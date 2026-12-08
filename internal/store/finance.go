package store

import (
	"context"
	"database/sql"
	"net/url"
	"slices"
	"strings"
	"time"
)

var financeCategories = []string{"logistics", "platform", "marketing", "payroll", "rent", "supplies", "tax", "other"}

const dateLayout = "2006-01-02"
const recognizedSales = `status IN ('confirmed','shipped') AND
 COALESCE(recognized_at,created) >= ($1::date::timestamp AT TIME ZONE 'Asia/Jakarta') AND
 COALESCE(recognized_at,created) < (($2::date+1)::timestamp AT TIME ZONE 'Asia/Jakarta')`

type Expenses struct {
	ID          string  `json:"id"`
	Date        string  `json:"date"`
	Category    string  `json:"category"`
	Description string  `json:"description"`
	Amount      int64   `json:"amount"`
	VoidReason  *string `json:"voidReason"`
}
type FinanceDay struct {
	Date         string `json:"date"`
	ProductSales int64  `json:"productSales"`
	Shipping     int64  `json:"shipping"`
	Expenses     int64  `json:"expenses"`
}
type MissingCost struct {
	ID           string `json:"id"`
	Date         string `json:"date"`
	ProductSales int64  `json:"productSales"`
}
type Finance struct {
	From         string           `json:"from"`
	To           string           `json:"to"`
	GrossSales   int64            `json:"grossSales"`
	Discounts    int64            `json:"discounts"`
	NetSales     int64            `json:"netSales"`
	Shipping     int64            `json:"shipping"`
	KnownCost    int64            `json:"knownCost"`
	ExpenseTotal int64            `json:"expenseTotal"`
	GrossProfit  *int64           `json:"grossProfit"`
	NetProfit    *int64           `json:"netProfit"`
	Orders       int              `json:"orders"`
	MissingCosts int              `json:"missingCosts"`
	LegacyOrders int              `json:"legacyOrders"`
	ExpenseCount int              `json:"expenseCount"`
	ByCategory   map[string]int64 `json:"byCategory"`
	Days         []FinanceDay     `json:"days"`
	Expenses     []Expenses       `json:"expenses"`
	Missing      []MissingCost    `json:"missing"`
}

func reportDates(values url.Values) (string, string, error) {
	now := time.Now().In(time.FixedZone("WIB", 7*3600))
	from, to := values.Get("from"), values.Get("to")
	if from == "" && to == "" {
		return now.Format("2006-01") + "-01", now.Format(dateLayout), nil
	}
	first, errFrom := time.Parse(dateLayout, from)
	last, errTo := time.Parse(dateLayout, to)
	if errFrom != nil || errTo != nil || last.Before(first) || last.Sub(first) > 365*24*time.Hour ||
		first.Year() < 2000 || last.Year() > 9999 {
		return "", "", fail(400, "Periode harus valid dan maksimum 366 hari.")
	}
	return from, to, nil
}

func (app *App) finance(ctx context.Context, dates url.Values) (Finance, error) {
	out := Finance{Expenses: []Expenses{}, Days: []FinanceDay{}, Missing: []MissingCost{}, ByCategory: map[string]int64{}}
	from, to, err := reportDates(dates)
	if err != nil {
		return out, err
	}
	out.From, out.To = from, to
	tx, err := app.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(COALESCE(gross,subtotal)),0),
 COALESCE(sum(subtotal - points_used),0),COALESCE(sum(shipping),0),COALESCE(sum(unit_cost_total),0),
 count(*) FILTER (WHERE unit_cost_total IS NULL),count(*) FILTER (WHERE gross IS NULL OR recognized_at IS NULL)
 FROM orders WHERE `+recognizedSales, from, to).Scan(&out.Orders, &out.GrossSales, &out.NetSales, &out.Shipping, &out.KnownCost, &out.MissingCosts, &out.LegacyOrders)
	if err != nil {
		return out, err
	}
	out.Discounts = out.GrossSales - out.NetSales
	rows, err := tx.QueryContext(ctx, `SELECT category, sum(amount) FROM finance_expenses
 WHERE occurred BETWEEN $1::date AND $2::date AND voided IS NULL GROUP BY category`, from, to)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var category string
		var amount int64
		if err = rows.Scan(&category, &amount); err != nil {
			rows.Close()
			return out, err
		}
		out.ByCategory[category] = amount
		out.ExpenseTotal += amount
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	if out.MissingCosts == 0 {
		gross := out.NetSales - out.KnownCost
		net := gross + out.Shipping - out.ExpenseTotal
		out.GrossProfit = &gross
		out.NetProfit = &net
	}
	rows, err = tx.QueryContext(ctx, `WITH sales AS(
 SELECT (COALESCE(recognized_at,created) AT TIME ZONE 'Asia/Jakarta')::date AS day,sum(subtotal - points_used) AS net,sum(shipping) AS shipping
 FROM orders WHERE `+recognizedSales+` GROUP BY 1
 ), expense AS(
 SELECT occurred AS day,sum(amount) AS amount FROM finance_expenses
 WHERE occurred BETWEEN $1::date AND $2::date AND voided IS NULL GROUP BY 1
 )
 SELECT to_char(COALESCE(sales.day,expense.day),'YYYY-MM-DD'),COALESCE(net,0),COALESCE(shipping,0),COALESCE(amount,0)
 FROM sales FULL JOIN expense USING(day) ORDER BY COALESCE(sales.day,expense.day)`, from, to)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var d FinanceDay
		if err = rows.Scan(&d.Date, &d.ProductSales, &d.Shipping, &d.Expenses); err != nil {
			rows.Close()
			return out, err
		}
		out.Days = append(out.Days, d)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	if out.MissingCosts > 0 {
		rows, err = tx.QueryContext(ctx, `SELECT id,to_char(COALESCE(recognized_at,created) AT TIME ZONE 'Asia/Jakarta','YYYY-MM-DD'),subtotal - points_used
  FROM orders WHERE `+recognizedSales+` AND unit_cost_total IS NULL ORDER BY COALESCE(recognized_at,created) DESC,id LIMIT 100`, from, to)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var item MissingCost
			if err = rows.Scan(&item.ID, &item.Date, &item.ProductSales); err != nil {
				rows.Close()
				return out, err
			}
			out.Missing = append(out.Missing, item)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return out, err
		}
	}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM finance_expenses WHERE occurred BETWEEN $1::date AND $2::date", from, to).Scan(&out.ExpenseCount); err != nil {
		return out, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT id,to_char(occurred,'YYYY-MM-DD'),category,description,amount,void_reason
 FROM finance_expenses WHERE occurred BETWEEN $1::date AND $2::date ORDER BY occurred DESC,created DESC,id LIMIT 200`, from, to)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var e Expenses
		if err = rows.Scan(&e.ID, &e.Date, &e.Category, &e.Description, &e.Amount, &e.VoidReason); err != nil {
			rows.Close()
			return out, err
		}
		out.Expenses = append(out.Expenses, e)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func (app *App) recordExpense(ctx context.Context, actor string, in Expenses) error {
	date, err := time.Parse(dateLayout, in.Date)
	if !requestPattern.MatchString(in.ID) || err != nil || date.Year() < 2000 || !slices.Contains(financeCategories, in.Category) ||
		!length(in.Description, 3, 240) || in.Amount < 1 || in.Amount > 1000000000000 || in.VoidReason != nil {
		return fail(400, "Data biaya tidak valid.")
	}
	in.Description = strings.TrimSpace(in.Description)
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO finance_expenses(id,occurred,category,description,amount,actor) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, in.ID, in.Date, in.Category, in.Description, in.Amount, actor)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			var match bool
			err = tx.QueryRowContext(ctx, `SELECT occurred=$2::date AND category=$3 AND description=$4 AND amount=$5 AND actor=$6 FROM finance_expenses WHERE id=$1`,
				in.ID, in.Date, in.Category, in.Description, in.Amount, actor).Scan(&match)
			if err != nil {
				return err
			}
			if !match {
				return fail(409, "Biaya sudah tercatat dengan data lain.")
			}
			return nil
		}
		return audit(ctx, tx, actor, "finance.expense", in.ID, map[string]any{"category": in.Category, "amount": in.Amount, "date": in.Date})
	})
}

type financeCorrection struct {
	ID     string
	Reason string
	Amount *int64
}

func (app *App) correctFinance(ctx context.Context, actor string, in financeCorrection, void bool) error {
	in.Reason = strings.TrimSpace(in.Reason)
	if !length(in.Reason, 5, 240) {
		return fail(400, "Alasan wajib diisi.")
	}
	return trans(ctx, app.DB, func(tx *sql.Tx) error {
		var err error
		var res sql.Result
		var action string
		if void {
			if !requestPattern.MatchString(in.ID) {
				return fail(400, "ID biaya tidak valid.")
			}
			res, err = tx.ExecContext(ctx, "UPDATE finance_expenses SET voided=now(),void_reason=$2 WHERE id=$1 AND voided IS NULL", in.ID, in.Reason)
			action = "finance.void"
		} else {
			if !imageID.MatchString(in.ID) || in.Amount == nil || *in.Amount < 0 || *in.Amount > 100000000000 {
				return fail(400, "HPP pesanan tidak valid.")
			}
			res, err = tx.ExecContext(ctx, "UPDATE orders SET unit_cost_total=$2 WHERE id=$1 AND unit_cost_total IS NULL AND status IN ('confirmed','shipped')", in.ID, *in.Amount)
			action = "finance.order-cost"
		}
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fail(409, "Catatan sudah berubah atau tidak dapat disesuaikan.")
		}
		return audit(ctx, tx, actor, action, in.ID, map[string]any{"reason": in.Reason, "amount": in.Amount})
	})
}
