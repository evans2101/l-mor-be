package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type profileInput struct{ Name, Phone string }

func validPhone(phone string) bool {
	return length(phone, 8, 24) && phonePattern.MatchString(phone) && len(nonDigit.ReplaceAllString(phone, "")) >= 8
}

func (app *App) saveProfile(ctx context.Context, id string, in profileInput) error {
	in.Name = strings.TrimSpace(in.Name)
	in.Phone = strings.TrimSpace(in.Phone)
	if !length(in.Name, 2, 100) || !validPhone(in.Phone) {
		return fail(400, "Nama atau nomor HP tidak valid.")
	}
	encrypted, err := app.seal("phone:"+id, []byte(in.Phone), true)
	if err != nil {
		return err
	}
	_, err = app.DB.ExecContext(ctx, "UPDATE users SET name=$2,phone_encrypted=$3 WHERE id=$1 AND role='enduser'", id, in.Name, encrypted)
	return err
}

type SavedAddress struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Default bool   `json:"default"`
	Address
}
type addressInput struct {
	SavedAddress
	Remove bool
}

func normalizeAddress(a *Address) bool {
	for _, f := range []*string{&a.Recipient, &a.Phone, &a.City, &a.Postcode, &a.Street} {
		*f = strings.TrimSpace(*f)
	}
	return length(a.Recipient, 2, 100) && validPhone(a.Phone) && length(a.City, 2, 100) && postcodePattern.MatchString(a.Postcode) && length(a.Street, 10, 300)
}

func (app *App) decodeAddress(id string, data []byte) (SavedAddress, error) {
	var a SavedAddress
	clear, err := app.seal("saved-address:"+id, data, false)
	if err != nil {
		return a, err
	}
	err = json.Unmarshal(clear, &a)
	a.ID = id
	return a, err
}

func (app *App) customerAddresses(ctx context.Context, user string) ([]SavedAddress, error) {
	rows, err := app.DB.QueryContext(ctx, "SELECT id,body,is_default FROM customer_addresses WHERE user_id=$1 ORDER BY is_default DESC,created DESC,id", user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SavedAddress{}
	for rows.Next() {
		var id string
		var raw []byte
		var primary bool
		if err = rows.Scan(&id, &raw, &primary); err != nil {
			return nil, err
		}
		value, err := app.decodeAddress(id, raw)
		if err != nil {
			return nil, err
		}
		value.Default = primary
		result = append(result, value)
	}
	return result, rows.Err()
}

func (app *App) saveAddress(ctx context.Context, user string, in addressInput) error {
	if in.ID != "" && !imageID.MatchString(in.ID) {
		return fail(400, "ID alamat tidak valid.")
	}
	if !in.Remove && (!length(in.Label, 1, 32) || !normalizeAddress(&in.Address)) {
		return fail(400, "Periksa label, alamat, kode pos, dan nomor HP.")
	}
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		var locked string
		if err := tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", user).Scan(&locked); err != nil {
			return err
		}
		id := in.ID
		var wasDefault bool
		if id != "" {
			err := tx.QueryRowContext(ctx, "SELECT is_default FROM customer_addresses WHERE id=$1 AND user_id=$2", id, user).Scan(&wasDefault)
			if errors.Is(err, sql.ErrNoRows) {
				return fail(404, "Alamat tidak ditemukan.")
			}
			if err != nil {
				return err
			}
		}
		if in.Remove {
			if id == "" {
				return fail(400, "Pilih alamat untuk dihapus.")
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM customer_addresses WHERE id=$1 AND user_id=$2", id, user); err != nil {
				return err
			}
			if wasDefault {
				_, err := tx.ExecContext(ctx, `UPDATE customer_addresses SET is_default=true WHERE id=(SELECT id FROM customer_addresses WHERE user_id=$1 ORDER BY created DESC,id LIMIT 1)`, user)
				return err
			}
			return nil
		}
		primary := in.Default || wasDefault
		if id == "" {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM customer_addresses WHERE user_id=$1", user).Scan(&count); err != nil {
				return err
			}
			if count >= 20 {
				return fail(409, "Maksimum 20 alamat tersimpan.")
			}
			primary = primary || count == 0
			id = token()
		}
		payload, err := json.Marshal(SavedAddress{Label: strings.TrimSpace(in.Label), Address: in.Address})
		if err != nil {
			return err
		}
		raw, err := app.seal("saved-address:"+id, payload, true)
		if err != nil {
			return err
		}
		if primary {
			if _, err = tx.ExecContext(ctx, "UPDATE customer_addresses SET is_default=false WHERE user_id=$1 AND is_default", user); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO customer_addresses(id,user_id,body,is_default) VALUES($1,$2,$3,$4)
   ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,is_default=EXCLUDED.is_default WHERE customer_addresses.user_id=EXCLUDED.user_id`, id, user, raw, primary)
		return err
	})
}

type LoyaltyEntry struct {
	Order   string `json:"order"`
	Action  string `json:"action"`
	Amount  int64  `json:"amount"`
	Created int64  `json:"created"`
}
type Loyalty struct {
	Balance int64          `json:"balance"`
	Entries []LoyaltyEntry `json:"entries"`
}

func (app *App) loyalty(ctx context.Context, user string) (Loyalty, error) {
	out := Loyalty{Entries: []LoyaltyEntry{}}
	if err := app.DB.QueryRowContext(ctx, "SELECT loyalty_balance FROM users WHERE id=$1", user).Scan(&out.Balance); err != nil {
		return out, err
	}
	rows, err := app.DB.QueryContext(ctx, "SELECT order_id,action,amount,created FROM loyalty_entries WHERE user_id=$1 ORDER BY id DESC LIMIT 50", user)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var e LoyaltyEntry
		var created time.Time
		if err = rows.Scan(&e.Order, &e.Action, &e.Amount, &created); err != nil {
			return out, err
		}
		e.Created = created.UnixMilli()
		out.Entries = append(out.Entries, e)
	}
	return out, rows.Err()
}

func loyaltyChange(ctx context.Context, tx *sql.Tx, user, order, action string, amount int64) error {
	if amount == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO loyalty_entries(user_id,order_id,action,amount) VALUES($1,$2,$3,$4)", user, order, action, amount); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE users SET loyalty_balance=loyalty_balance+$2 WHERE id=$1", user, amount)
	return err
}
