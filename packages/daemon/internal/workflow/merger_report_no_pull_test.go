package workflow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// M merges and waits at its merge's gate for X; X runs its one implementer step; each has its own
// open pull request. X's implementer completes and X passes, so M moves into its merge and its
// merger's start is queued; the outbox runs the start. The record then holds no pull request of
// the issue: neither open, nor merged, nor closed. M's merger reports. M must have a next move after
// that report: the report refused (so the merger's step stays owed), M done or moved out of its
// merge, a wait on M, or a start queued.
//
// It is ProgressProof's cx_mergeAtClosedPull (infra-6532/progress's
// Cores/Workflow/ProgressCloseCx.lean, fact_mergeAtClosedPull): in the Lean copy the merger's
// report is taken and moves nothing, and the merge task stays running at its merge, owed to no one
// and held by no wait. The record here loses the pull requests by a delete after the move into the
// merge; which engine path removes them in production is not what this test decides.
func TestAMergerReportWithNoPullRequestLeavesTheMergeTaskANextMove(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"x"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		// X passed once at head-x, and the reads of X's and M's heads stand.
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
		// M's owner signed off at head-m: its step's work stands, and M waits at its merge's gate.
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
	if at := issueAt(t, f.pool, f.issue.Key); at != phase.Merging || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")) != 1 {
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M (M = %+v); want merging and one",
			at, len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")), tasksOf(t, f.pool, f.engine, f.issue.Key)["m"])
	}
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		for _, id := range []string{"x", "m"} {
			if err := record.NewStore().DeletePullRequest(t.Context(), tx, f.pulls[id].Repo, f.pulls[id].Number); err != nil {
				return err
			}
		}
		return nil
	})
	if pulls := pullRequestsOf(t, f.pool, f.issue.Key); len(pulls) != 0 {
		t.Fatalf("the record still holds pull requests of the issue: %+v", pulls)
	}
	starts := len(issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindSupervise)))
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleMerger)
	report := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.HandoffRecord = run.Claim, run.Entry.Entry, "merger-report"
	result := applyFactsRaw(t, f.pool, f.engine)("merger-report", report)
	m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	at := issueAt(t, f.pool, f.issue.Key)
	queued := len(issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindSupervise))) - starts
	t.Logf("after the merger's report: refusal %+v (unspent %t, duplicate %t); issue in %s; M = state %s, place %+v, wait %q; supervise rows queued since the start ran: %d",
		result.Refusal, result.Unspent, result.Duplicate, at, m.State, m.Place, m.StepWait, queued)
	if result.Refusal == nil && at == phase.Merging && m.State == record.TaskRunning && m.StepWait == record.StepWaitNone && queued <= 0 {
		t.Fatalf("the merger's report with no pull request left M running at its merge with no next move: no refusal, no move, "+
			"no wait and no start (M = state %s, place %+v)", m.State, m.Place)
	}
}

// M stands at its merge with its merger's start run (mergeTaskAtItsMerge), and X's pull request,
// on X's branch, is open. In "no pull request of its own", the record holds no pull request of M's,
// and the run of M's merger names X's open pull request: the pull request the core's report reads
// for M (workflowcore's pullRequestRow, the one the latest run of M's place names) is X's open one,
// and M's own, the row the record ranks for M (record.Store.PullRequestRowOfTask, which the core's
// loader reads as M's PullState: workflowcore's task), is none. Which engine path leaves a run so is
// not what this test decides; it is the state rule 16a must read right. M's merger reports before a
// merge, as its role says. The report is refused, 409 MERGE_NO_PULL_REQUEST, and records nothing:
// M's merger run stays open and its row of M's merge uncompleted, so the merger's step stays owed
// and M keeps its next move. The control, "its own pull request open", is the same report with M's
// own pull request open and named by the run: it is taken. The fault it catches is rule 16a reading
// the pull request of the report, X's open one, in place of M's own, which takes a report no merge
// can follow and leaves M with no next move.
func TestAMergerReportOfATaskWithNoPullRequestOfItsOwnIsRefusedBesideAnotherTasksOpenOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		own  bool
	}{{name: "no pull request of its own"}, {name: "its own pull request open", own: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := mergeTaskAtItsMerge(t)
			deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
			key, own, x := f.issue.Key, f.pulls["m"], f.pulls["x"]
			named := own
			if !tc.own {
				named = x
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					if err := record.NewStore().DeletePullRequest(t.Context(), tx, own.Repo, own.Number); err != nil {
						return err
					}
					tag, err := tx.Exec(t.Context(), `update step_starts set pr_repo = $1, pr_number = $2
						where issue = $3 and task = 'm' and kind = 'merge' and role = 'merger' and run = 'open'`, x.Repo, x.Number, key)
					if err == nil && tag.RowsAffected() != 1 {
						err = fmt.Errorf("name X's pull request on M's merger run: %d runs written, want one", tag.RowsAffected())
					}
					return err
				})
			}
			pulls := pullRequestsOf(t, f.pool, key)
			if x := pulls[x.Number]; x.State != record.PullRequestOpen || x.Task != "x" {
				t.Fatalf("X's pull request = %+v; want it open on X's branch", x)
			}
			if _, held := pulls[own.Number]; held != tc.own {
				t.Fatalf("the record holds M's pull request %t; want %t", held, tc.own)
			}
			run := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
			var ranks, reads *record.PullRequest
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				stored, err := f.engine.store.Plan(t.Context(), tx, key, 1)
				if err != nil {
					return err
				}
				row, _ := stored.TaskOf("m")
				if ranks, err = f.engine.store.PullRequestRowOfTask(t.Context(), tx, row.ID); err != nil {
					return err
				}
				reads, err = f.engine.store.PullRequestRowOfRun(t.Context(), tx, run.Ref)
				return err
			})
			loaded := committedCoreState(t, f.pool, f.engine, key)
			loadedM := loaded.Tasks[slices.IndexFunc(loaded.Tasks, func(t coreworkflow.Task) bool { return t.ID == "m" })]
			t.Logf("before the report: M's own pull request %+v; the run's %+v; M loaded with PullState %q, %s#%d",
				ranks, reads, loadedM.PullState, loadedM.PullRepo, loadedM.PullNumber)
			if reads == nil || reads.Number != named.Number || reads.State != record.PullRequestOpen || (ranks == nil) == tc.own ||
				(loadedM.PullState == "") == tc.own {
				t.Fatalf("premise: M's merger run names %+v, M's own is %+v and M loads with PullState %q; want the run to name #%d open, "+
					"and M to hold and load an own pull request %t", reads, ranks, loadedM.PullState, named.Number, tc.own)
			}
			report := completedBy(t, key, claim.RoleMerger, "merger", "m", "")
			report.Claim, report.Entry, report.Commit = run.Claim, run.Entry.Entry, own.HeadSHA
			report.HandoffRecord, report.HandoffVersion = "", 0
			report.Summary = fmt.Sprintf("Merging %s#%d at %s.", own.Repo, own.Number, own.HeadSHA)
			result := applyFactsRaw(t, f.pool, f.engine)("merger-report", report)
			row := taskRoleRow(t, f.pool, f.engine, key, "m", claim.RoleMerger)
			completed := !row.CompletedAt.IsZero()
			runs, m := newPullMergerRuns(t, f.pool, key), tasksOf(t, f.pool, f.engine, key)["m"]
			t.Logf("after the merger's report: refusal %+v (unspent %t, duplicate %t); issue in %s; M = state %s, place %+v, wait %q; "+
				"merger runs open %v; the merger's row of M's merge completed %t", result.Refusal, result.Unspent, result.Duplicate,
				issueAt(t, f.pool, key), m.State, m.Place, m.StepWait, runs, completed)
			if tc.own {
				mustTake(t, "M's merger's report with M's own pull request open", result)
				return
			}
			if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "MERGE_NO_PULL_REQUEST" {
				t.Fatalf("the merger's report of M, which holds no pull request of its own beside X's open one, = %+v (refusal %+v); "+
					"want it refused 409 MERGE_NO_PULL_REQUEST", result, result.Refusal)
			}
			if len(runs) != 1 || runs[0] != run.Entry.Entry || completed || m.State != record.TaskRunning {
				t.Fatalf("after the refused report merger runs open %v, the merger's row completed %t, M %s; want run %d open, the row "+
					"uncompleted and M running at its merge", runs, completed, m.State, run.Entry.Entry)
			}
		})
	}
}

// A run with no plan rows stands at its merge, its merger's run open. The seed at merging writes the
// plan rows of today's line (seedAt), and the test deletes them: the step runs migration fills plan
// rows for every run in a working phase, so which path leaves a run at its merge with none is not
// what this test decides. In "its merge pull request open", the issue's merge pull request, #42 on
// the issue's branch (record.Store.MergePullRequestRow, the one the core's report reads for a run
// with no plan rows: workflowcore's pullRequestRow), is open, and the core loads the run's task with
// #42 as its own pull request: its PullState is open. The merger's report before the merge is
// taken. The control, "no pull request", is the same run with #42 gone from the record: the task
// loads with no pull request, and the report is refused 409 MERGE_NO_PULL_REQUEST, so the merger's
// step stays owed. The fault it catches is the loader leaving the pull request of a task with no
// plan rows unread, so rule 16a, which reads the task's own pull request, refuses every merger
// report of such a run.
func TestAMergerReportOfARunWithNoPlanRowsReadsItsMergePullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pull bool
	}{{name: "its merge pull request open", pull: true}, {name: "no pull request"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Merging)
			seedAt(t, pool, root, phase.Merging)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `delete from plan_tasks where issue = $1 and generation = $2`, root.Key, int64(root.Generation)); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `delete from issue_plans where issue = $1 and generation = $2`, root.Key, int64(root.Generation))
				return err
			})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				stored, err := record.NewStore().Plan(t.Context(), tx, root.Key, root.Generation)
				if err == nil && stored != nil {
					err = fmt.Errorf("premise: %s still holds plan rows at generation %d: %+v", root.Key, root.Generation, stored.Tasks)
				}
				return err
			})
			if !tc.pull {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
				})
			}
			var merger record.Run
			seedRecord(t, pool, func(tx pgx.Tx) error {
				open, err := record.NewStore().OpenRuns(t.Context(), tx, []string{root.Key})
				for _, run := range open {
					if run.Role == claim.RoleMerger {
						merger = run
					}
				}
				return err
			})
			if merger.Claim == "" {
				t.Fatalf("premise: %s at its merge has no open run of its merger", root.Key)
			}
			loaded := committedCoreState(t, pool, engine, root.Key)
			if len(loaded.Tasks) != 1 {
				t.Fatalf("premise: %s with no plan rows loads the tasks %+v; want its one task", root.Key, loaded.Tasks)
			}
			task := loaded.Tasks[0]
			t.Logf("before the report: the task loads with PullState %q, %s#%d, head %q", task.PullState, task.PullRepo, task.PullNumber, task.PullHead)
			result := applyFactsRaw(t, pool, engine)("merger-report", intake.HandoffComplete{Issue: root.Key, Role: claim.RoleMerger,
				Claim: merger.Claim, Generation: root.Generation, Entry: merger.Entry.Entry, Summary: "Merging sjawhar/legion#42 at head.", Commit: "head"})
			t.Logf("after the merger's report: refusal %+v (unspent %t)", result.Refusal, result.Unspent)
			if tc.pull {
				if task.PullState != string(record.PullRequestOpen) || task.PullNumber != 42 || task.PullHead != "head" {
					t.Errorf("the task of %s with no plan rows loads with PullState %q, %s#%d at %q; want #42 open at head, its merge pull request",
						root.Key, task.PullState, task.PullRepo, task.PullNumber, task.PullHead)
				}
				mustTake(t, "the merger's report of a run with no plan rows whose merge pull request is open", result)
				return
			}
			if task.PullState != "" {
				t.Errorf("the task of %s with no pull request loads with PullState %q; want none", root.Key, task.PullState)
			}
			if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "MERGE_NO_PULL_REQUEST" {
				t.Fatalf("the merger's report of a run with no plan rows and no pull request = %+v (refusal %+v); want it refused 409 MERGE_NO_PULL_REQUEST",
					result, result.Refusal)
			}
		})
	}
}
