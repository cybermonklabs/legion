package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Expiry tells task b's reviewer topic, not task a's newer role row. An approval
// kept across a merge of main still counts: a behind head is stuck on GitHub's
// merge state, and a clean head is not stuck at all.
func TestDeferredReviewExpiryNamesTheTasksOwnReviewer(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const approvedHead = "head-before-merge"
	for _, tc := range []struct {
		name       string
		mergeState record.MergeState
		wantReason string
	}{
		{name: "legacy report without a verdict", wantReason: "the reviewer has not recorded a verdict"},
		{name: "completion at a confirmed conflict", mergeState: record.MergeStateDirty, wantReason: "GitHub reports that head dirty"},
		{name: "kept_approval_on_behind_head", mergeState: record.MergeStateBehind, wantReason: "GitHub reports that head behind"},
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

			before := tasksOf(t, pool, engine, key)["b"]
			for range 2 {
				if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
					return engine.expireDeferredReviews(t.Context(), tx)
				}); err != nil {
					t.Fatalf("expireDeferredReviews: %v", err)
				}
			}
			if deferredReviewDue(t, pool, engine.store, engine.cfg.Project, engine.now()) {
				t.Fatal("the expired wait is still due")
			}
			notices := reviewStuckNotices(t, pool)
			if tc.wantReason == "" {
				if len(notices) != 0 {
					t.Fatalf("expiry on a clean head sent %+v, want no stuck notice", notices)
				}
				after := tasksOf(t, pool, engine, key)["b"]
				if after.Place != before.Place || after.State != before.State || after.Counts.Pass != before.Counts.Pass {
					t.Errorf("expiry on a clean head moved task b from %v to %v", before.Place, after.Place)
				}
				return
			}
			if len(notices) != 1 {
				t.Fatalf("two expiry sweeps sent %+v, want one stuck notice", notices)
			}
			if messages := stuckRoleMessages(t, pool); len(messages) != 0 {
				t.Errorf("expiry sent separate reviewer messages %q, want only the architect's notice", messages)
			}
			got := notices[0]
			if !strings.Contains(got.Reason, tc.wantReason) || !strings.Contains(got.Reason, "sjawhar/legion#45") ||
				!strings.Contains(got.Reason, ownTaskHeadB) {
				t.Errorf("expired deferred review reason = %q, want %q on task b's head", got.Reason, tc.wantReason)
			}
			if want := notify.RoleTopicPrefix + string(revB); got.Topic != want || got.Role != claim.RoleReviewer ||
				got.Phase != phase.Reviewing || got.Summary != "the wait for a merge-state answer expired" {
				t.Errorf("notice = %+v, want expiry in reviewing with task b's reviewer topic %s", got, want)
			}
		})
	}
}
