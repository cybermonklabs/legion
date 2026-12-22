package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestOwnPullRequestMergeEndsItsMergeRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base string
		external   bool
		wantPhase  phase.Phase
	}{
		{"other_issue_base", claim.IssueBranch("LEGION-209"), true, phase.Merging},
		{"own_base", "main", false, phase.Verifying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := mergeTaskAtItsMerge(t)
			deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
			own := f.pulls["m"]
			if tc.external {
				parent := f.issue.Key
				seedIssue(t, f.pool, record.Issue{Key: "LEGION-209", Repo: own.Repo, DefaultBranch: "main", GitHubRepo: own.Repo,
					Tree: f.issue.Tree, Project: "LEGION", Title: "another issue", Parent: &parent, Phase: phase.Implementing,
					Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
				seedPR(t, f.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: own.Repo,
					Number: 50, Branch: tc.base, Base: "main", HeadSHA: "head-209", Failing: []string{}})
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleMerger)
			report := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "m", "")
			report.Claim, report.Entry, report.Commit = run.Claim, run.Entry.Entry, own.HeadSHA
			report.HandoffRecord, report.HandoffVersion = "", 0
			mustTake(t, "the merger's report before the merge", apply("merger-report", report))
			var open []record.Run
			readOpen := func() []record.Run {
				var rows []record.Run
				seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
					rows, err = f.engine.store.OpenRuns(t.Context(), tx, []string{f.issue.Key})
					return err
				})
				return rows
			}
			for _, r := range readOpen() {
				if r.Role == claim.RoleMerger {
					open = append(open, r)
				}
			}
			if len(open) != 1 || open[0].Ref != run.Ref {
				t.Fatalf("the report left open merger runs %+v, want only the run it reported: %+v", open, run.Ref)
			}

			mustTake(t, "the merge of the task's own pull request", apply("merged", intake.PullRequestMerged{Repo: own.Repo,
				Number: own.Number, HeadSHA: own.HeadSHA, MergeSHA: "merge-m", Base: tc.base, MergedAt: stepClock.Add(time.Hour)}))
			merged := pullRequestsOf(t, f.pool, f.issue.Key)[own.Number]
			if merged.State != record.PullRequestMerged || merged.MergedIntoIssueBase != tc.external || merged.MergedAsOwn == tc.external {
				t.Fatalf("pull request after merge into %s = %+v; want merged, external=%t, merged as own=%t", tc.base, merged, tc.external, !tc.external)
			}
			if got := issueAt(t, f.pool, f.issue.Key); got != tc.wantPhase {
				t.Fatalf("issue phase after merge = %s, want %s", got, tc.wantPhase)
			}
			if tc.external {
				if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.State != record.TaskRunning || m.Place.Kind != record.PlaceMerge {
					t.Fatalf("task after external merge = %+v, want it still at its merge", m)
				}
			}
			for _, r := range readOpen() {
				if r.Role == claim.RoleMerger {
					t.Errorf("merge into %s left merger run %+v open (reported run %+v)", tc.base, r.Ref, run.Ref)
				}
			}
		})
	}
}

// mergeTaskAtItsMerge starts m's merge when x's report releases its attestation wait.
func mergeTaskAtItsMerge(t *testing.T) *attestationFixture {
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
		if err := store.MarkSignedOff(ctx, tx, row.ID, stepPlace(2), stepClock); err != nil {
			return err
		}
		since := stepClock
		return store.SetStepWait(ctx, tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	mustTake(t, "x's implementation", f.complete("x", claim.RoleImplementer, "impl-x", "", "x-report"))
	if at := issueAt(t, f.pool, f.issue.Key); at != phase.Merging {
		t.Fatalf("issue after x's report is in %s, want merging", at)
	}
	return f
}
