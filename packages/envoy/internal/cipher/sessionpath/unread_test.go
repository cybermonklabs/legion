package sessionpath

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/testpool"
)

type endsAt struct {
	context.Context
	at time.Time
}

func (c endsAt) Deadline() (time.Time, bool) { return c.at, true }

func TestAReadThatFailsSaysHowMuchTimeItHadAndWhatItsPoolDid(t *testing.T) {
	t.Parallel()
	settings, err := testpool.ParseConfig(storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	opens := make(chan struct{}, 3)
	settings.BeforeConnect = func(ctx context.Context, _ *pgx.ConnConfig) error {
		select {
		case <-opens:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	acquire := func() *pgxpool.Conn {
		conn, err := pool.Acquire(testwait.Context(t))
		if err != nil {
			t.Error(err)
			return nil
		}
		t.Cleanup(conn.Release)
		return conn
	}
	opens <- struct{}{}
	opens <- struct{}{}
	acquire()
	idle := acquire()
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		acquire()
	}()
	testwait.Eventually(t, "the third connection to be on its way", func() bool { return pool.Stat().ConstructingConns() == 1 })
	idle.Release()

	arrived := time.Now()
	fake := clocktest.New(arrived.Add(340 * time.Millisecond))
	ended := Reading(endsAt{t.Context(), fake.Now().Add(200 * time.Millisecond)}, fake, pool)
	endedLate := Reading(endsAt{t.Context(), arrived}, fake, pool)
	fake.Advance(150 * time.Millisecond)
	opens <- struct{}{}
	testwait.Receive(t, "the third connection", opened)

	if err := ended(nil); err != nil {
		t.Errorf("a read that did not fail gave %v", err)
	}
	cause := errors.New("no answer")
	for _, row := range []struct {
		name  string
		ended func(error) error
		left  int64
	}{{"a read in its time", ended, 200}, {"a read whose time was over", endedLate, 0}} {
		err := row.ended(cause)
		var unread *Unread
		if !errors.As(err, &unread) || !errors.Is(err, cause) || err.Error() != cause.Error() {
			t.Fatalf("%s gave %v, want its own error as an Unread", row.name, err)
		}
		want := []any{"used_ms", int64(340), "left_ms", row.left, "pool_busy", int32(1), "pool_open", int32(2), "pool_opening", int32(1),
			"pool_busy_at_end", int32(2), "pool_open_at_end", int32(3), "pool_opening_at_end", int32(0)}
		if got := unread.Fields(arrived); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", row.name, got, want)
		}
	}
}
