package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Address struct {
	Recipient string `json:"recipient"`
	Phone     string `json:"phone"`
	City      string `json:"city"`
	Postcode  string `json:"postcode"`
	Street    string `json:"street"`
}
type Line struct {
	Item
	Name      string `json:"name"`
	ColorName string `json:"colorName"`
	Price     int64  `json:"price"`
	ListPrice int64  `json:"listPrice,omitempty"`
}
type Order struct {
	ID             string  `json:"id"`
	Status         string  `json:"status"`
	Address        Address `json:"address"`
	Lines          []Line  `json:"lines"`
	Subtotal       int64   `json:"subtotal"`
	Shipping       int64   `json:"shipping"`
	Total          int64   `json:"total"`
	Created        int64   `json:"created"`
	Email          string  `json:"email,omitempty"`
	BuyerConfirmed bool    `json:"buyerConfirmed"`
	PointsUsed     int64   `json:"pointsUsed"`
	PointsEarned   int64   `json:"pointsEarned"`
}
type checkoutInput struct {
	RequestID string
	Address   Address
	AddressID string `json:"addressId,omitempty"`
	Points    int64  `json:"points,omitempty"`
	Items     []Item
	Total     *int64
}
type scanner interface{ Scan(...any) error }

const fields = "o.id,o.status,o.address,o.lines,o.subtotal,o.shipping,o.total,o.created,o.buyer_confirmed_at IS NOT NULL,o.points_used,o.points_earned"

var requestPattern = regexp.MustCompile(`^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)
var postcodePattern = regexp.MustCompile(`^[0-9]{5}$`)
var phonePattern = regexp.MustCompile(`^\+?[0-9 ()-]+$`)
var nonDigit = regexp.MustCompile(`[^0-9]`)

func (app *App) scanOrder(s scanner, extras ...any) (Order, error) {
	var o Order
	var encrypted, lines []byte
	var created time.Time
	if err := s.Scan(append([]any{&o.ID, &o.Status, &encrypted, &lines, &o.Subtotal, &o.Shipping, &o.Total, &created, &o.BuyerConfirmed, &o.PointsUsed, &o.PointsEarned}, extras...)...); err != nil {
		return o, err
	}
	clear, err := app.seal(o.ID, encrypted, false)
	if err != nil {
		return o, err
	}
	if err = json.Unmarshal(clear, &o.Address); err != nil {
		return o, err
	}
	if err = json.Unmarshal(lines, &o.Lines); err != nil {
		return o, err
	}
	o.Created = created.UnixMilli()
	return o, nil
}
func (app *App) orders(ctx context.Context, user string, admin bool, filter string) ([]Order, error) {
	rows, err := app.DB.QueryContext(ctx, `SELECT `+fields+`,CASE WHEN $1 THEN u.email ELSE '' END FROM orders o JOIN users u ON u.id=o.user_id WHERE ($1 OR o.user_id=$2) AND
 ($3='' OR o.status=$3 OR o.status='pending' AND ($3='submitted' AND o.buyer_confirmed_at IS NOT NULL OR $3='waiting' AND o.buyer_confirmed_at IS NULL))
 ORDER BY o.created DESC,o.id DESC LIMIT 100`, admin, user, filter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	orders := []Order{}
	for rows.Next() {
		var email string
		o, err := app.scanOrder(rows, &email)
		if err != nil {
			return nil, err
		}
		o.Email = email
		orders = append(orders, o)
	}
	return orders, rows.Err()
}
func (app *App) checkout(ctx context.Context, user string, in checkoutInput) (Order, error) {
	var out Order
	if !requestPattern.MatchString(in.RequestID) || in.Total == nil || *in.Total < 0 || in.Points < 0 ||
		(in.AddressID != "" && !imageID.MatchString(in.AddressID)) || len(in.Items) < 1 || len(in.Items) > 50 {
		return out, fail(400, "Periksa alamat, poin, dan isi bag.")
	}
	if in.AddressID == "" && !normalizeAddress(&in.Address) {
		return out, fail(400, "Lengkapi alamat pengiriman dan nomor HP penerima.")
	}
	slices.SortFunc(in.Items, func(a, b Item) int {
		return cmp.Or(strings.Compare(a.ID, b.ID), cmp.Compare(a.Color, b.Color), strings.Compare(a.Size, b.Size))
	})
	serialized, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	signature := hash(string(serialized))
	err = trans(ctx, app.DB, func(tx *sql.Tx) error {
		id, err := lockAccountBasket(ctx, tx, user)
		if err != nil {
			return err
		}
		var existing string
		out, err = app.scanOrder(tx.QueryRowContext(ctx, "SELECT "+fields+",o.request_hash FROM orders o WHERE o.user_id=$1 AND o.request_id=$2", user, in.RequestID), &existing)
		if err == nil {
			if existing != signature {
				return fail(409, "ID checkout sudah dipakai dengan data berbeda.")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		a := in.Address
		if in.AddressID != "" {
			var raw []byte
			err := tx.QueryRowContext(ctx, "SELECT body FROM customer_addresses WHERE id=$1 AND user_id=$2", in.AddressID, user).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				return fail(404, "Alamat pengiriman tidak ditemukan.")
			}
			if err != nil {
				return err
			}
			saved, err := app.decodeAddress(in.AddressID, raw)
			if err != nil {
				return err
			}
			a = saved.Address
		}
		if !normalizeAddress(&a) {
			return fail(400, "Lengkapi alamat pengiriman dan nomor HP penerima.")
		}
		var balance int64
		var phone bool
		if err = tx.QueryRowContext(ctx, "SELECT loyalty_balance,phone_encrypted IS NOT NULL FROM users WHERE id=$1 FOR UPDATE", user).Scan(&balance, &phone); err != nil {
			return err
		}
		if !phone {
			return fail(409, "Lengkapi nomor HP di profil sebelum checkout.")
		}
		if in.Points > max(0, balance) {
			return fail(409, "Saldo poin berubah. Muat ulang dan coba lagi.")
		}
		b, err := basket(ctx, tx, id)
		if err != nil {
			return err
		}
		if b.Unavailable || !slices.Equal(b.Cart, in.Items) {
			return fail(409, "Isi bag atau stok berubah. Periksa kembali sebelum checkout.")
		}
		lines := []Line{}
		subtotal, gross, cost := int64(0), int64(0), int64(0)
		costComplete := true
		for _, i := range b.Cart {
			var body []byte
			err = tx.QueryRowContext(ctx, "SELECT data FROM products WHERE id=$1 AND active FOR SHARE", i.ID).Scan(&body)
			if errors.Is(err, sql.ErrNoRows) {
				return fail(409, "Produk sudah tidak tersedia.")
			}
			if err != nil {
				return err
			}
			var p Product
			if err = json.Unmarshal(body, &p); err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `UPDATE inventory SET quantity=quantity-$4 WHERE product_id=$1 AND color=$2 AND size=$3 AND quantity>=$4`, i.ID, i.Color, i.Size, i.Quantity)
			if err != nil {
				return err
			}
			count, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return fail(409, "Stok berubah. Periksa kembali isi bag.")
			}
			price := p.effectivePrice()
			qty := int64(i.Quantity)
			lines = append(lines, Line{Item: i, Name: p.Name, ColorName: p.Colors[i.Color].Name, Price: price, ListPrice: p.Price})
			subtotal += price * qty
			gross += p.Price * qty
			if p.UnitCost == nil {
				costComplete = false
			} else {
				cost += *p.UnitCost * qty
			}
		}
		fee, err := shipping(ctx, tx, subtotal)
		if err != nil {
			return err
		}
		if in.Points > subtotal || b.Subtotal != subtotal || b.Shipping != fee || *in.Total != subtotal+fee-in.Points {
			return fail(409, "Harga atau ongkir berubah. Periksa kembali isi bag.")
		}
		total := subtotal + fee - in.Points
		var qr *string
		if total > 0 {
			var image string
			err = tx.QueryRowContext(ctx, "SELECT image_id FROM payment_config WHERE singleton").Scan(&image)
			if errors.Is(err, sql.ErrNoRows) {
				return fail(503, "QR pembayaran belum tersedia. Hubungi L’MOR.")
			}
			if err != nil {
				return err
			}
			qr = &image
		}
		orderID := token()
		address, err := json.Marshal(a)
		if err != nil {
			return err
		}
		encrypted, err := app.seal(orderID, address, true)
		if err != nil {
			return err
		}
		items, err := json.Marshal(lines)
		if err != nil {
			return err
		}
		var created time.Time
		var totalCost *int64
		if costComplete {
			totalCost = &cost
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO orders(id,user_id,request_id,request_hash,status,address,lines,subtotal,shipping,total,gross,unit_cost_total,points_used,payment_image_id,buyer_confirmed_at)
  VALUES($1,$2,$3,$4,'pending',$5,$6::jsonb,$7,$8,$9,$10,$11,$12,$13,CASE WHEN $14::boolean THEN now() END) RETURNING created`, orderID, user, in.RequestID, signature, encrypted, string(items), subtotal, fee, total, gross, totalCost, in.Points, qr, total == 0).Scan(&created)
		if err != nil {
			return err
		}
		if err = loyaltyChange(ctx, tx, user, orderID, "redeem", -in.Points); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM basket_items WHERE basket=$1", id); err != nil {
			return err
		}
		out = Order{ID: orderID, Status: "pending", Address: a, Lines: lines, Subtotal: subtotal, Shipping: fee, Total: total, Created: created.UnixMilli(), BuyerConfirmed: total == 0, PointsUsed: in.Points}
		return nil
	})
	return out, err
}

type orderInput struct{ ID, Status string }

func (app *App) updateOrder(ctx context.Context, actor string, in orderInput) error {
	if !imageID.MatchString(in.ID) {
		return fail(400, "ID pesanan tidak valid.")
	}
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		var status, user string
		var raw []byte
		var claimed bool
		var subtotal, used, earned int64
		err := tx.QueryRowContext(ctx, "SELECT status,lines,user_id,buyer_confirmed_at IS NOT NULL,subtotal,points_used,points_earned FROM orders WHERE id=$1 FOR UPDATE", in.ID).Scan(&status, &raw, &user, &claimed, &subtotal, &used, &earned)
		if errors.Is(err, sql.ErrNoRows) {
			return fail(404, "Pesanan tidak ditemukan.")
		}
		if err != nil {
			return err
		}
		if !(status == "pending" && (in.Status == "confirmed" || in.Status == "cancelled") || status == "confirmed" && (in.Status == "shipped" || in.Status == "cancelled")) {
			return fail(409, "Perubahan status tidak diizinkan.")
		}
		if in.Status == "confirmed" && !claimed {
			return fail(409, "Pelanggan belum mengirim konfirmasi pembayaran.")
		}
		if in.Status == "confirmed" || in.Status == "cancelled" {
			var locked string
			if err = tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", user).Scan(&locked); err != nil {
				return err
			}
		}
		if in.Status == "confirmed" {
			earned = (subtotal - used) / 100
			if err = loyaltyChange(ctx, tx, user, in.ID, "earn", earned); err != nil {
				return err
			}
		}
		if in.Status == "cancelled" {
			if err = loyaltyChange(ctx, tx, user, in.ID, "return", used); err != nil {
				return err
			}
			if err = loyaltyChange(ctx, tx, user, in.ID, "reverse", -earned); err != nil {
				return err
			}
			var lines []Line
			if err = json.Unmarshal(raw, &lines); err != nil {
				return err
			}
			for _, line := range lines {
				if _, err = tx.ExecContext(ctx, "UPDATE inventory SET quantity=quantity+$4 WHERE product_id=$1 AND color=$2 AND size=$3", line.ID, line.Color, line.Size, line.Quantity); err != nil {
					return err
				}
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE orders SET status=$2,recognized_at=CASE WHEN $2='confirmed' THEN now() ELSE recognized_at END,points_earned=$3 WHERE id=$1", in.ID, in.Status, earned); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "order.status", in.ID, map[string]string{"from": status, "to": in.Status})
	})
}

func (app *App) claimPayment(ctx context.Context, user, id string) error {
	if !imageID.MatchString(id) {
		return fail(404, "Pesanan tidak ditemukan.")
	}
	res, err := app.DB.ExecContext(ctx, `UPDATE orders SET buyer_confirmed_at=COALESCE(buyer_confirmed_at,now())
 WHERE id=$1 AND user_id=$2 AND status='pending'`, id, user)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fail(404, "Pesanan tidak tersedia untuk dikonfirmasi.")
	}
	return nil
}

func (app *App) paymentAlerts(ctx context.Context) (map[string]int, error) {
	var submitted, unsubmitted int
	err := app.DB.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE buyer_confirmed_at IS NOT NULL),
 count(*) FILTER(WHERE buyer_confirmed_at IS NULL) FROM orders WHERE status='pending'`).Scan(&submitted, &unsubmitted)
	return map[string]int{"submitted": submitted, "unsubmitted": unsubmitted}, err
}
