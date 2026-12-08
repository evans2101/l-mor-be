package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

//go:embed schema.sql seed.json
var embedded embed.FS

type App struct {
	DB            *sql.DB
	Origin        string
	Secure        bool
	dataKey       []byte
	cachePassword chan struct{}
	adminEmail    string
	adminPassword string
	adminTOTP     []byte
}
type errorStatus struct {
	Status  int
	Message string
}

func (e *errorStatus) Error() string        { return e.Message }
func fail(status int, message string) error { return &errorStatus{status, message} }
func write(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

type handler func(http.ResponseWriter, *http.Request) error

func (app *App) route(m *http.ServeMux, pattern string, handler handler) {
	m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == "POST" && (r.Header.Get("Origin") != app.Origin || r.Header.Get("Sec-Fetch-Site") == "cross-site") {
			write(w, 403, map[string]string{"error": "Permintaan lintas situs ditolak."})
			return
		}
		if err := handler(w, r); err != nil {
			var expected *errorStatus
			if errors.As(err, &expected) {
				write(w, expected.Status, map[string]string{"error": expected.Message})
				return
			}
			slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err.Error())
			write(w, 500, map[string]string{"error": "Layanan sedang mengalami gangguan."})
		}
	})
}
func (app *App) Router() http.Handler {
	mux := http.NewServeMux()
	app.route(mux, "GET /api/health", app.health)
	app.route(mux, "GET /api/shop/{action}", app.read)
	app.route(mux, "POST /api/shop/{action}", app.mutate)
	app.route(mux, "POST /api/admin-media", app.upload)
	app.route(mux, "GET /api/media/{id}", app.media)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The frontend proxy accepts slash-terminated routes; normalize without redirects.
		r = r.Clone(r.Context())
		if len(r.URL.Path) > 1 {
			r.URL.Path = strings.TrimRight(r.URL.Path, "/")
		}
		mux.ServeHTTP(w, r)
	})
}
func (app *App) health(w http.ResponseWriter, r *http.Request) error {
	if err := app.DB.PingContext(r.Context()); err != nil {
		return fail(503, "Database belum siap.")
	}
	write(w, 200, map[string]string{"status": "ok"})
	return nil
}

type queried interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func trans(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func audit(ctx context.Context, q queried, actor, action, target string, details any) error {
	body, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "INSERT INTO audit(actor,action,target,details) VALUES($1,$2,$3,$4::jsonb)", actor, action, target, string(body))
	return err
}

type Audit struct {
	ID      int64  `json:"id"`
	Actor   string `json:"actor"`
	Action  string `json:"action"`
	Target  string `json:"target"`
	Details string `json:"details"`
	Created int64  `json:"created"`
}

func auditLog(ctx context.Context, q queried) ([]Audit, error) {
	rows, err := q.QueryContext(ctx, "SELECT a.id,u.email,a.action,a.target,a.details::text,a.created FROM audit a JOIN users u ON u.id=a.actor ORDER BY a.id DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Audit{}
	for rows.Next() {
		var row Audit
		var created time.Time
		if err := rows.Scan(&row.ID, &row.Actor, &row.Action, &row.Target, &row.Details, &created); err != nil {
			return nil, err
		}
		row.Created = created.UnixMilli()
		out = append(out, row)
	}
	return out, rows.Err()
}
func (app *App) limit(ctx context.Context, key string, max, seconds int) error {
	var count int
	err := app.DB.QueryRowContext(ctx, `INSERT INTO limits(bucket,count,expires) VALUES($1,1,now()+make_interval(secs=>$3))
 ON CONFLICT(bucket) DO UPDATE SET count=CASE WHEN limits.expires<=now() THEN 1 ELSE limits.count+1 END,
 expires=CASE WHEN limits.expires<=now() THEN EXCLUDED.expires ELSE limits.expires END
 WHERE limits.expires<=now() OR limits.count<$2 RETURNING count`, hash(key), max, seconds).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(429, "Terlalu banyak percobaan. Tunggu beberapa saat.")
	}
	return err
}
func (app *App) cleanup(ctx context.Context) {
	for _, query := range []string{"DELETE FROM sessions WHERE expires<=now()", "DELETE FROM baskets WHERE expires<=now()", "DELETE FROM limits WHERE expires<=now()"} {
		if _, err := app.DB.ExecContext(ctx, query); err != nil {
			slog.Warn("cleanup failed", "error", err.Error())
		}
	}
}
func secret(name string) (string, error) {
	if path := os.Getenv(name + "_FILE"); path != "" {
		bytes, err := os.ReadFile(path)
		return strings.TrimSpace(string(bytes)), err
	}
	return strings.TrimSpace(os.Getenv(name)), nil
}
func New(db *sql.DB) (*App, error) {
	origin := strings.TrimSpace(os.Getenv("APP_ORIGIN"))
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("APP_ORIGIN must be an exact scheme and host")
	}
	host := parsed.Hostname()
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")) {
		return nil, fmt.Errorf("APP_ORIGIN requires https outside loopback")
	}
	key, err := readDataKey()
	if err != nil {
		return nil, err
	}
	pass, err := secret("LMOR_ADMIN_PASSWORD")
	if err != nil {
		return nil, err
	}
	otp, err := secret("LMOR_ADMIN_TOTP")
	if err != nil {
		return nil, err
	}
	app := &App{DB: db, Origin: origin, Secure: parsed.Scheme == "https", dataKey: key, cachePassword: make(chan struct{}, 2),
		adminEmail: strings.ToLower(strings.TrimSpace(os.Getenv("LMOR_ADMIN_EMAIL"))), adminPassword: pass}
	if app.adminEmail != "" {
		if !validEmail(app.adminEmail) || !validPassword(pass, true) {
			return nil, fmt.Errorf("invalid admin bootstrap configuration")
		}
		app.adminTOTP, err = decodeTOTP(otp)
		if err != nil {
			return nil, err
		}
	}
	return app, nil
}
func (app *App) Start(ctx context.Context) error {
	if err := app.migrate(ctx); err != nil {
		return err
	}
	if err := app.bootstrap(ctx); err != nil {
		return err
	}
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				app.cleanup(ctx)
			}
		}
	}()
	return nil
}
func (app *App) migrate(ctx context.Context) error {
	schema, err := embedded.ReadFile("schema.sql")
	if err != nil {
		return err
	}
	bytes, err := embedded.ReadFile("seed.json")
	if err != nil {
		return err
	}
	var seed struct {
		Products []Product
		Content  json.RawMessage
	}
	if err = json.Unmarshal(bytes, &seed); err != nil {
		return err
	}
	stock, _ := strconv.Atoi(os.Getenv("LMOR_SEED_STOCK"))
	if stock < 0 || stock > 1000 {
		stock = 0
	}
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(8112085183)"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(schema)); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "INSERT INTO content(key,value) VALUES('storefront',$1::jsonb) ON CONFLICT DO NOTHING", string(seed.Content))
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 0 {
			return err
		}
		for _, p := range seed.Products {
			if err := insertProduct(ctx, tx, p, true, stock); err != nil {
				return err
			}
		}
		return nil
	})
}

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func validSlug(s string) bool { return len(s) > 0 && len(s) <= 64 && slugPattern.MatchString(s) }
