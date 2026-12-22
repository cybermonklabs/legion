package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// legionPullRequest says what is wrong with pull, the one pull request the fake holds, as the one
// Legion opens for task of taskBranchIssue against base: "" where it is that one, on the task's
// branch head, against base, titled `<issue>: <task>`, its body holding the line
// `Dispatch: <issue>`, opened with the implement App's token.
func legionPullRequest(pull githubtest.PullRequest, task, head, base string) string {
	switch {
	case pull.Head != head || pull.Base != base:
		return "it is of " + pull.Head + " against " + pull.Base + ", want of " + head + " against " + base
	case pull.Title != "LEGION-208: "+task:
		return "its title is " + pull.Title + ", want LEGION-208: " + task
	case !strings.Contains("\n"+pull.Body+"\n", "\nDispatch: LEGION-208\n"):
		return "its body holds no line Dispatch: LEGION-208"
	case pull.OpenedWith != "implement-app-token-for-acme":
		return "it was opened with " + pull.OpenedWith + ", want the implement App's token"
	}
	return ""
}

// Each shape of task gets the pull request R2 of the spec names, once the row of its join ran. A
// task with no implementation step whose branch holds work ahead of its base gets one from Legion
// against the base record.StoredPlan.BaseOf gives: e, a reviewer's, needs a and c and merges, so
// its branch holds their join, against main; d, a reviewer's, needs a and does not merge (z needs
// it), so its branch holds a's work, against main too, since a task with no implementation step
// has the default branch for its base. A task with no implementation step and no needs, b, whose
// branch holds nothing main lacks, gets no pull request, no error and no commit, and the end of
// its join is applied, so it goes on to its step. A task with an implementation step, f, which
// needs a, gets none from Legion: its implementer opens it.
//
// The fault it catches is a pull request Legion opens for every task with no implementation step
// (its control: openTaskPullRequest without its compare's AheadBy, under which b's row fails on
// GitHub's 422 No commits between main and b's branch), and one for a task its implementer
// serves (its control: taskBranch without its read of record.StoredPlan.Implements, under which f
// gets one).
func TestEachShapeOfTaskGetsThePullRequestR2Names(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tasks []plannedTask
		task  string
		want  bool
	}{
		{"a task with no implementation step and several needs that merges", []plannedTask{{id: "a"}, {id: "c"},
			{id: "e", needs: []string{"a", "c"}, stepType: stepplan.TypeReview}}, "e", true},
		{"a task with no implementation step and one need that does not merge", []plannedTask{{id: "a"},
			{id: "d", needs: []string{"a"}, stepType: stepplan.TypeReview}, {id: "z", needs: []string{"d"}}}, "d", true},
		{"a task with no implementation step, no needs and nothing ahead of its base", []plannedTask{{id: "a"},
			{id: "b", stepType: stepplan.TypeReview}}, "b", false},
		{"a task with an implementation step", []plannedTask{{id: "a"}, {id: "f", needs: []string{"a"}}}, "f", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, tc.tasks...)
			handler := &outboxFactHandler{}
			rig.runner.handlers = []intake.Handler{handler}
			for _, need := range rig.task(t, tc.task).Needs {
				rig.github.Commit(t, rig.branch(t, need), map[string]string{need + ".txt": need + "\n"}, need)
			}
			main := rig.github.Head(t, "main")

			rig.run(t, tc.task)

			pulls := rig.github.PullRequests()
			switch {
			case tc.want && len(pulls) != 1:
				t.Fatalf("the pull requests GitHub holds = %+v, want the one Legion opens for task %s", pulls, tc.task)
			case tc.want:
				if wrong := legionPullRequest(pulls[0], tc.task, rig.branch(t, tc.task), "main"); wrong != "" {
					t.Fatalf("the pull request Legion opened for task %s = %+v: %s", tc.task, pulls[0], wrong)
				}
			case len(pulls) != 0:
				t.Fatalf("the pull requests GitHub holds = %+v, want none for task %s", pulls, tc.task)
			}
			if facts := handler.facts(); len(facts) != 1 {
				t.Fatalf("the row of task %s applied %#v, want the end of its join", tc.task, facts)
			}
			if len(rig.task(t, tc.task).Needs) == 0 {
				if head := rig.github.Head(t, rig.branch(t, tc.task)); head != main {
					t.Fatalf("task %s's branch stands at %s, want main's head %s: no commit made", tc.task, head, main)
				}
			}
		})
	}
}

// A task none of whose steps implements gets its pull request from Legion, as the implement App,
// once its join leaves its branch with a commit its base lacks: e, a reviewer's alone, needs d and
// is the task that merges, so its pull request is against the default branch. The default branch
// moves after d's work, so GitHub's compare of e's branch reads diverged, with ahead_by above 0,
// and the pull request is opened all the same: head e's branch, base main, the title
// naming the issue and the task and the body holding the issue's `Dispatch:` line. A row that
// runs again opens none. A task with no implementation step whose branch holds no commit its base
// lacks gets none.
//
// The fault it catches is the sink of a plan with no implementation step left with no pull request
// once main moved, so the issue never merges (its controls: the open only where the compare's
// status is ahead, and the executor without the open).
func TestASinkWithNoImplementationStepGetsItsPullRequestFromLegion(t *testing.T) {
	t.Parallel()
	tasks := []plannedTask{{id: "d"}, {id: "e", needs: []string{"d"}, stepType: stepplan.TypeReview}}
	t.Run("a branch diverged from its base", func(t *testing.T) {
		t.Parallel()
		rig := newTaskBranchRig(t, tasks...)
		rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
		rig.github.Commit(t, rig.branch(t, "d"), map[string]string{"d.txt": "d\n"}, "d")
		rig.github.Commit(t, "main", map[string]string{"main.txt": "main moved\n"}, "main moved")

		rig.run(t, "e")

		pulls := rig.github.PullRequests()
		if len(pulls) != 1 {
			t.Fatalf("the pull requests GitHub holds = %+v, want the one Legion opens for task e", pulls)
		}
		if wrong := legionPullRequest(pulls[0], "e", "legion/LEGION-208.e", "main"); wrong != "" {
			t.Fatalf("the pull request Legion opened = %+v: %s", pulls[0], wrong)
		}

		rig.run(t, "e")
		if again := rig.github.PullRequests(); len(again) != 1 {
			t.Fatalf("the pull requests GitHub holds after the row ran again = %+v, want the one", again)
		}
	})

	t.Run("a branch with nothing its base lacks", func(t *testing.T) {
		t.Parallel()
		rig := newTaskBranchRig(t, tasks...)
		rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
		fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+rig.branch(t, "d"), rig.github.Head(t, "main"))

		rig.run(t, "e")

		if pulls := rig.github.PullRequests(); len(pulls) != 0 {
			t.Fatalf("the pull requests GitHub holds = %+v, want none: e's branch holds nothing main lacks", pulls)
		}
	})
}

func TestLinkedMergeTakesTheMergeOfATaskWithoutItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		withOwn    bool
		lateOwn    bool
		duringBoot bool
		want       phase.Phase
	}{
		{name: "nothing ahead of base", want: phase.Verifying},
		{name: "linked merge during boot", duringBoot: true, want: phase.Verifying},
		{name: "own pull request still open", withOwn: true, want: phase.Merging},
		{name: "own pull request recorded after the merge run ends", withOwn: true, lateOwn: true, want: phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const input, sink = "input", "sink"
			rig := newTaskBranchRig(t, plannedTask{id: input}, plannedTask{id: sink, needs: []string{input}, stepType: stepplan.TypeReview})
			issue := taskBranchIssue
			ctx := t.Context()
			if tc.withOwn {
				rig.github.Commit(t, rig.branch(t, input), map[string]string{"work.txt": "work\n"}, "work")
			} else {
				fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+rig.branch(t, input), rig.github.Head(t, "main"))
			}
			inputTask := rig.task(t, input)
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return rig.records.MoveTask(ctx, tx, inputTask.ID, inputTask.Place, record.TaskDone)
			}); err != nil {
				t.Fatal(err)
			}

			rig.run(t, sink)

			pulls := rig.github.PullRequests()
			if tc.withOwn && len(pulls) != 1 || !tc.withOwn && len(pulls) != 0 {
				t.Fatalf("after the join: GitHub pull requests = %+v, want an own pull request: %t", pulls, tc.withOwn)
			}
			const linkedNumber = 42
			task := rig.task(t, sink)
			head := rig.github.Head(t, rig.branch(t, sink))
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				var own record.PullRequest
				if tc.withOwn {
					pull := pulls[0]
					own = record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: pull.Number,
						Branch: pull.Head, Base: pull.Base, HeadSHA: head, State: record.PullRequestOpen}
					if !tc.lateOwn {
						if err := rig.records.PutPullRequest(ctx, tx, own, record.PullRequestWritePut); err != nil {
							return err
						}
					}
				}
				if err := rig.records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: issue.Repo, Number: linkedNumber}}); err != nil {
					return err
				}
				if err := rig.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: linkedNumber,
					Branch: "fix/linked", Base: "main", HeadSHA: "linked-head", State: record.PullRequestOpen}, record.PullRequestWritePut); err != nil {
					return err
				}
				place := record.TaskPlace{Kind: record.PlaceMerge}
				if err := rig.records.MoveTask(ctx, tx, task.ID, place, record.TaskRunning); err != nil {
					return err
				}
				token, err := claim.NewToken("legion", issue.Key, claim.RoleMerger)
				if err != nil {
					return err
				}
				run, err := rig.records.StartRun(ctx, tx, task.ID, place, record.RunStart{
					Claim: token, StartedAt: time.Now(),
					PullRequestRead: tc.lateOwn,
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
							Task: sink, Kind: place.Kind, Role: string(claim.RoleMerger), Agent: string(token), Generation: issue.Generation}
					},
				})
				if err != nil {
					return err
				}
				if tc.lateOwn {
					// Recording a pull request binds open runs but leaves the selection of an ended run intact.
					if _, _, err := rig.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					if err := rig.records.PutPullRequest(ctx, tx, own, record.PullRequestWritePut); err != nil {
						return err
					}
				}
				issue.Status = "retro"
				_, err = seedIssueAt(ctx, tx, rig.records, issue, phase.Merging)
				if err != nil {
					return err
				}
				runPull, err := rig.records.MergeRunPullRequestRow(ctx, tx, issue.Key)
				if wantOwn := tc.withOwn && !tc.lateOwn; err == nil && (runPull != nil) != wantOwn {
					t.Fatalf("the merge run names %+v, want an own pull request: %t", runPull, wantOwn)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}

			if tc.duringBoot {
				rig.runner.handlers[0].(*workflow.Engine).AwaitBoot("daemon", "boot")
			}
			result, err := intake.ApplyFact(ctx, rig.pool, "github", "linked-merge", intake.PullRequestMerged{
				Repo: issue.Repo, Number: linkedNumber, Base: "main", HeadSHA: "linked-head", MergeSHA: "linked-merge", MergedAt: time.Now(),
			}, rig.runner.handlers...)
			if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
				t.Fatalf("deliver the linked merge: result %+v, error %v", result, err)
			}

			if tc.duringBoot {
				if got := rig.task(t, sink); got.State != record.TaskRunning {
					t.Fatalf("before the boot fact: task state = %s, want running", got.State)
				}
				result, err := intake.ApplyFact(ctx, rig.pool, "daemon", "boot", intake.DaemonBooted{Boot: 1}, rig.runner.handlers...)
				if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
					t.Fatalf("apply the boot fact: result %+v, error %v", result, err)
				}
			}

			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := rig.records.PullRequestRowByNumber(ctx, tx, issue.Repo, linkedNumber)
				if err != nil {
					return err
				}
				if pr == nil || !pr.Linked || pr.State != record.PullRequestMerged || pr.MergedAsOwn {
					t.Fatalf("recorded pull request = %+v, want a merged link, not the task's own pull request", pr)
				}
				got, err := rig.records.Issue(ctx, tx, issue.Key)
				if err != nil {
					return err
				}
				if got == nil {
					t.Fatal("the linked merge left no issue record")
				}
				if got.Phase != tc.want {
					t.Fatalf("after the linked merge: phase = %s, want %s", got.Phase, tc.want)
				}
				if !tc.withOwn && (got.Merge.Number != linkedNumber || got.Merge.SHA != "linked-merge") {
					t.Fatalf("merge snapshot = %+v, want the linked merge", got.Merge)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			wantTask := record.TaskDone
			if tc.withOwn {
				wantTask = record.TaskRunning
			}
			if got := rig.task(t, sink); got.State != wantTask {
				t.Fatalf("merging task state = %s, want %s", got.State, wantTask)
			}
		})
	}
}

// The opener acts for the current attempt of a task's join alone, since it runs after the
// executor's check of that attempt: task e has no implementation step and needs d, whose branch
// holds work main lacks. The row of e's join attempt 1, run after the owner stopped e, opens no
// pull request on the fake GitHub; the row of attempt 2, after a start again of e, on the same
// refs, opens one.
//
// The fault it catches is a stale row that opens the pull request of a task its owner stopped (its
// control: taskBranch without its check of the task's state, its wait and its attempt, under which
// attempt 1's row opens the pull request).
func TestAnObsoleteJoinRowOpensNoPullRequest(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "d"}, plannedTask{id: "e", needs: []string{"d"}, stepType: stepplan.TypeReview})
	handler := &outboxFactHandler{}
	rig.runner.handlers = []intake.Handler{handler}
	rig.github.Commit(t, rig.branch(t, "d"), map[string]string{"d.txt": "d\n"}, "d")
	first := rig.task(t, "e").JoinAttempt
	stale, err := rig.rowOf(taskBranchIssue.Generation, "e")
	if err != nil {
		t.Fatal(err)
	}
	asAFact(t, rig, "stop e", func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.StopTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, "e"), "task e of LEGION-208 was stopped by its owner")
	})

	if err := rig.runner.execute(context.Background(), stale); err != nil {
		t.Fatalf("the row of attempt 1 after the owner stopped e answered %v, want it finished without a retry", err)
	}
	if pulls := rig.github.PullRequests(); len(pulls) != 0 {
		t.Fatalf("the pull requests GitHub holds after the row of attempt 1 ran = %+v, want none: e was stopped", pulls)
	}
	if facts := handler.facts(); len(facts) != 0 {
		t.Fatalf("the row of attempt 1 applied %#v, want no fact", facts)
	}

	asAFact(t, rig, "start e again", func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, "e"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		_, err := rig.records.WaitForJoin(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, "e", time.Now())
		return err
	})
	if attempt := rig.task(t, "e").JoinAttempt; attempt != first+1 {
		t.Fatalf("premise: e's start again waits for join attempt %d, want one after the stale row's", attempt)
	}
	rig.run(t, "e")

	pulls := rig.github.PullRequests()
	if len(pulls) != 1 {
		t.Fatalf("the pull requests GitHub holds after the row of attempt 2 ran = %+v, want the one Legion opens for task e", pulls)
	}
	if wrong := legionPullRequest(pulls[0], "e", "legion/LEGION-208.e", "main"); wrong != "" {
		t.Fatalf("the pull request Legion opened = %+v: %s", pulls[0], wrong)
	}
}
