package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func personsTodo(key string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo", Title: "root", Rank: "U"}
}

const restartedBy = "Reason: the issue was set to todo while its task was stopped."

func loggedEngine() (*Engine, *bytes.Buffer) {
	engine := returnEngine()
	logged := &bytes.Buffer{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	return engine, logged
}

func stoppedAtTesting(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	return stopsAtTesting(t, pool, engine, stepRoot(t, pool, phase.Admitted))
}

func stopsAtTesting(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) record.Issue {
	t.Helper()
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
	held := issueOf(t, pool, engine, root.Key)
	if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped, Since: new(engine.now())}) {
		t.Fatalf("%s after the stop stands in %s with hold %+v, want held from testing for the stopped task since the engine's %s",
			root.Key, held.Phase, held.Hold, engine.now())
	}
	return held
}

func TestATodoOnAStoppedRootStartsItsTaskAtStepOne(t *testing.T) {
	t.Parallel()
	t.Run("a task stopped at testing starts again at step 1", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stoppedAtTesting(t, pool, engine)
		stopped := taskOf(t, pool, engine, root.Key)
		entry := roleEntryOf(t, pool, engine, root.Key, claim.RoleImplementer).Entry.Entry
		writes, statuses, prompts := len(stepWrites(t, pool, root.Key)), len(statusWrites(t, pool, root.Key)), len(hookPrompts(t, pool))
		logged.Reset()

		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}

		issue := issueOf(t, pool, engine, root.Key)
		if issue.Phase != phase.Implementing || issue.Hold != nil {
			t.Fatalf("%s after the todo stands in %s with hold %+v, want implementing, the phase of step 1, with no hold", root.Key, issue.Phase, issue.Hold)
		}
		if issue.Status != "in_progress" || issue.DispatchStatus != "todo" || issue.LastDispatchSeq != 2 {
			t.Fatalf("%s after the todo has status %q, Dispatch at %q and sequence %d, want in_progress, todo and 2", root.Key, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq)
		}
		task := taskOf(t, pool, engine, root.Key)
		if task.State != record.TaskRunning || task.StoppedReason != "" || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
			t.Fatalf("task a after the todo is %s (%q) at %+v, want running at step 1 with no stop reason", task.State, task.StoppedReason, task.Place)
		}
		want := stopped.Counts
		want.Pass++
		if !sameReturnCounts(task.Counts, want) {
			t.Fatalf("task a counts %+v after the todo, want %+v: the pass raised by one, no pair and no round", task.Counts, want)
		}
		if got := len(hookPrompts(t, pool)); got != prompts {
			t.Fatalf("the todo fired %d hook prompts, want none", got-prompts)
		}
		run := roleEntryOf(t, pool, engine, root.Key, claim.RoleImplementer)
		if run.Entry.Entry != entry+1 || !run.Entry.MovedBack || !strings.Contains(run.Entry.Task, restartedBy) {
			t.Fatalf("the implementer's run has entry %d (moved back %v) and task %q, want entry %d, raised as a move back, whose task holds %q",
				run.Entry.Entry, run.Entry.MovedBack, run.Entry.Task, entry+1, restartedBy)
		}
		starts := superviseRowsOf(t, pool, root.Key, "start")
		if start := starts[len(starts)-1]; start.Role != claim.RoleImplementer || start.Phase != phase.Implementing || start.Entry != run.Entry.Entry || start.Task != run.Entry.Task {
			t.Fatalf("the last start = %+v, want the implementer's start of implementing at entry %d with its run's task", start, run.Entry.Entry)
		}
		added := stepWrites(t, pool, root.Key)[writes:]
		if len(added) != 1 || !isStart(added[0]) || added[0].Role != "implementer" || added[0].ID != StepID(root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, 2) {
			t.Fatalf("the todo wrote the step records %+v, want only the start of the second run of task a's step 1", added)
		}
		var ends []string
		for _, write := range stepWrites(t, pool, root.Key) {
			if isEnd(write) && write.Role == "tester" {
				ends = append(ends, resultOf(write))
			}
		}
		if !reflect.DeepEqual(ends, []string{"stopped"}) {
			t.Fatalf("the tester's step record ends %v, want the one end of the stop, stopped", ends)
		}
		if got := statusWrites(t, pool, root.Key)[statuses:]; len(got) != 1 || got[0] != record.OrdinaryStatusWrite("in_progress", "todo", "") {
			t.Fatalf("the todo queued the status writes %+v, want the one of implementing over the todo Dispatch shows", got)
		}
		line := logged.String()
		if strings.Count(line, "workflow: a stopped task starts again at its first step") != 1 || !strings.Contains(line, "act=task_restarted") ||
			!strings.Contains(line, "the issue was set to todo while its task was stopped") || strings.Contains(line, "workflow: a held phase is released") {
			t.Fatalf("the log of the todo = %q, want one line of the task restarted, act task_restarted, naming the todo, and no release of a held phase", line)
		}
	})

	t.Run("a todo on a root held for its children leaves the hold and says why", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Retro)
		heldWork{from: phase.Retro, reason: record.HoldForChildren}.stand(t, pool, root)
		task, outbox, statuses := taskOf(t, pool, engine, root.Key), outboxRowsOf(t, pool, root.Key), len(statusWrites(t, pool, root.Key))

		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}

		issue := issueOf(t, pool, engine, root.Key)
		if issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != (record.Hold{From: phase.Retro, Reason: record.HoldForChildren}) {
			t.Fatalf("%s after the todo stands in %s with hold %+v, want held from retro for its children still", root.Key, issue.Phase, issue.Hold)
		}
		if issue.Status != "in_progress" || issue.DispatchStatus != "todo" || issue.LastDispatchSeq != 2 {
			t.Fatalf("%s after the todo has status %q, Dispatch at %q and sequence %d, want in_progress kept, todo and 2 recorded", root.Key, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq)
		}
		if after := taskOf(t, pool, engine, root.Key); !reflect.DeepEqual(after, task) {
			t.Fatalf("task a after the todo = %+v, want %+v as it stood", after, task)
		}
		why := root.Key + " waits before its retro while these issues beneath it are still in the workflow: " + heldBeneath + ". " + retroHeldStarts
		if notice := retroHeldNotice(root.Key, acceptanceHold{code: signOffChildInWorkflow, names: heldBeneath}, false, phase.Retro).Reason; !strings.Contains(notice, record.EndChildRule) || !strings.Contains(notice, record.StatusNotTakenYet) {
			t.Fatalf("the architect's retro-held notice = %q, want it carrying the rules for ending a child and the sentence on a status not taken yet", notice)
		}
		if got, writes := outboxRowsOf(t, pool, root.Key), statusWrites(t, pool, root.Key); got != outbox+1 || len(writes) != statuses+1 ||
			writes[len(writes)-1] != record.OrdinaryStatusWrite("in_progress", "todo", why) {
			t.Fatalf("the todo queued %d outbox rows of %s, its status writes now %+v; want one, the status the record keeps, in_progress, written back over the todo with the reason %q for the person, and nothing started",
				got-outbox, root.Key, writes, why)
		}
		if line := logged.String(); strings.Count(line, "workflow: a todo leaves the hold of a root that waits before its retro") != 1 || !strings.Contains(line, heldBeneath) {
			t.Fatalf("the log of the todo = %q, want one line saying the hold stays, naming %s", line, heldBeneath)
		}
	})

	for _, tc := range []struct {
		name, status string
		state        record.TaskState
		reason       string
	}{
		{"a task that is done", "done", record.TaskDone, ""},
		{"a task that left the workflow with its issue", "backlog", record.TaskLeft, stopsBy},
	} {
		t.Run(tc.name+" starts nothing at a todo", func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := loggedEngine()
			root := stoppedAtTesting(t, pool, engine)
			apply := applyFacts(t, pool, engine)
			moved := personsTodo(root.Key)
			moved.Status = tc.status
			if result := apply("move", moved); result.Refusal != nil {
				t.Fatalf("the person's move to %s was refused: %+v", tc.status, result.Refusal)
			}
			task := taskOf(t, pool, engine, root.Key)
			if task.State != tc.state || task.StoppedReason != tc.reason || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
				t.Fatalf("task a after the move to %s is %s (%q) at %+v, want %s at step 2 with the reason %q", tc.status, task.State, task.StoppedReason, task.Place, tc.state, tc.reason)
			}
			entry := roleEntryOf(t, pool, engine, root.Key, claim.RoleImplementer).Entry.Entry
			writes, statuses := len(stepWrites(t, pool, root.Key)), len(statusWrites(t, pool, root.Key))
			starts := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer))
			todo := personsTodo(root.Key)
			todo.Seq = 3

			if result := apply("todo", todo); result.Refusal != nil {
				t.Fatalf("the todo after the move to %s was refused: %+v", tc.status, result.Refusal)
			}

			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Done || issue.Generation != root.Generation {
				t.Fatalf("%s after the todo stands in %s at generation %d, want done at %d: nothing of its run starts again", root.Key, issue.Phase, issue.Generation, root.Generation)
			}
			if after := taskOf(t, pool, engine, root.Key); !reflect.DeepEqual(after, task) {
				t.Fatalf("task a after the todo = %+v, want %+v as it stood", after, task)
			}
			if got := roleEntryOf(t, pool, engine, root.Key, claim.RoleImplementer).Entry.Entry; got != entry {
				t.Fatalf("the implementer's entry is %d after the todo, want %d", got, entry)
			}
			if got := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer)); got != starts {
				t.Fatalf("the todo queued %d starts of the implementer, want none", got-starts)
			}
			if w, s := len(stepWrites(t, pool, root.Key)), len(statusWrites(t, pool, root.Key)); w != writes || s != statuses {
				t.Fatalf("the todo wrote %d step records and %d status writes, want none", w-writes, s-statuses)
			}
		})
	}

	t.Run("the twin: a root on today's plan that a failed claim holds is released as today", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Held)
		root.Hold = &record.Hold{From: phase.Implementing}
		seedAt(t, pool, root, phase.Held)

		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}

		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
			t.Fatalf("%s on today's plan after the todo stands in %s with hold %+v, want implementing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
		if len(starts) != 1 || starts[0].Phase != phase.Implementing || !strings.Contains(starts[0].Task, "Reason: the issue was set to todo while its phase was held.") {
			t.Fatalf("the implementer's starts = %+v, want one of implementing naming the release", starts)
		}
		if got := statusWrites(t, pool, root.Key); len(got) != 1 || got[0] != record.OrdinaryStatusWrite("in_progress", "todo", "") {
			t.Fatalf("the status writes = %+v, want the one of implementing over the todo", got)
		}
		if line := logged.String(); !strings.Contains(line, "workflow: a held phase is released") || strings.Contains(line, "task_restarted") {
			t.Fatalf("the log of the todo = %q, want the release of a held phase and no restart of a task", line)
		}
	})
}

func stoppedWithItsGateOpen(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
	return stopsAtTesting(t, pool, engine, root)
}

func restartsAtStepOne(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	if result := applyFacts(t, pool, engine)("todo", personsTodo(key)); result.Refusal != nil {
		t.Fatalf("the todo was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
}

func TestATodoOnATaskStoppedAtAPlanRolesFirstStepStartsThatRole(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, string(critic), "implementer")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and task = 'a' and position = 1", root.Key); err != nil {
		t.Fatalf("store the type of the critic: %v", err)
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	if starts := roleStartsOf(t, pool, root.Key, critic); len(starts) != 1 {
		t.Fatalf("the critic's starts at the gate's opening = %+v, want one", starts)
	}
	apply := applyFacts(t, pool, engine)
	if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
	if held := issueOf(t, pool, engine, root.Key); !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Step, Reason: record.HoldTaskStopped, Since: new(engine.now())}) {
		t.Fatalf("%s after the stop stands in %s with hold %+v, want held from step for the stopped task since the engine's %s",
			root.Key, held.Phase, held.Hold, engine.now())
	}

	if result := apply("todo", personsTodo(root.Key)); result.Refusal != nil {
		t.Fatalf("the todo was refused: %+v", result.Refusal)
	}

	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Hold != nil {
		t.Fatalf("%s after the todo holds %+v, want no hold", root.Key, issue.Hold)
	}
	starts := roleStartsOf(t, pool, root.Key, critic)
	if len(starts) != 1 {
		t.Fatalf("the critic's starts after the todo = %+v, want one: the restart's, in place of the gate's start, which was never sent", starts)
	}
	if start := starts[0]; start.Phase != phase.Step || start.Entry != 2 || !strings.Contains(start.Task, restartedBy) {
		t.Fatalf("the critic's start after the todo = %+v, want the restart's: a start of step at entry 2 whose task holds %q", start, restartedBy)
	}
}

func TestARestartDoesWhatAMoveDoesAfterItsStart(t *testing.T) {
	t.Parallel()
	t.Run("an ask of the merge forward made before the stop is dropped", func(t *testing.T) {
		pool := migratedPool(t)
		engine := gatedStepEngine(config.DesignGateRootIssues, nil)
		root := stoppedWithItsGateOpen(t, pool, engine)
		pr := recordedPR(t, pool, root.Key)
		pr.MergeForward = &record.MergeForward{Head: pr.HeadSHA, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
			Why: record.ConflictCheckNotGreen, AskedAt: stepClock}
		seedPR(t, pool, pr)
		if mf := recordedPR(t, pool, root.Key).MergeForward; mf == nil || mf.Head != pr.HeadSHA {
			t.Fatalf("before the restart the record's merge forward = %+v, want the ask seeded for %s: the check after the restart would prove nothing", mf, pr.HeadSHA)
		}

		restartsAtStepOne(t, pool, engine, root.Key)

		if mf := recordedPR(t, pool, root.Key).MergeForward; mf != nil {
			t.Fatalf("after the restart into implementing the record's merge forward = %+v, want none, as a move into implementing leaves it", mf)
		}
	})
}

func TestEachReleaseOutOfHeldQueuesTheReconcileOfNewsItsHoldOwedNothing(t *testing.T) {
	t.Parallel()
	for _, release := range []struct {
		name    string
		held    func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue
		release func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string)
	}{
		{name: "the restart of a stopped task", held: stoppedWithItsGateOpen, release: restartsAtStepOne},
		{
			name: "the retry of a held phase",
			held: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				t.Helper()
				root := stepRoot(t, pool, phase.Held)
				root.Hold = &record.Hold{From: phase.Implementing}
				seedAt(t, pool, root, phase.Held)
				return root
			},
			release: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
				t.Helper()
				if result := applyFacts(t, pool, engine)("todo", personsTodo(key)); result.Refusal != nil {
					t.Fatalf("the todo was refused: %+v", result.Refusal)
				}
				if issue := issueOf(t, pool, engine, key); issue.Phase != phase.Implementing || issue.Hold != nil {
					t.Fatalf("%s after the todo stands in %s with hold %+v, want implementing with no hold", key, issue.Phase, issue.Hold)
				}
			},
		},
		{
			name: "the start of a held retro",
			held: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				t.Helper()
				root := stepRoot(t, pool, phase.Admitted)
				seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
				seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
				seedAt(t, pool, stepChild(t, pool, heldParentChild, phase.Implementing, nil), phase.Implementing)
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				walksTodaysLine(t, pool, root.Key, root.Generation)
				move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
				approveReview(t, pool, engine)
				held := issueOf(t, pool, engine, root.Key)
				if !record.HeldForChildren(held) {
					t.Fatalf("%s after the approval stands in %s with hold %+v, want held from retro for its children", root.Key, held.Phase, held.Hold)
				}
				return held
			},
			release: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
				t.Helper()
				childLeavesDone(t, pool, engine)
				assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
			},
		},
	} {
		for _, tc := range []struct {
			name string
			took int
			want int
		}{
			{name: "a holder that took the version before the approved one", took: 3, want: 1},
			{name: "control: a holder that took the approved version", took: 4, want: 0},
		} {
			t.Run(release.name+", "+tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				engine := gatedStepEngine(config.DesignGateRootIssues, nil)
				root := release.held(t, pool, engine)
				seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4), EverOpened: true})
				seedAgentTold(t, pool, root.Key, record.AudienceHolder, claim.Agent(claim.RoleImplementer),
					map[record.DesignStep]int{record.DesignStepSpec: tc.took})
				seedTold(t, pool, root.Key, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 4})
				assertOutboxCount(t, pool, "design_changes", 0)

				release.release(t, pool, engine, root.Key)

				assertOutboxCount(t, pool, "design_changes", tc.want)
			})
		}
	}
}

func TestARestartNamesThePullRequestItsNewRunRecords(t *testing.T) {
	t.Parallel()
	const (
		repo         = "sjawhar/legion"
		x, y         = 42, 46
		headX, headY = "head-x", "head-y"
	)
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	branch := claim.IssueBranch(root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x, Branch: branch,
		Base: "release/a", HeadSHA: headX, Failing: []string{}})
	root = stopsAtTesting(t, pool, engine, root)

	numberOf := func(t *testing.T, ref record.StepRef) int {
		t.Helper()
		var pr *record.PullRequest
		seedRecord(t, pool, func(tx pgx.Tx) (err error) {
			pr, err = record.NewStore().PullRequestOfRun(t.Context(), tx, ref)
			return err
		})
		if pr == nil || pr.Repo != repo {
			return 0
		}
		return pr.Number
	}

	ended := latestStepOneRun(t, pool, root.Key, "a")
	if ended.Mark != record.RunEnded || ended.Ref.Starts() != 1 || ended.Branch != branch {
		t.Fatalf("task a's step 1 after the stop holds run %d on %q, %s; want its first run, on %s, ended", ended.Ref.Starts(), ended.Branch, ended.Mark, branch)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: y, Branch: branch,
		Base: "main", HeadSHA: headY, Failing: []string{}})
	if got := numberOf(t, ended.Ref); got != x {
		t.Fatalf("once #%d opened, the ended run of task a's step 1 records #%d of %s (0: none), want #%d: the premise of the case", y, got, repo, x)
	}
	if own := ownTaskPullRequest(t, pool, "a"); own.Repo != repo || own.Number != y {
		t.Fatalf("the ranked pull request of task a is %s#%d, want %s#%d onto main: the premise of the case", own.Repo, own.Number, repo, y)
	}
	writes := len(stepWrites(t, pool, root.Key))

	restartsAtStepOne(t, pool, engine, root.Key)

	run := latestStepOneRun(t, pool, root.Key, "a")
	if run.Mark != record.RunOpen || run.Ref.Starts() != ended.Ref.Starts()+1 {
		t.Fatalf("task a's step 1 after the todo holds run %d, %s; want run %d, the restart's, open", run.Ref.Starts(), run.Mark, ended.Ref.Starts()+1)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) == 0 || starts[len(starts)-1].Entry != run.Entry.Entry {
		t.Fatalf("the implementer's starts after the todo = %+v, want the last at entry %d, the restart's run's", starts, run.Entry.Entry)
	}
	start := starts[len(starts)-1]
	added := stepWrites(t, pool, root.Key)[writes:]
	var began *record.StepRecord
	for i := range added {
		if isStart(added[i]) && added[i].ID == StepID(root.Key, root.Generation, run.Ref.Place(), run.Ref.Starts()) {
			began = &added[i]
		}
	}

	t.Run("the run's entry names the pull request the run records", func(t *testing.T) {
		namesOnce(t, "restarted run's entry", run.Entry.Task, y)
	})
	t.Run("the queued start names the pull request the run records", func(t *testing.T) {
		namesOnce(t, "queued restart", start.Task, y)
	})
	t.Run("the run starts at the head of the pull request it records", func(t *testing.T) {
		if run.StartCommit != headY {
			t.Fatalf("the restart's run of task a's step 1 starts at %q, want %s, the head of #%d", run.StartCommit, headY, y)
		}
	})
	t.Run("the step's start record starts at that head", func(t *testing.T) {
		if began == nil {
			t.Fatalf("the todo wrote the step records %+v, want the start of run %d of task a's step 1", added, run.Ref.Starts())
		}
		var commit string
		if began.StartCommit != nil {
			commit = *began.StartCommit
		}
		if commit != headY {
			t.Fatalf("the start record of the restart's run names the start commit %q, want %s, the head of #%d", commit, headY, y)
		}
	})
	t.Run("the run records the pull request its branch ranks first", func(t *testing.T) {
		if got := numberOf(t, run.Ref); got != y {
			t.Fatalf("the restart's run records #%d of %s (0: none), want #%d", got, repo, y)
		}
	})
	t.Run("the ended run keeps the pull request it worked on", func(t *testing.T) {
		if got := numberOf(t, ended.Ref); got != x {
			t.Fatalf("after the restart the ended run of task a's step 1 records #%d of %s (0: none), want #%d", got, repo, x)
		}
	})
}

func TestAReturnFromChildrenKeepsThePullRequestOfItsSavedStart(t *testing.T) {
	t.Parallel()
	const (
		repo         = "sjawhar/legion"
		x, y         = 42, 46
		headX, headY = "head-x", "head-y"
	)
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	branch := claim.IssueBranch(root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x,
		Branch: branch, Base: "release/a", HeadSHA: headX, Failing: []string{}})
	root = stopsAtTesting(t, pool, engine, root)
	ended := latestStepOneRun(t, pool, root.Key, "a")
	if ended.Mark != record.RunEnded || !ended.PullRequest.Names(repo, x) {
		t.Fatalf("the earlier run = %+v, want an ended run naming %s#%d", ended, repo, x)
	}
	seedMirrorChild(t, pool, cwChild, "todo", root.Key)
	if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
		t.Fatalf("the restart was refused: %+v", result.Refusal)
	}
	waiting := storedIssue(t, pool, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil {
		t.Fatalf("the restart left %+v, want its start held on open children", waiting)
	}
	wait := *waiting.ChildrenWait
	if want := (record.PullRequestSnapshot{Known: true, Repo: repo, Number: x}); wait.TaskPull != want {
		t.Fatalf("the kept selection = %+v, want %+v", wait.TaskPull, want)
	}
	kept := wait.Task
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: y,
		Branch: branch, Base: "main", HeadSHA: headY, Failing: []string{}})
	if own := ownTaskPullRequest(t, pool, "a"); own.Repo != repo || own.Number != y {
		t.Fatalf("the fresh branch selection = %s#%d, want %s#%d, the premise", own.Repo, own.Number, repo, y)
	}
	writes := len(stepWrites(t, pool, root.Key))

	returnsFromChildren(t, pool, engine, root.Key)

	run := latestStepOneRun(t, pool, root.Key, "a")
	if run.Mark != record.RunOpen || run.Ref.Starts() != ended.Ref.Starts()+1 {
		t.Fatalf("the return's run = %+v, want the next run open", run)
	}
	t.Run("the run sends the kept bytes", func(t *testing.T) {
		if run.Entry.Task != kept || run.Entry.Given != kept {
			t.Fatalf("the return's task = %q, given = %q, want the kept bytes %q", run.Entry.Task, run.Entry.Given, kept)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
		if len(starts) == 0 || starts[len(starts)-1].Entry != run.Entry.Entry || starts[len(starts)-1].Task != kept {
			t.Fatalf("the implementer's starts = %+v, want the return's entry %d with the kept task %q", starts, run.Entry.Entry, kept)
		}
	})
	t.Run("the run starts at X's head", func(t *testing.T) {
		if run.StartCommit != headX {
			t.Fatalf("the return's start commit = %q, want %s", run.StartCommit, headX)
		}
	})
	t.Run("the step start records X's head", func(t *testing.T) {
		startRecordsHead(t, pool, root, run, writes, headX)
	})
	t.Run("the new run records X and the ended run keeps its identity", func(t *testing.T) {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			for ref, want := range map[record.StepRef]int{run.Ref: x, ended.Ref: x} {
				pr, err := record.NewStore().PullRequestOfRun(t.Context(), tx, ref)
				if err != nil {
					return err
				}
				if pr == nil || pr.Repo != repo || pr.Number != want {
					t.Fatalf("run %+v records %+v, want %s#%d", ref, pr, repo, want)
				}
			}
			return nil
		})
	})
}

func latestStepOneRun(t *testing.T, pool *pgxpool.Pool, key, task string) record.Run {
	t.Helper()
	var run record.Run
	var found bool
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		run, found, err = record.NewStore().LatestRun(t.Context(), tx, key, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 1})
		return err
	})
	if !found {
		t.Fatalf("task %s of %s has no stored run of its first step", task, key)
	}
	return run
}

func startRecordsHead(t *testing.T, pool *pgxpool.Pool, root record.Issue, run record.Run, writes int, head string) {
	t.Helper()
	for _, write := range stepWrites(t, pool, root.Key)[writes:] {
		if isStart(write) && write.ID == StepID(root.Key, root.Generation, run.Ref.Place(), run.Ref.Starts()) {
			if write.StartCommit == nil || *write.StartCommit != head {
				t.Fatalf("the return's step record = %+v, want start commit %s", write, head)
			}
			return
		}
	}
	t.Fatal("the return wrote no start record for its run")
}

func TestAFirstStartsGivenWorkKeepsItsResolvedPullRequestThroughChildren(t *testing.T) {
	t.Parallel()
	const (
		repo         = "sjawhar/legion"
		x, y         = 42, 46
		headX, headY = "head-x", "head-y"
	)
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	branch := claim.IssueBranch(root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x,
		Branch: branch, Base: "release/a", HeadSHA: headX, Failing: []string{}})
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.startReady(ctx, tx, s.issue, s.plan, "", "the owner gave version 3 of the plan")
	})

	first := latestStepOneRun(t, pool, root.Key, "a")
	want := record.PullRequestSnapshot{Known: true, Repo: repo, Number: x}
	if first.Mark != record.RunOpen || first.StartCommit != headX || !first.PullRequest.Names(repo, x) {
		t.Fatalf("the first run = %+v, want an open run of %s#%d at %s", first, repo, x, headX)
	}
	if first.Entry.Given == "" || strings.Contains(first.Entry.Given, repo+"#") {
		t.Fatalf("the first start's given task = %q, want composed work naming no own pull request", first.Entry.Given)
	}
	if first.Entry.GivenPull != want {
		t.Fatalf("the first start's saved selection = %+v, want its actual selection %+v", first.Entry.GivenPull, want)
	}
	if start := newestStart(t, pool, root.Key, claim.RoleImplementer); start.Task != first.Entry.Task {
		t.Fatalf("the first queued start = %+v, want its run's task %q", start, first.Entry.Task)
	}
	seedMirrorChild(t, pool, cwChild, "todo", root.Key)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		stopped, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: cwChild, Status: "todo"}}, nil)
		if err == nil && !stopped {
			t.Fatal("the first run was not held on its open child")
		}
		return err
	})
	waiting := storedIssue(t, pool, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil {
		t.Fatalf("the first run's child wait = %+v, want its work held", waiting)
	}
	if wait := waiting.ChildrenWait; wait.Task != first.Entry.Given || wait.TaskPull != want {
		t.Fatalf("the child wait = %+v, want the first given bytes %q and selection %+v", wait, first.Entry.Given, want)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: y,
		Branch: branch, Base: "main", HeadSHA: headY, Failing: []string{}})
	if own := ownTaskPullRequest(t, pool, "a"); own.Repo != repo || own.Number != y {
		t.Fatalf("the fresh branch selection = %s#%d, want %s#%d, the premise", own.Repo, own.Number, repo, y)
	}
	writes := len(stepWrites(t, pool, root.Key))

	returnsFromChildren(t, pool, engine, root.Key)

	run := latestStepOneRun(t, pool, root.Key, "a")
	if run.Mark != record.RunOpen || run.Ref.Starts() != first.Ref.Starts()+1 ||
		run.StartCommit != headX || !run.PullRequest.Names(repo, x) || run.Entry.GivenPull != want {
		t.Fatalf("the return's run = %+v, want the next open run naming X at %s with selection %+v", run, headX, want)
	}
	if run.Entry.Given != first.Entry.Given || run.Entry.Task != first.Entry.Given {
		t.Fatalf("the return's given/task = %q / %q, want the first given bytes %q", run.Entry.Given, run.Entry.Task, first.Entry.Given)
	}
	if start := newestStart(t, pool, root.Key, claim.RoleImplementer); start.Entry != run.Entry.Entry || start.Task != first.Entry.Given {
		t.Fatalf("the return's queued start = %+v, want its entry %d with the first given bytes %q", start, run.Entry.Entry, first.Entry.Given)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ended, found, err := record.NewStore().Run(t.Context(), tx, first.Ref)
		if err == nil && (!found || ended.Mark != record.RunEnded || !ended.PullRequest.Names(repo, x)) {
			t.Fatalf("the first run after the return = %+v, found %t, want ended still naming X", ended, found)
		}
		return err
	})
	startRecordsHead(t, pool, root, run, writes, headX)
}

func TestADeferredFirstStartKeepsItsProvenanceWithoutReinterpretingLegacyWork(t *testing.T) {
	t.Parallel()
	for _, wait := range []record.StepWait{record.StepWaitJoin, record.StepWaitAgent} {
		t.Run(string(wait), func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				first bool
			}{
				{"a marked first start", true},
				{"legacy unknown work from admitted", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					const (
						repo         = "sjawhar/legion"
						x, y         = 43, 46
						headX, headY = "head-x", "head-y"
						legacyTask   = "The saved legacy task names sjawhar/legion#43."
					)
					pool := migratedPool(t)
					engine := returnEngine()
					root := stepRoot(t, pool, phase.Admitted)
					seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
					role, release := claim.RoleImplementer, TriggerImplementationReady
					var needs []string
					if wait == record.StepWaitJoin {
						role, release = claim.RoleTester, TriggerTesterPassed
						needs = []string{"x"}
					}
					step := string(role) + ":k"
					seedKeyed(t, pool, root.Key, root.Generation,
						keyedTask{id: "x", steps: []string{step}, state: record.TaskWaiting},
						keyedTask{id: "y", steps: []string{step}, needs: needs, state: record.TaskWaiting},
						keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
					if wait == record.StepWaitJoin {
						// A legacy wait remains parked while its input x is not done.
						seedTaskBranch(t, pool, root.Key, "y", claim.TaskBranch(root.Key, "y"))
						seedRecord(t, pool, func(tx pgx.Tx) error {
							records := record.NewStore()
							ctx := t.Context()
							if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, "y"), stepPlace(1), record.TaskRunning); err != nil {
								return err
							}
							if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, root.Key, root.Generation, "y", stepClock); err != nil {
								return err
							}
							return records.KeepWaitedStart(ctx, tx, root.Key, root.Generation, "y", record.WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true})
						})
					}
					firstStepRaw(t, pool, engine, root.Key)
					tasks := tasksOf(t, pool, engine, root.Key)
					assertWaits(t, tasks, "y", stepPlace(1), wait)
					if !tasks["y"].StartFirst {
						t.Fatal("the persisted wait lost its first-start marker")
					}
					branch := tasks["y"].BranchOf(root.Key)
					seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x,
						Branch: branch, Base: "release/a", HeadSHA: headX, Failing: []string{}})
					if !tc.first {
						mark := tasksOf(t, pool, engine, root.Key)["y"].AgentWaitEffect
						seedRecord(t, pool, func(tx pgx.Tx) error {
							return record.NewStore().KeepWaitedStart(t.Context(), tx, root.Key, root.Generation, "y",
								record.WaitedStart{StepWaitFrom: phase.Admitted, StartTask: legacyTask, AgentWaitEffect: mark})
						})
					}
					tasks = tasksOf(t, pool, engine, root.Key)
					assertWaits(t, tasks, "y", stepPlace(1), wait)
					kept := tasks["y"].WaitedStart
					if kept.StartFirst != tc.first || kept.StartPull != (record.PullRequestSnapshot{}) || !tc.first && kept.StepWaitFrom != phase.Admitted {
						t.Fatalf("the reloaded waiting start = %+v, want first %t with no saved selection (legacy: from admitted)", kept, tc.first)
					}
					assertNothingStarted(t, pool, root.Key, "y", stepPlace(1))
					seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: y,
						Branch: branch, Base: "main", HeadSHA: headY, Failing: []string{}})
					if own := ownTaskPullRequest(t, pool, "y"); own.Repo != repo || own.Number != y {
						t.Fatalf("the fresh selection = %s#%d, want %s#%d, the premise", own.Repo, own.Number, repo, y)
					}
					taskMovesRaw(t, pool, engine, root.Key, "x", release, "")

					run := latestStepOneRun(t, pool, root.Key, "y")
					if run.Mark != record.RunOpen || run.Ref.Starts() != 1 || run.StartCommit != headY || !run.PullRequest.Names(repo, y) {
						t.Fatalf("the released run = %+v, want its first run open at today's selection %s#%d, head %s", run, repo, y, headY)
					}
					wantPull := record.PullRequestSnapshot{}
					if tc.first {
						wantPull = record.PullRequestSnapshot{Known: true, Repo: repo, Number: y}
						if run.Entry.Given == "" || strings.Contains(run.Entry.Given, repo+"#") {
							t.Fatalf("the delayed first start's given work = %q, want composed work naming no own pull request", run.Entry.Given)
						}
					} else if run.Entry.Given != legacyTask || run.Entry.Task != legacyTask {
						t.Fatalf("the legacy given/task = %q / %q, want unchanged %q", run.Entry.Given, run.Entry.Task, legacyTask)
					}
					if run.Entry.GivenPull != wantPull {
						t.Fatalf("the released run's saved selection = %+v, want %+v", run.Entry.GivenPull, wantPull)
					}
					start := newestStart(t, pool, root.Key, role)
					if start.PlanTask != "y" || start.Entry != run.Entry.Entry || start.Task != run.Entry.Task {
						t.Fatalf("the released start = %+v, want the run's entry %d and task %q", start, run.Entry.Entry, run.Entry.Task)
					}
				})
			}
		})
	}
}

func TestAWaitedFirstStartCopiesAndClearsItsProvenanceWithItsWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "x", steps: []string{"tester:k"}, state: record.TaskWaiting},
		keyedTask{id: "y", steps: []string{"tester:k"}, needs: []string{"x"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "y", claim.TaskBranch(root.Key, "y"))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, "y"), stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, root.Key, root.Generation, "y", stepClock); err != nil {
			return err
		}
		return records.KeepWaitedStart(ctx, tx, root.Key, root.Generation, "y", record.WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true})
	})
	firstStepRaw(t, pool, engine, root.Key)
	original := tasksOf(t, pool, engine, root.Key)["y"]
	if original.StepWait != record.StepWaitJoin || !original.StartFirst {
		t.Fatalf("the waiting first start = %+v, want a marked legacy join wait", original)
	}
	readTask := func(t *testing.T, generation uint64) record.PlanTask {
		t.Helper()
		var task record.PlanTask
		seedRecord(t, pool, func(tx pgx.Tx) error {
			stored, err := record.NewStore().Plan(t.Context(), tx, root.Key, generation)
			if err != nil {
				return err
			}
			if stored == nil {
				t.Fatalf("generation %d has no plan", generation)
			}
			var found bool
			task, found = stored.TaskOf("y")
			if !found {
				t.Fatalf("generation %d has no task y", generation)
			}
			return nil
		})
		return task
	}
	for i, tc := range []struct {
		name    string
		carried bool
		stop    bool
	}{
		{"a carried wait ends at a move", true, false},
		{"a carried wait ends at a stop", true, true},
		{"a fresh generation", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generation := root.Generation + uint64(i) + 1
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().CarryPlan(t.Context(), tx, root.Key, root.Generation, generation, tc.carried)
			})
			copied := readTask(t, generation)
			if tc.carried {
				if copied.StepWait != original.StepWait || !reflect.DeepEqual(copied.WaitedStart, original.WaitedStart) {
					t.Fatalf("the carried wait = %+v, want the original start %+v", copied, original.WaitedStart)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					if tc.stop {
						return record.NewStore().StopTask(t.Context(), tx, copied.ID, "the owner stops the waiting task")
					}
					return record.NewStore().MoveTask(t.Context(), tx, copied.ID, stepPlace(1), record.TaskRunning)
				})
			}
			cleared := readTask(t, generation)
			if cleared.StepWait != record.StepWaitNone || !reflect.DeepEqual(cleared.WaitedStart, record.WaitedStart{}) {
				t.Fatalf("the cleared/fresh task = %+v, want no wait or saved-start work", cleared)
			}
			if kept := readTask(t, root.Generation); !reflect.DeepEqual(kept.WaitedStart, original.WaitedStart) {
				t.Fatalf("the original waiting start = %+v, want unchanged %+v", kept.WaitedStart, original.WaitedStart)
			}
		})
	}
}

func TestAFirstStepHeldOnChildrenKeepsThePullRequestItResolved(t *testing.T) {
	t.Parallel()
	const (
		repo         = "sjawhar/legion"
		x, y         = 42, 46
		headX, headY = "head-x", "head-y"
	)
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	branch := claim.IssueBranch(root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x,
		Branch: branch, Base: "release/a", HeadSHA: headX, Failing: []string{}})
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	seedMirrorChild(t, pool, cwChild, "todo", root.Key)
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.startReady(ctx, tx, s.issue, s.plan, "", "the owner gave version 3 of the plan")
	})

	waiting := storedIssue(t, pool, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Implementing {
		t.Fatalf("the first step after the ready start = %+v, want its start of implementing held on the open child", waiting)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the held first step started the implementer: %+v", starts)
	}
	wait := *waiting.ChildrenWait
	if want := (record.PullRequestSnapshot{Known: true, Repo: repo, Number: x}); wait.TaskPull != want {
		t.Fatalf("the held first step's selection = %+v, want %+v", wait.TaskPull, want)
	}
	if wait.Task == "" || strings.Contains(wait.Task, repo+"#") {
		t.Fatalf("the held first step's task = %q, want composed work naming no own pull request", wait.Task)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: y,
		Branch: branch, Base: "main", HeadSHA: headY, Failing: []string{}})
	if own := ownTaskPullRequest(t, pool, "a"); own.Repo != repo || own.Number != y {
		t.Fatalf("the fresh branch selection = %s#%d, want %s#%d, the premise", own.Repo, own.Number, repo, y)
	}
	writes := len(stepWrites(t, pool, root.Key))

	returnsFromChildren(t, pool, engine, root.Key)

	run := latestStepOneRun(t, pool, root.Key, "a")
	if run.Mark != record.RunOpen || run.Ref.Starts() != 1 || run.StartCommit != headX || !run.PullRequest.Names(repo, x) ||
		run.Entry.GivenPull != wait.TaskPull {
		t.Fatalf("the return's run = %+v, want task a's first run open, naming X at %s with selection %+v", run, headX, wait.TaskPull)
	}
	if run.Entry.Given != wait.Task || run.Entry.Task != wait.Task {
		t.Fatalf("the return's given/task = %q / %q, want the kept bytes %q", run.Entry.Given, run.Entry.Task, wait.Task)
	}
	if start := newestStart(t, pool, root.Key, claim.RoleImplementer); start.Entry != run.Entry.Entry || start.Task != wait.Task {
		t.Fatalf("the return's queued start = %+v, want its entry %d with the kept bytes %q", start, run.Entry.Entry, wait.Task)
	}
	startRecordsHead(t, pool, root, run, writes, headX)
}
