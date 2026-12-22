package workflowcore_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A replacement pull request at a task's merge, through the engine's events door and a real merge
// run (the quality and deep reviews of PR #11469 at 33b5d587). Task default stands at its merge,
// bound to #43 (plan_tasks.merge_pull), #43 approved at c3, and its merger's run there ended naming
// #43: an ended run keeps the pull request it named (record's nameRunsPullRequest names only open
// runs), yet no run of a bound merge decides the task's pull request (record's boundMergeRun). #43
// then closes unmerged and #44 opens on the same branch. With #43 no longer open the record ranks
// #44 the task's own (record's mergeStandsOn), so the event of #44 loads #44's row
// (workflowcore's pullRequestRow) and the core resets the task for it, all together
// (core/workflow's resetForReplacement): #44's approval reads no for why, its merger is told to
// hold, the merge is bound to #44, and the review step is owed in place; at another head nothing
// proves #44's head was tested, so the tester's step is owed too. The control: #43 still open while
// #44, onto the task's base, would rank first. That is no replacement: the bound #43 stays the
// task's own, the merge stays on it, and #44 holds no reset.
func TestAReplacementAtTheMergeIsResetOnItsOwnRow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                  string
		closed                bool
		base43, head44        string
		wantMerge             int
		wantReset, wantTester bool
	}{
		{name: "replaced at the same head", closed: true, base43: "main", head44: "c3", wantMerge: 44, wantReset: true},
		{name: "replaced at another head", closed: true, base43: "main", head44: "c4", wantMerge: 44, wantReset: true, wantTester: true},
		{name: "control: the merge's pull request still open while another ranks first", base43: "release/v1", head44: "c4", wantMerge: 43},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Merging, nil)
			r.seedPullRequest(record.PullRequest{Number: 43, State: record.PullRequestOpen, Base: c.base43, HeadSHA: "c3",
				Approval: &record.Approval{Yes: true, Head: "c3", MergerTold: "merge@c3"}})
			records := record.NewStore()
			var tester, reviewer int64
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `update step_starts set run = 'ended' where issue = $1 and generation = 7 and task = 'default'
					and role = 'merger' and run = 'open' and pr_number = 43`, issueKey)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("ended %d merge runs naming #43, want one", tag.RowsAffected())
				}
				if err := records.SetMergePull(ctx, tx, issueKey, 7, "default", 43); err != nil {
					return err
				}
				stored, err := records.Plan(ctx, tx, issueKey, 7)
				if err != nil {
					return err
				}
				for _, step := range stored.Steps["default"] {
					switch step.Role {
					case "tester":
						tester = int64(step.Position)
					case "reviewer":
						reviewer = int64(step.Position)
					}
				}
				if c.closed {
					_, err = tx.Exec(ctx, `update pull_requests set state = 'closed' where issue = $1 and number = 43`, issueKey)
				}
				return err
			})
			if tester == 0 || reviewer == 0 {
				t.Fatalf("the default plan gives the tester place %d and the reviewer place %d, want both", tester, reviewer)
			}
			r.seedPullRequest(record.PullRequest{Number: 44, State: record.PullRequestOpen, Base: "main", HeadSHA: c.head44,
				MergeState: record.MergeStateClean})
			if before := r.load(workflow.NewSettle(0)); before.Attests {
				t.Fatalf("the default plan attests: the tester's step goes stale with a new head only on a plan that does not; this case proves nothing")
			}
			core := r.adapter()
			events := workflowcore.NewEvents(workflowcore.Runner(r.facts, core).WithClock(r.clock), core)
			if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.facts, func(ctx context.Context, tx pgx.Tx) error {
				return events.PullRequest(ctx, tx, issueKey, "pull_request:opened:sjawhar/legion#44:"+c.head44, "default",
					record.PullRequest{Issue: issueKey, Repo: "sjawhar/legion", Number: 44, Task: "default", Branch: claim.IssueBranch(issueKey),
						HeadSHA: c.head44, State: record.PullRequestOpen}, true, workflow.PullRequestSnapshot{}, false, workflow.CauseOpened, "", r.clock.Now())
			}); err != nil {
				t.Fatal(err)
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Plan(ctx, tx, issueKey, 7)
				if err != nil {
					return err
				}
				task, _ := stored.TaskOf("default")
				pr44, err := records.PullRequestRowByNumber(ctx, tx, "sjawhar/legion", 44)
				if err != nil || pr44 == nil {
					return fmt.Errorf("read #44: %+v, %v", pr44, err)
				}
				reset := pr44.Approval != nil && !pr44.Approval.Yes &&
					strings.Contains(pr44.Approval.ResetWhy, "pull request sjawhar/legion#44 replaced pull request sjawhar/legion#43") &&
					pr44.Approval.MergerTold == "hold@"+c.head44
				if task.MergePull != c.wantMerge || reset != c.wantReset || slices.Contains(task.Reruns, reviewer) != c.wantReset ||
					slices.Contains(task.Reruns, tester) != c.wantTester || reset && task.RerunWhy != pr44.Approval.ResetWhy {
					return fmt.Errorf("after #44's event the merge stands on #%d with reruns %v owed for %q, #44's approval %+v; "+
						"want the merge on #%d, #44 reset and its merger held %v, the reviewer %d owed %v, the tester %d owed %v",
						task.MergePull, task.Reruns, task.RerunWhy, pr44.Approval, c.wantMerge, c.wantReset, reviewer, c.wantReset, tester, c.wantTester)
				}
				return nil
			})
			if !c.wantReset {
				return
			}
			// The merge stays bound to #44 for every later read (the reviews of 98de9cb0): the next
			// event of the task loads #44, not the closed #43 the ended merge run still names.
			next := r.load(workflow.Event{Kind: workflow.EventReport, Report: workflow.Report{Key: "read", Role: "reviewer", Task: "default"}})
			if next.PullRequest.Number != 44 || next.PullRequest.State != workflow.PullRequestOpen ||
				next.Tasks[0].MergePullHead != c.head44 {
				t.Fatalf("after the reset the task loads pull request #%d (%s) and bound head %q, want open #44 at %s",
					next.PullRequest.Number, next.PullRequest.State, next.Tasks[0].MergePullHead, c.head44)
			}
			if c.wantTester {
				return
			}
			// A vote does not decide the replacement's review. The rerun's completion can
			// approve its own pull request, even though an ended merger run still names #43.
			applyRoundLoadFact(r, "github-vote-on-replacement", intake.PullRequestReview{
				Repo: "sjawhar/legion", Number: 44, ID: 501, State: "approved", CommitID: c.head44, HeadSHA: c.head44,
				Author: "maintainer", AuthorCanWrite: true, SubmittedAt: r.clock.Now(),
			})
			next = r.load(workflow.NewReport(0, workflow.Report{Task: "default", Role: workflow.Reviewer}))
			if next.PullRequest.Approval.Yes || !slices.Equal(next.Tasks[0].Reruns, []int64{reviewer}) {
				t.Fatalf("GitHub's vote changed the replacement's approval or queue: pull request %+v, task %+v",
					next.PullRequest, next.Tasks[0])
			}
			run := runOf(t, next, workflow.Reviewer)
			if run.Task != "default" || run.Entry == 0 || run.PullRequest != 44 {
				t.Fatalf("review rerun = %+v, want the new run of task default on #44", run)
			}
			r.clock.Advance(time.Minute)
			const key = "review-completion-on-replacement"
			result := r.apply(key, workflow.NewReport(workflowcore.TimeOf(r.clock.Now()), workflow.Report{
				Key: key, Task: "default", Claim: run.Claim, Role: workflow.Reviewer, Generation: 7, Serving: 7,
				Entry: run.Entry, Commit: c.head44, Verdict: workflow.VerdictPass,
				Body: `{"review":"approved"}`, Record: "rec-review-44", Version: 1,
			}))
			if answer := workflowcore.AnswerOf(result); answer.Refusal != nil {
				t.Fatalf("review completion for #44 refused: %+v", answer.Refusal)
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				pr44, err := records.PullRequestRowByNumber(ctx, tx, "sjawhar/legion", 44)
				if err != nil || pr44 == nil || pr44.Approval == nil || !pr44.Approval.Yes || pr44.Approval.Head != c.head44 {
					return fmt.Errorf("after the reviewer completed #44 at %s, #44 reads %+v (%v), want its approval yes at %s",
						c.head44, pr44, err, c.head44)
				}
				rows, err := records.Phases(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				row, _ := record.StepRowOf(rows, claim.RoleReviewer, "default", int(reviewer))
				if pull := row.Decision.PullRequestAt(c.head44); pull == nil || pull.Number != 44 || pull.Repo != pr44.Repo {
					return fmt.Errorf("review decision %+v does not name #44 at %s", row.Decision, c.head44)
				}
				stored, err := records.Plan(ctx, tx, issueKey, 7)
				if err != nil {
					return err
				}
				task, _ := stored.TaskOf("default")
				if len(task.Reruns) != 0 || task.RerunWhy != "" {
					return fmt.Errorf("completion left reruns %v owed for %q", task.Reruns, task.RerunWhy)
				}
				return nil
			})
		})
	}
}

// A Settle loads the own pull request of a task
// that stands at its merge's gate, so the move into its merge takes a merge already made and owes no
// merger start. The Lean copy states it as the loader's contract on a Settle's state
// (Cores/Workflow/MergedGate.lean GatePullLoaded; Faults/MergedGateUnloaded.lean breaks it). A task
// signed off at its owner's acceptance comes after those two: the settle's sign-off pass moves it into
// the step after the acceptance, whose start reads its pull request as a report's does. With no such
// task, it loads the pull request of a task whose merge a replacement pull request took
// (workflow.ReplacedAtMerge), so the settle's reset of that task writes the replacement's approval
// and tells its merger (core/workflow's resetForReplacement). A task with stale steps and no
// replacement needs none: its reruns carry their own reason.
func TestTheSettleLoadsThePullRequestOfTheTaskAtItsMergeGate(t *testing.T) {
	t.Parallel()
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl", Implements: true}
	merge := workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger, Claim: "merger"}
	accept := workflow.LineStep{Phase: workflow.Accepting, Role: workflow.Architect, Claim: "owner", Owner: true}
	done := workflow.Task{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskDone}
	atGate := workflow.Task{ID: "m", Line: []workflow.LineStep{impl, merge}, At: 1, State: workflow.TaskRunning,
		Wait: workflow.WaitAttestation}
	running := atGate
	running.Wait = ""
	held := workflow.Task{ID: "h", Line: []workflow.LineStep{impl, merge}, At: 2, State: workflow.TaskHeldForChildren}
	replaced := workflow.Task{ID: "r", Line: []workflow.LineStep{impl, merge}, At: 2, State: workflow.TaskRunning,
		PullState: workflow.PullRequestOpen, PullRepo: "o/r", PullNumber: 8, MergePull: 7}
	bound := replaced
	bound.MergePull = 8
	rerun := bound
	rerun.Reruns, rerun.RerunWhy = []int64{1}, "a review was dismissed"
	accepting := workflow.Task{ID: "s", Line: []workflow.LineStep{impl, accept, merge}, At: 2, State: workflow.TaskRunning}
	signedOff := []workflow.Row{{Task: "s", Place: 2, Role: workflow.Architect, Completed: 100}}
	acceptingFirst := workflow.Task{ID: "f", Line: []workflow.LineStep{accept, merge}, At: 1, State: workflow.TaskRunning}
	signedOffFirst := []workflow.Row{{Task: "f", Place: 1, Role: workflow.Architect, Completed: 100}}
	otherRole := []workflow.Row{{Task: "s", Place: 2, Role: workflow.Reviewer, Completed: 100}}
	for _, c := range []struct {
		name  string
		tasks []workflow.Task
		rows  []workflow.Row
		want  string
		ok    bool
	}{
		{name: "a task at its merge gate", tasks: []workflow.Task{done, atGate}, want: "m", ok: true},
		{name: "a task held for its children", tasks: []workflow.Task{done, held}, want: "h", ok: true},
		{name: "the task at its merge gate before a held task", tasks: []workflow.Task{held, atGate}, want: "m", ok: true},
		{name: "a task at its last step that waits for nothing", tasks: []workflow.Task{done, running}, want: "", ok: false},
		{name: "a task whose merge a replacement took", tasks: []workflow.Task{done, replaced}, want: "r", ok: true},
		{name: "the task held for its children before a replaced one", tasks: []workflow.Task{replaced, held}, want: "h", ok: true},
		{name: "a task at its merge on its own pull request", tasks: []workflow.Task{done, bound}, want: "", ok: false},
		{name: "a task at its merge with stale steps and no replacement", tasks: []workflow.Task{done, rerun}, want: "", ok: false},
		{name: "a task signed off at its owner's acceptance", tasks: []workflow.Task{done, accepting}, rows: signedOff, want: "s", ok: true},
		{name: "a task at its owner's acceptance with no sign-off", tasks: []workflow.Task{done, accepting}, want: "", ok: false},
		{name: "a held task before a signed-off task", tasks: []workflow.Task{accepting, held}, rows: signedOff, want: "h", ok: true},
		{name: "a sign-off of an acceptance with no step before it", tasks: []workflow.Task{done, acceptingFirst}, rows: signedOffFirst, want: "f", ok: true},
		{name: "a completed row of another role at the acceptance's place", tasks: []workflow.Task{done, accepting}, rows: otherRole, want: "", ok: false},
		{name: "a signed-off task before a replaced one", tasks: []workflow.Task{replaced, accepting}, rows: signedOff, want: "s", ok: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := workflowcore.SettleSubject(workflow.State{Tasks: c.tasks, Rows: c.rows}); got != c.want || ok != c.ok {
				t.Errorf("the Settle loads the pull request of %q (%v), want %q (%v)", got, ok, c.want, c.ok)
			}
		})
	}
}

// The same decision on the record: a Settle of an issue whose task waits for attestation at its
// owner's acceptance, the last step before its retro and merge, loads that task's own pull request
// as the state's, merged to main, and the task reads it merged to main (not into another issue's
// branch). Before the decision the Settle loaded a pull request only for a task held for its
// children, so the state held none here.
func TestASettleLoadsThePullRequestOfTheTaskWaitingAtItsMergeGate(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "h4"})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'running', step_wait = 'attestation', step_wait_since = now() where issue = $1`, issueKey)
		return err
	})
	s := r.load(workflow.NewSettle(0))
	if len(s.Tasks) != 1 || !workflow.WaitsAtMergeGate(s.Tasks[0]) {
		t.Fatalf("the Settle loads the tasks %+v, want the one task default waiting at its merge's gate: this case proves nothing", s.Tasks)
	}
	if task := s.Tasks[0]; task.PullState != workflow.PullRequestMerged || task.PullMergedIntoIssueBase {
		t.Errorf("the task reads its pull request %q, merged into another issue's branch %v; want merged to main", task.PullState,
			task.PullMergedIntoIssueBase)
	}
	if pr := s.PullRequest; pr.Task != "default" || pr.Number != 42 || pr.State != workflow.PullRequestMerged || pr.Head != "h4" {
		t.Fatalf("the Settle loads the pull request %+v, want the task default's own, #42 merged at h4", pr)
	}
}
