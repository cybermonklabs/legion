package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// assertNoClaimStarts fails when key's outbox holds a start of any claim: an owner's step is told
// to the owner, never started as a worker.
func assertNoClaimStarts(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if starts := superviseRowsOf(t, pool, key, "start"); len(starts) != 0 {
		t.Fatalf("%s queued claim starts %+v, want none for the owner's step", key, starts)
	}
}

// stepStartsAt is each start record queued for key's step of kind at place, in order: one for
// each start of the place, over every run of it.
func stepStartsAt(t *testing.T, pool *pgxpool.Pool, key, kind string, place int) []record.StepRecord {
	t.Helper()
	var starts []record.StepRecord
	for _, write := range writesAt(stepWrites(t, pool, key), kind, place) {
		if isStart(write) {
			starts = append(starts, write)
		}
	}
	return starts
}

// A step or a retro whose agent is the owner of its task is told to the owner, the architect that
// owns the issue (here the root's own), as one notice owner-step that carries the step's task, from
// each path that starts a step: a transition (the gate's opening into `implementer:owner`), a task
// started again after its stop, the retro of a parent held for its child, and the move into the
// owner's planned and source-default acceptance. None starts a claim for that owner's work, and
// the transition writes the run's one start record under the owner's claim and its entry on the
// stored run. A
// PR-present parent's return starts the merger beside its owner's retro; it starts
// no worker for that retro. A parent's return from awaiting_children to the owner's implementation
// tells the whole task the wait held, unchanged.
//
// The operator's retry of the owner's claim at its step tells the owner its step again once the
// owner-step it was told is published, and starts no second run, as a worker's retry hands it its
// entry again; while an owner-step of the same run still waits in the outbox, the retry tells
// nothing more, so the owner hears its step once.
//
// The controls: starting a worker beside the owner-step fails the no-claim-start assertions;
// choosing the worker from the step's role instead of its owner starts the implementer or a fresh
// acceptance agent; a retry that ignores the queued notice writes a second owner-step of the same
// run beside it.
func TestAnOwnerStepIsToldToTheOwnerFromEachStartPath(t *testing.T) {
	t.Parallel()
	owner := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
	t.Run("a transition", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		notices := ownerSteps(t, pool, root.Key)
		if len(notices) != 1 || notices[0].Role != claim.RoleImplementer || notices[0].Phase != phase.Implementing || notices[0].OwnerStep == nil || notices[0].OwnerStep.Task != "a" || notices[0].OwnerStep.Place != 1 {
			t.Fatalf("transition told %+v", notices)
		}
		assertNoClaimStarts(t, pool, root.Key)
		if starts := stepStartsAt(t, pool, root.Key, record.PlaceStep, 1); len(starts) != 1 || starts[0].Agent != owner {
			t.Fatalf("start records = %+v, want one naming %s", starts, owner)
		}
		if run := roleEntryOf(t, pool, engine, root.Key, claim.RoleImplementer); run.Claim != claim.Token(owner) || run.Entry.Entry != 1 || run.Ref.Position() != 1 {
			t.Fatalf("entry run = %+v", run)
		}
	})
	t.Run("a task started again after its stop", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		mustTake(t, "stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
		mustTake(t, "todo", applyFacts(t, pool, engine)("todo", personsTodo(root.Key)))
		if notices := ownerSteps(t, pool, root.Key); len(notices) != 2 || notices[1].Role != claim.RoleImplementer {
			t.Fatalf("restart told %+v", notices)
		}
		if starts := stepStartsAt(t, pool, root.Key, record.PlaceStep, 1); len(starts) != 2 || starts[1].Agent != owner {
			t.Fatalf("restart records = %+v", starts)
		}
		assertNoClaimStarts(t, pool, root.Key)
	})
	t.Run("the retro of a parent held for its child", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Testing)
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "tester")
		markedRunStarted(t, pool, engine, root)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: "tester-claim", HandoffCommit: stepHead, Verdict: "pass", StepTask: "a", StepPlace: 1})
		move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) {
			t.Fatalf("parent = %+v, want held before retro", held)
		}
		childLeavesDone(t, pool, engine)
		notices := ownerSteps(t, pool, root.Key)
		if len(notices) != 1 || notices[0].Phase != phase.Retro || notices[0].OwnerStep == nil || notices[0].OwnerStep.Kind != record.PlaceRetro || notices[0].OwnerStep.Task != "a" {
			t.Fatalf("child leave told %+v", notices)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
		if starts := superviseRowsOf(t, pool, root.Key, "start"); len(starts) != 1 || starts[0].Role != claim.RoleMerger {
			t.Fatalf("the PR-present parent's return queued %+v, want only the merger beside the owner's retro", starts)
		}
	})
	t.Run("the owner's planned acceptance", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedStepsAt(t, pool, root.Key, root.Generation, 3, nil, "implementer", "tester", "reviewer", "acceptance:owner")
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		if notices := ownerSteps(t, pool, root.Key); len(notices) != 1 || notices[0].Role != claim.RoleAcceptance || notices[0].Phase != phase.Accepting {
			t.Fatalf("approval told %+v", notices)
		}
		if starts := stepStartsAt(t, pool, root.Key, record.PlaceStep, 4); len(starts) != 1 || starts[0].Agent != owner {
			t.Fatalf("acceptance start = %+v", starts)
		}
		assertNoClaimStarts(t, pool, root.Key)
	})
	t.Run("the source-default acceptance", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Reviewing)
		seedAt(t, pool, root, phase.Reviewing)
		move(t, pool, returnEngine(), root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		if notices := ownerSteps(t, pool, root.Key); len(notices) != 1 || notices[0].Phase != phase.Accepting {
			t.Fatalf("default approval told %+v", notices)
		}
		if starts := stepStartsAt(t, pool, root.Key, record.PlaceStep, 5); len(starts) != 1 || starts[0].Agent != owner {
			t.Fatalf("default start = %+v", starts)
		}
		assertNoClaimStarts(t, pool, root.Key)
	})
	t.Run("a parent returns from its children to an owner implementation", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := stepEngine(nil)
		parent := cwSeedWaitingOn(t, pool, cwParent, phase.Implementing, func() { seedStepsAt(t, pool, cwParent, 1, 1, nil, "implementer:owner", "reviewer") })
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, parent.Key)
			if err != nil {
				return err
			}
			return engine.ReturnFromChildren(ctx, tx, *issue)
		})
		if got := issueAt(t, pool, parent.Key); got != phase.Implementing {
			t.Fatalf("return stands at %s", got)
		}
		notices := ownerSteps(t, pool, parent.Key)
		if len(notices) != 1 || notices[0].Role != claim.RoleImplementer || notices[0].OwnerStep == nil || notices[0].OwnerStep.Place != 1 || notices[0].Reason != parent.ChildrenWait.Task {
			t.Fatalf("return told %+v, want entire task %q", notices, parent.ChildrenWait.Task)
		}
		assertNoClaimStarts(t, pool, parent.Key)
	})
	for _, published := range []bool{false, true} {
		t.Run(fmt.Sprint("retry after publication: ", published), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			if published {
				dropNotices(t, pool, root.Key)
			}
			mustTake(t, "retry", applyFacts(t, pool, engine)("retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleArchitect}))
			if notices := ownerSteps(t, pool, root.Key); len(notices) != 1 || notices[0].Role != claim.RoleImplementer {
				t.Fatalf("retry told %+v", notices)
			}
			if starts := stepStartsAt(t, pool, root.Key, record.PlaceStep, 1); len(starts) != 1 {
				t.Fatalf("retry started %+v, want original run", starts)
			}
			assertNoClaimStarts(t, pool, root.Key)
		})
	}
}

// ownerReportAt is the owner's report of position of key's task a, as complete_step applies it:
// role, the work role the place is reported as, under by, naming the actual stored run and the entry
// its start raised, with a handoff record of the implementer's phase. It reads that run through
// LatestRun rather than reconstructing an identity from a phase row.
func ownerReportAt(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, by claim.Token, role claim.Role, position int, handoff string) intake.HandoffComplete {
	t.Helper()
	run := featureRun(t, pool, engine, key, "a", position)
	return intake.HandoffComplete{Issue: key, Task: "a", Role: role, Claim: by, Generation: run.Ref.Generation(), Entry: run.Entry.Entry, OwnerRun: run.Ref,
		Summary: "implemented", Commit: stepHead, HandoffRecord: handoff, HandoffVersion: 1}
}

// The engine takes the owner's report of a step only for the step that runs, read in the fact's
// own transaction: on `implementer:owner tester:owner`, the owner's report of step 1 moves the
// task to step 2, the tester's step, which the owner does too; the same report of step 1 sent
// again while the task stands at step 2 is refused OWNER_STEP_NOT_RUNNING, and step 1's row keeps
// the handoff the first report named, and the refused report queues no outbox row. At step 1, the
// report of a fresh implementer's claim is not the owner's, so it moves nothing and the row keeps
// the owner's claim.
//
// The control: the engine without its check of the stored run records the second report of step 1
// and moves the task.
func TestTheEngineTakesTheOwnersReportOnlyForTheStepThatRuns(t *testing.T) {
	t.Parallel()
	for _, wrongOwner := range []bool{false, true} {
		t.Run(fmt.Sprint("wrong owner: ", wrongOwner), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "tester:owner")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			owner := subArchitect(t, root.Key)
			report := ownerReportAt(t, pool, engine, root.Key, owner, claim.RoleImplementer, 1, "implement-LEGION-208")
			code := "OWNER_STEP_NOT_RUNNING"
			if wrongOwner {
				report.Claim = claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))
				code = "NOT_THE_OWNER"
			} else {
				mustTake(t, "owner's report", applyFacts(t, pool, engine)("step-1", report))
				assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			}
			before := outboxRowsOf(t, pool, root.Key)
			result := applyFacts(t, pool, engine)("refused-report", report)
			if result.Refusal == nil || result.Refusal.Code != code {
				t.Fatalf("report = %+v, want %s", result, code)
			}
			if after := outboxRowsOf(t, pool, root.Key); after != before {
				t.Fatalf("refused report queued %d rows", after-before)
			}
			row := roleRowOf(t, pool, engine, root.Key, claim.RoleImplementer)
			if row.Claim != owner || wrongOwner && row.LastHandoff != "" || !wrongOwner && row.LastHandoff != "implement-LEGION-208" {
				t.Fatalf("refused report changed row: %+v", row)
			}
		})
	}
}

// markedRunStarted marks root's current run started, in a fact's transaction (markRunStarted).
func markedRunStarted(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.markRunStarted(ctx, tx, root)
	})
}
