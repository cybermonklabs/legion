package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var (
	atRetro = record.TaskPlace{Kind: record.PlaceRetro}
	atMerge = record.TaskPlace{Kind: record.PlaceMerge}
)

// seedMergingPair puts two merging tasks on their own branches. Task a takes the issue's branch
// and existing pull request, and b gets pull request #45. bMerges sets b's explicit merge flag.
func seedMergingPair(t *testing.T, pool *pgxpool.Pool, issue record.Issue, a, b record.TaskPlace, bMerges bool, others ...planTask) {
	t.Helper()
	seedMergingPairOf(t, pool, issue, [2]claim.Agent{"impl-a", "impl-b"}, a, b, bMerges, others...)
}

// seedMergingPairOf is seedMergingPair with the agents of a's and b's implementer steps named
// agents.
func seedMergingPairOf(t *testing.T, pool *pgxpool.Pool, issue record.Issue, agents [2]claim.Agent, a, b record.TaskPlace, bMerges bool, others ...planTask) {
	t.Helper()
	seedTasks(t, pool, issue.Key, issue.Generation, append([]planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{agents[0]}, state: record.TaskWaiting},
		{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{agents[1]}, state: record.TaskWaiting, merges: bMerges},
	}, others...)...)
	var branch string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		if _, err := store.AssignTaskBranch(t.Context(), tx, issue.Key, issue.Generation, "a"); err != nil {
			return err
		}
		var err error
		branch, err = store.AssignTaskBranch(t.Context(), tx, issue.Key, issue.Generation, "b")
		if err != nil {
			return err
		}
		if err := store.MoveTask(t.Context(), tx, issue.Key, issue.Generation, "a", a, record.TaskRunning); err != nil {
			return err
		}
		return store.MoveTask(t.Context(), tx, issue.Key, issue.Generation, "b", b, record.TaskRunning)
	})
	seedPR(t, pool, record.PullRequest{Issue: issue.Key, State: record.PullRequestOpen, Repo: issue.GitHubRepo,
		Number: 45, Branch: branch, Base: issue.DefaultBranch, HeadSHA: "head-b", Failing: []string{}})
}

// completeTaskAct passes the task's current step or retro with the pull request of its own branch.
func completeTaskAct(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, trigger TriggerKind) {
	t.Helper()
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.pullRequestByBranch(ctx, tx, s.issue.GitHubRepo, s.walk.Branch)
		if err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.issue.Phase))
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, trigger, record.TaskPlace{}, row, pr, "")
	})
}

// assertPassedAct checks that the step record ends the named task's retro or merge as passed.
func assertPassedAct(t *testing.T, pool *pgxpool.Pool, key, task, kind string) {
	t.Helper()
	for _, write := range stepWrites(t, pool, key) {
		if write.Task == task && write.Kind == kind && isEnd(write) && *write.Result == "passed" {
			return
		}
	}
	t.Errorf("the step records of %s do not end task %s's %s as passed", key, task, kind)
}

func assertNoClose(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	for _, write := range statusWrites(t, pool, key) {
		t.Errorf("status write for %s: %+v, want none for a non-final merge", key, write)
	}
	for _, op := range []string{"issue_close", "suspend"} {
		if rows := superviseRowsOf(t, pool, key, op); len(rows) != 0 {
			t.Errorf("the %s rows of %s = %+v, want none", op, key, rows)
		}
	}
	if rows := issueSuspensions(t, pool, key); len(rows) != 0 {
		t.Errorf("the issue_suspend rows of %s = %v, want none", key, rows)
	}
	if rows := issueOutboxOf(t, pool, key, string(record.OutboxKindLingerClose)); len(rows) != 0 {
		t.Errorf("the linger_close rows of %s = %d, want none", key, len(rows))
	}
	if check := productionCheck(t, pool, key); check != nil {
		t.Errorf("the production check of %s = %+v, want none", key, check)
	}
}

// lingeringMergeChild seeds a child with an open pull request under a root that left the workflow.
func lingeringMergeChild(t *testing.T, pool *pgxpool.Pool, at phase.Phase) record.Issue {
	t.Helper()
	until := stepClock.Add(time.Hour)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: record.DoneStatus, Rank: "U", LingerUntil: &until, LastDispatchSeq: 1})
	child := stepChild(t, pool, heldParentChild, at, nil)
	if status := PhaseStatus(at); child.Status != status {
		child.Status = status
		seedIssue(t, pool, child)
	}
	seedChildPR(t, pool, record.PullRequestOpen)
	return child
}

// An early merge makes only its task done, even in a lingering tree. The control omits the
// last-task check: the running tree waits for its child, and the lingering tree writes a close.
// A merge already in progress also closes if the task no longer has a live merge slot.
// The other rows control for a task that still has its slot.
func TestTheMergeOfOneTaskMakesItDoneAndTheIssueGoesOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		lingers  bool
		recorded bool
	}{
		{name: "runs"},
		{name: "lingers", lingers: true},
		{name: "lingers after the task lost its live merge slot", lingers: true, recorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			var issue record.Issue
			number := 42
			if tc.lingers {
				issue, number = lingeringMergeChild(t, pool, phase.Implementing), 43
			} else {
				issue = stepRoot(t, pool, phase.Implementing)
				stepChild(t, pool, heldParentChild, phase.Implementing, nil)
			}
			seedMergingPair(t, pool, issue, atMerge, stepPlace(1), false)
			if tc.recorded {
				bootBefore(t, pool, engine)
				execSQL(t, pool, `update plan_tasks set needs = array['a'] where issue = $1 and generation = $2 and task = 'b'`, issue.Key, issue.Generation)
			}
			before := tasksOf(t, pool, engine, issue.Key)["b"]
			mustTake(t, "merge a's pull request", applyFacts(t, pool, engine)("merged-a",
				intake.PullRequestMerged{Repo: issue.GitHubRepo, Number: number, MergeSHA: "merge-a"}))

			tasks := tasksOf(t, pool, engine, issue.Key)
			assertTask(t, tasks, "a", record.TaskDone, atMerge)
			if !reflect.DeepEqual(tasks["b"], before) {
				t.Errorf("task b after a's merge = %+v, want %+v", tasks["b"], before)
			}
			if got := issueOf(t, pool, engine, issue.Key); got.Phase != phase.Implementing || got.Hold != nil || got.Status != issue.Status {
				t.Errorf("%s after a's merge stands in %s (hold %+v) with status %q, want implementing with status %q", issue.Key, got.Phase, got.Hold, got.Status, issue.Status)
			}
			assertPassedAct(t, pool, issue.Key, "a", record.PlaceMerge)
			assertNoClose(t, pool, issue.Key)
			if notices := noticesOfKind(t, pool, issue.Tree, "child-closed"); len(notices) != 0 {
				t.Errorf("child-closed notices for %s = %+v, want none", issue.Tree, notices)
			}
			if containsNotice(noticeKinds(t, pool, issue.Key), "child-closed") {
				t.Errorf("the notices of %s include child-closed, want none", issue.Key)
			}
		})
	}
}

// The last merge ends its task at once and moves the issue into verifying. In the live tree,
// the child and both tasks' production checks hold the close, even when the final merge was
// recorded for a task outside the current merge set. In the lingering tree, both tasks start
// at their merge. If closeMerged skips its last-task check there, the webhook and boot sweep
// both write a close-waits notice on the first merge instead of waiting for the second.
func TestOnlyTheLastMergeWaitsForTheIssuesBeneath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		boot     bool
		recorded bool
		lingers  bool
	}{
		{name: "child leaves"},
		{name: "boot sweep", boot: true},
		{name: "child leaves with a recorded merge outside the current merge set", recorded: true},
		{name: "boot sweep with a recorded merge outside the current merge set", boot: true, recorded: true},
		{name: "lingering tree webhook", lingers: true},
		{name: "lingering tree boot sweep", lingers: true, boot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			var issue record.Issue
			number, bPlace := 42, atRetro
			if tc.lingers {
				issue, number, bPlace = lingeringMergeChild(t, pool, phase.Merging), 43, atMerge
			} else {
				issue = stepRoot(t, pool, phase.Retro)
				stepChild(t, pool, heldParentChild, phase.Implementing, nil)
			}
			seedMergingPair(t, pool, issue, atMerge, bPlace, false)
			apply := applyFacts(t, pool, engine)

			takeMerge := func(task string, pr int, boot bool) {
				sha := "merge-" + task
				if boot {
					execSQL(t, pool, `update pull_requests set state = 'merged', merge_sha = $1 where issue = $2 and number = $3`, sha, issue.Key, pr)
					factTx(t, pool, engine, engine.sweepMerged)
				} else {
					mustTake(t, "merge "+task+"'s pull request", apply("merged-"+task, intake.PullRequestMerged{Repo: issue.GitHubRepo, Number: pr, MergeSHA: sha}))
				}
			}
			if tc.lingers && tc.boot {
				bootBefore(t, pool, engine)
			}
			takeMerge("a", number, tc.lingers && tc.boot)
			tasks := tasksOf(t, pool, engine, issue.Key)
			assertTask(t, tasks, "a", record.TaskDone, atMerge)
			assertTask(t, tasks, "b", record.TaskRunning, bPlace)
			if notices := noticesOfKind(t, pool, issue.Key, "pr-merged"); len(notices) != 0 {
				t.Fatalf("pr-merged notices after a's merge = %+v, want none", notices)
			}
			if tc.lingers {
				assertNoClose(t, pool, issue.Key)
				if got := issueOf(t, pool, engine, issue.Key); got.Phase != phase.Merging || got.Hold != nil || got.Status != issue.Status {
					t.Errorf("%s after a's merge stands in %s (hold %+v) with status %q, want merging with status %q", issue.Key, got.Phase, got.Hold, got.Status, issue.Status)
				}
				if notices := noticesOfKind(t, pool, issue.Key, "close-waits"); len(notices) != 0 {
					t.Fatalf("close-waits notices after a's merge = %+v, want none before b merges", notices)
				}
			} else {
				// Seed an earlier check of the run. The close must keep and wait for it when
				// the verifying read opens the last merge's check.
				firstMerge := issueOf(t, pool, engine, issue.Key)
				factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.openCheck(ctx, tx, firstMerge, firstMerge.Merge, false)
				})

				completeTaskAct(t, pool, engine, issue.Key, "b", TriggerRetroCompleted)
				assertPassedAct(t, pool, issue.Key, "b", record.PlaceRetro)
				assertTask(t, tasksOf(t, pool, engine, issue.Key), "b", record.TaskRunning, atMerge)
				if tc.recorded {
					execSQL(t, pool, `update plan_tasks set needs = array['b'] where issue = $1 and generation = $2 and task = 'a'`, issue.Key, issue.Generation)
				}
			}
			takeMerge("b", 45, tc.boot)
			assertTask(t, tasksOf(t, pool, engine, issue.Key), "b", record.TaskDone, atMerge)
			assertPassedAct(t, pool, issue.Key, "b", record.PlaceMerge)
			if got := issueOf(t, pool, engine, issue.Key); got.Phase != phase.Verifying || got.Status != "testing" || got.Lingers() {
				t.Fatalf("%s after b's merge stands in %s with status %q (lingers %t), want verifying/testing without linger", issue.Key, got.Phase, got.Status, got.Lingers())
			}
			notices := noticesOfKind(t, pool, issue.Key, "close-waits")
			if len(notices) != 1 {
				t.Fatalf("close-waits notices after b's merge = %+v, want one", notices)
			}
			if tc.lingers {
				return
			}
			if !strings.Contains(notices[0].Reason, heldParentChild) {
				t.Fatalf("close-waits notice after b's merge = %+v, want it to name its child", notices[0])
			}
			first := productionCheck(t, pool, issue.Key)
			if first == nil || first.MergeSHA != "merge-a" {
				t.Fatalf("check while the child runs = %+v, want task a's earlier check", first)
			}
			childLeavesDone(t, pool, engine)
			answer := answerOf(issue.Key, nil, passing("c-after", "merge-b"))
			mustTake(t, "read the close checks", apply("last-merge-read", intake.CloseChecksRead{Issue: issue.Key,
				Generation: issue.Generation, ReadAt: stepClock.Add(time.Minute), Answer: &answer}))
			last := productionCheck(t, pool, issue.Key)
			if last == nil || last.MergeSHA != "merge-b" || last.OpenedAt.Equal(first.OpenedAt) {
				t.Fatalf("check after the fresh read = %+v, want task b's check beside a's", last)
			}
			mustTake(t, "pass b's check", apply("check-b-passed", intake.CheckReport{Issue: issue.Key, Look: last.Looks, OpenedAt: last.OpenedAt, Verdict: "pass"}))
			mustTake(t, "read after b's check passes", apply("read-after-b", intake.CloseChecksRead{Issue: issue.Key,
				Generation: issue.Generation, ReadAt: stepClock.Add(2 * time.Minute), Answer: &answer}))
			if got := issueOf(t, pool, engine, issue.Key); got.Phase != phase.Verifying {
				t.Fatalf("before a's check passes, %s stands in %s, want verifying", issue.Key, got.Phase)
			}
			mustTake(t, "pass a's check", apply("check-a-passed", intake.CheckReport{Issue: issue.Key, Look: first.Looks, OpenedAt: first.OpenedAt, Verdict: "pass"}))
			mustTake(t, "read after both checks pass", apply("read-after-a", intake.CloseChecksRead{Issue: issue.Key,
				Generation: issue.Generation, ReadAt: stepClock.Add(3 * time.Minute), Answer: &answer}))
			if got := issueOf(t, pool, engine, issue.Key); got.Phase != phase.Done || got.Status != record.DoneStatus || !got.Lingers() {
				t.Fatalf("%s stands in %s with status %q (lingers %t), want done and lingering", issue.Key, got.Phase, got.Status, got.Lingers())
			}
			if notices := noticesOfKind(t, pool, issue.Key, "close-waits"); len(notices) != 1 {
				t.Errorf("close-waits notices after close = %+v, want only the original wait", notices)
			}
		})
	}
}

// A merged pull request of a task whose work merges only through another task's is no merge of the
// issue (merged, Walk.Merges): task b needs a, so a's work merges through b's, and a's pull request
// #42, on the issue's own branch, merging while a implements leaves the issue's merge snapshot as it
// was, and the architect is told of a merge outside merging (pr-merged). The control is the same
// merge where b needs nothing, so a merges by itself: the snapshot then names #42 at its merge
// commit. The fault is the snapshot written for any task's merge.
func TestTheMergeOfATaskThatDoesNotMergeIsNoMergeOfTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		needs  []string
		merges bool
	}{
		{name: "b needs a", needs: []string{"a"}},
		{name: "control: b needs nothing", merges: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			issue := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, issue.Key, issue.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, needs: tc.needs, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				store := record.NewStore()
				branch, err := store.AssignTaskBranch(t.Context(), tx, issue.Key, issue.Generation, "a")
				if err != nil {
					return err
				}
				if branch != claim.IssueBranch(issue.Key) {
					return fmt.Errorf("task a took the branch %s, want the issue's own, where its pull request #42 is", branch)
				}
				return store.MoveTask(t.Context(), tx, issue.Key, issue.Generation, "a", stepPlace(1), record.TaskRunning)
			})
			before := issueOf(t, pool, engine, issue.Key).Merge

			mustTake(t, "merge a's pull request", applyFacts(t, pool, engine)("merged-a",
				intake.PullRequestMerged{Repo: issue.GitHubRepo, Number: 42, MergeSHA: "merge-a"}))

			got := issueOf(t, pool, engine, issue.Key).Merge
			switch {
			case tc.merges && (got.Number != 42 || got.SHA != "merge-a"):
				t.Errorf("%s's merge snapshot after a's merge = %+v, want #42 at merge-a, the merge of a task that merges", issue.Key, got)
			case !tc.merges && !reflect.DeepEqual(got, before):
				t.Errorf("%s's merge snapshot after a's merge = %+v, want it as it was, %+v: a's work merges only through b's", issue.Key, got, before)
			}
			if notices := noticesOfKind(t, pool, issue.Key, "pr-merged"); len(notices) != 1 {
				t.Errorf("pr-merged notices after a's merge = %+v, want one: a stands in implementing", notices)
			}
		})
	}
}

// Of two tasks that merge, both done, the task whose merge moved the issue into verifying, the
// last merge, which the issue's merge snapshot names (b's #45, record.StoredPlan.MergedTask),
// stands there with its issue, and the other stands in done (record.StandingOfTask). So the scope
// a reader of the step the issue stands in reads where nothing names a task (standingScope, which
// phaseRow and LineOf read too) is b's, and a's copy stands in done. The fault is the first such
// task by id, a, read as the task the issue verifies.
func TestOfTwoDoneTasksThatMergeTheLastToMergeStandsInVerifying(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	issue := stepRoot(t, pool, phase.Retro)
	seedMergingPair(t, pool, issue, atMerge, atRetro, false)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "merge a's pull request", apply("merged-a", intake.PullRequestMerged{Repo: issue.GitHubRepo, Number: 42, MergeSHA: "merge-a"}))
	completeTaskAct(t, pool, engine, issue.Key, "b", TriggerRetroCompleted)
	mustTake(t, "merge b's pull request", apply("merged-b", intake.PullRequestMerged{Repo: issue.GitHubRepo, Number: 45, MergeSHA: "merge-b"}))

	tasks := tasksOf(t, pool, engine, issue.Key)
	assertTask(t, tasks, "a", record.TaskDone, atMerge)
	assertTask(t, tasks, "b", record.TaskDone, atMerge)
	verifying := issueOf(t, pool, engine, issue.Key)
	if verifying.Phase != phase.Verifying || verifying.Merge.Number != 45 || verifying.Merge.SHA != "merge-b" {
		t.Fatalf("%s after b's merge stands in %s with the merge snapshot %+v, want verifying on #45 at merge-b", issue.Key, verifying.Phase, verifying.Merge)
	}
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, _, err := engine.standingScope(ctx, tx, verifying)
		if err != nil {
			return err
		}
		if s.Task().String() != "b" || s.issue.Phase != phase.Verifying {
			t.Errorf("the scope of the step %s stands in = task %q in %s, want task b in verifying, the last task to merge", issue.Key, s.Task(), s.issue.Phase)
		}
		for task, want := range map[string]phase.Phase{"a": phase.Done, "b": phase.Verifying} {
			id, _ := record.TaskOf(task)
			copied, err := engine.scopeOf(ctx, tx, verifying, id)
			if err != nil {
				return err
			}
			if copied.issue.Phase != want || copied.issue.Hold != nil {
				t.Errorf("the copy of %s read for task %s stands in %s (hold %+v), want %s", issue.Key, task, copied.issue.Phase, copied.issue.Hold, want)
			}
		}
		return nil
	})
}

// Removing the last stopped task after another task merged starts verification of that merge.
// The issue closes on its checks and only after any issue beneath it leaves the workflow.
// The control takes leaveWhereDone's done path instead of enterVerifying: the root is done
// before its checks pass, and the root with a child is done while that child still runs.
func TestAVersionThatRemovesTheLastUndoneTaskEntersTheClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		child   bool
		beneath bool
	}{
		{name: "a root"},
		{name: "a child", child: true},
		{name: "an issue beneath still runs", beneath: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			issue, number := stepRoot(t, pool, phase.Implementing), 42
			if tc.child {
				issue, number = stepChild(t, pool, heldParentChild, phase.Implementing, nil), 43
				seedChildPR(t, pool, record.PullRequestOpen)
			}
			if tc.beneath {
				stepChild(t, pool, heldParentChild, phase.Implementing, nil)
			}
			seedMergingPair(t, pool, issue, atMerge, stepPlace(1), false)
			execSQL(t, pool, `update plan_tasks set merges = true where issue = $1 and generation = $2 and task = 'a'`, issue.Key, issue.Generation)
			apply := applyFacts(t, pool, engine)
			const sha = "merge-a"
			mustTake(t, "merge a's pull request", apply("merged-a",
				intake.PullRequestMerged{Repo: issue.GitHubRepo, Number: number, MergeSHA: sha, Base: issue.DefaultBranch}))
			mustTake(t, "stop b", apply("stop-b", ownersStop(t, issue, "b")))
			tasks := tasksOf(t, pool, engine, issue.Key)
			assertTask(t, tasks, "a", record.TaskDone, atMerge)
			assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
			held := issueOf(t, pool, engine, issue.Key)
			if !record.HeldFor(held, record.HoldTaskStopped) {
				t.Fatalf("%s after b stops = %s (hold %+v), want held for the stopped task", issue.Key, held.Phase, held.Hold)
			}
			if tc.beneath {
				// A verifying read cannot open the check while the child runs. Seed the check
				// of a's earlier merge so it can pass without the child having to leave first.
				factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.openCheck(ctx, tx, held, held.Merge, false)
				})
			}

			a := keyed(t, "a", "", []string{"implementer"})
			a.Merges = true
			mustTake(t, "give version 2 without stopped task b", apply("version-2", laterVersion(t, issue.Key, issue.Generation, 2, a)))
			got := issueOf(t, pool, engine, issue.Key)
			if got.Phase != phase.Verifying || got.Status != "testing" || got.Hold != nil || got.Lingers() {
				t.Fatalf("%s after version 2 = %s (status %q, hold %+v, lingers %t), want verifying before checks pass and any child leaves",
					issue.Key, got.Phase, got.Status, got.Hold, got.Lingers())
			}
			if got.Merge.Number != number || got.Merge.SHA != sha || got.Merge.Base != issue.DefaultBranch || !reflect.DeepEqual(got.Merge, held.Merge) {
				t.Fatalf("%s after version 2 has merge snapshot %+v, want a's #%d at %s, unchanged from %+v", issue.Key, got.Merge, number, sha, held.Merge)
			}
			if tc.child {
				if notices := noticesOfKind(t, pool, issue.Key, "child-closed"); len(notices) != 0 {
					t.Fatalf("child-closed notices before checks pass = %+v, want none", notices)
				}
			}

			answer := answerOf(issue.Key, nil, passing("c-after", sha))
			mustTake(t, "read the close checks", apply("first-read", intake.CloseChecksRead{Issue: issue.Key,
				Generation: issue.Generation, ReadAt: stepClock.Add(time.Minute), Answer: &answer}))
			check := productionCheck(t, pool, issue.Key)
			if check == nil || check.MergeSHA != sha || check.Number != number {
				t.Fatalf("production check after version 2 = %+v, want a's #%d at %s", check, number, sha)
			}
			mustTake(t, "pass a's production check", apply("check-passed",
				intake.CheckReport{Issue: issue.Key, Look: check.Looks, OpenedAt: check.OpenedAt, Verdict: "pass"}))
			mustTake(t, "read again after the check passes", apply("second-read", intake.CloseChecksRead{Issue: issue.Key,
				Generation: issue.Generation, ReadAt: stepClock.Add(2 * time.Minute), Answer: &answer}))
			if tc.beneath {
				waiting := issueOf(t, pool, engine, issue.Key)
				if waiting.Phase != phase.Verifying || waiting.Lingers() {
					t.Fatalf("%s after checks pass while %s runs = %s (lingers %t), want verifying",
						issue.Key, heldParentChild, waiting.Phase, waiting.Lingers())
				}
				stored, err := storedWaitOf(waiting)
				if err != nil {
					t.Fatal(err)
				}
				if len(stored.Beneath) != 1 || stored.Beneath[0].Key != heldParentChild ||
					stored.Unread != nil || len(stored.Checks) != 0 || len(stored.ProductionHolds()) != 0 {
					t.Fatalf("wait after checks pass = %+v, want only the issue beneath, %s", stored, heldParentChild)
				}
				childLeavesDone(t, pool, engine)
				mustTake(t, "read after the child leaves", apply("read-after-child", intake.CloseChecksRead{Issue: issue.Key,
					Generation: issue.Generation, ReadAt: stepClock.Add(3 * time.Minute), Answer: &answer}))
			}

			ended := issueOf(t, pool, engine, issue.Key)
			if ended.Phase != phase.Done || ended.Status != record.DoneStatus || ended.Hold != nil || ended.ClosedOnChecksAt == nil {
				t.Fatalf("%s after its waits clear = %s (status %q, hold %+v, closed on checks at %v), want done on its checks",
					issue.Key, ended.Phase, ended.Status, ended.Hold, ended.ClosedOnChecksAt)
			}
			if writes := statusWrites(t, pool, issue.Key); len(writes) == 0 || writes[len(writes)-1].Status != record.DoneStatus {
				t.Fatalf("status writes of %s = %+v, want the last of done", issue.Key, writes)
			}
			if tc.child {
				if notices := noticesOfKind(t, pool, issue.Key, "child-closed"); len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
					t.Fatalf("child-closed notices of %s = %+v, want one for the architect", issue.Key, notices)
				}
			} else if rows := issueOutboxOf(t, pool, issue.Key, string(record.OutboxKindLingerClose)); !ended.Lingers() || len(rows) != 1 {
				t.Fatalf("%s after close lingers %t with %d linger_close rows, want a lingering tree with one row", issue.Key, ended.Lingers(), len(rows))
			}
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				checks, err := engine.store.ProductionChecksOfIssue(ctx, tx, issue.Key)
				if err != nil {
					return err
				}
				if len(checks) != 1 || !checks[0].OpenedAt.Equal(check.OpenedAt) {
					t.Errorf("production checks of %s = %+v, want only the check of a's merge", issue.Key, checks)
				}
				return nil
			})
		})
	}
}

// When the last merge would close the tree, an admitted child with its own merge under way
// still keeps the tree open. The control treats all admitted children as unstarted and closes
// the tree, stopping the work of the child's merger.
func TestALastMergeWaitsForAnAdmittedChildThatStillRunsItsMerge(t *testing.T) {
	t.Parallel()
	for _, state := range []record.TaskState{record.TaskRunning, record.TaskHeld} {
		t.Run(string(state), func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Merging)
			child := stepChild(t, pool, heldParentChild, phase.Admitted, nil)
			seedTasks(t, pool, child.Key, child.Generation,
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: state, place: atMerge, merges: true},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"b"}, state: record.TaskWaiting})

			mustTake(t, "merge the root while its child is admitted", applyFacts(t, pool, engine)("merged-root",
				intake.PullRequestMerged{Repo: root.GitHubRepo, Number: 42, MergeSHA: "merge-root"}))
			after := issueOf(t, pool, engine, root.Key)
			if after.Phase != phase.Verifying || after.Lingers() {
				t.Fatalf("the root stands at %s (lingers %t), want verifying until the admitted child's work finishes", after.Phase, after.Lingers())
			}
			assertTask(t, tasksOf(t, pool, engine, child.Key), "b", state, atMerge)
		})
	}
}

// An early retro and merge keep their running step and their claim's work even when another task
// makes the issue held or admitted. The old standing yields retro/merging too early; fencing
// starts and deliveries by that aggregate phase instead of the running step drops b's work.
func TestAnEarlyRetroAndMergeKeepRunningWhileTheIssueIsHeldOrAdmitted(t *testing.T) {
	t.Parallel()
	t.Run("held at a step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedMergingPair(t, pool, root, stepPlace(1), stepPlace(1), false)
		apply := applyFacts(t, pool, engine)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.HoldTask(t.Context(), tx, root.Key, root.Generation, "a", "")
		})

		completeTaskAct(t, pool, engine, root.Key, "b", TriggerImplementationReady)
		assertIssueAt(t, pool, engine, root.Key, phase.Held, &record.Hold{From: phase.Implementing, Since: new(engine.now())})
		assertActContinues(t, pool, engine, root.Key, atRetro, phase.Retro, claim.RoleImplementer, "impl-b")
		completeTaskAct(t, pool, engine, root.Key, "b", TriggerRetroCompleted)
		assertPassedAct(t, pool, root.Key, "b", record.PlaceRetro)
		assertIssueAt(t, pool, engine, root.Key, phase.Held, &record.Hold{From: phase.Implementing, Since: new(engine.now())})
		merge := assertActContinues(t, pool, engine, root.Key, atMerge, phase.Merging, claim.RoleMerger, "merger")

		mustTake(t, "retry a's held step", apply("retry-a", intake.RetryOrEscalate{Issue: root.Key, Task: "a", Decision: intake.RetryDecision}))
		completeTaskAct(t, pool, engine, root.Key, "a", TriggerImplementationReady)
		assertIssueAt(t, pool, engine, root.Key, phase.Retro, nil)
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, atRetro)
		if after := assertActContinues(t, pool, engine, root.Key, atMerge, phase.Merging, claim.RoleMerger, "merger"); !reflect.DeepEqual(after, merge) {
			t.Fatal("retrying a replaced b's merger start")
		}
	})

	t.Run("waiting for b to merge", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		// Task c needs b, so b must explicitly set merges.
		seedMergingPair(t, pool, root, atMerge, stepPlace(1), true,
			planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"b"}, state: record.TaskWaiting})
		apply := applyFacts(t, pool, engine)
		mustTake(t, "merge a before b's retro", apply("merged-a", intake.PullRequestMerged{Repo: root.GitHubRepo, Number: 42, MergeSHA: "merge-a"}))
		completeTaskAct(t, pool, engine, root.Key, "b", TriggerImplementationReady)
		// On entry to merging, a confirmed conflict asks b's merger, not anyone on c.
		seedRecord(t, pool, func(tx pgx.Tx) error {
			b, _ := record.TaskOf("b")
			pr, err := engine.store.PullRequestOfTask(t.Context(), tx, root.Key, b)
			if err != nil {
				return err
			}
			pr.Base, pr.ConflictingHead = "main", pr.HeadSHA
			return engine.store.PutPullRequest(t.Context(), tx, *pr)
		})
		completeTaskAct(t, pool, engine, root.Key, "b", TriggerRetroCompleted)
		assertTask(t, tasksOf(t, pool, engine, root.Key), "c", record.TaskWaiting, record.TaskPlace{})
		assertIssueAt(t, pool, engine, root.Key, phase.Admitted, nil)
		assertActContinues(t, pool, engine, root.Key, atMerge, phase.Merging, claim.RoleMerger, "merger")
		messages := mergeForwardMessages(t, pool)
		if len(messages) != 1 || messages[0].PullRequest != 45 || messages[0].Role != claim.RoleMerger || messages[0].Step != record.MergeForwardAsk {
			t.Fatalf("merge-forward messages = %+v, want an ask of b's merger on #45", messages)
		}
		ask := messages[0]
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			_, _, why, err := MergeForwardAt(ctx, engine.store, tx, engine.Deployment(), root.Key, ask.PullRequest, ask.Role, ask.Step, ask.Head)
			if err == nil && why != "" {
				t.Errorf("b's merge-forward ask is fenced out while c waits: %s", why)
			}
			return err
		})
		// A delivery to launch 1 must not leave the next launch without b's ask.
		askRowEnds(t, pool, engine, true, 1, 2)
		messages = mergeForwardMessages(t, pool)
		if len(messages) != 1 || messages[0].PullRequest != 45 || messages[0].SentLaunch != 2 || messages[0].Phase != phase.Merging {
			t.Errorf("b's merge-forward ask after launch 1 was told = %+v, want #45 in merging for launch 2", messages)
		}

		mustTake(t, "merge b while c waits", apply("merged-b", intake.PullRequestMerged{Repo: root.GitHubRepo, Number: 45, MergeSHA: "merge-b"}))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskDone, atMerge)
		assertTask(t, tasks, "c", record.TaskRunning, stepPlace(1))
		assertPassedAct(t, pool, root.Key, "b", record.PlaceMerge)
	})
}

func assertIssueAt(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, at phase.Phase, hold *record.Hold) {
	t.Helper()
	got := issueOf(t, pool, engine, key)
	if got.Phase != at || !reflect.DeepEqual(got.Hold, hold) {
		t.Errorf("%s stands at %s with hold %+v, want %s with hold %+v", key, got.Phase, got.Hold, at, hold)
	}
}

func assertActContinues(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, place record.TaskPlace, at phase.Phase, role claim.Role, agent claim.Agent) record.SuperviseRequest {
	t.Helper()
	assertTask(t, tasksOf(t, pool, engine, key), "b", record.TaskRunning, place)
	issue := issueOf(t, pool, engine, key)
	starts := startsIn(t, pool, key, role, at)
	if len(starts) != 1 {
		t.Fatalf("task b's %s starts = %+v, want exactly one", at, starts)
	}
	start := starts[0]
	assertScopedStart(t, start, "b")
	b, _ := record.TaskOf("b")
	if step, ok := issue.StepOf(b); !ok || step.Held || step.Agent != agent || step.Phase != at {
		t.Errorf("task b's %s running step = %+v (found %t), want it unheld, of %s", at, step, ok, agent)
	}
	if task, named := record.TaskOf(start.PlanTask); !named || !issue.HoldsStart(start) || !record.PhaseHolds(&issue, at, task, issue.Generation) {
		t.Errorf("task b's %s work is fenced out while the issue is %s", at, issue.Phase)
	}
	if len(issueSuspensions(t, pool, key)) != 0 {
		t.Errorf("%s was suspended while b ran at %s", key, at)
	}
	for _, op := range []string{"step_stop", "suspend"} {
		for _, stop := range superviseRowsOf(t, pool, key, op) {
			if token := agentClaim(t, key, claim.Agent(role)); stop.Claim == token || stop.Claim == "" && (stop.Role == "" || stop.Role == role) {
				t.Errorf("task b's %s claim was stopped: %+v", at, stop)
			}
		}
	}
	return start
}

// seedRetroWait gives a separate root a pending request on basis. A root outside the workflow
// does not hold the retro, but its retained pending step still needs to end at acceptance.
func seedRetroWait(t *testing.T, pool *pgxpool.Pool, basis string, live bool) string {
	t.Helper()
	const key = "LEGION-300"
	at, status := phase.Done, "backlog"
	if live {
		at, status = phase.Admitted, "in_progress"
	}
	seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: key, Project: "LEGION", Title: "resting root", Phase: at, Generation: 1, Status: status, Rank: "V",
		HandedOver: true, LastDispatchSeq: 1, ViewOf: basis})
	seedTreeLifecycle(t, pool, key)
	seedArchitectClaim(t, pool, key)
	waiting := pendingBasis()
	waiting.Issue, waiting.RegisteredAt = basis, stepClock
	waiting.Serves = []string{"dispatch://" + basis + "/spec#b-r1@v4"}
	seedGate(t, pool, record.PendOnBasis(record.DesignGate{Issue: key, ArtifactID: gateDoc, LatestVersion: 4}, *waiting, waiting.Pending.Ask))
	return key
}

func assertRetroWait(t *testing.T, pool *pgxpool.Pool, root string, waiting bool) {
	t.Helper()
	gate := gatesOf(t, pool, root)[record.DesignStepSpec]
	if gate.PendingOnBasis() != waiting || (waiting && gate.Basis.Pending.Ask != "ask-100") {
		t.Fatalf("the spec step of %s waits on the acceptance: %t, want %t", root, gate.PendingOnBasis(), waiting)
	}
	if record.GateOpen(gate) {
		t.Fatalf("the spec step of %s opened when only its wait should change", root)
	}
}

func assertTaskRetroHeld(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) {
	t.Helper()
	tasks := tasksOf(t, pool, engine, key)
	assertTask(t, tasks, task, record.TaskHeld, atRetro)
	if got := tasks[task].HoldReason; got != record.HoldForChildren {
		t.Fatalf("task %s's retro is held for %q, want %q", task, got, record.HoldForChildren)
	}
	assertNothingStarted(t, pool, key, task, atRetro)
}

// The last task to enter retro is the acceptance when every other task is done, left, or at its
// retro or merge. Earlier retros start without holds and leave pending waits intact. Removing
// the last unfinished task after another task's early retro and merge ends the wait at close.
// The controls check an ungated retro hold, using the close test for acceptance, and a version
// close that leaves the resting root waiting.
// When removal makes an already running retro the acceptance, the control omits ending the wait
// after the version; the resting root then keeps waiting even though all working steps are past.
func TestOnlyTheLastTasksRetroIsTheIssuesAcceptance(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T, pair bool, aAt record.TaskPlace, live, pending bool) (*pgxpool.Pool, *Engine, record.Issue, string) {
		t.Helper()
		pool := migratedPool(t)
		engine := gatedStepEngine(config.DesignGateRootIssues, nil)
		root := stepRoot(t, pool, phase.Implementing)
		if pair {
			seedMergingPair(t, pool, root, aAt, stepPlace(1), false)
		} else {
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)})
		}
		seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", root.Key)
		var resting string
		if pending {
			resting = seedRetroWait(t, pool, root.Key, live)
			assertRetroWait(t, pool, resting, true)
		}
		return pool, engine, root, resting
	}

	t.Run("only the last retro holds and ends the wait", func(t *testing.T) {
		pool, engine, root, resting := fixture(t, true, stepPlace(1), false, true)
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, atRetro)
		if got := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(got) != 1 {
			t.Fatalf("starts after a enters retro = %+v, want one", got)
		}
		if got := noticesOfKind(t, pool, root.Key, "retro-held"); len(got) != 0 {
			t.Fatalf("holds after a enters retro = %+v, want none", got)
		}
		assertRetroWait(t, pool, resting, true)
		taskMoves(t, pool, engine, root.Key, "a", TriggerRetroCompleted, "")
		assertRetroWait(t, pool, resting, true)
		mustTake(t, "merge a's pull request", applyFacts(t, pool, engine)("merged-a",
			intake.PullRequestMerged{Repo: root.GitHubRepo, Number: 42, MergeSHA: "merge-a"}))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskDone, atMerge)

		taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
		assertTaskRetroHeld(t, pool, engine, root.Key, "b")
		assertRetroWait(t, pool, resting, true)
		if got := noticesOfKind(t, pool, root.Key, "retro-held"); len(got) != 1 {
			t.Fatalf("holds after b enters retro = %+v, want one", got)
		}

		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: heldParentNeverReleased,
				Project: root.Project, Seq: 2, Status: record.Carry("done"), Parent: record.Carry(root.Key)})
		})
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, current record.Issue) error {
			started, err := engine.StartHeldRetro(ctx, tx, current)
			if err == nil && !started {
				t.Error("closing the Dispatch child did not start the held retro")
			}
			return err
		})
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskDone, atMerge)
		assertTask(t, tasks, "b", record.TaskRunning, atRetro)
		assertScopedStart(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "b")
		assertRetroWait(t, pool, resting, false)
	})

	t.Run("another task is still at its merge", func(t *testing.T) {
		pool, engine, root, _ := fixture(t, true, atMerge, false, false)
		taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
		assertTaskRetroHeld(t, pool, engine, root.Key, "b")
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, atMerge)
	})

	t.Run("one task", func(t *testing.T) {
		pool, engine, root, _ := fixture(t, false, record.TaskPlace{}, false, false)
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		heldBeforeItsRetro(t, pool, engine, root.Key, "with an open Dispatch child")
	})

	for _, closeByVersion := range []bool{false, true} {
		name := "another task is held at a step"
		if closeByVersion {
			name = "a version closes the issue"
		}
		t.Run(name, func(t *testing.T) {
			pool, engine, root, resting := fixture(t, true, stepPlace(1), true, true)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.HoldTask(t.Context(), tx, root.Key, root.Generation, "a", record.HoldEscalated)
			})
			taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
			assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskRunning, atRetro)
			assertRetroWait(t, pool, resting, true)
			if !closeByVersion {
				return
			}

			// A version can delete a stopped task, not a held one. Task b must finish its merge
			// before deleting a can leave only done tasks.
			apply := applyFacts(t, pool, engine)
			mustTake(t, "stop a before removing it", apply("stop-a", ownersStop(t, root, "a")))
			completeTaskAct(t, pool, engine, root.Key, "b", TriggerRetroCompleted)
			mustTake(t, "merge b's pull request", apply("merged-b", intake.PullRequestMerged{Repo: root.GitHubRepo, Number: 45, MergeSHA: "merge-b"}))
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
			assertTask(t, tasks, "b", record.TaskDone, atMerge)
			assertRetroWait(t, pool, resting, true)
			b := keyed(t, "b", "", []string{"implementer"})
			mustTake(t, "give version 2 without stopped task a", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, b)))
			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Verifying || got.Status != "testing" || got.Lingers() {
				t.Fatalf("%s after version 2 = %s (status %q, lingers %t), want verifying before its checks pass", root.Key, got.Phase, got.Status, got.Lingers())
			}
			assertRetroWait(t, pool, resting, false)
			answer := answerOf(root.Key, nil, passing("c-after", "merge-b"))
			mustTake(t, "read checks after version 2", apply("read-after-version", intake.CloseChecksRead{Issue: root.Key,
				Generation: root.Generation, ReadAt: stepClock.Add(time.Minute), Answer: &answer}))
			check := productionCheck(t, pool, root.Key)
			if check == nil || check.MergeSHA != "merge-b" {
				t.Fatalf("production check after version 2 = %+v, want b's merge", check)
			}
			mustTake(t, "pass the check", apply("pass-after-version",
				intake.CheckReport{Issue: root.Key, Look: check.Looks, OpenedAt: check.OpenedAt, Verdict: "pass"}))
			mustTake(t, "read again after the check passes", apply("reread-after-version", intake.CloseChecksRead{Issue: root.Key,
				Generation: root.Generation, ReadAt: stepClock.Add(2 * time.Minute), Answer: &answer}))
			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Done || got.Status != "done" || !got.Lingers() {
				t.Fatalf("%s after the checks pass = %s (status %q, lingers %t), want done and lingering", root.Key, got.Phase, got.Status, got.Lingers())
			}
		})
	}

	t.Run("a version makes the running retro the acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := gatedStepEngine(config.DesignGateRootIssues, nil)
		root := stepRoot(t, pool, phase.Implementing)
		// A stop acts on the role's claim. Give a a different role from b's retro so
		// stopping a does not also stop b's worker.
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskRunning, place: stepPlace(1)})
		resting := seedRetroWait(t, pool, root.Key, false)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.HoldTask(t.Context(), tx, root.Key, root.Generation, "a", record.HoldEscalated)
		})
		completeTaskAct(t, pool, engine, root.Key, "b", TriggerImplementationReady)
		apply := applyFacts(t, pool, engine)
		mustTake(t, "stop a before removing it", apply("stop-a", ownersStop(t, root, "a")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskStopped, stepPlace(1))
		assertRetroWait(t, pool, resting, true)

		b := keyed(t, "b", "", []string{"implementer"})
		mustTake(t, "give version 2 without stopped task a", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, b)))
		assertRetroWait(t, pool, resting, false)
		assertIssueAt(t, pool, engine, root.Key, phase.Retro, nil)
		assertActContinues(t, pool, engine, root.Key, atRetro, phase.Retro, claim.RoleImplementer, "impl-b")
	})
}

// The removal of b's pull request queues a GitHub read and then a message to the merger
// while a implements. The removal of a's pull request queues neither. The control reads
// the issue's phase in leftMergingAt and drops b's removal because the issue is implementing.
func TestAQueueRemovalOfOneTasksPullRequestReachesItsMerger(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedMergingPair(t, pool, root, stepPlace(1), atMerge, false)
	apply := applyFacts(t, pool, engine)

	for _, pr := range []record.MergeQueueRead{{Number: 45, Head: "head-b"}, {Number: 42, Head: "head"}} {
		mustTake(t, "pull request dequeued", apply(fmt.Sprintf("dequeued-%d", pr.Number),
			intake.PullRequestDequeued{Repo: root.GitHubRepo, Number: pr.Number, HeadSHA: pr.Head}))
		mustTake(t, "merge queue read done", apply(fmt.Sprintf("read-%d", pr.Number),
			intake.MergeQueueReadDone{Issue: root.Key, Number: pr.Number, Head: pr.Head}))
	}
	for _, row := range []struct {
		kind record.OutboxKind
		want record.OutboxPayload
	}{
		{record.OutboxKindMergeQueueRead, record.MergeQueueRead{Number: 45, Head: "head-b"}},
		{record.OutboxKindMergeQueueRemoval, record.MergeQueueRemoval{Number: 45, Head: "head-b"}},
	} {
		rows := issueOutboxOf(t, pool, root.Key, string(row.kind))
		if len(rows) != 1 {
			t.Fatalf("%s rows = %d, want one for b's pull request #45 while a implements", row.kind, len(rows))
		}
		got, err := record.DecodeOutboxPayload(record.OutboxRow{ID: rows[0].id, Issue: root.Key, Kind: row.kind, Payload: rows[0].payload})
		if err != nil || got != row.want {
			t.Fatalf("%s = %+v, %v; want %+v", row.kind, got, err, row.want)
		}
	}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		_, _, why, err := MergingAt(ctx, engine.store, tx, root.Key, 42, "head")
		if err == nil && why != "task a stands at step 1 (implementer), not at its merge" {
			t.Errorf("removal of a's pull request #42: %q, want a refusal that names a's implementer step", why)
		}
		return err
	})
}

// Both tasks stand at their merges, but a is waiting for the merger while b runs. The merger's
// move back, which names b, the task its claim works (intake.BackwardMove.Task, which the route
// reads from the claim), restarts b's implementer. A stays at its merge and starts on the freed
// merger. The control reads the move on the merge fallback rather than the task it names, which
// refuses it while both tasks merge, or sends a back instead of b.
func TestTheMergersMoveBackReturnsItsTaskAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedMergingPair(t, pool, root, atMerge, atMerge, false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		since := stepClock
		return engine.store.SetStepWait(t.Context(), tx, root.Key, root.Generation, "a", record.StepWaitAgent, &since)
	})
	before := tasksOf(t, pool, engine, root.Key)["a"]
	assertNothingStarted(t, pool, root.Key, "a", atMerge)
	starts := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer))

	mustTake(t, "the merger's move back", applyFacts(t, pool, engine)("merger-back", intake.BackwardMove{
		Issue: root.Key, Requester: claim.RoleMerger, To: phase.Implementing, Reason: "the merge queue refused the head",
		By: agentClaim(t, root.Key, claim.Agent("merger")), Task: "b",
	}))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "a", atMerge, record.StepWaitNone)
	assertScopedStart(t, newestStart(t, pool, root.Key, claim.RoleMerger), "a")
	// The hand-on ends a's wait, but the move back must change nothing else of a.
	before.StepWait, before.StepWaitSince = record.StepWaitNone, nil
	if !reflect.DeepEqual(tasks["a"], before) {
		t.Fatalf("task a after the merger moved b back = %+v, want %+v", tasks["a"], before)
	}
	implementers := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(implementers) != starts+1 {
		t.Fatalf("implementer starts after the merger moved b back = %d, want %d", len(implementers), starts+1)
	}
	assertScopedStart(t, implementers[starts], "b")
}

// assertScopedStart checks the task's prompt and outbox key. A start with the role's ordinary
// claim omits an explicit claim key (record.SuperviseClaimNamed).
func assertScopedStart(t *testing.T, start record.SuperviseRequest, task string) {
	t.Helper()
	assertStartOf(t, start, task)
	if start.PlanTask != task || start.Claim != "" {
		t.Fatalf("start names task %q and claim %q, want task %q with the ordinary role claim", start.PlanTask, start.Claim, task)
	}
}

func TestPhaseFinishedReadsTheMergingTasksPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedMergingPair(t, pool, root, atMerge, atMerge, false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		a, _ := record.TaskOf("a")
		pr, err := engine.store.PullRequestOfTask(t.Context(), tx, root.Key, a)
		if err != nil {
			return err
		}
		pr.State, pr.MergeSHA = record.PullRequestMerged, "merge-a"
		return engine.store.PutPullRequest(t.Context(), tx, *pr)
	})
	for _, want := range []struct {
		task     string
		finished bool
	}{{"a", true}, {"b", false}} {
		onTask(t, pool, engine, root.Key, want.task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			finished, err := PhaseFinished(ctx, engine.store, tx, s.issue)
			if err == nil && finished != want.finished {
				t.Errorf("PhaseFinished for task %s = %t, want %t", want.task, finished, want.finished)
			}
			return err
		})
	}
}

// The pull request of a one-task child that merges after a person took the child out of the
// workflow is the child's merge (rememberMerge), whether the person closed it, which ends its
// task done, or parked it in backlog, which ends its task left: the task merges as the merge
// slots stood (record.StoredPlan.TasksThatMerge, which holds a left task as it stood before its
// leave), so the snapshot names #43 at its merge commit either way, and the child's production
// check, once it is done, reads that merge and no earlier run's. The fault it catches is the merge
// read on the live merge slots (record.StoredPlan.Merging), which leave a left task out (its
// control: scopeAtRecordedMerge only for a task that waits at its merge, under which the backlog
// row records no snapshot).
func TestAMergeAfterAPersonTookAOneTaskChildOutIsItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status, kind string
		state        record.TaskState
	}{
		{status: record.DoneStatus, kind: "issue.closed", state: record.TaskDone},
		{status: "backlog", kind: "issue.updated", state: record.TaskLeft},
	} {
		t.Run(tc.status, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			stepRoot(t, pool, phase.Implementing)
			child := stepChild(t, pool, heldParentChild, phase.Implementing, nil)
			seedChildPR(t, pool, record.PullRequestOpen)
			seedTasks(t, pool, child.Key, child.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				store := record.NewStore()
				branch, err := store.AssignTaskBranch(t.Context(), tx, child.Key, child.Generation, "a")
				if err != nil {
					return err
				}
				if branch != claim.IssueBranch(child.Key) {
					return fmt.Errorf("task a took the branch %s, want the child's own, where its pull request #43 is", branch)
				}
				return store.MoveTask(t.Context(), tx, child.Key, child.Generation, "a", stepPlace(1), record.TaskRunning)
			})
			apply := applyFacts(t, pool, engine)
			mustTake(t, "the person's "+tc.status, apply("child-"+tc.status, intake.DispatchIssue{Key: child.Key, ResolvedRepo: child.GitHubRepo, Seq: 2,
				Type: tc.kind, Status: tc.status, Title: child.Title, Parent: "LEGION-208", Rank: child.Rank}))
			assertTask(t, tasksOf(t, pool, engine, child.Key), "a", tc.state, stepPlace(1))

			mustTake(t, "merge #43", apply("merged-43", intake.PullRequestMerged{Repo: child.GitHubRepo, Number: 43, MergeSHA: "merge-43", HeadSHA: "head-43"}))
			if got := issueOf(t, pool, engine, child.Key).Merge; got.Number != 43 || got.SHA != "merge-43" {
				t.Errorf("%s's merge snapshot after #43 merged = %+v, want #43 at merge-43: its one task merges", child.Key, got)
			}
		})
	}
}

// A one-task plan's merge that a hold the release before wrote on the issue alone holds, while the
// task's row still runs at the merge (heldBefore), is no merge the workflow works (MergingAt): a
// queue removal or a read of its merge state is dropped while the issue waits for its owner's
// retry, as for a run with no plan rows held from merging. The control is the same merge with the
// issue not held, which the workflow works. The fault it catches is the task's own state alone read
// for its merge, which reads it running there.
func TestAMergeHeldWithItsIssueIsNoMergeTheWorkflowWorks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
		want string
	}{
		{name: "held from merging on the issue alone", held: true, want: "task a is held at its merge with LEGION-208"},
		{name: "control: not held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Merging)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				store := record.NewStore()
				if _, err := store.AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, "a"); err != nil {
					return err
				}
				return store.MoveTask(t.Context(), tx, root.Key, root.Generation, "a", atMerge, record.TaskRunning)
			})
			if tc.held {
				holdFrom(t, pool, root.Key, phase.Merging)
			}
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				_, _, why, err := MergingAt(ctx, engine.store, tx, root.Key, 42, "head")
				if err == nil && why != tc.want {
					t.Errorf("the merge of a's pull request #42 is left because %q, want %q", why, tc.want)
				}
				return err
			})
		})
	}
}
