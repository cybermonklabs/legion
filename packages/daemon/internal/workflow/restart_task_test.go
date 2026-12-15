package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// personsTodo is a person's move of key to todo in the Dispatch dashboard: the event after the
// one the record took last (stepRoot's sequence 1).
func personsTodo(key string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo", Title: "root", Rank: "U"}
}

// restartedBy is the reason the worker of the step a stopped task starts again at is told, where
// restartVersion, version 3 of its plan, starts it.
const restartedBy = "the owner gave version 3 of the plan while task a was stopped"

// loggedEngine is returnEngine logging into a buffer the test reads.
func loggedEngine() (*Engine, *bytes.Buffer) {
	engine := returnEngine()
	logged := &bytes.Buffer{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	return engine, logged
}

// stoppedAtImplementing is LEGION-208 walking the plan `implementer tester`, its task a stopped by
// its owner at step 1.
func stoppedAtImplementing(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	return stopsAtImplementing(t, pool, engine, stepRoot(t, pool, phase.Admitted))
}

// stopsAtImplementing walks root, standing at admitted, through the plan `implementer tester` to
// its step 1, where its owner stops its task a.
func stopsAtImplementing(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) record.Issue {
	t.Helper()
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	mustTake(t, "the owner's stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
	return issueOf(t, pool, engine, root.Key)
}

// stoppedAtTesting is LEGION-208 walking the plan `implementer tester` to its step 2, where its
// owner stops its task a.
func stoppedAtTesting(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	mustTake(t, "the owner's stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
	return issueOf(t, pool, engine, root.Key)
}

// restartVersion is version 3 of the plan of key at generation, which changes only the text of its
// task a on `implementer tester`: a stopped a starts again at the step where it stopped.
func restartVersion(t *testing.T, key string, generation uint64) intake.PlanGiven {
	t.Helper()
	return laterVersion(t, key, generation, 3, plan.Task{ID: "a", Text: "Build the widget. Again.",
		Steps: []plan.Step{{Role: "implementer"}, {Role: "tester"}}})
}

// A person's todo on a root releases a hold but starts no stopped task: only its owner's later
// version of the plan that changes the task does (restartTask). A todo on a root held for the
// issues beneath it leaves the hold, writes back over the todo the status the record keeps, and one
// log line says why. A task that is done, or left the workflow with its issue, after a person moved
// its stopped root to done or to backlog has nothing left to start: a todo on it is refused nothing
// and starts nothing. The twin: a todo on a root with no plan rows that a failed claim holds puts
// back the phase the hold is from and starts its role, as today.
func TestATodoReleasesAHoldAndStartsNoStoppedTask(t *testing.T) {
	t.Parallel()
	t.Run("a todo on a root whose task is stopped starts nothing of the task", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stoppedAtImplementing(t, pool, engine)
		stopped := taskOf(t, pool, engine, root.Key)
		starts := len(superviseRowsOf(t, pool, root.Key, "start"))

		mustTake(t, "the todo", applyFacts(t, pool, engine)("todo", personsTodo(root.Key)))

		if task := taskOf(t, pool, engine, root.Key); !reflect.DeepEqual(task, stopped) {
			t.Fatalf("task a after the todo = %+v, want %+v as its stop left it", task, stopped)
		}
		if got := len(superviseRowsOf(t, pool, root.Key, "start")); got != starts {
			t.Fatalf("the todo queued %d starts on %s, want none", got-starts, root.Key)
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
		// The write carries why the hold stands, written for the person who set the todo and read
		// beside the board's move: the issues the retro waits for. The architect's rules for
		// ending a child stay in the architect's retro-held notice, which this text is not.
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

	// A task done, or left the workflow with its issue, after its owner stopped it: a person's move
	// of the root to done, or to icebox, ends the stopped task with its run where it stands
	// (leave, leaveState), and a left task keeps its stop's reason (record.Store.MoveTask). A
	// person's todo after it has nothing of that task to start: it is refused nothing, the root
	// stays done at its generation (a closed root's re-admission is admission's, a stub here), the
	// task keeps its state, its place and its reason, the implementer's entry stands, no start of the
	// implementer is queued, and no step record or status is written.
	for _, tc := range []struct {
		name, status string
		state        record.TaskState
		reason       string
	}{
		{"a task that is done", "done", record.TaskDone, ""},
		{"a task that left the workflow with its issue", "icebox", record.TaskLeft, stopsBy},
	} {
		t.Run(tc.name+" starts nothing at a todo", func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := loggedEngine()
			root := stoppedAtImplementing(t, pool, engine)
			apply := applyFacts(t, pool, engine)
			moved := personsTodo(root.Key)
			moved.Status = tc.status
			if result := apply("move", moved); result.Refusal != nil {
				t.Fatalf("the person's move to %s was refused: %+v", tc.status, result.Refusal)
			}
			task := taskOf(t, pool, engine, root.Key)
			if task.State != tc.state || task.StoppedReason != tc.reason || task.Place != stepPlace(1) {
				t.Fatalf("task a after the move to %s is %s (%q) at %+v, want %s at step 1 with the reason %q", tc.status, task.State, task.StoppedReason, task.Place, tc.state, tc.reason)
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

// stoppedWithItsGateOpen is stoppedAtImplementing on a root whose gate stands open at version 3 of
// its spec from the start.
func stoppedWithItsGateOpen(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
	return stopsAtImplementing(t, pool, engine, root)
}

// restartsAtStepOne gives key, whose task a its owner stopped at step 1, restartVersion, which
// starts the task again at step 1, in implementing.
func restartsAtStepOne(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	mustTake(t, "version 3", applyFacts(t, pool, engine)("version-3", restartVersion(t, key, issueOf(t, pool, engine, key).Generation)))
	assertWalksAt(t, pool, engine, key, phase.Implementing, stepPlace(1))
}

// A later version starts a stopped task again at its step whatever role that step names, a role
// the deployment defines among them: of the plan `critic implementer`, the critic's step runs as
// step, the gate's opening starts the critic there, the owner stops task a at it, and version 3,
// which changes a's text alone, starts a again at step 1, starting the critic again with the
// restart's reason. The gate's start of the critic was never sent, so the restart's start takes its
// place in the queue (Store.EnqueueStart): the one start of the critic left is the restart's, of
// step at entry 2. The role is read on the task's walk at its place (restartTask,
// Walk.endingRole), the step's own role.
//
// The fault it catches is a restart that starts no worker where the step's phase names no role
// (its control: restartTask reading the role of the phase alone, recordtest.LineRole(at), which is
// none at step, so the restart starts nothing, the one start of the critic is the gate's, at entry
// 1 with no restart reason, and the test fails).
func TestALaterVersionStartsATaskStoppedAtADeploymentRolesStepWithThatRole(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	pool := migratedPool(t)
	engine := returnEngine()
	// The deployment defines the critic, so its step is no step of a role the deployment lost.
	engine.cfg.Deployment = checkerAndCriticDeployment()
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
	mustTake(t, "the owner's stop", apply("stop", ownersStop(t, root, "a")))

	mustTake(t, "version 3", apply("version-3", laterVersion(t, root.Key, root.Generation, 3, plan.Task{ID: "a", Text: "Build the widget. Again.",
		Steps: []plan.Step{{Role: string(critic)}, {Role: "implementer"}}})))

	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	// The gate's start of the critic was never sent, so the restart's start takes its place in the
	// queue (Store.EnqueueStart): the one start that stands is the restart's.
	starts := roleStartsOf(t, pool, root.Key, critic)
	if len(starts) != 1 {
		t.Fatalf("the critic's starts after version 3 = %+v, want one: the restart's, in place of the gate's start, which was never sent", starts)
	}
	if start := starts[0]; start.Phase != phase.Step || start.Entry != 2 || !strings.Contains(start.Task, restartedBy) {
		t.Fatalf("the critic's start after version 3 = %+v, want the restart's: a start of step at entry 2 whose task holds %q", start, restartedBy)
	}
}

// A restart moves the issue into the phase of the step it starts again at, as a move takes an
// issue into a phase (transition), so after its start it acts on the pull request's merge forward
// as a move does there (restartTask, mergeForwardOnEntry): a move into implementing drops the
// record's ask, since the implementer works the head there, so an ask made before the stop no
// longer holds back a later ask of that head (mergeForward asks once for each head). The news a
// restart queues is TestEachReleaseOutOfHeldQueuesTheReconcileOfNewsItsHoldOwedNothing's. The
// deployment gates the spec of each root, and the root's gate stands open at version 3 from the
// start.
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

// Each release out of held, and each restart of a stopped task, puts the issue back in a phase
// and, after the start of that phase's worker, queues the reconcile of the tree's news as a move
// does (queueMovedNews), so a version of the design approved while the work stood would reach the
// holder of the phase entered with no change set recorded, which that start cannot carry. The
// three releases are the restart of a stopped task at its step (restartTask), here at step 1 by
// a later version of the plan; the retry of any other hold back into the phase it is from
// (retryPhase), here a person's todo on a root on today's plan that a failed claim holds; and
// the start of a parent's retro once nothing beneath it has work still to happen (StartHeldRetro,
// record.WorkBeneath), for a parent walking `implementer reviewer`. Each is crossed with its
// control, a holder that took the approved version, which is owed nothing and queues no
// reconcile. The holder each release starts is the implementer, and what it took is its own
// record: the restart and the retro bring it back to its task, where it keeps the record its first
// entry wrote and is owed what that record lacks, and the retry, with no record of its own, starts
// from the issue's. The deployment gates the spec of each root, and no reconcile stands queued
// before the release, so the count is the release's own.
func TestEachReleaseOutOfHeldQueuesTheReconcileOfNewsItsHoldOwedNothing(t *testing.T) {
	t.Parallel()
	for _, release := range []struct {
		name string
		// held seeds LEGION-208 held as the release finds it, and answers it.
		held func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue
		// release takes key out of held and checks where it then stands.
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
				// A person approves version 4 of the spec while the root is held: the hold owes it
				// nothing, so no reconcile stands for it.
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

// A restart of a stopped task names one pull request at its start: the one its new run records.
// Task a of the plan `implementer tester` works the issue's own branch, where #42 stands open onto
// release/a at head-x before the gate opens, so the implementer's run of step 1 names #42 from its
// start; the owner then stops a there, which ends that run. After the stop, #46 opens on the same
// branch onto main, the issue's default branch, at head-y: the ranking of the task's own pull
// request prefers it (record.Store.PullRequestOfTask), while the ended run keeps #42, the pull
// request it worked on. A later version restarts a at step 1 (restartTask), and the run that start
// opens records #46 (record.Store.PullRequestOfRun). So the run's entry task and the implementer's
// queued start each name sjawhar/legion#46 and no other pull request, the run and its step's start
// record each start at head-y, and the ended implementer run still names #42. Each outcome is read
// where it is kept, in a subtest of its own, so one that fails hides none of the others.
//
// The fault it catches is a restart that composes its task and its start commit on the pull
// request an ended run names while its new run records the one its branch ranks first (its
// control: restartTask handing its start the pull request the guard of open children read from
// the latest run of the stopped place, childrenHoldingTaskStart, under which the task names #42
// and both start commits are head-x, while the run records #46).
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
	// stepRoot's #42 stands on the issue's own branch, which task a works: before the gate opens it
	// stands onto a base of its own at head-x, so each run of a names it from its start.
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x, Branch: branch,
		Base: "release/a", HeadSHA: headX, Failing: []string{}})
	root = stopsAtImplementing(t, pool, engine, root)

	// numberOf is the number of the pull request the run ref records, as the store reads it
	// (record.Store.PullRequestOfRun): 0 for none, or for one of another repository than repo.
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
		t.Fatalf("task a's step 1 after the restart holds run %d, %s; want run %d, the restart's, open", run.Ref.Starts(), run.Mark, ended.Ref.Starts()+1)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) == 0 || starts[len(starts)-1].Entry != run.Entry.Entry {
		t.Fatalf("the implementer's starts after the restart = %+v, want the last at entry %d, the restart's run's", starts, run.Entry.Entry)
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
			t.Fatalf("the restart wrote the step records %+v, want the start of run %d of task a's step 1", added, run.Ref.Starts())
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

// A restart held on open children keeps the pull request selected when its task was composed.
// Opening a preferred branch peer during the wait changes neither the kept bytes nor the head
// and identity of the run the return starts. The negative control is the return selecting a
// fresh branch row instead of the saved snapshot: its text still names X, but its run names Y.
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
	root = stopsAtImplementing(t, pool, engine, root)
	ended := latestStepOneRun(t, pool, root.Key, "a")
	if ended.Mark != record.RunEnded || !ended.PullRequest.Names(repo, x) {
		t.Fatalf("the earlier run = %+v, want an ended run naming %s#%d", ended, repo, x)
	}
	seedMirrorChild(t, pool, cwChild, "todo", root.Key)
	mustTake(t, "the restart", applyFacts(t, pool, engine)("version-3", restartVersion(t, root.Key, root.Generation)))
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

// latestStepOneRun is the latest stored run of task's first step on key; it fails where none is
// stored.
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

// startRecordsHead fails unless one of the step records root's issue wrote after its first writes
// records is the start of run and names head as its start commit.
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

// A task's first start (startReady, firstStartPull) names no own pull request in its text, but it
// resolves its row before it composes its given work, so the given work, its saved selection,
// start commit and run share X. A later child wait keeps X even once Y ranks first. Its control is
// composing the given work before the first start resolves its row: the saved selection is then
// unknown, and the return selects Y.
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
	// A version taken once the work is under way starts the waiting task through startReady with
	// no open child, so the first start runs at once.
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

// A first start keeps its explicit provenance through a persisted join or agent wait and
// resolves its selection only when it starts. A legacy unknown start with the same admitted
// origin keeps its saved text and unknown snapshot instead of becoming a first start.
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
					seedKeyed(t, pool, root.Key, root.Generation,
						keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
						keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
						keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
					firstStepRaw(t, pool, engine, root.Key)
					tasks := tasksOf(t, pool, engine, root.Key)
					assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitJoin)
					if !tasks["y"].StartFirst {
						t.Fatal("the first start's persisted join wait lost its first-start marker")
					}
					branch := tasks["y"].BranchOf(root.Key)
					seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x,
						Branch: branch, Base: "release/a", HeadSHA: headX, Failing: []string{}})
					if wait == record.StepWaitAgent {
						joinEnds(t, pool, engine, root.Key, "y")
					}
					if !tc.first {
						// This is the row an older release left: an admitted origin and saved work,
						// with neither a selection snapshot nor explicit first-start provenance.
						seedRecord(t, pool, func(tx pgx.Tx) error {
							return record.NewStore().KeepWaitedStart(t.Context(), tx, root.Key, root.Generation, "y",
								record.WaitedStart{StepWaitFrom: phase.Admitted, StartTask: legacyTask})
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
					// Free k without completing the join for the join case. The agent case already
					// finished that join and now starts in the settle of x's move.
					taskMovesRaw(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
					if wait == record.StepWaitJoin {
						assertNothingStarted(t, pool, root.Key, "y", stepPlace(1))
						joinEnds(t, pool, engine, root.Key, "y")
					}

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
					start := newestStart(t, pool, root.Key, claim.RoleImplementer)
					if start.PlanTask != "y" || start.Entry != run.Entry.Entry || start.Task != run.Entry.Task {
						t.Fatalf("the released start = %+v, want the run's entry %d and task %q", start, run.Entry.Entry, run.Entry.Task)
					}
				})
			}
		})
	}
}

// A carried waiting start keeps the explicit first-start marker with the rest of its work.
// A fresh generation, a move and a stop each leave no such provenance behind.
func TestAWaitedFirstStartCopiesAndClearsItsProvenanceWithItsWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	firstStepRaw(t, pool, engine, root.Key)
	original := tasksOf(t, pool, engine, root.Key)["y"]
	if original.StepWait != record.StepWaitJoin || !original.StartFirst {
		t.Fatalf("the waiting first start = %+v, want a marked join wait", original)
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

// A task's first step that comes due while an open Dispatch child holds it (startReady,
// holdFirstStep) resolves its row before it composes the held work: the wait keeps text naming
// no pull request of its own beside known X. Once Y ranks first and the child closes, the return's
// run records X, starts at X's head and sends the kept bytes. Its control is holdFirstStep
// composing on no read and saving an unknown selection: the return then takes the legacy path,
// and its run records Y.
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
	// A version taken once the work is under way starts the waiting task through startReady,
	// whose guard of open children reaches every start but the gate's opening.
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

// A later version that changes a stopped task starts it again at the step where it stopped, and
// one that alters an earlier step of it starts it again at that step. Task a walks `implementer
// tester reviewer`, and its owner stops it at the reviewer's step, step 3. A version that changes
// a's text alone starts the reviewer again there; one that gives step 2 another agent starts the
// tester again at step 2. Neither starts the implementer, whose step neither version changed.
//
// The fault it catches is a start again at the task's first step (its control: the place of the
// start again read as step 1, under which the implementer starts).
func TestALaterVersionStartsAStoppedTaskAgainAtItsPlace(t *testing.T) {
	t.Parallel()
	steps := func(testerKey string) []plan.Step {
		return []plan.Step{{Role: "implementer"}, {Role: "tester", Key: testerKey}, {Role: "reviewer"}}
	}
	for _, tc := range []struct {
		name  string
		given plan.Task
		at    record.TaskPlace
		works phase.Phase
		role  claim.Role
	}{
		{"a version that changes its text alone starts it again at step 3", plan.Task{ID: "a", Text: "Build the widget. Again.", Steps: steps("")},
			stepPlace(3), phase.Reviewing, claim.RoleReviewer},
		{"a version that alters step 2 starts it again at step 2", plan.Task{ID: "a", Text: "Build the widget.", Steps: steps("second")},
			stepPlace(2), phase.Testing, claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
			apply := applyFacts(t, pool, engine)
			mustTake(t, "the owner's stop", apply("stop", ownersStop(t, root, "a")))
			mark := lastOutboxID(t, pool)

			mustTake(t, "version 3", apply("version-3", laterVersion(t, root.Key, root.Generation, 3, tc.given)))

			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != tc.at || task.StoppedReason != "" || task.Counts.Pass != 1 {
				t.Fatalf("task a after version 3 = %+v, want it running at %+v with no stop's reason and its pass raised to 1", task, tc.at)
			}
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != tc.works || issue.Hold != nil {
				t.Fatalf("%s after version 3 stands in %s (hold %+v), want %s with no hold", root.Key, issue.Phase, issue.Hold, tc.works)
			}
			starts := startsSince(t, pool, root.Key, mark)
			if len(starts) != 1 || starts[0].Role != tc.role || starts[0].Phase != tc.works || starts[0].PlanTask != "a" {
				t.Fatalf("version 3 queued the starts %+v on %s, want the one of the %s's step of task a, in %s", starts, root.Key, tc.role, tc.works)
			}
		})
	}
}

// A stop does not pause an issue; a move to backlog does (R36), and a later version of the plan
// given while the issue is paused changes no status of it (R7: a plan edit alone does not change the
// status of backlogged work). Its owner stopped task a at the implementer's step and a person moved
// the root to backlog, which pauses it with the task kept as it stood, stopped with its stop's
// reason (backlogLeave). Version 3, which changes a's text, is taken and makes the task eligible to
// start again at its place, step 1, its stop's reason gone (restartTask); the root stays paused in
// backlog at its generation, its record keeps the status Dispatch shows, and no status is queued
// for it: Dispatch keeps the backlog the person gave until the pause ends (ResumeFromBacklog, or
// a todo before the save). No agent of the task starts meanwhile: while the save runs the daemon's
// outbox holds every start of the paused issue, and once the save stopped it a workflow start
// finishes without acting, and the promotion that ends the pause queues the starts again.
//
// The fault it catches is a restart that writes the status of its place over the pause (its
// control: restartTask queueing the phase's status whatever the pause, under which version 3
// queues in_progress over the backlog).
func TestALaterVersionGivenInBacklogStartsNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stoppedAtImplementing(t, pool, engine)
	apply := applyFacts(t, pool, engine)
	backlog := personsTodo(root.Key)
	backlog.Status = "backlog"
	mustTake(t, "the person's move to backlog", apply("backlog", backlog))
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != stopsBy || task.Place != stepPlace(1) {
		t.Fatalf("the premise: task a after the move to backlog is %s (%q) at %+v, want stopped at step 1 with its stop's reason %q", task.State, task.StoppedReason, task.Place, stopsBy)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Backlog == nil {
		t.Fatalf("the premise: %s after the move to backlog holds no pause, want the backlog to pause it", root.Key)
	}
	statuses := len(statusWrites(t, pool, root.Key))

	mustTake(t, "version 3", apply("version-3", restartVersion(t, root.Key, root.Generation)))

	if issue := issueOf(t, pool, engine, root.Key); issue.Backlog == nil || issue.Generation != root.Generation || issue.Status != issue.DispatchStatus {
		t.Fatalf("%s after version 3 holds the pause %+v at generation %d with status %q over Dispatch's %q, want it still paused at %d with the status Dispatch shows: a plan edit alone ends no pause",
			root.Key, issue.Backlog, issue.Generation, issue.Status, issue.DispatchStatus, root.Generation)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(1) || task.StoppedReason != "" {
		t.Fatalf("task a after version 3 = %s at %+v (%q), want it eligible at step 1, its place, with no stop's reason", task.State, task.Place, task.StoppedReason)
	}
	if got := statusWrites(t, pool, root.Key)[statuses:]; len(got) != 0 {
		t.Fatalf("version 3 queued the status writes %+v on %s in backlog, want none: a plan edit alone does not change the status of backlogged work", got, root.Key)
	}
}

// The place a later version starts a stopped task again at is the step where it stopped, matched
// by what the step is (its role, agent key and type), not by its position, unless the version
// added or altered a step before it, where the earliest such step is the place. A version that
// only removes an earlier step moves the stopped step up and adds or alters nothing before it, so
// the task starts again at its own step, at its new position. Where the version removes the stopped
// step itself, the next step that stays is the place, and where it removes every step from there on,
// the task's last step. A task stopped at its merge starts at the earliest step the version added
// or altered, else at its merge, and a task stopped at no act starts at its first step.
//
// The fault it catches is a place read by position (its control: restartPlace comparing before[i]
// with after[i], under which the removal of step 2 starts the task again at the passed step that
// moved into position 2).
func TestARestartPlaceIsTheStoppedStepWhereNothingBeforeItWasAddedOrAltered(t *testing.T) {
	t.Parallel()
	steps := func(roles ...string) []record.PlanStep {
		var out []record.PlanStep
		for i, role := range roles {
			name, key, _ := strings.Cut(role, ":")
			out = append(out, record.PlanStep{Task: "a", Position: i + 1, Role: name, AgentKey: key})
		}
		return out
	}
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	for _, tc := range []struct {
		name          string
		before, after []record.PlanStep
		stopped, want record.TaskPlace
	}{
		{"the same steps", steps("implementer", "tester", "reviewer", "checker"), steps("implementer", "tester", "reviewer", "checker"), stepPlace(4), stepPlace(4)},
		{"an earlier step altered", steps("implementer", "tester", "reviewer", "checker"), steps("implementer", "tester:second", "reviewer", "checker"), stepPlace(4), stepPlace(2)},
		{"an earlier step removed", steps("implementer", "tester", "reviewer", "checker"), steps("implementer", "reviewer", "checker"), stepPlace(4), stepPlace(3)},
		{"an earlier step added", steps("implementer", "reviewer", "checker"), steps("implementer", "tester", "reviewer", "checker"), stepPlace(3), stepPlace(2)},
		{"the stopped step removed", steps("implementer", "tester", "reviewer", "checker"), steps("implementer", "tester", "checker"), stepPlace(3), stepPlace(3)},
		{"the stopped step and every later one removed", steps("implementer", "tester", "reviewer"), steps("implementer", "tester"), stepPlace(3), stepPlace(2)},
		{"the stopped step altered", steps("implementer", "tester", "reviewer"), steps("implementer", "tester", "reviewer:second"), stepPlace(3), stepPlace(3)},
		{"a later step altered", steps("implementer", "tester", "reviewer"), steps("implementer", "tester", "reviewer:second"), stepPlace(2), stepPlace(2)},
		{"stopped at its merge, a step altered", steps("implementer", "reviewer"), steps("implementer", "tester"), merge, stepPlace(2)},
		{"stopped at its merge, the same steps", steps("implementer", "reviewer"), steps("implementer", "reviewer"), merge, merge},
		{"stopped at no act", steps("implementer", "reviewer"), steps("tester", "reviewer"), record.TaskPlace{}, stepPlace(1)},
	} {
		if got := restartPlace(tc.before, tc.after, tc.stopped); got != tc.want {
			t.Errorf("%s: the restart place = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A restart asks GitHub's merge state again where a read decides a conflict confirmed at the head
// that no one decided while the task was stopped, and nowhere else. In the first two cases
// LEGION-208's pull request #42 holds a conflict confirmed at its head (conflicting_head), which
// mergeability decides for no stopped task. Version 3 starts task a again at the step where it
// stopped:
//   - stopped at its implementer's step, the restart asks one read of #42, since the base's rules
//     decide a conflict there (classify.ConflictReadsHeadChecks). The restart's entry rule has told
//     the conflict and asked no merge forward (mergeForwardOnEntry at implementing); the read that
//     follows asks the implementer to merge forward, as a confirming read does for a running task;
//   - stopped at its tester's step, the restart asks none: the round defers for a conflict there,
//     so a read would decide nothing, and the entry rule has told the conflict already;
//   - a first conflict read of #42's head that waits for its confirming read (conflict_read, no
//     conflicting_head): the restart asks none, since the record holds no confirmed conflict yet
//     (classify.ConflictRound), and the ConflictConfirm row owes that confirming read whatever the
//     task's state.
//
// The control is the same restart where #42 holds no conflict: no read is asked.
//
// The fault it catches is a restart that reads a conflict it should not: without readConflictAgain,
// a confirmed conflict at the implementer's step asks no read and the implementer works at a
// conflicting head; without its ConflictRound test, an unconfirmed first read asks a read the
// ConflictConfirm row owes already.
func TestARestartReadsAgainAConflictNoOneDecidedWhileTheTaskWasStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue
		place   record.TaskPlace
		seed    func(t *testing.T, pool *pgxpool.Pool, key string)
		reads   int
	}{
		{"stopped at its implementer's step, which the base's rules decide", stoppedAtImplementing, stepPlace(1), confirmConflict, 1},
		{"stopped at its tester's step, where the round defers", stoppedAtTesting, stepPlace(2), confirmConflict, 0},
		{"a first conflict read of the head still waits for its confirming read", stoppedAtImplementing, stepPlace(1), firstConflictReadWaiting, 0},
		{"control: no conflict", stoppedAtImplementing, stepPlace(1), func(*testing.T, *pgxpool.Pool, string) {}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := tc.stopped(t, pool, engine)
			tc.seed(t, pool, root.Key)
			var reads []PullRequestKey
			engine.cfg.ReadMergeState = func(key PullRequestKey) { reads = append(reads, key) }

			mustTake(t, "version 3", applyFacts(t, pool, engine)("version-3", restartVersion(t, root.Key, root.Generation)))

			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != tc.place {
				t.Fatalf("the premise: task a after version 3 = %s at %+v, want running at %+v", task.State, task.Place, tc.place)
			}
			if len(reads) != tc.reads {
				t.Fatalf("the restart asked the merge state %d times (%+v), want %d", len(reads), reads, tc.reads)
			}
			if tc.reads == 0 {
				return
			}
			if reads[0] != (PullRequestKey{Repo: "sjawhar/legion", Number: 42}) {
				t.Fatalf("the restart asked the merge state of %+v, want sjawhar/legion#42", reads[0])
			}
			if before := recordedPR(t, pool, root.Key); before.ConflictNotice == nil || before.MergeForward != nil {
				t.Fatalf("after the restart #42 = notice %+v, ask %+v; want the conflict told and no ask", before.ConflictNotice, before.MergeForward)
			}
			applyRefusingNothing(t, pool, engine, intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main",
				HeadSHA: "head", Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
				HeadChecks: record.HeadChecksConcluded, Rules: &record.BaseRules{Required: []string{"ci"}}})
			if ask := recordedPR(t, pool, root.Key).MergeForward; ask == nil || ask.Role != claim.RoleImplementer {
				t.Fatalf("the ask the read made = %+v, want the implementer's merge forward", ask)
			}
		})
	}
}

// confirmConflict records #42's head as conflicting with its base, a conflict confirmed.
func confirmConflict(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), "update pull_requests set conflicting_head = head_sha where issue = $1", key); err != nil {
		t.Fatalf("record the conflict at #42's head: %v", err)
	}
}

// firstConflictReadWaiting records a first CONFLICTING read of #42's head that waits for its
// confirming read (record.PullRequest.ConflictRead), with no conflict confirmed.
func firstConflictReadWaiting(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	read, err := json.Marshal(record.ConflictRead{Head: "head", Base: "main", At: time.Date(2026, 11, 19, 1, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("encode the first conflict read: %v", err)
	}
	if _, err := pool.Exec(t.Context(), "update pull_requests set conflict_read = $2 where issue = $1", key, read); err != nil {
		t.Fatalf("record the first conflict read of #42's head: %v", err)
	}
}
