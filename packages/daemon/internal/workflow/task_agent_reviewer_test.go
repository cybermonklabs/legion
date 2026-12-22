package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestDeferredReviewExpiryNamesTheTasksOwnReviewer(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const approvedHead = "head-before-merge"
	for _, tc := range []struct {
		name       string
		mergeState record.MergeState
		undecided  bool
	}{
		{name: "legacy report without a verdict", undecided: true},
		{name: "completion at a confirmed conflict", mergeState: record.MergeStateDirty},
		{name: "kept approval on a behind head", mergeState: record.MergeStateBehind},
		{name: "kept_approval_on_clean_head", mergeState: record.MergeStateClean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
			revB := agentClaim(t, key, "rev-b")
			if tc.mergeState == record.MergeStateDirty {
				onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, _ TaskScope, pr *record.PullRequest) error {
					pr.Mergeability, pr.MergeState = record.MergeabilityConflicting, record.MergeStateDirty
					pr.CheckedHead = pr.HeadSHA
					pr.CheckRuns = []record.AttemptRun{{Name: "ci", ID: 1, Head: pr.HeadSHA, Conclusion: record.RunSucceeded}}
					return engine.store.PutPullRequest(ctx, tx, *pr)
				})
				entryOnOpenRun(t, pool, key, stepPlace(3).StepPlace("b"), record.RunEntry{Entry: 1, Task: "Review task b."})
				run := taskRoleRun(t, pool, engine, key, "b", claim.RoleReviewer)
				report := reviewCompletionOfRun(key, run, ownTaskHeadB, "pass")
				report.HandoffRecord = "review-b"
				mustTake(t, "b's reviewer completion", complete(t, pool, engine, "review-b", report))
				row := taskRoleRow(t, pool, engine, key, "b", claim.RoleReviewer)
				if row.Decision == nil || row.Decision.DeferredStuck == nil || row.Decision.DeferredStuck.HandoffRecord != report.HandoffRecord {
					t.Fatalf("b's reviewer row = %+v, want a deferred review after its completion", row)
				}
				clockReads(engine, engine.now().Add(classify.NullMergeableTellAfter+time.Minute))
			} else {
				row := record.PhaseRow{
					Issue: key, Role: claim.RoleReviewer, Claim: revB,
					StepTask: "b", StepPlace: 3, Entry: 1,
					CompletedAt:   engine.now().Add(-classify.NullMergeableTellAfter - time.Minute),
					HandoffCommit: ownTaskHeadB, HandoffRecord: "review-b", HandoffVersion: 1,
					Decision: &record.ReviewDecision{DeferredStuck: &record.DeferredReviewStuck{
						Repo: "sjawhar/legion", Number: 45, Head: ownTaskHeadB,
						HandoffRecord: "review-b", HandoffVersion: 1,
					}},
				}
				if tc.mergeState != "" {
					onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, _ TaskScope, pr *record.PullRequest) error {
						pr.ConflictingHead = ""
						pr.Mergeability, pr.MergeState = record.MergeabilityMergeable, tc.mergeState
						pr.Approval = &record.Approval{Yes: true, Head: approvedHead}
						pr.CheckedHead = pr.HeadSHA
						pr.CheckRuns = []record.AttemptRun{{Name: "ci", ID: 1, Head: pr.HeadSHA, Conclusion: record.RunSucceeded}}
						return engine.store.PutPullRequest(ctx, tx, *pr)
					})
					row.Verdict, row.HandoffCommit = "pass", approvedHead
					row.Decision.State, row.Decision.Head, row.Decision.Entry = "approved", approvedHead, 1
				}
				// Task a's reviewer has the newer entry. The saved wait belongs to b.
				seedPhase(t, pool, row)
			}

			kind := string(record.OutboxKindRoleMessage)
			beforeMessages := len(issueOutboxOf(t, pool, key, kind))
			before, found := tasksOf(t, pool, engine, key)["b"]
			if !found {
				t.Fatal("the fixture has no task b to expire")
			}
			migrateLegacyTechnicalReads(t, pool)
			if applied := heldReleaseDuePoints(t, pool, engine, key); len(applied) != 1 ||
				applied[0] != "technical_read LEGION-208/b/3/technical-read work" {
				t.Fatalf("points applied = %q, want task b's work point", applied)
			}
			if again := heldReleaseDuePoints(t, pool, engine, key); len(again) != 0 {
				t.Fatalf("points applied again = %q, want none", again)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				rows, err := engine.store.Phases(t.Context(), tx, key)
				for _, row := range rows {
					if row.Role == claim.RoleReviewer && row.StepTask == "b" && row.StepPlace == 3 {
						if row.Decision != nil && row.Decision.DeferredStuck != nil {
							t.Errorf("task b's expired wait is still recorded: %+v", row.Decision.DeferredStuck)
						}
						return err
					}
				}
				t.Error("task b's reviewer row is missing after expiry")
				return err
			})
			after := tasksOf(t, pool, engine, key)["b"]
			if after.Generation != before.Generation {
				t.Errorf("expiry changed task b's generation from %d to %d", before.Generation, after.Generation)
			}
			notices := reviewStuckNotices(t, pool)
			if messages := len(issueOutboxOf(t, pool, key, kind)); messages != beforeMessages {
				t.Errorf("expiry sent %d separate role messages, want none", messages-beforeMessages)
			}
			if tc.mergeState == record.MergeStateClean {
				if len(notices) != 0 {
					t.Fatalf("expiry on a clean head sent %+v, want no stuck notice", notices)
				}
				if after.Place != before.Place || after.State != before.State || after.Counts.Pass != before.Counts.Pass {
					t.Errorf("expiry on a clean head moved task b from %v to %v", before.Place, after.Place)
				}
				return
			}
			if len(notices) != 1 {
				t.Fatalf("two drains of the due points sent %+v, want one stuck notice", notices)
			}
			got := notices[0]
			if want := notify.RoleTopicPrefix + string(revB); got.Topic != want || got.Role != claim.RoleReviewer ||
				got.Phase != phase.Reviewing || got.Summary != "the wait for a merge-state answer expired" {
				t.Errorf("notice = %+v, want expiry in reviewing with task b's reviewer topic %s", got, want)
			}
			decision := taskRoleRow(t, pool, engine, key, "b", claim.RoleReviewer).Decision
			if decision == nil || decision.DeferredStuck != nil {
				t.Fatalf("the reviewer's decision = %+v, want an expired wait", decision)
			}
			if tc.undecided {
				if !slices.Contains(decision.Stuck, "undecided@"+ownTaskHeadB) {
					t.Errorf("stuck marks = %v, want the undecided mark at %s", decision.Stuck, ownTaskHeadB)
				}
			} else if decision.ToldStuckHead != ownTaskHeadB || decision.ToldStuckState != tc.mergeState {
				t.Errorf("the reviewer's stuck state = %+v, want %s at %s", decision, tc.mergeState, ownTaskHeadB)
			}
		})
	}
}

// migrateLegacyTechnicalReads backfills the old-format rows seeded after the test database was
// cloned from its already upgraded template.
func migrateLegacyTechnicalReads(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, "_legacy_technical_reads.up.sql") {
			if _, err := pool.Exec(t.Context(), migration.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("legacy technical read migration not found")
}
