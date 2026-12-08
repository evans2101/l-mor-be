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
	"unicode/utf8"
)

type Color struct {
	Name string `json:"name"`
	Hex  string `json:"hex"`
}
type Discount struct {
	Kind  string `json:"kind"`
	Value int64  `json:"value"`
}
type Product struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Category    string    `json:"category"`
	Type        string    `json:"type"`
	Gender      string    `json:"gender"`
	Price       int64     `json:"price"`
	SalePrice   int64     `json:"salePrice,omitempty"`
	Discount    *Discount `json:"discount,omitempty"`
	UnitCost    *int64    `json:"unitCost,omitempty"`
	Image       string    `json:"image"`
	Colors      []Color   `json:"colors"`
	Description string    `json:"description"`
	Fit         string    `json:"fit"`
	Material    string    `json:"material"`
	Badge       string    `json:"badge,omitempty"`
}

func (p Product) effectivePrice() int64 {
	if p.Discount == nil {
		return p.Price
	}
	if p.Discount.Kind == "percent" {
		return p.Price - p.Price*p.Discount.Value/100
	}
	return p.Price - p.Discount.Value
}
func (p Product) view(admin bool) Product {
	p.SalePrice = p.effectivePrice()
	if !admin {
		p.UnitCost = nil
	}
	return p
}

type Stock struct {
	Color    int    `json:"color"`
	Size     string `json:"size"`
	Quantity int    `json:"quantity"`
}
type CatalogEntry struct {
	Product  Product `json:"product"`
	Active   bool    `json:"active"`
	Revision int     `json:"revision"`
	Stock    []Stock `json:"stock"`
}

var sizes = []string{"XS", "S", "M", "L", "XL", "XXL"}
var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
var imageID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func length(s string, min, max int) bool {
	n := utf8.RuneCountInString(strings.TrimSpace(s))
	return n >= min && n <= max && !strings.ContainsRune(s, 0)
}
func insertProduct(ctx context.Context, q queried, p Product, active bool, stock int) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err = q.ExecContext(ctx, "INSERT INTO products(id,data,active) VALUES($1,$2::jsonb,$3)", p.ID, string(body), active); err != nil {
		return err
	}
	return ensureVariants(ctx, q, p, stock)
}
func ensureVariants(ctx context.Context, q queried, p Product, stock int) error {
	for color := range p.Colors {
		_, err := q.ExecContext(ctx, `INSERT INTO inventory(product_id,color,size,quantity)
  SELECT $1,$2,s,$3 FROM unnest(ARRAY['XS','S','M','L','XL','XXL']) s ON CONFLICT DO NOTHING`, p.ID, color, stock)
		if err != nil {
			return err
		}
	}
	return nil
}
func catalog(ctx context.Context, q queried, admin bool, id string) ([]CatalogEntry, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.data,p.active,p.revision,
 COALESCE((SELECT jsonb_agg(jsonb_build_object('color',i.color,'size',i.size,'quantity',i.quantity) ORDER BY i.color,i.size)
 FROM inventory i WHERE i.product_id=p.id AND ($1 OR $2<>'')),'[]'::jsonb)
 FROM products p WHERE ($1 OR p.active) AND ($2='' OR p.id=$2)
 ORDER BY CASE WHEN $1 THEN p.updated ELSE p.created END DESC,p.id`, admin, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CatalogEntry{}
	for rows.Next() {
		var e CatalogEntry
		var body, stock []byte
		if err = rows.Scan(&body, &e.Active, &e.Revision, &stock); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(body, &e.Product); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(stock, &e.Stock); err != nil {
			return nil, err
		}
		e.Product = e.Product.view(admin)
		out = append(out, e)
	}
	return out, rows.Err()
}

type productInput struct {
	Product  Product
	Active   *bool
	Revision int
}

func (app *App) saveProduct(ctx context.Context, actor string, in productInput) (map[string]any, error) {
	p := in.Product
	p.SalePrice = 0
	if p.UnitCost != nil && (*p.UnitCost < 0 || *p.UnitCost > 100000000) {
		return nil, fail(400, "Harga pokok tidak valid.")
	}
	if d := p.Discount; d != nil {
		if d.Value < 1 || !(d.Kind == "percent" && d.Value <= 99 || d.Kind == "fixed" && d.Value < p.Price) || p.effectivePrice() < 1 {
			return nil, fail(400, "Diskon harus menghasilkan harga jual di atas Rp 0.")
		}
	}
	top := p.Category == "tops" && slices.Contains([]string{"tee", "shirt", "hoodie", "jacket"}, p.Type)
	bottom := p.Category == "bottoms" && slices.Contains([]string{"trousers", "denim", "cargo", "shorts"}, p.Type)
	if in.Active == nil || in.Revision < 0 || !validSlug(p.ID) || (!top && !bottom) ||
		!slices.Contains([]string{"male", "female", "unisex"}, p.Gender) || p.Price < 1000 || p.Price > 100000000 ||
		!length(p.Name, 1, 120) || !length(p.Material, 1, 100) || !length(p.Fit, 1, 80) || !length(p.Description, 1, 1000) || !length(p.Badge, 0, 32) ||
		len(p.Colors) < 1 || len(p.Colors) > 10 {
		return nil, fail(400, "Data produk tidak valid.")
	}
	names := map[string]bool{}
	for i, c := range p.Colors {
		c.Name = strings.TrimSpace(c.Name)
		key := strings.ToLower(c.Name)
		if names[key] || !length(c.Name, 1, 60) || !hexColor.MatchString(c.Hex) {
			return nil, fail(400, "Warna harus unik dan memakai kode #RRGGBB.")
		}
		names[key] = true
		p.Colors[i] = c
	}
	err := trans(ctx, app.DB, func(tx *sql.Tx) error {
		if err := validateImage(ctx, tx, p.Image); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1)::bigint)", p.ID); err != nil {
			return err
		}
		var old []byte
		var rev int
		err := tx.QueryRowContext(ctx, "SELECT data,revision FROM products WHERE id=$1 FOR UPDATE", p.ID).Scan(&old, &rev)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if rev != in.Revision {
			return fail(409, "Data berubah. Muat ulang sebelum menyimpan.")
		}
		action := "catalog.create"
		if rev == 0 {
			if err := insertProduct(ctx, tx, p, *in.Active, 0); err != nil {
				return err
			}
		} else {
			var previous Product
			if err = json.Unmarshal(old, &previous); err != nil {
				return err
			}
			for i, c := range previous.Colors {
				if i >= len(p.Colors) || p.Colors[i].Name != c.Name {
					return fail(409, "Warna lama dipertahankan untuk riwayat pesanan. Warna baru bisa ditambahkan.")
				}
			}
			body, err := json.Marshal(p)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE products SET data=$2::jsonb,active=$3,revision=revision+1,updated=now() WHERE id=$1", p.ID, string(body), *in.Active); err != nil {
				return err
			}
			if err = ensureVariants(ctx, tx, p, 0); err != nil {
				return err
			}
			action = "catalog.update"
		}
		return audit(ctx, tx, actor, action, p.ID, map[string]any{"active": *in.Active, "price": p.Price, "discount": p.Discount, "unitCost": p.UnitCost})
	})
	return map[string]any{"id": p.ID, "revision": in.Revision + 1}, err
}

type variantChange struct {
	Color    int    `json:"color"`
	Size     string `json:"size"`
	Quantity *int   `json:"quantity"`
	Expected *int   `json:"expected"`
}
type stockInput struct {
	variantChange
	ID      string
	Reason  string
	Changes []variantChange
}

func (app *App) adjust(ctx context.Context, actor string, in stockInput) error {
	if !validSlug(in.ID) || !length(in.Reason, 5, 180) {
		return fail(400, "Data penyesuaian stok tidak valid.")
	}
	changes := in.Changes
	if changes == nil {
		changes = []variantChange{in.variantChange}
	}
	if len(changes) < 1 || len(changes) > 60 {
		return fail(400, "Pilih 1–60 varian untuk disimpan.")
	}
	seen := map[[2]int]bool{}
	for _, v := range changes {
		size := slices.Index(sizes, v.Size)
		key := [2]int{v.Color, size}
		if seen[key] || v.Color < 0 || v.Color > 9 || size < 0 || v.Quantity == nil || v.Expected == nil ||
			*v.Quantity < 0 || *v.Quantity > 1000000 || *v.Expected < 0 || *v.Expected > 1000000 {
			return fail(400, "Jumlah stok atau varian tidak valid.")
		}
		seen[key] = true
	}
	slices.SortFunc(changes, func(a, b variantChange) int {
		return cmp.Or(cmp.Compare(a.Color, b.Color), strings.Compare(a.Size, b.Size))
	})
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		for _, v := range changes {
			res, err := tx.ExecContext(ctx, `UPDATE inventory SET quantity=$4 WHERE product_id=$1 AND color=$2 AND size=$3 AND quantity=$5`, in.ID, v.Color, v.Size, *v.Quantity, *v.Expected)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return fail(409, "Stok salah satu varian berubah. Muat ulang sebelum menyimpan lagi.")
			}
		}
		return audit(ctx, tx, actor, "inventory.adjust", in.ID, map[string]any{"changes": changes, "reason": strings.TrimSpace(in.Reason)})
	})
}
