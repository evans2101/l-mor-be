package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func TestCrossOriginRejected(t *testing.T) {
	app := &App{Origin: "http://localhost:5183"}
	request := httptest.NewRequest(http.MethodPost, "/api/shop/register/", strings.NewReader("{}"))
	request.Header.Set("Origin", "https://example.invalid")
	response := httptest.NewRecorder()
	app.Router().ServeHTTP(response, request)
	if response.Code != 403 {
		t.Fatalf("expected forbidden, got %d", response.Code)
	}
}

func TestTOTPAndAddressCipher(t *testing.T) {
	secret := []byte("12345678901234567890")
	if step := otpStep(secret, "287082", time.Unix(59, 0)); step != 1 {
		t.Fatalf("wrong TOTP step: %d", step)
	}
	app := &App{dataKey: make([]byte, 32)}
	sealed, err := app.seal("order-one", []byte("test address"), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.seal("order-two", sealed, false); err == nil {
		t.Fatal("ciphertext accepted under a different order ID")
	}
	clear, err := app.seal("order-one", sealed, false)
	if err != nil || string(clear) != "test address" {
		t.Fatalf("expected decrypted address, got %q (%v)", clear, err)
	}
}

func TestCommercePostgreSQL(t *testing.T) {
	dsn := os.Getenv("LMOR_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LMOR_TEST_DATABASE_URL is required; use a disposable PostgreSQL database")
	}
	const origin = "http://localhost:5183"
	const password = "integration-test-pw-only-26"
	t.Setenv("APP_ORIGIN", origin)
	t.Setenv("LMOR_DATA_KEY", strings.Repeat("23", 32))
	t.Setenv("LMOR_ADMIN_EMAIL", "admin@example.test")
	t.Setenv("LMOR_ADMIN_PASSWORD", password)
	t.Setenv("LMOR_ADMIN_TOTP", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	t.Setenv("LMOR_SEED_STOCK", "2")
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var fresh bool
	if err = db.QueryRowContext(ctx, "SELECT to_regclass('products') IS NULL").Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if !fresh {
		t.Fatal("integration test requires a new database")
	}
	app, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	if err = app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO payment_images(id,body) VALUES('fixture',decode('00','hex'));
 INSERT INTO payment_config(singleton,image_id) VALUES(true,'fixture');`); err != nil {
		t.Fatal(err)
	}
	routes := app.Router()
	call := func(method, route string, body any, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/api/shop/"+route, bytes.NewReader(payload))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", origin)
		}
		res := httptest.NewRecorder()
		routes.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s returned %d, expected %d: %s", method, route, res.Code, want, res.Body.String())
		}
		return res
	}
	item := Item{ID: "essential-tee", Color: 0, Size: "M", Quantity: 1}
	call("GET", "content", nil, nil, 200)
	call("GET", "catalog", nil, nil, 200)
	call("GET", "product?id=essential-tee", nil, nil, 200)
	saved := call("POST", "basket", basketInput{Action: "add", Item: item}, nil, 200)
	guest := saved.Result().Cookies()[0]
	call("POST", "basket", map[string]any{"action": "favorite", "id": item.ID, "favorite": true}, guest, 200)
	signup := call("POST", "register", credentials{Email: "customer@example.test", Name: "Test Customer", Password: password, Phone: "081222333444"}, guest, 201)
	session := signup.Result().Cookies()[0]
	result := call("GET", "basket", nil, session, 200)
	var b Basket
	if err = json.Unmarshal(result.Body.Bytes(), &b); err != nil || len(b.Cart) != 1 || len(b.Favorites) != 1 || b.Total < 1 {
		t.Fatalf("guest basket was not merged: %s", result.Body)
	}
	call("GET", "admin-catalog", nil, session, 403)
	call("POST", "stock", stockInput{}, session, 403)
	input := checkoutInput{RequestID: "90109648-fe4b-4865-b886-5085a8fe5086", Address: Address{Recipient: "Test Customer", Phone: "081222333444", City: "Jakarta", Postcode: "11210", Street: "Jalan Pengujian 10"}, Items: []Item{item}, Total: &b.Total}
	wrongTotal := b.Total + 1
	stale := input
	stale.Total = &wrongTotal
	call("POST", "checkout", stale, session, 409)
	placed := call("POST", "checkout", input, session, 200)
	var order Order
	if err = json.Unmarshal(placed.Body.Bytes(), &order); err != nil || order.ID == "" {
		t.Fatalf("order missing: %s", placed.Body)
	}
	retried := call("POST", "checkout", input, session, 200)
	if !strings.Contains(retried.Body.String(), order.ID) {
		t.Fatal("idempotent checkout returned a different order")
	}
	var qty int
	if err = db.QueryRowContext(ctx, "SELECT quantity FROM inventory WHERE product_id=$1 AND color=0 AND size='M'", item.ID).Scan(&qty); err != nil || qty != 1 {
		t.Fatalf("expected one stock deduction, got %d (%v)", qty, err)
	}
	call("GET", "orders", nil, session, 200)
	call("POST", "claim-payment", map[string]string{"id": order.ID}, session, 200)
	call("POST", "claim-payment", map[string]string{"id": order.ID}, session, 200)
	call("GET", "loyalty", nil, session, 200)
	call("POST", "partner", Partner{Program: "/join-reseller", Name: "Test Partner", Email: "partner@example.test", City: "Jakarta", Channel: "Marketplace"}, nil, 201)
	call("POST", "logout", nil, session, 200)
	call("GET", "orders", nil, session, 401)
	call("POST", "login", credentials{Email: "customer@example.test", Password: password}, nil, 200)
	call("POST", "login", credentials{Email: "admin@example.test", Password: password}, nil, 401)
}
