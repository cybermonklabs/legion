package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

// The event of a priority records the priority alone. An event or a listing that is older than that priority can so be newer
// than all else that the row took. It records its title and leaves the priority.
func TestAnOlderFactOfDispatchLeavesTheNewerPriority(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	older := record.Resolved{Priority: record.P0, From: "LEGION-9", Known: true}
	newer := record.Resolved{Priority: record.P1, From: "LEGION-9", Known: true}
	running := func(t *testing.T, pool *pgxpool.Pool, took int64) {
		seedSlottedInPhase(t, pool, testProject, key, "A", phase.Testing, func(issue *record.Issue) {
			issue.LastDispatchSeq, issue.DispatchStatus, issue.Resolved, issue.PrioritySeq = took, "in_progress", newer, 9
		})
	}
	closed := func(t *testing.T, pool *pgxpool.Pool, shape func(*record.Issue)) intake.DispatchIssue {
		root := record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Rank: "A", HandedOver: true, Repo: "acme/widgets",
			DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done, Generation: 3, Status: "done", DispatchStatus: "done",
			LastDispatchSeq: 5, Resolved: newer, PrioritySeq: 9}
		shape(&root)
		putIssue(t, pool, root)
		return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 8, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: "a new title",
			Rank: "A", HandedOver: true, PersonActor: "alice", Resolved: older}
	}
	for _, tc := range []struct {
		name, title string
		generation  uint64
		apply       func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "an event of a running issue", title: "a new title", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			running(t, pool, 5)
			applyFact(t, pool, admission, "older", intake.DispatchIssue{Key: key, Seq: 8, Type: "issue.updated", Status: "in_progress", Title: "a new title",
				Rank: "A", HandedOver: true, Resolved: older})
		}},
		{name: "an event of a status that a session wrote on a running issue", title: "a new title", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			running(t, pool, 5)
			applyFact(t, pool, admission, "older", intake.DispatchIssue{Key: key, Seq: 8, Type: "issue.updated", Status: "needs_review", StatusChanged: true,
				ActorSession: "ses_another", Title: "a new title", Rank: "A", HandedOver: true, Resolved: older})
		}},
		{name: "a listing of a queued root", title: "a new title", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			queued := queuedRoot(key, "", "A", 5)
			queued.Resolved, queued.PrioritySeq = newer, 9
			putIssue(t, pool, queued)
			runPass(t, pool, admission, func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
				_, err := admission.Recover(ctx, tx, []intake.DispatchIssue{{Key: key, ResolvedRepo: "acme/widgets", Seq: 8, Listed: true, Status: "todo",
					Title: "a new title", Rank: "A", HandedOver: true, Resolved: older}}, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true})
				return err
			})
		}},
		{name: "a listing that still shows a running issue in todo", title: key, apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			running(t, pool, 8)
			if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "settle the listing", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				if err := store.LockAdmission(ctx, tx); err != nil {
					return err
				}
				_, err := admission.applySummary(ctx, tx, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 8, Listed: true, Status: "todo",
					Title: key, Rank: "A", HandedOver: true, Resolved: older}, map[string]struct{}{key: {}}, false)
				return err
			}); err != nil {
				t.Fatalf("settle the listing: %v", err)
			}
		}},
		{name: "a move back to todo that admits a closed root again", title: "a new title", generation: 4, apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			until := fixedNow.Add(time.Hour)
			applyFact(t, pool, admission, "older", closed(t, pool, func(root *record.Issue) { root.LingerUntil = &until }))
		}},
		{name: "a move back to todo that starts the next change of a verified root", title: "a new title", generation: 4, apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			moved := closed(t, pool, func(root *record.Issue) { root.ClosedOnChecksAt = new(fixedNow) })
			if _, err := applyRankedFact(t, intake.WithTaskRootReopen(context.Background(), key, 8), pool, "dispatch", "older", moved, admission.engine, admission); err != nil {
				t.Fatalf("reopen %s: %v", key, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedNoRankRoute(t, pool)
			tc.apply(t, pool, newAdmissionWithGate(t, 3, config.DesignGateRootIssues, silent()))
			got := issue(t, pool, key)
			if got.Title != tc.title || got.Resolved != newer || got.PrioritySeq != 9 {
				t.Errorf("the row holds title %q, priority %+v of revision %d, want title %q and %+v of revision 9", got.Title, got.Resolved, got.PrioritySeq, tc.title, newer)
			}
			if tc.generation != 0 && got.Generation != tc.generation {
				t.Errorf("%s runs generation %d, want %d: the move did not start it again", key, got.Generation, tc.generation)
			}
		})
	}
}
