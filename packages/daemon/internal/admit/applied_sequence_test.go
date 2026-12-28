package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestOnlyAnAppliedIssueFactHoldsBackAnOlderListingOrView(t *testing.T) {
	t.Parallel()
	const key = "LEGION-READ"
	summary := dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: "read", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 5}
	view := intake.ObservedIssue(dispatch.Issue{Key: key, ResolvedRepo: "acme/widgets", Title: "read", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 5})
	for _, at6 := range []struct {
		name    string
		records bool
		fact    intake.Fact
	}{
		{name: "the turn's re-read", records: true, fact: intake.ControllerTick{Observed: []intake.IssueStatus{
			{Key: key, Project: testProject, Status: "todo", Seq: 6, Labels: []string{dispatch.LegionLabel}, Rank: "A"}}}},
		{name: "an event that recorded nothing", records: false, fact: intake.DispatchIssue{Key: key, ResolvedRepo: "acme/unread", Seq: 6,
			Type: "issue.updated", Status: "todo", Title: "read", Rank: "A", HandedOver: handed}},
	} {
		for _, path := range []struct {
			name          string
			before, after func(t *testing.T, pool *pgxpool.Pool, admission *Admission, mirror *blockers.Mirror)
		}{
			{name: "a listing the consumer has caught up with", after: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, _ *blockers.Mirror) {
				reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{summary}, 10, 10, false)
			}},
			{name: "a held summary at its release", before: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, _ *blockers.Mirror) {
				reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{summary}, 10, 0, false)
				if !admission.Held() {
					t.Fatal("Held() = false after a labelled todo summary behind the stream, want it held")
				}
			}, after: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, mirror *blockers.Mirror) {
				applyWith(t, pool, "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10}, mirror, admission)
			}},
			{name: "a view of an admission event", after: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, mirror *blockers.Mirror) {
				applyWith(t, pool, "the-view", view, mirror, admission)
			}},
		} {
			t.Run(at6.name+", then "+path.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
				mirror := blockers.NewMirror(record.NewStore(), testProject)
				if path.before != nil {
					path.before(t, pool, admission, mirror)
				}
				applyWith(t, pool, "at-6", at6.fact, mirror, admission)
				if got := maybeIssue(t, pool, key); got != nil {
					t.Fatalf("%s recorded by %s = %#v, want none", key, at6.name, got)
				}
				path.after(t, pool, admission, mirror)
				got := maybeIssue(t, pool, key)
				switch {
				case at6.records && (got == nil || got.Repo != "acme/widgets" || got.LastDispatchSeq != 5):
					t.Fatalf("%s after %s at 6 and %s at 5 = %#v, want it recorded on acme/widgets at 5: no issue fact of it was applied at 6",
						key, at6.name, path.name, got)
				case !at6.records && got != nil:
					t.Fatalf("%s after %s at 6 and %s at 5 = %#v, want it unrecorded: an issue fact of it was applied at 6", key, at6.name, path.name, got)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestReconcileAnswersEachSummaryOlderThanAnAppliedFact(t *testing.T) {
	t.Parallel()
	const stale, fresh = "LEGION-STALE", "LEGION-FRESH"
	for _, tc := range []struct {
		name             string
		target, ackFloor int64
	}{
		{name: "the consumer caught up", target: 10, ackFloor: 10},
		{name: "the consumer behind", target: 10, ackFloor: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			mirror := blockers.NewMirror(record.NewStore(), testProject)
			applyWith(t, pool, "at-6", intake.DispatchIssue{Key: stale, ResolvedRepo: "acme/unread", Seq: 6, Type: "issue.updated",
				Status: "todo", Title: "stale", Rank: "A", HandedOver: handed}, mirror, admission)
			refused := reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: stale, ResolvedRepo: "acme/widgets", Title: "stale", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 5},
				{Key: fresh, ResolvedRepo: "acme/unread", Title: "fresh", Status: "todo", Rank: "B", HandedOver: handed, LastSeq: 5},
			}, tc.target, tc.ackFloor, false)
			if len(refused) != 1 || refused[0] != stale {
				t.Fatalf("Reconcile answered %q, want only %s, whose summary at 5 is older than its event at 6", refused, stale)
			}
			if got := maybeIssue(t, pool, stale); got != nil {
				t.Fatalf("%s recorded from its stale summary = %#v, want none", stale, got)
			}
			admission.mu.Lock()
			_, held := admission.pending[stale]
			admission.mu.Unlock()
			if held {
				t.Fatalf("%s is held for release, want it answered instead: release would refuse it and answer nothing", stale)
			}
		})
	}
}

func applyWith(t *testing.T, pool *pgxpool.Pool, id string, fact intake.Fact, mirror *blockers.Mirror, admission *Admission) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", id, fact, mirror, admission.engine, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
}
