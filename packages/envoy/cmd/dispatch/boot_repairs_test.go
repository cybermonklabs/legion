package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		runBootRepairs(ctx, clk, retry, func(job bootRepairJob) bootRepairOutcome {
			if job.name != "retire-plain-refresh-tokens" {
				return bootRepairOutcome{finished: true}
			}
			select {
			case attempted <- struct{}{}:
			case <-ctx.Done():
			}
			return bootRepairOutcome{}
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

func TestABootRepairThatProgressedIsTriedAgainAfterTheFirstWait(t *testing.T) {
	t.Parallel()
	const retry = time.Millisecond
	clk := clocktest.New(time.Time{})
	ctx, cancel := context.WithCancel(t.Context())
	progressed := []bool{false, false, true, false, false}
	attempted := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var pass int
		runBootRepairs(ctx, clk, retry, func(job bootRepairJob) bootRepairOutcome {
			if job.name != "fill-task-run-starts" {
				return bootRepairOutcome{finished: true}
			}
			select {
			case attempted <- struct{}{}:
			case <-ctx.Done():
			}
			outcome := bootRepairOutcome{progressed: pass < len(progressed) && progressed[pass]}
			pass++
			return outcome
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "boot repairs to stop", done)
	})

	testwait.Receive(t, "the fill's first pass", attempted)
	for i, multiplier := range []time.Duration{1, 2, 1, 2, 4} {
		deadline := clk.AwaitArmed(t, "the wait before the fill's next pass", 1)[0]
		base := multiplier * retry
		if got := deadline.Sub(clk.Now()); got < base || got > base+base/10 {
			t.Fatalf("wait after pass %d (progressed %t) = %v, want between %v and %v", i+1, progressed[i], got, base, base+base/10)
		}
		clk.Set(deadline)
		testwait.Receive(t, "the fill's next pass", attempted)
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
