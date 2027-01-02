package sessionpath

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// Unread is the failure of a read, with what tells a request whose time was over from a pool with no free
// connection and from a slow database.
type Unread struct {
	cause       error
	began       time.Time
	left        time.Duration
	first, last connections
}

type connections struct{ busy, open, opening int32 }

func connectionsOf(pool *pgxpool.Pool) connections {
	stat := pool.Stat()
	return connections{busy: stat.AcquiredConns(), open: stat.AcquiredConns() + stat.IdleConns(), opening: stat.ConstructingConns()}
}

// Reading is called before a read over pool under ctx, whose deadline is one of clk. What it returns is
// called with the read's error once the read has ended, and answers that error as an Unread.
func Reading(ctx context.Context, clk clock.Clock, pool *pgxpool.Pool) (ended func(error) error) {
	unread := Unread{began: clk.Now(), first: connectionsOf(pool)}
	if ends, limited := ctx.Deadline(); limited {
		unread.left = max(0, ends.Sub(unread.began))
	}
	return func(err error) error {
		if err == nil {
			return nil
		}
		unread.cause, unread.last = err, connectionsOf(pool)
		return &unread
	}
}

func (u *Unread) Error() string { return u.cause.Error() }

func (u *Unread) Unwrap() error { return u.cause }

// Fields is the read's part of a log line about a request that arrived at arrived: names and values in
// turn. The first of the pool's numbers are those of the read's start.
func (u *Unread) Fields(arrived time.Time) []any {
	return []any{
		"used_ms", u.began.Sub(arrived).Milliseconds(), "left_ms", u.left.Milliseconds(),
		"pool_busy", u.first.busy, "pool_open", u.first.open, "pool_opening", u.first.opening,
		"pool_busy_at_end", u.last.busy, "pool_open_at_end", u.last.open, "pool_opening_at_end", u.last.opening,
	}
}
