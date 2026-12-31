package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestUnfinishedBootRepairRetriesWithCappedExponentialBackoff(t *testing.T) {
	t.Parallel()
	const retry = time.Millisecond
	clk := clocktest.New(time.Time{})
	ctx, cancel := context.WithCancel(t.Context())
	attempted := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runBootRepairs(ctx, clk, retry, func(job bootRepairJob) bool {
			if job.name != "retire-plain-refresh-tokens" {
				return true
			}
			select {
			case attempted <- struct{}{}:
			case <-ctx.Done():
			}
			return false
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "boot repairs to stop", done)
	})

	testwait.Receive(t, "the first failed repair attempt", attempted)
	for i, multiplier := range []time.Duration{1, 2, 4, 8, 16, 32, 64, 64, 64} {
		deadline := clk.AwaitArmed(t, "the next boot repair retry", 1)[0]
		base := multiplier * retry
		if got := deadline.Sub(clk.Now()); got < base || got > base+base/10 {
			t.Fatalf("retry %d wait = %v, want between %v and %v", i+1, got, base, base+base/10)
		}
		clk.Set(deadline)
		testwait.Receive(t, "the next failed repair attempt", attempted)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheDeliverySeedTriesAHeldEventAgainUpToItsBound(t *testing.T) {
	held := func(id int64, n int) []error {
		answers := make([]error, n)
		for i := range answers {
			answers[i] = &store.DeliverySeedBusyError{EventID: id}
		}
		return answers
	}
	for _, row := range []struct {
		name    string
		answers []error
		failure string
	}{
		{name: "an event freed at the last try", answers: held(7, deliverySeedBusyTries-1)},
		{name: "two events held one after the other", answers: append(held(7, deliverySeedBusyTries-1), held(9, deliverySeedBusyTries-1)...)},
		{name: "an event held past the bound", answers: held(7, deliverySeedBusyTries), failure: "another transaction holds event 7"},
		{name: "a failure after a held event", answers: append(held(7, 1), errors.New("the database refused the page")), failure: "the database refused the page"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			clk := clocktest.New(time.Time{})
			clk.MoveAtEachArm(t)
			pages := 0
			done := runDeliverySeed(t.Context(), clk, func(context.Context) (bool, error) {
				pages++
				if pages > len(row.answers) {
					return true, nil
				}
				return false, row.answers[pages-1]
			})
			wantPages, wantLines := len(row.answers)+1, 0
			if row.failure != "" {
				wantPages, wantLines = len(row.answers), 1
			}
			lines := logged.Lines("dispatch: seed event delivery state")
			if done != (row.failure == "") || pages != wantPages || strings.Count(lines, "\n") != wantLines || !strings.Contains(lines, row.failure) {
				t.Fatalf("done=%t after %d pages with log %q, want %d pages and %d lines with %q", done, pages, lines, wantPages, wantLines, row.failure)
			}
		})
	}
}

func seedLegacyBootReviews(t *testing.T, db *store.Store, n int) {
	t.Helper()
	migrateSQL(t, db, migrateProject+`
		with document as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('REL-1', 'REL', 'review', 'review.md', 'doc', true, '{"kind":"user","id":"alice"}')
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown)
		select id, 1, 'The reviewed document.' from document`)
	ctx := testwait.Context(t)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `alter table artifact_reviews disable trigger artifact_reviews_content_sha256_insert`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_reviews (id, artifact_id, version, state, actor)
		select ('00000000-0000-0000-0000-' || lpad(n::text, 12, '0'))::uuid,
		       a.id, 1, 'approved', '{"kind":"user","id":"alice"}'
		from artifacts a cross join generate_series(1, $1::int) n`, n); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		set constraints all immediate;
		alter table artifact_reviews enable trigger artifact_reviews_content_sha256_insert`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
