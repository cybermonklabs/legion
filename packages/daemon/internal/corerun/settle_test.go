package corerun_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// settling is the tally core held to a rule over each whole apply, as the workflow engine holds the
// end of a step's run to a whole fact: its carrier refuses a ctx no fact was opened on, and its
// settle records how many asks the subject's queue holds, which it can count only after the last
// carrier, and refuses a tally of 13, which rolls the whole apply back.
type settling struct{ tally }

type openFact struct{}

var errUnsettled = errors.New("the settle refuses a tally of 13")

func (settling) OpenFact(ctx context.Context) context.Context {
	return context.WithValue(ctx, openFact{}, true)
}

func (settling) SettleFact(ctx context.Context, tx pgx.Tx) error {
	if ctx.Value(openFact{}) == nil {
		return errors.New("a settle of a fact nothing opened")
	}
	var total int64
	if err := tx.QueryRow(ctx, `select coalesce((select total from corerun_tallies where subject = 's'), 0)`).Scan(&total); err != nil {
		return err
	}
	if total == 13 {
		return errUnsettled
	}
	_, err := tx.Exec(ctx, `insert into corerun_settled (queued) select count(*) from corerun_queue where subject = 's'`)
	return err
}

func (s settling) Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f tallyEffect) error {
	if ctx.Value(openFact{}) == nil {
		return errors.New("an effect carried outside the apply's fact")
	}
	return s.tally.Carry(ctx, tx, subject, at, f)
}

// A core has its fact opened before the apply loads and carries, and settled once after the last
// carrier, in the apply's transaction: the settle counts the ask the apply carried, and a settle
// that fails leaves nothing of the apply.
func TestASettlerSettlesEachApplyAfterItsLastCarrierInItsTransaction(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	if _, err := pool.Exec(t.Context(), `create table corerun_settled (queued bigint not null)`); err != nil {
		t.Fatal(err)
	}
	r := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](store.NewPool(pool), settling{}).WithClock(clocktest.New(epoch))
	apply(t, r, "s", "ask-1", tallyEvent{Kind: "add", N: 1, Ask: true})
	if n := count(t, pool, `select count(*) from corerun_settled where queued = 1`); n != 1 {
		t.Fatalf("settles that counted the one ask the apply carried = %d, want 1", n)
	}
	if _, err := r.Apply(t.Context(), "s", "add-12", tallyEvent{Kind: "add", N: 12}); !errors.Is(err, errUnsettled) {
		t.Fatalf("the apply whose settle fails answered %v, want the settle's refusal", err)
	}
	if got := total(t, pool, "s"); got != 1 {
		t.Fatalf("the tally after a settle that failed = %d, want 1: the apply's save survived it", got)
	}
	if n := count(t, pool, `select count(*) from core_events where core = 'tally' and subject = 's' and key = 'add-12'`); n != 0 {
		t.Fatalf("the key of the apply whose settle failed is spent %d times, want unspent", n)
	}
}
