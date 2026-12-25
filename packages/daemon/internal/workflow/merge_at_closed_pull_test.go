package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAMergeTaskWhoseOwnPullRequestMergesTakesTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mergeAt time.Duration
	}{
		{name: "a merge made before the run began, seen late", mergeAt: -time.Hour},
		{name: "a timely merge", mergeAt: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, own, apply := closedPullMergerReported(t)
			made := stepClock.Add(tc.mergeAt)
			mustTake(t, "the merge of M's own pull request", apply("merged-45", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
				MergeSHA: "merge-45", HeadSHA: own.HeadSHA, Base: own.Base, MergedAt: made}))
			row, held := pullRequestsOf(t, f.pool, f.issue.Key)[own.Number]
			m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
			at := issueAt(t, f.pool, f.issue.Key)
			t.Logf("after the merge: #%d held %t (state %q); issue in %s; M = state %s, place %+v, wait %q",
				own.Number, held, row.State, at, m.State, m.Place, m.StepWait)
			if !held || row.State != record.PullRequestMerged {
				t.Errorf("after the merge the record holds #%d %t, state %q; want it held merged: the own pull request of a task standing at its merge is never cleared",
					own.Number, held, row.State)
			}
			if m.Place.Kind == record.PlaceMerge && (m.State == record.TaskRunning || m.State == record.TaskHeld) {
				t.Fatalf("M still stands at its merge (state %s, wait %q, issue in %s): the merge of its own pull request is not taken",
					m.State, m.StepWait, at)
			}
		})
	}
}

func closedPullMergerReported(t *testing.T) (*attestationFixture, record.PullRequest, func(string, intake.Fact) intake.Result) {
	t.Helper()
	f := closedPullMergeTask(t)
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
	own := f.pulls["m"]
	apply := applyFactsRaw(t, f.pool, f.engine)
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleMerger)
	report := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.Commit = run.Claim, run.Entry.Entry, own.HeadSHA
	report.HandoffRecord, report.HandoffVersion = "", 0
	report.Summary = fmt.Sprintf("Merging %s#%d at %s.", own.Repo, own.Number, own.HeadSHA)
	if closedPullMergerCompleted(t, f.pool, f.issue.Key) {
		t.Fatalf("premise: M's merger's row is completed before its handoff_complete")
	}
	mustTake(t, "M's merger's handoff_complete", apply("merger-report", report))
	if !closedPullMergerCompleted(t, f.pool, f.issue.Key) {
		t.Fatalf("M's merger's row is not completed after its handoff_complete")
	}
	return f, own, apply
}

func closedPullMergeTask(t *testing.T) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"x"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "x", "head-x"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "x", "head-x", map[string]string{
			record.HeadReadKey("x"): "head-x", record.ReadInputsKey("x"): record.ReadInputsDigest(map[string]string{})}); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "m", "head-m", map[string]string{"x": "head-x",
			record.HeadReadKey("m"): "head-m", record.ReadInputsKey("m"): record.ReadInputsDigest(map[string]string{"x": "head-x"})}); err != nil {
			return err
		}
		if err := store.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: "acceptance", StepTask: "m", StepPlace: 2,
			HandoffCommit: "head-m", HandoffRecord: "owner-m", HandoffVersion: 1, Verdict: "pass", CompletedAt: stepClock}); err != nil {
			return err
		}
		stored, err := store.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("m")
		if err := record.NewStore().MarkSignedOff(ctx, tx, row.ID, stepPlace(2), stepClock); err != nil {
			return err
		}
		since := stepClock
		return store.SetStepWait(ctx, tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	mustTake(t, "X's implementation", f.complete("x", claim.RoleImplementer, "impl-x", "", "x-report"))
	if at := issueAt(t, f.pool, f.issue.Key); len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")) != 1 {
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M; want one",
			at, len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")))
	}
	return f
}

func closedPullMergerCompleted(t *testing.T, pool *pgxpool.Pool, key string) bool {
	t.Helper()
	var completed bool
	if err := pool.QueryRow(context.Background(), `select coalesce(bool_or(completed_at > timestamptz '0001-01-01 00:00:00+00'), false) from phases
		where issue = $1 and role = $2 and step_task = 'm'`, key, string(claim.RoleMerger)).Scan(&completed); err != nil {
		t.Fatalf("read the merger's row of %s: %v", key, err)
	}
	return completed
}
