package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
)

type Item struct {
	ID       string `json:"id"`
	Color    int    `json:"color"`
	Size     string `json:"size"`
	Quantity int    `json:"quantity"`
}
type Basket struct {
	Cart        []Item    `json:"cart"`
	Favorites   []string  `json:"favorites"`
	Products    []Product `json:"products"`
	Subtotal    int64     `json:"subtotal"`
	Shipping    int64     `json:"shipping"`
	Total       int64     `json:"total"`
	Unavailable bool      `json:"unavailable"`
}
type shippingPolicy struct {
	Flat     int64
	FreeFrom int64
}

func shipping(ctx context.Context, q queried, subtotal int64) (int64, error) {
	var body []byte
	var policy shippingPolicy
	if err := q.QueryRowContext(ctx, "SELECT value->'shipping' FROM content WHERE key='storefront'").Scan(&body); err != nil {
		return 0, err
	}
	if err := json.Unmarshal(body, &policy); err != nil {
		return 0, err
	}
	if subtotal == 0 || subtotal >= policy.FreeFrom {
		return 0, nil
	}
	return policy.Flat, nil
}
func lockAccountBasket(ctx context.Context, tx *sql.Tx, user string) (string, error) {
	id := token()
	if _, err := tx.ExecContext(ctx, "INSERT INTO baskets(id,user_id) VALUES($1,$2) ON CONFLICT(user_id) DO NOTHING", id, user); err != nil {
		return "", err
	}
	err := tx.QueryRowContext(ctx, "SELECT id FROM baskets WHERE user_id=$1 FOR UPDATE", user).Scan(&id)
	return id, err
}
func mergeBasket(ctx context.Context, tx *sql.Tx, user, guest string) error {
	if guest == "" {
		return nil
	}
	id, err := lockAccountBasket(ctx, tx, user)
	if err != nil {
		return err
	}
	var existing string
	err = tx.QueryRowContext(ctx, "SELECT id FROM baskets WHERE id=$1 AND expires>now() FOR UPDATE", guest).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO basket_items(basket,product,color,size,qty)
 SELECT $1,old.product,old.color,old.size,LEAST(old.qty,i.quantity) FROM basket_items old
 JOIN inventory i ON (i.product_id,i.color,i.size)=(old.product,old.color,old.size) JOIN products p ON p.id=i.product_id
 WHERE old.basket=$2 AND i.quantity>0 AND p.active ORDER BY old.product,old.color,old.size
 LIMIT GREATEST(0,50-(SELECT count(*) FROM basket_items WHERE basket=$1))
 ON CONFLICT(basket,product,color,size) DO UPDATE SET qty=LEAST(20,EXCLUDED.qty+basket_items.qty)`, id, guest); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO favorites(basket,product) SELECT $1,product FROM favorites WHERE basket=$2 ORDER BY product
 LIMIT GREATEST(0,200-(SELECT count(*) FROM favorites WHERE basket=$1)) ON CONFLICT DO NOTHING`, id, guest); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM baskets WHERE id=$1", guest)
	return err
}
func basket(ctx context.Context, q queried, id string) (Basket, error) {
	out := Basket{Cart: []Item{}, Favorites: []string{}, Products: []Product{}}
	if id == "" {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT b.product,b.color,b.size,b.qty,p.data,p.active,i.quantity FROM basket_items b JOIN products p ON p.id=b.product
 JOIN inventory i ON (i.product_id,i.color,i.size)=(b.product,b.color,b.size)
 WHERE b.basket=$1 ORDER BY b.product COLLATE "C",b.color,b.size COLLATE "C"`, id)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for rows.Next() {
		var item Item
		var data []byte
		var active bool
		var available int
		if err = rows.Scan(&item.ID, &item.Color, &item.Size, &item.Quantity, &data, &active, &available); err != nil {
			rows.Close()
			return out, err
		}
		out.Cart = append(out.Cart, item)
		if !active || item.Quantity > available {
			out.Unavailable = true
		}
		if !active {
			continue
		}
		var p Product
		if err = json.Unmarshal(data, &p); err != nil {
			rows.Close()
			return out, err
		}
		if !seen[p.ID] {
			out.Products = append(out.Products, p.view(false))
			seen[p.ID] = true
		}
		out.Subtotal += p.effectivePrice() * int64(item.Quantity)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows, err = q.QueryContext(ctx, "SELECT f.product FROM favorites f JOIN products p ON p.id=f.product WHERE f.basket=$1 AND p.active ORDER BY f.product", id)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var product string
		if err = rows.Scan(&product); err != nil {
			rows.Close()
			return out, err
		}
		out.Favorites = append(out.Favorites, product)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	out.Shipping, err = shipping(ctx, q, out.Subtotal)
	out.Total = out.Subtotal + out.Shipping
	return out, err
}
func (app *App) readBasket(r *http.Request, u *User) (Basket, error) {
	ctx := r.Context()
	var id string
	var err error
	if u != nil && u.Role == "enduser" {
		err = app.DB.QueryRowContext(ctx, "SELECT id FROM baskets WHERE user_id=$1", u.ID).Scan(&id)
	} else if guest := app.cookie(r, "guest"); guest != "" {
		err = app.DB.QueryRowContext(ctx, "SELECT id FROM baskets WHERE id=$1 AND expires>now()", guest).Scan(&id)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Basket{}, err
	}
	return basket(ctx, app.DB, id)
}

type basketInput struct {
	Action string
	Item
	Favorite *bool
}

func (app *App) editBasket(w http.ResponseWriter, r *http.Request, user *User, in basketInput) (Basket, error) {
	var out Basket
	if user != nil && user.Role != "enduser" {
		return out, fail(403, "Gunakan akun pelanggan untuk keranjang.")
	}
	if !validSlug(in.ID) {
		return out, fail(400, "Produk tidak valid.")
	}
	if in.Action != "favorite" && (in.Color < 0 || in.Color > 9 || !slices.Contains(sizes, in.Size) || in.Quantity < 0 || in.Quantity > 20) {
		return out, fail(400, "Varian tidak valid.")
	}
	ctx := r.Context()
	guest := app.cookie(r, "guest")
	created := ""
	if user == nil && guest == "" {
		if err := app.limit(ctx, "guest:create", 300, 60); err != nil {
			return out, err
		}
	}
	err := trans(ctx, app.DB, func(tx *sql.Tx) error {
		id := guest
		var err error
		if user != nil {
			id, err = lockAccountBasket(ctx, tx, user.ID)
			if err != nil {
				return err
			}
		} else {
			err = tx.QueryRowContext(ctx, "SELECT id FROM baskets WHERE id=$1 AND expires>now() FOR UPDATE", guest).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				created = token()
				id = hash(created)
				if _, err = tx.ExecContext(ctx, "INSERT INTO baskets(id,expires) VALUES($1,now()+interval '14 days')", id); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
		switch in.Action {
		case "favorite":
			if in.Favorite == nil {
				return fail(400, "Status favorit diperlukan.")
			}
			if *in.Favorite {
				res, err := tx.ExecContext(ctx, `INSERT INTO favorites(basket,product) SELECT $1,id FROM products WHERE id=$2 AND active
    AND (SELECT count(*) FROM favorites WHERE basket=$1)<200 ON CONFLICT DO NOTHING`, id, in.ID)
				if err != nil {
					return err
				}
				count, err := res.RowsAffected()
				if err != nil {
					return err
				}
				if count == 0 {
					var exists bool
					err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM favorites WHERE basket=$1 AND product=$2)", id, in.ID).Scan(&exists)
					if err != nil {
						return err
					}
					if !exists {
						return fail(409, "Produk tidak tersedia atau batas favorit tercapai.")
					}
				}
			} else if _, err = tx.ExecContext(ctx, "DELETE FROM favorites WHERE basket=$1 AND product=$2", id, in.ID); err != nil {
				return err
			}
		case "add", "quantity":
			if in.Action == "quantity" && in.Quantity == 0 {
				_, err = tx.ExecContext(ctx, "DELETE FROM basket_items WHERE basket=$1 AND product=$2 AND color=$3 AND size=$4", id, in.ID, in.Color, in.Size)
				if err != nil {
					return err
				}
				break
			}
			var current, available int
			err = tx.QueryRowContext(ctx, `SELECT i.quantity,COALESCE(b.qty,0) FROM inventory i JOIN products p ON p.id=i.product_id
   LEFT JOIN basket_items b ON (b.product,b.color,b.size,b.basket)=(i.product_id,i.color,i.size,$1)
   WHERE i.product_id=$2 AND i.color=$3 AND i.size=$4 AND p.active`, id, in.ID, in.Color, in.Size).Scan(&available, &current)
			if errors.Is(err, sql.ErrNoRows) {
				return fail(409, "Varian sudah tidak tersedia.")
			}
			if err != nil {
				return err
			}
			qty := in.Quantity
			if in.Action == "add" {
				if qty < 1 {
					return fail(400, "Jumlah tidak valid.")
				}
				qty += current
			}
			if qty > 20 || qty > available {
				return fail(409, "Jumlah melebihi stok atau batas per varian.")
			}
			if current == 0 {
				var count int
				if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM basket_items WHERE basket=$1", id).Scan(&count); err != nil {
					return err
				}
				if count >= 50 {
					return fail(409, "Bag sudah berisi 50 varian.")
				}
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO basket_items(basket,product,color,size,qty) VALUES($1,$2,$3,$4,$5)
   ON CONFLICT(basket,product,color,size) DO UPDATE SET qty=EXCLUDED.qty`, id, in.ID, in.Color, in.Size, qty); err != nil {
				return err
			}
		default:
			return fail(400, "Aksi keranjang tidak valid.")
		}
		out, err = basket(ctx, tx, id)
		return err
	})
	if err == nil && created != "" {
		app.setCookie(w, "guest", created, 14*24*60*60)
	}
	return out, err
}
