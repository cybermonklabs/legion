package workflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// hfStands is where a task of LEGION-208's plan stands: its state, its place and its counts of
// returns (record.ReturnCounts).
type hfStands struct {
	state  record.TaskState
	place  record.TaskPlace
	pass   int
	rounds int
}

// hfStandsOf is where task of LEGION-208's plan stands now.
func hfStandsOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, task string) hfStands {
	t.Helper()
	row, ok := tasksOf(t, pool, engine, "LEGION-208")[task]
	if !ok {
		t.Fatalf("the plan of LEGION-208 holds no task %s", task)
	}
	return hfStands{state: row.State, place: row.Place, pass: row.Counts.Pass, rounds: row.Counts.Rounds}
}

// hfLatestRun is LEGION-208's latest run of place as the store holds it now. It fails the test
// where the place holds none.
func hfLatestRun(t *testing.T, pool *pgxpool.Pool, engine *Engine, place record.StepPlace) record.Run {
	t.Helper()
	var run record.Run
	var ran bool
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		run, ran, err = engine.store.LatestRun(t.Context(), tx, "LEGION-208", place)
		return err
	})
	if !ran {
		t.Fatalf("LEGION-208 holds no run of %+v", place)
	}
	return run
}

// hfRunOpen fails the test unless LEGION-208's latest run of place is open.
func hfRunOpen(t *testing.T, pool *pgxpool.Pool, engine *Engine, place record.StepPlace) {
	t.Helper()
	if run := hfLatestRun(t, pool, engine, place); run.Mark != record.RunOpen {
		t.Fatalf("the latest run of %+v is %s, want it open", place, run.Mark)
	}
}

// hfRunEndedFailed fails the test unless LEGION-208's latest run of place ended (record.RunEnded)
// and the outbox holds that run's one step record of an end (StepID), ended failed and returning
// to returnedTo, the position of the place it returns to, 0 for an end that names none.
func hfRunEndedFailed(t *testing.T, pool *pgxpool.Pool, engine *Engine, place record.StepPlace, returnedTo int) {
	t.Helper()
	run := hfLatestRun(t, pool, engine, place)
	if run.Mark != record.RunEnded {
		t.Fatalf("the latest run of %+v is %s, want it ended", place, run.Mark)
	}
	id := StepID("LEGION-208", run.Ref.Generation(), place, run.Ref.Starts())
	var ends []record.StepRecord
	for _, row := range issueOutboxOf(t, pool, "LEGION-208", "step_record") {
		var written record.StepRecord
		if err := json.Unmarshal(row.payload, &written); err != nil {
			t.Fatalf("decode step record %d of LEGION-208: %v", row.id, err)
		}
		if written.ID == id && written.Result != nil {
			ends = append(ends, written)
		}
	}
	if len(ends) != 1 {
		t.Fatalf("the outbox holds %d step records of the end of the latest run of %+v (%s), want one", len(ends), place, id)
	}
	got := 0
	if ends[0].ReturnedTo != nil {
		got = *ends[0].ReturnedTo
	}
	if *ends[0].Result != "failed" || got != returnedTo {
		t.Fatalf("the end of the latest run of %+v is %s returning to %d, want failed returning to %d", place, *ends[0].Result, got, returnedTo)
	}
}

// hfApplied fails the test where result is a refusal, or a fact left unspent.
func hfApplied(t *testing.T, what string, result intake.Result) {
	t.Helper()
	if result.Refusal != nil || result.Unspent {
		t.Fatalf("%s = %+v (refusal %+v), want it spent with no refusal", what, result, result.Refusal)
	}
}

// hfStartSays fails the test unless start's task, the text its worker is sent, holds each of words
// in turn.
func hfStartSays(t *testing.T, start record.SuperviseRequest, words ...string) {
	t.Helper()
	for _, w := range words {
		if !strings.Contains(start.Task, w) {
			t.Fatalf("the %s's start of task %s is sent %q, want it to hold %q", start.Role, start.PlanTask, start.Task, w)
		}
	}
}

// A CI settlement that applies for the head the record holds and names a failed check raises the
// core's head_failed{ci} for the task whose branch the pull request is on (Engine.ciFailedAt,
// whichever task that is: ciFailureRaises answers true), and the core sends the work back to where
// it can be fixed (design row 1 of INFRA-3570). LEGION-208 stands in testing on a plan of two
// tasks: a, `implementer`, done, with no merge of its own, its own pull request #44 open at head-a,
// and f, `tester`, needing a, at its tester with the run of that step open, its own pull request
// #42 open at head on the issue's branch. The settlement of head that fails unit returns a to its
// implementer, counted (its Pass and its review rounds each one up), the implementer owed one start
// of it, whose task says why in head_failed's own words and names the failing check; f waits passed
// at its tester; and the tester's run ends failed, returning nowhere. Once a's implementer reports
// again, a second settlement of the same head that fails more (a newer generation, which applies)
// changes nothing more: the event's key names the pull request and the head, which the first one
// spent, so a is not sent back a second time for one head, which a raise under a fresh key would do
// (a returnable again, and f's pull request still at head). A task that implements, a at its tester
// on a plan of one, goes back to its first implementation step, counted, its implementer started
// once at the entry above the one it ran, with the same words naming a.
//
// The fault it catches is a settlement that raises nothing (its control: ciFailureRaises answering
// false, under which a stays done with no return counted), a key that does not stay spent for the
// head (its control: the key naming the settlement's generation too, under which the second
// settlement sends a back again), a start the runner refuses for carrying no report (its control:
// workflowcore's carry.go as fb0b21e2 wrote it), and a returned input's start that says the
// attestation report in place of head_failed's words (its control: oweTask's reason of a failed
// input always the attestation report). Its other control is a settlement of a head the record no
// longer holds, which moves nothing.
func TestAHeadFailedFromCISendsTheInputBackOncePerHead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	// seed records LEGION-208 in testing on the plan of tasks, its pull request #42 on the issue's
	// branch at head, the branch of the task tested there, and the run of that task's tester's step,
	// at, open at entry 1, as the engine's start of that step leaves it: the core reads a run only
	// where its start raised an entry (workflowcore's runs).
	seed := func(t *testing.T, head string, at record.StepPlace, tasks ...planTask) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedTasks(t, pool, root.Key, root.Generation, tasks...)
		for _, task := range tasks {
			branch := "legion/LEGION-208." + task.id
			if task.id == at.Task {
				branch = claim.IssueBranch(root.Key)
			}
			seedTaskBranch(t, pool, root.Key, task.id, branch)
		}
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: head, Failing: []string{}})
		seedRunAt(t, pool, root.Key, root.Generation, at, agentClaim(t, root.Key, "tester"), record.RunEntry{Entry: 1}, stepClock, true)
		hfRunOpen(t, pool, engine, at)
		return pool, engine
	}
	aDone := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)}
	fTesting := planTask{id: "f", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskRunning,
		place: stepPlace(1)}
	fTester := record.StepPlace{Task: "f", Kind: record.PlaceStep, Place: 1}
	// integration is the plan of a and f, f at its tester, a's own pull request #44 open at head-a:
	// an implementation of a moves on only where a pull request is recorded (record.LetsImplementationMove).
	integration := func(t *testing.T, head string) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool, engine := seed(t, head, fTester, aDone, fTesting)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 44,
			Branch: "legion/LEGION-208.a", HeadSHA: "head-a", Failing: []string{}})
		return pool, engine
	}

	t.Run("a failed check at the head of a task that implements nothing returns its input once", func(t *testing.T) {
		t.Parallel()
		pool, engine := integration(t, "head")
		apply := applyFacts(t, pool, engine)
		hfApplied(t, "the failed settlement of head", apply("settled-head-1", settledAt("head", 1, "unit")))

		if got, want := hfStandsOf(t, pool, engine, "a"), (hfStands{state: record.TaskRunning, place: stepPlace(1), pass: 1, rounds: 1}); got != want {
			t.Fatalf("after a failed check at head a stands %+v, want %+v: back at its implementer, counted", got, want)
		}
		if got := hfStandsOf(t, pool, engine, "f"); got.state != record.TaskPassed || got.place != stepPlace(1) {
			t.Fatalf("after a failed check at head f stands %+v, want it passed at its tester", got)
		}
		hfRunEndedFailed(t, pool, engine, fTester, 0)
		starts := startsOfTask(t, pool, key, claim.RoleImplementer, "a")
		if len(starts) != 1 {
			t.Fatalf("after a failed check at head the implementer's starts of a = %+v, want one", starts)
		}
		hfStartSays(t, starts[0], "a CI check failed at head head of task f of LEGION-208", "; failing: unit")

		hfApplied(t, "a's implementation", apply("a-implemented", completedBy(t, key, claim.RoleImplementer, "implementer", "a", "")))
		passed := hfStandsOf(t, pool, engine, "a")
		if passed.state != record.TaskPassed && passed.state != record.TaskDone || passed.pass != 1 {
			t.Fatalf("after a's implementation a stands %+v, want it passed or done with the one return counted", passed)
		}
		hfApplied(t, "the second failed settlement of head", apply("settled-head-2", settledAt("head", 2, "build", "unit")))
		if got := hfStandsOf(t, pool, engine, "a"); got != passed {
			t.Fatalf("after a second failed settlement of head a stands %+v, want %+v: one head sends a back once", got, passed)
		}
		if starts := startsOfTask(t, pool, key, claim.RoleImplementer, "a"); len(starts) != 1 {
			t.Fatalf("after a second failed settlement of head the implementer's starts of a = %+v, want still one", starts)
		}
	})

	t.Run("control: a failed settlement of a head the record no longer holds moves nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := integration(t, "head-2")
		hfApplied(t, "the failed settlement of head", applyFacts(t, pool, engine)("settled-head-1", settledAt("head", 1, "unit")))

		if got := hfStandsOf(t, pool, engine, "a"); got != (hfStands{state: record.TaskDone, place: stepPlace(1)}) {
			t.Fatalf("after a failed settlement of head, the record at head-2, a stands %+v, want it done with no return counted", got)
		}
		if got := hfStandsOf(t, pool, engine, "f"); got.state != record.TaskRunning || got.place != stepPlace(1) {
			t.Fatalf("after a failed settlement of head, the record at head-2, f stands %+v, want it running at its tester", got)
		}
		hfRunOpen(t, pool, engine, fTester)
		if starts := startsOfTask(t, pool, key, claim.RoleImplementer, "a"); len(starts) != 0 {
			t.Fatalf("after a failed settlement of an earlier head the implementer's starts of a = %+v, want none", starts)
		}
	})

	t.Run("a failed check at the head of a task that implements returns it to its first implementation step", func(t *testing.T) {
		t.Parallel()
		aTester := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}
		pool, engine := seed(t, "head", aTester, planTask{id: "a", steps: []string{"implementer", "tester"},
			agents: []claim.Agent{"implementer", "tester"}, state: record.TaskRunning, place: stepPlace(2)})
		// a's implementer ran its step at entry 1 before a reached its tester.
		seedRunAt(t, pool, key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, agentClaim(t, key, "implementer"),
			record.RunEntry{Entry: 1}, stepClock, false)
		hfApplied(t, "the failed settlement of head", applyFacts(t, pool, engine)("settled-head-1", settledAt("head", 1, "unit")))

		if got, want := hfStandsOf(t, pool, engine, "a"), (hfStands{state: record.TaskRunning, place: stepPlace(1), pass: 1, rounds: 1}); got != want {
			t.Fatalf("after a failed check at the head of a, which implements, a stands %+v, want %+v: back at its implementer, counted", got, want)
		}
		hfRunEndedFailed(t, pool, engine, aTester, 1)
		starts := startsOfTask(t, pool, key, claim.RoleImplementer, "a")
		if len(starts) != 1 || starts[0].Entry != 2 {
			t.Fatalf("after a failed check at the head of a, which implements, the implementer's starts of a = %+v, want one at entry 2", starts)
		}
		hfStartSays(t, starts[0], "a CI check failed at head head of task a of LEGION-208", "; failing: unit")
	})
}

// The merge-queue read that finds the merge of a task that implements nothing gone with no merge
// raises the core's head_failed{merge} at the head in place of the merger's message
// (Engine.mergeFailedAt), and the core sends the work back to where it can be fixed (design row 1
// of INFRA-3570). LEGION-208 stands in merging on a plan of two tasks: a, `implementer`, done, with
// no merge of its own, and f, `tester`, needing a, the task that merges, at its merge with the
// merger's run open, its own pull request #42 open at head on the issue's branch. The read of #42
// at head that answered writes no merge_queue_removal row; a returns to its implementer, counted,
// the implementer owed one start of it, whose task says why in head_failed's own words; f waits
// passed at its merge; and the merger's run ends failed, returning nowhere.
//
// Its controls: a read that never answered (Unread), which cannot tell a removal from the merge,
// and a merging task that implements, each write the merger's message and move nothing; and the
// faults it catches are a read that raises nothing (its control: mergeFailedAt answering false at
// once, under which the first row writes the message and a stays done), a start the runner refuses
// for carrying no report, and a returned input's start that says the attestation report in place of
// head_failed's words (their controls: those of TestAHeadFailedFromCISendsTheInputBackOncePerHead).
func TestAHeadFailedFromTheMergeQueueSendsTheInputBack(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	merger := record.StepPlace{Task: "f", Kind: record.PlaceMerge}
	read := intake.MergeQueueReadDone{Issue: key, Repo: "sjawhar/legion", Number: 42, Head: "head"}
	// seed records LEGION-208 in merging on the plan of a and f, f of steps, with the merger's run
	// open at entry 1, as the engine's start of the merge leaves it.
	seed := func(t *testing.T, steps []string, agents []claim.Agent) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool := migratedPool(t)
		engine := noCheckEngine()
		root := stepRoot(t, pool, phase.Merging)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "f", steps: steps, agents: agents, needs: []string{"a"}, state: record.TaskRunning, place: merge})
		seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208.a")
		seedTaskBranch(t, pool, root.Key, "f", claim.IssueBranch(root.Key))
		seedRunAt(t, pool, root.Key, root.Generation, merger, wakeTokenOf(t, root.Key, claim.RoleMerger), record.RunEntry{Entry: 1}, stepClock, true)
		hfRunOpen(t, pool, engine, merger)
		if issue := issueOf(t, pool, engine, key); issue.Phase != phase.Merging {
			t.Fatalf("before the read LEGION-208 stands in %s, want merging", issue.Phase)
		}
		return pool, engine
	}
	integration := func(t *testing.T) (*pgxpool.Pool, *Engine) {
		t.Helper()
		return seed(t, []string{"tester"}, []claim.Agent{"tester"})
	}
	// nothingMoved fails the test unless the read wrote the merger's one message and left a done,
	// f at its merge with the merger's run open, and no start of a's implementer.
	nothingMoved := func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
		t.Helper()
		assertOutboxCount(t, pool, "merge_queue_removal", 1)
		if got := hfStandsOf(t, pool, engine, "a"); got != (hfStands{state: record.TaskDone, place: stepPlace(1)}) {
			t.Fatalf("after the read a stands %+v, want it done at its implementer with no return counted", got)
		}
		if got := hfStandsOf(t, pool, engine, "f"); got.state != record.TaskRunning || got.place != merge {
			t.Fatalf("after the read f stands %+v, want it running at its merge", got)
		}
		hfRunOpen(t, pool, engine, merger)
		if starts := startsOfTask(t, pool, key, claim.RoleImplementer, "a"); len(starts) != 0 {
			t.Fatalf("after the read the implementer's starts of a = %+v, want none", starts)
		}
	}

	t.Run("the failed merge of a task that implements nothing sends its input back", func(t *testing.T) {
		t.Parallel()
		pool, engine := integration(t)
		hfApplied(t, "the merge-queue read", applyFacts(t, pool, engine)("read-done", read))

		assertOutboxCount(t, pool, "merge_queue_removal", 0)
		if got, want := hfStandsOf(t, pool, engine, "a"), (hfStands{state: record.TaskRunning, place: stepPlace(1), pass: 1, rounds: 1}); got != want {
			t.Fatalf("after the failed merge a stands %+v, want %+v: back at its implementer, counted", got, want)
		}
		if got := hfStandsOf(t, pool, engine, "f"); got.state != record.TaskPassed || got.place != merge {
			t.Fatalf("after the failed merge f stands %+v, want it passed at its merge", got)
		}
		hfRunEndedFailed(t, pool, engine, merger, 0)
		starts := startsOfTask(t, pool, key, claim.RoleImplementer, "a")
		if len(starts) != 1 {
			t.Fatalf("after the failed merge the implementer's starts of a = %+v, want one", starts)
		}
		hfStartSays(t, starts[0], "the merge of task f of LEGION-208 failed at head head")
	})

	t.Run("control: a read that never answered tells the merger and moves nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := integration(t)
		unread := read
		unread.Unread = true
		hfApplied(t, "the unread merge-queue read", applyFacts(t, pool, engine)("read-done", unread))
		nothingMoved(t, pool, engine)
	})

	t.Run("control: a merging task that implements tells the merger and moves nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := seed(t, []string{"implementer", "tester"}, []claim.Agent{"implementer-2", "tester"})
		hfApplied(t, "the merge-queue read", applyFacts(t, pool, engine)("read-done", read))
		nothingMoved(t, pool, engine)
	})
}
