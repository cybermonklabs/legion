package onepassword

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

const ListRequests = 1

func GetRequests(n int) int { return 1 }

type Spending int

const (
	SpendList Spending = iota + 1
	SpendDescribe
	SpendFirst
	SpendRead
)

func (s Spending) String() string {
	switch s {
	case SpendList:
		return "list"
	case SpendDescribe:
		return "describe"
	case SpendFirst:
		return "first"
	case SpendRead:
		return "read"
	}
	return fmt.Sprintf("spending(%d)", int(s))
}

type Budget interface {
	Spend(ctx context.Context, s Spending, n int) (spent bool, err error)
}

var Unlimited Budget = unlimited{}

type unlimited struct{}

func (unlimited) Spend(context.Context, Spending, int) (bool, error) { return true, nil }

var ErrBudgetSpent = errors.New("the 1Password request budget is spent; this replica calls 1Password again once the window has room")

const (
	heldMessage    = "onepassword requests held"
	resumedMessage = "onepassword requests resumed"
)

const budgetLock int64 = 8330042

const budgetKeep = 48 * time.Hour

type pgBudget struct {
	db    secretstore.Database
	limit int
	now   func() time.Time
	log   *slog.Logger

	mu      sync.Mutex
	holding [SpendFirst]bool
}

func NewBudget(db secretstore.Database, limit int, now func() time.Time, log *slog.Logger) Budget {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &pgBudget{db: db, limit: limit, now: now, log: log}
}

func (b *pgBudget) Spend(ctx context.Context, call Spending, n int) (bool, error) {
	at := b.now().UTC()
	hour := at.Truncate(time.Hour)
	reserve := b.limit / 5
	cap := b.limit / 10
	listLimit := b.limit - reserve
	var spent, describes int
	paid, pastHold := false, false
	err := b.db.InTx(ctx, func(tx secretstore.Tx) error {
		if err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, budgetLock); err != nil {
			return fmt.Errorf("lock the 1Password request count: %w", err)
		}
		if err := tx.QueryRow(ctx, `select coalesce(sum(requests), 0)::bigint,
			coalesce(sum(describe_requests), 0)::bigint from onepassword_requests where hour >= $1`,
			hour.Add(-24*time.Hour)).Scan(&spent, &describes); err != nil {
			return fmt.Errorf("read the 1Password request count: %w", err)
		}
		pastHold = spent-describes+n > listLimit
		switch call {
		case SpendDescribe:
			if spent+n > listLimit+cap || describes+n > cap {
				return nil
			}
		case SpendRead, SpendFirst:
			if spent+n > b.limit {
				return ErrBudgetSpent
			}
		default:
			if spent+n > b.limit {
				return ErrBudgetSpent
			}
			if pastHold {
				return nil
			}
		}
		describe := 0
		if call == SpendDescribe {
			describe = n
		}
		if err := tx.Exec(ctx, `insert into onepassword_requests (hour, requests, describe_requests) values ($1, $2, $3)
			on conflict (hour) do update set requests = onepassword_requests.requests + excluded.requests,
			describe_requests = onepassword_requests.describe_requests + excluded.describe_requests`, hour, n, describe); err != nil {
			return fmt.Errorf("add to the 1Password request count: %w", err)
		}
		if err := tx.Exec(ctx, `delete from onepassword_requests where hour < $1`, hour.Add(-budgetKeep)); err != nil {
			return fmt.Errorf("delete old 1Password request counts: %w", err)
		}
		paid = true
		return nil
	})
	switch {
	case errors.Is(err, ErrBudgetSpent):
		return false, err
	case err != nil:
		return false, fmt.Errorf("count 1Password requests: %w", err)
	case !paid:
		b.held(call, spent, reserve, describes, cap)
		return false, nil
	case call == SpendFirst && pastHold:
		b.held(call, spent, reserve, describes, cap)
	}
	b.spent(call, spent+n)
	return true, nil
}

func (b *pgBudget) held(call Spending, spent, reserve, describes, cap int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kind := call
	if kind == SpendFirst {
		kind = SpendList
	}
	if b.holding[kind] {
		return
	}
	b.holding[kind] = true
	b.log.Warn(heldMessage, "call", call.String(), "spent", spent, "budget", b.limit, "reserve", reserve,
		"describes", describes, "describe_cap", cap)
}

func (b *pgBudget) spent(call Spending, total int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if (call == SpendList || call == SpendDescribe) && b.holding[call] {
		b.holding[call] = false
		b.log.Info(resumedMessage, "call", call.String(), "spent", total, "budget", b.limit)
	}
}
