package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"
)

type User struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
	Phone string `json:"phone,omitempty"`
}
type credentials struct{ Name, Email, Password, OTP, Phone string }

func token() string          { return hex.EncodeToString(randBytes(32)) }
func randBytes(n int) []byte { out := make([]byte, n); rand.Read(out); return out }
func hash(s string) string   { out := sha256.Sum256([]byte(s)); return hex.EncodeToString(out[:]) }
func readDataKey() ([]byte, error) {
	value, err := secret("LMOR_DATA_KEY")
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(value)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("LMOR_DATA_KEY requires 32 hex-encoded bytes")
	}
	return key, nil
}
func (app *App) seal(id string, body []byte, encrypt bool) ([]byte, error) {
	block, err := aes.NewCipher(app.dataKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if encrypt {
		nonce := randBytes(gcm.NonceSize())
		return gcm.Seal(nonce, nonce, body, []byte(id)), nil
	}
	if len(body) < gcm.NonceSize() {
		return nil, fmt.Errorf("invalid encrypted data")
	}
	return gcm.Open(nil, body[:gcm.NonceSize()], body[gcm.NonceSize():], []byte(id))
}
func validEmail(s string) bool {
	v, err := mail.ParseAddress(s)
	return len(s) <= 254 && err == nil && v.Address == s
}
func validPassword(s string, admin bool) bool {
	min := 14
	if admin {
		min = 20
	}
	return len(s) <= 256 && utf8.RuneCountInString(s) >= min
}
func derive(pass string, salt []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, pass, salt, 600000, 32)
}
func passwordHash(pass string) (string, error) {
	salt := randBytes(16)
	key, err := derive(pass, salt)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(append(salt, key...)), nil
}
func verifyPassword(stored, pass string) bool {
	raw, _ := hex.DecodeString(stored)
	valid := len(raw) == 48
	if !valid {
		raw = make([]byte, 48)
	}
	key, err := derive(pass, raw[:16])
	return err == nil && subtle.ConstantTimeCompare(key, raw[16:]) == 1 && valid
}
func decodeTOTP(s string) ([]byte, error) {
	out, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(s))
	if err != nil || len(out) < 20 {
		return nil, fmt.Errorf("LMOR_ADMIN_TOTP requires at least 20 base32-encoded bytes")
	}
	return out, nil
}
func otpStep(secret []byte, value string, now time.Time) int64 {
	if len(value) != 6 || len(secret) == 0 {
		return -1
	}
	current := now.Unix() / 30
	for _, step := range []int64{current, current - 1, current + 1} {
		msg := binary.BigEndian.AppendUint64(nil, uint64(step))
		mac := hmac.New(sha1.New, secret)
		mac.Write(msg)
		digest := mac.Sum(nil)
		offset := digest[len(digest)-1] & 15
		code := (binary.BigEndian.Uint32(digest[offset:]) & 0x7fffffff) % 1000000
		if subtle.ConstantTimeCompare([]byte(fmt.Sprintf("%06d", code)), []byte(value)) == 1 {
			return step
		}
	}
	return -1
}
func (app *App) bootstrap(ctx context.Context) error {
	if app.adminEmail == "" {
		return nil
	}
	defer func() { app.adminPassword = "" }()
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(8112085184)"); err != nil {
			return err
		}
		var email string
		err := tx.QueryRowContext(ctx, "SELECT email FROM users WHERE role='superadmin' LIMIT 1").Scan(&email)
		if err == nil && email != app.adminEmail {
			return fmt.Errorf("configured admin does not match existing superadmin")
		}
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		pass, err := passwordHash(app.adminPassword)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO users(id,email,name,password,role) VALUES($1,$2,'Superadmin',$3,'superadmin')", token(), app.adminEmail, pass)
		return err
	})
}
func (app *App) cookieName(name string) string {
	if app.Secure {
		return "__Host-lmor_" + name
	}
	return "lmor_" + name
}
func (app *App) cookie(r *http.Request, name string) string {
	c, err := r.Cookie(app.cookieName(name))
	if err != nil || len(c.Value) != 64 {
		return ""
	}
	if _, err = hex.DecodeString(c.Value); err != nil {
		return ""
	}
	return hash(c.Value)
}
func (app *App) setCookie(w http.ResponseWriter, name, value string, max int) {
	http.SetCookie(w, &http.Cookie{Name: app.cookieName(name), Value: value, Path: "/", MaxAge: max, HttpOnly: true, Secure: app.Secure, SameSite: http.SameSiteLaxMode})
}
func (app *App) viewer(r *http.Request) (*User, error) {
	key := app.cookie(r, "session")
	if key == "" {
		return nil, nil
	}
	var u User
	var phone []byte
	err := app.DB.QueryRowContext(r.Context(), `SELECT u.id,u.name,u.email,u.role,u.phone_encrypted FROM sessions s JOIN users u ON u.id=s.user_id
 WHERE s.token=$1 AND s.expires>now() AND u.enabled`, key).Scan(&u.ID, &u.Name, &u.Email, &u.Role, &phone)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(phone) > 0 {
		clear, err := app.seal("phone:"+u.ID, phone, false)
		if err != nil {
			return nil, err
		}
		u.Phone = string(clear)
	}
	return &u, nil
}
func require(u *User, role string) error {
	if u == nil {
		return fail(401, "Masuk untuk melanjutkan.")
	}
	if u.Role != role {
		return fail(403, "Akses ditolak.")
	}
	return nil
}
func (app *App) authenticate(w http.ResponseWriter, r *http.Request, register bool) (User, error) {
	var input credentials
	var u User
	if err := decode(w, r, &input); err != nil {
		return u, err
	}
	ctx := r.Context()
	input.Email = strings.ToLower(strings.TrimSpace(input.Email))
	input.Name = strings.TrimSpace(input.Name)
	input.Phone = strings.TrimSpace(input.Phone)
	if !validEmail(input.Email) || len(input.Password) < 1 || len(input.Password) > 256 {
		return u, fail(400, "Email atau password tidak valid.")
	}
	if err := app.limit(ctx, "auth:all", 120, 60); err != nil {
		return u, err
	}
	if err := app.limit(ctx, "auth:"+input.Email, 8, 300); err != nil {
		return u, err
	}
	select {
	case app.cachePassword <- struct{}{}:
		defer func() { <-app.cachePassword }()
	default:
		return u, fail(429, "Layanan login sedang sibuk.")
	}
	var passwd string
	var enabled bool
	var step int64
	if register {
		if !validPassword(input.Password, false) || !length(input.Name, 2, 100) {
			return u, fail(400, "Nama atau password tidak valid. Password minimal 14 karakter.")
		}
		if !validPhone(input.Phone) {
			return u, fail(400, "Nomor HP wajib diisi dengan format yang valid.")
		}
		if input.Email == app.adminEmail {
			return u, fail(409, "Email sudah digunakan.")
		}
		u = User{ID: token(), Name: input.Name, Email: input.Email, Role: "enduser", Phone: input.Phone}
		var err error
		passwd, err = passwordHash(input.Password)
		if err != nil {
			return u, err
		}
	} else {
		err := app.DB.QueryRowContext(ctx, "SELECT id,name,email,role,password,enabled FROM users WHERE email=$1", input.Email).Scan(&u.ID, &u.Name, &u.Email, &u.Role, &passwd, &enabled)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return u, err
		}
		if !verifyPassword(passwd, input.Password) || !enabled {
			return u, fail(401, "Email, password, atau kode autentikator salah.")
		}
		if u.Role == "superadmin" {
			step = otpStep(app.adminTOTP, input.OTP, time.Now())
			if step < 0 {
				return u, fail(401, "Email, password, atau kode autentikator salah.")
			}
		}
	}
	session := token()
	duration := 7 * 24 * time.Hour
	if u.Role == "superadmin" {
		duration = 8 * time.Hour
	}
	err := trans(ctx, app.DB, func(tx *sql.Tx) error {
		if register {
			phone, err := app.seal("phone:"+u.ID, []byte(u.Phone), true)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, "INSERT INTO users(id,name,email,password,role,phone_encrypted) VALUES($1,$2,$3,$4,'enduser',$5) ON CONFLICT(email) DO NOTHING", u.ID, u.Name, u.Email, passwd, phone)
			if err != nil {
				return err
			}
			count, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if count == 0 {
				return fail(409, "Email sudah digunakan.")
			}
		} else if u.Role == "superadmin" {
			res, err := tx.ExecContext(ctx, "UPDATE users SET otp_step=$2 WHERE id=$1 AND enabled AND otp_step<$2", u.ID, step)
			if err != nil {
				return err
			}
			count, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return fail(401, "Kode autentikator sudah dipakai.")
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE token=$1", app.cookie(r, "session")); err != nil {
			return err
		}
		if u.Role == "enduser" {
			if err := mergeBasket(ctx, tx, u.ID, app.cookie(r, "guest")); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO sessions(token,user_id,expires) VALUES($1,$2,$3)", hash(session), u.ID, time.Now().Add(duration))
		return err
	})
	if err == nil {
		app.setCookie(w, "session", session, int(duration.Seconds()))
		if u.Role == "enduser" {
			app.setCookie(w, "guest", "", -1)
		}
	}
	return u, err
}
