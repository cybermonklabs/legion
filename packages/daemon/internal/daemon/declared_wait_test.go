package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestADeclaredWaitCancelsOlderBackstopsBeforeTheNextRelease(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	c := r.claim(claim.RoleImplementer, supervise.StateSuspended)
	var run record.Run
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.pauses.records.RunOfClaim(ctx, tx, pauseIssue, 1, c.Token)
		if err == nil && !found {
			t.Fatal("the fixture has no stored implementer run")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.GivenEntry, c.ServedEntry = run.Entry.Entry, run.Entry.Entry
	r.putClaim(c)
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion",
		backstop: time.Hour, now: time.Now, log: quietLogger()}
	issue, err := runner.issue(r.ctx, pauseIssue)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{string(c.Token)}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, want) {
		t.Fatalf("the first release armed %v, want %v", got, want)
	}
	at := time.Now().UTC()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.pauses.records.PutRunWait(ctx, tx, run.Ref, c.Token, record.RunWait{
			ID: "wait-a", WaitingOn: "the check result", Session: c.Session, TakenEntry: run.Entry.Entry,
			DeclaredAt: at, WakeAt: at.Add(time.Hour),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := openBackstopTokens(t, r.pool, pauseIssue); len(got) != 0 {
		t.Fatalf("the waiting worker retained or rearmed backstops: %v", got)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.pauses.records.EndRunWait(ctx, tx, run.Ref, "wait-a", "news", "test-news", at.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, want) {
		t.Fatalf("the ended wait still blocked backstops: %v, want %v", got, want)
	}
}
