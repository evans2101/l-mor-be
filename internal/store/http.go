package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"
)

func decode(w http.ResponseWriter, r *http.Request, out any) error {
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" {
		return fail(415, "Gunakan application/json.")
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if err = d.Decode(out); err == nil && d.Decode(new(any)) == io.EOF {
		return nil
	}
	return fail(400, "Format data tidak valid.")
}

type Content struct {
	Content  json.RawMessage `json:"content"`
	Revision int             `json:"revision"`
}

func storefront(ctx context.Context, q queried) (Content, error) {
	var out Content
	var raw []byte
	err := q.QueryRowContext(ctx, "SELECT value,revision FROM content WHERE key='storefront'").Scan(&raw, &out.Revision)
	out.Content = raw
	return out, err
}

type editorialBlock struct {
	Title, Label, Description, Image, SmallImage, PortraitImage, Alt, Tagline string
	Paragraphs                                                                []string
}
type collectionBlock struct {
	Name, Title, Description, Heading, Intro, Type string
	Products                                       []string
	Advice                                         [][2]string
}
type lookBlock struct {
	Name, Description string
	Pieces            []string
}
type storefrontValue struct {
	Collections, Programs  map[string]collectionBlock
	Featured               []string
	Hero, Editorial, About editorialBlock
	Looks                  []lookBlock
	Shipping               shippingPolicy
}

var seedMedia = []string{"tee-white", "tee-washed", "shirt-sage", "shirt-oxford", "hoodie", "jacket", "trousers", "denim", "chino", "denim-light", "atelier", "campaign", "campaign-small", "campaign-portrait", "cotton-detail"}

func validateImage(ctx context.Context, q queried, value string) error {
	if slices.Contains(seedMedia, value) {
		return nil
	}
	id := strings.TrimPrefix(value, "upload-")
	if id != value && imageID.MatchString(id) {
		var exists bool
		if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM media WHERE id=$1)", id).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
	}
	return fail(400, "Pilih gambar yang tersedia di pustaka media.")
}
func (app *App) saveContent(ctx context.Context, actor string, input Content) error {
	var value storefrontValue
	if input.Revision < 1 || json.Unmarshal(input.Content, &value) != nil || len(value.Featured) > 24 || len(value.Looks) > 16 ||
		len(value.Collections) > 24 || len(value.Programs) > 12 || value.Shipping.Flat < 0 || value.Shipping.Flat > 1000000 ||
		value.Shipping.FreeFrom < 1 || value.Shipping.FreeFrom > 100000000 {
		return fail(400, "Konten atau pengaturan ongkir tidak valid.")
	}
	for _, block := range []editorialBlock{value.Hero, value.Editorial, value.About} {
		if !length(block.Title, 1, 180) {
			return fail(400, "Judul konten wajib diisi.")
		}
	}
	if value.Featured == nil || value.Looks == nil || value.Collections == nil || value.Programs == nil || value.About.Paragraphs == nil {
		return fail(400, "Struktur konten belum lengkap.")
	}
	for _, id := range value.Featured {
		if !validSlug(id) {
			return fail(400, "Slug produk tidak valid.")
		}
	}
	for _, look := range value.Looks {
		if !length(look.Name, 1, 120) || !length(look.Description, 1, 600) || look.Pieces == nil || len(look.Pieces) > 12 {
			return fail(400, "Lookbook tidak valid.")
		}
		for _, id := range look.Pieces {
			if !validSlug(id) {
				return fail(400, "Slug lookbook tidak valid.")
			}
		}
	}
	for _, blocks := range []map[string]collectionBlock{value.Collections, value.Programs} {
		for key, b := range blocks {
			switch key {
			case "/", "/api", "/admin", "/account", "/catalog", "/cart", "/lookbook", "/about", "/product", "/media":
				return fail(400, "Path konten sudah dipakai.")
			}
			if !strings.HasPrefix(key, "/") || !validSlug(strings.TrimPrefix(key, "/")) || !length(b.Name, 1, 120) || !length(b.Heading, 1, 180) || b.Advice == nil {
				return fail(400, "Data halaman koleksi atau program tidak valid.")
			}
			if _, conflict := value.Collections[key]; conflict && value.Programs[key].Name != "" {
				return fail(400, "Path koleksi dan program harus unik.")
			}
		}
	}
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		media := []string{value.Hero.Image, value.Hero.SmallImage, value.Hero.PortraitImage, value.Editorial.Image, value.About.Image}
		for _, path := range media {
			if id, ok := strings.CutPrefix(path, "/media/"); ok && strings.HasSuffix(id, ".webp") {
				if err := validateImage(ctx, tx, strings.TrimSuffix(id, ".webp")); err != nil {
					return err
				}
				continue
			}
			if id, ok := strings.CutPrefix(path, "/api/media/"); ok && imageID.MatchString(strings.TrimSuffix(id, "/")) {
				if err := validateImage(ctx, tx, "upload-"+strings.TrimSuffix(id, "/")); err != nil {
					return err
				}
				continue
			}
			return fail(400, "URL gambar konten harus berasal dari pustaka media L’MOR.")
		}
		res, err := tx.ExecContext(ctx, "UPDATE content SET value=$1::jsonb,revision=revision+1 WHERE key='storefront' AND revision=$2", string(input.Content), input.Revision)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fail(409, "Konten sudah berubah. Muat ulang dan coba lagi.")
		}
		return audit(ctx, tx, actor, "content.update", "storefront", map[string]int{"revision": input.Revision + 1})
	})
}

type Partner struct {
	ID      string `json:"id"`
	Program string `json:"program"`
	Name    string `json:"name"`
	Email   string `json:"email"`
	City    string `json:"city"`
	Channel string `json:"channel"`
	Status  string `json:"status"`
	Created int64  `json:"created"`
}

func (app *App) partner(ctx context.Context, in Partner) (string, error) {
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	if !strings.HasPrefix(in.Program, "/") || !validSlug(strings.TrimPrefix(in.Program, "/")) || !validEmail(in.Email) ||
		!length(in.Name, 2, 100) || !length(in.City, 2, 80) || !length(in.Channel, 2, 300) {
		return "", fail(400, "Data pendaftaran belum lengkap.")
	}
	if err := app.limit(ctx, "partner:all", 150, 60); err != nil {
		return "", err
	}
	if err := app.limit(ctx, "partner:"+in.Email, 4, 3600); err != nil {
		return "", err
	}
	id := token()
	res, err := app.DB.ExecContext(ctx, `INSERT INTO partner_requests(id,program,name,email,city,channel)
 SELECT $1,$2,$3,$4,$5,$6 FROM content WHERE key='storefront' AND (value->'programs') ? $2`, id, in.Program, strings.TrimSpace(in.Name), in.Email, strings.TrimSpace(in.City), strings.TrimSpace(in.Channel))
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "", fail(404, "Program tidak tersedia.")
	}
	return id, nil
}
func (app *App) partners(ctx context.Context) ([]Partner, error) {
	rows, err := app.DB.QueryContext(ctx, "SELECT id,program,name,email,city,channel,status,created FROM partner_requests ORDER BY created DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Partner{}
	for rows.Next() {
		var p Partner
		var created time.Time
		if err = rows.Scan(&p.ID, &p.Program, &p.Name, &p.Email, &p.City, &p.Channel, &p.Status, &created); err != nil {
			return nil, err
		}
		p.Created = created.UnixMilli()
		out = append(out, p)
	}
	return out, rows.Err()
}
func (app *App) partnerStatus(ctx context.Context, actor string, in orderInput) error {
	if !imageID.MatchString(in.ID) || !slices.Contains([]string{"approved", "rejected"}, in.Status) {
		return fail(400, "Status kemitraan tidak valid.")
	}
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE partner_requests SET status=$2 WHERE id=$1 AND status='pending'", in.ID, in.Status)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fail(409, "Pendaftaran tidak tersedia untuk ditinjau.")
		}
		return audit(ctx, tx, actor, "partner.status", in.ID, map[string]string{"status": in.Status})
	})
}
func (app *App) read(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	action := r.PathValue("action")
	var data any
	var err error
	switch action {
	case "catalog", "product", "admin-catalog":
		admin := action == "admin-catalog"
		if admin {
			u, err := app.viewer(r)
			if err != nil {
				return err
			}
			if err = require(u, "superadmin"); err != nil {
				return err
			}
		}
		id := ""
		if action == "product" {
			id = r.URL.Query().Get("id")
			if !validSlug(id) {
				return fail(404, "Produk tidak ditemukan.")
			}
		}
		entries, err := catalog(ctx, app.DB, admin, id)
		if err != nil {
			return err
		}
		if admin {
			data = entries
		} else if id != "" {
			if len(entries) == 0 {
				return fail(404, "Produk tidak ditemukan.")
			}
			data = map[string]any{"product": entries[0].Product, "stock": entries[0].Stock}
		} else {
			products := make([]Product, 0, len(entries))
			for _, e := range entries {
				products = append(products, e.Product)
			}
			data = products
		}
	case "payment-qr":
		return app.paymentQR(w, r)
	case "content":
		data, err = storefront(ctx, app.DB)
	case "account", "orders", "basket", "admin-orders", "admin-audit", "admin-partners", "admin-media", "admin-finance", "customer-addresses", "loyalty", "admin-payment-alerts":
		u, err := app.viewer(r)
		if err != nil {
			return err
		}
		if strings.HasPrefix(action, "admin-") {
			if err = require(u, "superadmin"); err != nil {
				return err
			}
		}
		if action == "customer-addresses" || action == "loyalty" {
			if err = require(u, "enduser"); err != nil {
				return err
			}
		}
		switch action {
		case "account":
			data = map[string]any{"user": u}
		case "basket":
			data, err = app.readBasket(r, u)
		case "orders":
			if err = require(u, "enduser"); err != nil {
				return err
			}
			data, err = app.orders(ctx, u.ID, false, "")
		case "admin-orders":
			filter := r.URL.Query().Get("payment")
			if !slices.Contains([]string{"", "pending", "waiting", "submitted", "confirmed", "shipped", "cancelled"}, filter) {
				return fail(400, "Filter pesanan tidak valid.")
			}
			data, err = app.orders(ctx, "", true, filter)
		case "admin-audit":
			data, err = auditLog(ctx, app.DB)
		case "admin-partners":
			data, err = app.partners(ctx)
		case "admin-media":
			data, err = app.mediaList(ctx)
		case "customer-addresses":
			data, err = app.customerAddresses(ctx, u.ID)
		case "loyalty":
			data, err = app.loyalty(ctx, u.ID)
		case "admin-payment-alerts":
			data, err = app.paymentAlerts(ctx)
		case "admin-finance":
			data, err = app.finance(ctx, r.URL.Query())
		}
		if err != nil {
			return err
		}
	default:
		return fail(404, "API tidak ditemukan.")
	}
	if err != nil {
		return err
	}
	write(w, 200, data)
	return nil
}
func (app *App) mutate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	action := r.PathValue("action")
	var data any = map[string]bool{"ok": true}
	var err error
	status := 200
	switch action {
	case "register", "login":
		u, err := app.authenticate(w, r, action == "register")
		if err != nil {
			return err
		}
		data = u
		if action == "register" {
			status = 201
		}
	case "logout":
		if _, err = app.DB.ExecContext(ctx, "DELETE FROM sessions WHERE token=$1", app.cookie(r, "session")); err != nil {
			return err
		}
		app.setCookie(w, "session", "", -1)
	case "partner":
		var in Partner
		if err = decode(w, r, &in); err != nil {
			return err
		}
		id, err := app.partner(ctx, in)
		if err != nil {
			return err
		}
		data = map[string]string{"id": id}
		status = 201
	case "basket", "checkout", "product", "stock", "order", "admin-content", "partner-status", "finance-expense", "finance-void", "finance-order-cost", "customer-profile", "customer-address", "claim-payment":
		u, err := app.viewer(r)
		if err != nil {
			return err
		}
		if action != "basket" {
			role := "superadmin"
			if action == "checkout" || action == "customer-profile" || action == "customer-address" || action == "claim-payment" {
				role = "enduser"
			}
			if err = require(u, role); err != nil {
				return err
			}
		}
		if u != nil {
			if err = app.limit(ctx, "write:"+u.ID, 180, 60); err != nil {
				return err
			}
		}
		switch action {
		case "basket":
			var in basketInput
			if err = decode(w, r, &in); err == nil {
				data, err = app.editBasket(w, r, u, in)
			}
		case "customer-profile":
			var in profileInput
			if err = decode(w, r, &in); err == nil {
				err = app.saveProfile(ctx, u.ID, in)
			}
		case "customer-address":
			var in addressInput
			if err = decode(w, r, &in); err == nil {
				err = app.saveAddress(ctx, u.ID, in)
			}
		case "claim-payment":
			var in struct{ ID string }
			if err = decode(w, r, &in); err == nil {
				err = app.claimPayment(ctx, u.ID, in.ID)
			}
		case "checkout":
			var in checkoutInput
			if err = decode(w, r, &in); err == nil {
				data, err = app.checkout(ctx, u.ID, in)
			}
		case "product":
			var in productInput
			if err = decode(w, r, &in); err == nil {
				data, err = app.saveProduct(ctx, u.ID, in)
			}
		case "stock":
			var in stockInput
			if err = decode(w, r, &in); err == nil {
				err = app.adjust(ctx, u.ID, in)
			}
		case "order":
			var in orderInput
			if err = decode(w, r, &in); err == nil {
				err = app.updateOrder(ctx, u.ID, in)
			}
		case "admin-content":
			var in Content
			if err = decode(w, r, &in); err == nil {
				err = app.saveContent(ctx, u.ID, in)
			}
		case "finance-expense":
			var in Expenses
			if err = decode(w, r, &in); err == nil {
				err = app.recordExpense(ctx, u.ID, in)
			}
		case "finance-void", "finance-order-cost":
			var in financeCorrection
			if err = decode(w, r, &in); err == nil {
				err = app.correctFinance(ctx, u.ID, in, action == "finance-void")
			}
		case "partner-status":
			var in orderInput
			if err = decode(w, r, &in); err == nil {
				err = app.partnerStatus(ctx, u.ID, in)
			}
		}
		if err != nil {
			return err
		}
	default:
		return fail(404, "API tidak ditemukan.")
	}
	write(w, status, data)
	return nil
}
func (app *App) mediaList(ctx context.Context) ([]string, error) {
	rows, err := app.DB.QueryContext(ctx, "SELECT id FROM media ORDER BY created DESC LIMIT 500")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, "upload-"+id)
	}
	for _, id := range seedMedia {
		if !strings.HasPrefix(id, "campaign") && id != "atelier" && id != "cotton-detail" {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}
func (app *App) upload(w http.ResponseWriter, r *http.Request) error {
	u, err := app.viewer(r)
	if err != nil {
		return err
	}
	if err = require(u, "superadmin"); err != nil {
		return err
	}
	if err = app.limit(r.Context(), "upload:"+u.ID, 25, 3600); err != nil {
		return err
	}
	r.Body = http.MaxBytesReader(w, r.Body, (3<<20)+8192)
	reader, err := r.MultipartReader()
	if err != nil {
		return fail(400, "Upload harus berupa multipart.")
	}
	part, err := reader.NextPart()
	if err != nil || part.FormName() != "photo" {
		return fail(400, "Foto diperlukan.")
	}
	raw, err := io.ReadAll(io.LimitReader(part, (3<<20)+1))
	if err != nil || len(raw) > 3<<20 {
		return fail(413, "Ukuran foto maksimum 3 MB.")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width < 1 || config.Height < 1 || int64(config.Width)*int64(config.Height) > 12000000 || !slices.Contains([]string{"jpeg", "png"}, format) {
		return fail(400, "Gunakan JPEG atau PNG hingga 12 megapiksel.")
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return fail(400, "Foto tidak bisa dibaca.")
	}
	var clean bytes.Buffer
	payment := r.URL.Query().Get("purpose") == "payment"
	if format == "png" || payment {
		format = "png"
		err = png.Encode(&clean, decoded)
	} else {
		err = jpeg.Encode(&clean, decoded, &jpeg.Options{Quality: 86})
	}
	if err != nil {
		return err
	}
	if clean.Len() > 8<<20 {
		return fail(413, "Foto terlalu besar setelah diproses.")
	}
	id := hash(clean.String())
	typ := "image/" + format
	err = trans(r.Context(), app.DB, func(tx *sql.Tx) error {
		if payment {
			if _, err := tx.ExecContext(r.Context(), "INSERT INTO payment_images(id,body) VALUES($1,$2) ON CONFLICT DO NOTHING", id, clean.Bytes()); err != nil {
				return err
			}
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO payment_config(singleton,image_id) VALUES(true,$1) ON CONFLICT(singleton) DO UPDATE SET image_id=EXCLUDED.image_id`, id); err != nil {
				return err
			}
			return audit(r.Context(), tx, u.ID, "payment.qr.update", "payment", map[string]string{"mime": typ})
		}
		if _, err := tx.ExecContext(r.Context(), "INSERT INTO media(id,body,mime) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", id, clean.Bytes(), typ); err != nil {
			return err
		}
		return audit(r.Context(), tx, u.ID, "media.upload", id, map[string]string{"mime": typ})
	})
	if err != nil {
		return err
	}
	write(w, 201, map[string]string{"image": "upload-" + id})
	return nil
}
func (app *App) media(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !imageID.MatchString(id) {
		return fail(404, "Foto tidak ditemukan.")
	}
	var mime string
	var raw []byte
	err := app.DB.QueryRowContext(r.Context(), "SELECT mime,body FROM media WHERE id=$1", id).Scan(&mime, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(404, "Foto tidak ditemukan.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeContent(w, r, id, time.Time{}, bytes.NewReader(raw))
	return nil
}

func (app *App) paymentQR(w http.ResponseWriter, r *http.Request) error {
	u, err := app.viewer(r)
	if err != nil {
		return err
	}
	if u == nil {
		return fail(401, "Masuk untuk melanjutkan.")
	}
	var raw []byte
	if u.Role == "superadmin" && r.URL.Query().Get("order") == "" {
		err = app.DB.QueryRowContext(r.Context(), `SELECT p.body FROM payment_config c JOIN payment_images p ON p.id=c.image_id WHERE c.singleton`).Scan(&raw)
	} else {
		id := r.URL.Query().Get("order")
		if !imageID.MatchString(id) {
			return fail(404, "QR pembayaran tidak tersedia.")
		}
		err = app.DB.QueryRowContext(r.Context(), `SELECT p.body FROM orders o
   JOIN payment_images p ON p.id=COALESCE(o.payment_image_id,(SELECT image_id FROM payment_config WHERE singleton))
   WHERE o.id=$1 AND o.user_id=$2 AND o.status='pending' AND o.total>0`, id, u.ID).Scan(&raw)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fail(404, "QR pembayaran tidak tersedia.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "payment.png", time.Time{}, bytes.NewReader(raw))
	return nil
}
