package onepassword

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// The requests the store's two calls of 1Password spend of the account's daily limit, which the
// store spends from its Budget. 1 is the largest cost a List or a GetAll was measured at, by a
// program of its own reading `op service-account ratelimit` before and after each call against the
// test vault: a client's later calls counted 0, so the budget holds early, never late. The
// writer's calls spend from no Budget.
const ListRequests = 1

// GetRequests is the requests one Get of n items spends. GetAll of one item and of
// five items each cost one account request with a fresh SDK client on the test vault
// (SDK v0.4.1, measured with op 2.41.1); the cost did not grow with that batch size.
func GetRequests(n int) int { return 1 }

// Spending is what a store spends its Budget for, which says whether the budget may hold it.
type Spending int

const (
	// SpendList is a List of the vault, on a store that holds an earlier result to answer
	// instead: it holds once the moving 24 hours would pass four fifths of the budget.
	SpendList Spending = iota + 1
	// SpendDescribe is a Describe's read of one title. It also holds at a tenth of
	// the budget, so rereads cannot consume all of the reload headroom.
	SpendDescribe
	// SpendFirst is a List's or a Describe's call on a store that holds no earlier result to
	// answer, such as one that starts during a hold: it spends from the reserve up to the whole
	// budget, and past it the budget answers ErrBudgetSpent, counting nothing.
	SpendFirst
	// SpendRead is a value read's call, which never holds.
	SpendRead
)

// String is the name the budget's lines give s: list, describe, first or read.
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

// Budget is the deployment's daily budget of 1Password requests, which the store spends from
// before each call it makes.
type Budget interface {
	// Spend counts every request in the shared total. List and Describe hold before
	// that total plus n would pass limit-limit/5; Describe also holds before its own
	// moving count would pass limit/10. SpendFirst past limit answers ErrBudgetSpent.
	Spend(ctx context.Context, s Spending, n int) (spent bool, err error)
}

// Unlimited is the Budget that never holds: it spends every call and counts nothing.
var Unlimited Budget = unlimited{}

type unlimited struct{}

func (unlimited) Spend(context.Context, Spending, int) (bool, error) { return true, nil }

// ErrBudgetSpent is a List or a Describe the budget refused on a store that holds no earlier
// result: the whole day's budget is spent. The store answers it as a store error, so the policy
// keeps what it serves, and a boot's first load fails as it does on any store failure.
var ErrBudgetSpent = errors.New("the 1Password request budget is spent and this replica holds no earlier result; it calls 1Password again once the window has room")

// The lines a budget writes.
const (
	// heldMessage, at WARN, once when a replica's List or Describe first holds: call, spent (the
	// count of the moving 24 hours), budget and reserve.
	heldMessage = "onepassword requests held"
	// resumedMessage, at INFO, when a replica's List or Describe calls 1Password again after a
	// hold.
	resumedMessage = "onepassword requests resumed"
	// passedMessage, at WARN, at most once an hour, when a value read spends past the whole
	// budget: spent and budget.
	passedMessage = "onepassword budget passed by value reads"
)

// budgetLock is the advisory lock every replica's spend takes, so two replicas read and add to the
// count one at a time. store.Migrate's lock is 8330001, and enroll's serving lock 8330019.
const budgetLock int64 = 8330042

// budgetKeep is how long a row of the count is kept: two days, so the moving 24 hours always
// reads from rows a spend has not yet deleted.
const budgetKeep = 48 * time.Hour

// pgBudget is the count of onepassword_requests in the broker's Postgres, which every replica of
// the deployment shares.
type pgBudget struct {
	db    secretstore.Database
	limit int
	now   func() time.Time
	log   *slog.Logger

	mu sync.Mutex
	// holding is the call that held, or zero. A List cannot end a Describe-only hold.
	holding Spending
	// passedAt is when this replica last logged passedMessage.
	passedAt time.Time
}

// NewBudget is the budget of limit requests a moving 24 hours, counted in onepassword_requests of
// db by the hour of now (time.Now where nil), logging to log (slog.Default where nil). Each spend
// is one transaction: it takes budgetLock, reads the sum of the window below, and, where it
// spends, adds n to the current hour's row and deletes the rows past budgetKeep.
//
// The window is counted by the hour, so it cannot be exactly 24 hours: a row holds an hour's
// requests without saying when in that hour they were spent. It is counted the conservative way,
// as the 25 hourly rows from the hour 24 hours back through the current one, the oldest of them
// partly outside the day. So the count can hold requests up to an hour older than the day, and
// never drops a request before it is a day old. Counting 24 rows instead would drop the oldest
// row whole at the top of each hour, and the requests late in it with it, which at a budget of
// 900 lets 1,440 through in a rolling day (TestTheOldestPartlyOverlappingHourStaysInTheWindow).
// 1Password's own daily limit is a hard one, so over-counting by part of an hour is the safe
// direction.
func NewBudget(db secretstore.Database, limit int, now func() time.Time, log *slog.Logger) Budget {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &pgBudget{db: db, limit: limit, now: now, log: log}
}

// Spend counts n requests spent for call, as Budget says. A SpendFirst that spends past four fifths
// logs the hold as a held List or Describe does, since the window is past the hold all the same.
func (b *pgBudget) Spend(ctx context.Context, call Spending, n int) (bool, error) {
	at := b.now().UTC()
	hour := at.Truncate(time.Hour)
	reserve := b.limit / 5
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
		pastHold = spent+n > b.limit-reserve
		switch call {
		case SpendRead:
		case SpendDescribe:
			if pastHold || describes+n > b.limit/10 {
				return nil
			}
		case SpendFirst:
			if spent+n > b.limit {
				return ErrBudgetSpent
			}
		default:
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
		b.held(call, spent, reserve)
		return false, nil
	case call == SpendFirst && pastHold:
		b.held(call, spent, reserve)
	}
	b.spent(call, spent+n, at)
	return true, nil
}

// held logs the start of a hold.
func (b *pgBudget) held(call Spending, spent, reserve int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.holding != 0 {
		if call == SpendList {
			b.holding = SpendList
		}
		return
	}
	b.holding = call
	b.log.Warn(heldMessage, "call", call.String(), "spent", spent, "budget", b.limit, "reserve", reserve)
}

// spent logs the end of a hold, at a List or Describe that spent, and a value read's spend past the
// budget, once an hour.
func (b *pgBudget) spent(call Spending, total int, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case (call == SpendList || call == SpendDescribe) && b.holding != 0 && (call != SpendList || b.holding != SpendDescribe):
		b.holding = 0
		b.log.Info(resumedMessage, "call", call.String(), "spent", total, "budget", b.limit)
	case call == SpendRead && total > b.limit && (b.passedAt.IsZero() || at.Sub(b.passedAt) >= time.Hour):
		b.passedAt = at
		b.log.Warn(passedMessage, "spent", total, "budget", b.limit)
	}
}
