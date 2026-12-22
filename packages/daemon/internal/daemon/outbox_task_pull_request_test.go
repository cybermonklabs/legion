package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
			facts := handler.facts()
			if tc.want {
				if len(facts) != 2 {
					t.Fatalf("the row of task %s applied %#v, want the opened pull request before the end of its join", tc.task, facts)
				}
				opened, ok := facts[0].(intake.PullRequestOpened)
				if !ok || opened.Number != pulls[0].Number || opened.HeadSHA != rig.github.Head(t, rig.branch(t, tc.task)) {
					t.Fatalf("first fact = %#v, want the opened pull request at the joined head", facts[0])
				}
				facts = facts[1:]
			}
			if len(facts) != 1 {
				t.Fatalf("the row of task %s applied %#v after the pull request check, want the end of its join", tc.task, facts)
			}
			if joined, ok := facts[0].(intake.TaskJoined); !ok || joined.Task != tc.task {
				t.Fatalf("last fact = %#v, want the end of task %s's join", facts[0], tc.task)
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

func TestAnIntegrationPullRequestIsRecordedBeforeTheFirstAttesterStarts(t *testing.T) {
	t.Parallel()
	issue := taskBranchIssue
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview})
	head := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "input\n"}, "A's passed work")
	ctx := t.Context()
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, time.Now(), true); err != nil {
			return err
		}
		if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "a"),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskDone); err != nil {
			return err
		}
		if err := rig.records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "a", head); err != nil {
			return err
		}
		return rig.records.KeepWaitedStart(ctx, tx, issue.Key, issue.Generation, "c", record.WaitedStart{StartFirst: true})
	}); err != nil {
		t.Fatal(err)
	}
	// The fake serves GitHub's create response but sends no opened webhook.
	rig.run(t, "c")
	pulls := rig.github.PullRequests()
	if len(pulls) != 1 {
		t.Fatalf("GitHub holds %+v, want an open pull request of the integration task", pulls)
	}
	task := rig.task(t, "c")
	var run record.Run
	var found bool
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		run, found, err = rig.records.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := record.AttestationPull{Repo: issue.GitHubRepo, Number: pulls[0].Number, Head: task.JoinedHead}
	if !found || !run.PullRequest.Names(want.Repo, want.Number) || len(run.AttestationPulls) != 1 || run.AttestationPulls[0] != want {
		t.Fatalf("first attesting run names %+v and snapshots %+v (found %t), want %+v before the webhook",
			run.PullRequest, run.AttestationPulls, found, want)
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
