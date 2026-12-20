package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Only a check.state_changed event moves the tester: a result.recorded event, here a fail of k1
// at the head where k1 reads yes from the tester, is no state, and changes nothing the daemon
// holds. The tester's report then moves the issue to reviewing on the states it holds.
func TestOnlyTheStateEventMovesTheTester(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))

	fixture := checkstatetest.ReadFixture(t)
	recorded, err := json.Marshal(map[string]any{
		"id": 9001, "issue_key": "LEGION-208", "seq": 1500, "type": "result.recorded", "notify": false,
		"created_at": "2026-11-21T06:00:00Z", "actor": fixture.Actor, "payload": map[string]any{
			"result_id": "7d1c2b3a-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "issue": "LEGION-208", "check_issue": "LEGION-208",
			"check_artifact_id": "0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c", "check_block_id": "k1", "check_version": 1,
			"when": "before_merge", "verdict": "fail", "role": "tester", "commit_sha": headOne,
		},
	})
	if err != nil {
		t.Fatalf("encode the result.recorded event: %v", err)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", "LEGION-208", recorded)
	if err != nil {
		t.Fatalf("decode the result.recorded event: %v", err)
	}
	if fact != nil {
		r.apply("dispatch", "dispatch-event:LEGION-208:1500", fact)
	}
	if k1 := r.held(headOne).States["k1"]; k1.State != "yes" || k1.Seq != checkstatetest.Seq(1) {
		t.Fatalf("after the recorded fail the daemon holds k1 at %s as %+v, want yes at the sequence of its own event, %d", headOne, k1, checkstatetest.Seq(1))
	}
	assertPhase(t, r.pool, phase.Testing)

	r.complete(headOne, 2)
	assertPhase(t, r.pool, phase.Reviewing)
}

// The tester reports at H1 naming serial 2 while the daemon holds serial 2 alone: k1 yes and the
// set k1 and k2. The move waits for the fence, since serial 1 is not held. The live event of
// serial 1 then brings k2 yes, which reaches the fence and moves the issue on the states held.
func TestACompletionMissingSerialOneWaitsForItsLiveEvent(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 2, ofSet(passOf("k1", "tester"), "k1", "k2"))
	r.complete(headOne, 2)
	r.waitsFor(headOne, coreworkflow.WaitsForFence)
	r.states(headOne, 1, passOf("k2", "tester"))
	if held := r.held(headOne); held.States["k2"].State != "yes" || !slices.Equal(held.Checks, []string{"k1", "k2"}) {
		t.Fatalf("after the event of serial 1 the daemon holds %+v at %s, want k2 yes in the set k1 and k2", held, headOne)
	}
	assertPhase(t, r.pool, phase.Reviewing)
}

// An otherwise readable event at serial 1 whose state word this release does not know
// (intake.ErrUnknownCheckStateWord) is held nowhere, as the live consumer terminates it, and stays
// a barrier though later events are applied: with serials 2 and 3 held, k1 and k2 yes from the
// tester, the tester's report naming serial 3 waits for the fence, tells the architect so once and
// moves nothing, since the unread event may say k1 no longer passes.
func TestAnUnknownStateWordAtTheFirstSerialHoldsTheFence(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	state := ofSet(stateOf("k1", "pending", ""), "k1", "k2")
	state.Serial = 1
	event := checkstatetest.Event(t, "LEGION-208", statesRepo, headOne, checkstatetest.Seq(1), state)
	if fact, _, err := intake.DecodeDispatchEvent("LEGION", "LEGION-208", event); fact != nil || !errors.Is(err, intake.ErrUnknownCheckStateWord) {
		t.Fatalf("the event at serial 1 decoded to %#v, %v; want intake.ErrUnknownCheckStateWord: the case's own premise", fact, err)
	}
	r.states(headOne, 2, passOf("k1", "tester"), passOf("k2", "tester"))
	r.complete(headOne, 3)
	r.waitsFor(headOne, coreworkflow.WaitsForFence)
}

// The move reads the states at the head the tester's record names, not at the head of the pull
// request on record: k1 and k2 read yes from the tester at H1, and k2 reads no at H2, where the
// pull request now stands. A record of H1 goes to reviewing, and one of H2 goes back to
// implementing naming k2.
// Reading CI checks too, k3 has no result at H1 and its job has not ended, but k3 reads yes at H2.
// At the tester's report the move waits for k3 while the recorded head is not the tested head,
// even where the pull request already stands at a different head: only a GitHub read answered
// after the report that finds the pull request at a head other than the tested one sends the
// task back, naming that head, whether the record held that head at the report or a
// synchronize brought it there later. Both tasks name k3 and the two heads.
func TestTheMoveReadsTheStatesAtTheTestedHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		tested string
		want   phase.Phase
	}{
		{"the test record names H1", headOne, phase.Reviewing},
		{"the test record names H2", headTwo, phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			r.seedHeadAt(headTwo, time.Time{})
			r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
			r.states(headTwo, 3, passOf("k1", "tester"), ofSet(stateOf("k2", "no", "fail"), "k1", "k2"))
			r.complete(tc.tested, 4)
			assertPhase(t, r.pool, tc.want)
			if tc.want == phase.Implementing {
				r.movedBackFailing(headTwo, failingOf("k2", "no", "fail"))
			}
		})
	}

	k3Waiting := ofSet(inCI(stateOf("k3", "no", "no_result"), "not_completed"), "k1", "k2", "k3")
	k3Passed := ofSet(inCI(passOf("k3", "ci"), "success"), "k1", "k2", "k3")
	movedBack := func(r *statesRig) {
		r.t.Helper()
		failing := failingOf("k3", "no", "no_result")
		failing.MovedTo = headTwo
		r.movedBackFailing(headOne, failing)
		r.taskNames([]string{"k3"}, "k1", "k2")
		if task := startTask(r.t, r.pool, claim.RoleImplementer); !strings.Contains(task, headOne) || !strings.Contains(task, headTwo) {
			r.t.Fatalf("the implementer's task %q does not name both %s and %s", task, headOne, headTwo)
		}
	}
	t.Run("the tested head was already replaced at completion", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = false
		r.seedHeadAt(headTwo, time.Time{})
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Waiting)
		r.states(headTwo, 4, passOf("k1", "tester"), passOf("k2", "tester"), k3Passed)
		r.complete(headOne, 6)
		assertPhase(t, r.pool, phase.Testing)
		if reads := len(r.headReads()); reads != 1 {
			t.Fatalf("after the report the outbox holds %d reads of the pull request, want one", reads)
		}
		r.read(headTwo, r.afterCompletion(time.Second))
		movedBack(r)

		// The two strict decoders read the actual notice the move queued, including moved_to.
		for _, row := range issueOutboxOf(t, r.pool, "LEGION-208", string(record.OutboxKindNotice)) {
			notice, err := record.DecodeNotice(row.payload)
			if err != nil {
				t.Fatalf("decode queued notice: %v", err)
			}
			payload, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindNotice, Issue: "LEGION-208", Payload: row.payload})
			if err != nil || !reflect.DeepEqual(payload, notice) {
				t.Fatalf("decode outbox notice: got %+v, %v, want %+v", payload, err, notice)
			}
		}
	})

	t.Run("the tester's cleanup head is newer than the recorded head: the completion waits", func(t *testing.T) {
		// The tester pushes its neutral cleanup commit (headTwo) and reports there before the
		// daemon applies GitHub's synchronize, so the pull request on record still stands at the
		// pre-cleanup head (headOne, seeded by newStatesRig). A CI check has no result at the
		// cleanup head. The report must wait for a read of the pull request, not send the task
		// back as a pull request that moved away.
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = false
		r.states(headTwo, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Waiting)
		r.complete(headTwo, 3)
		r.waitsFor(headTwo, coreworkflow.WaitsForHead, "k3")
		// The synchronize onto the cleanup head keeps the wait, since the recorded head is now the
		// tested head; the CI result there then moves the task on.
		r.synchronize(headOne, headTwo)
		assertPhase(t, r.pool, phase.Testing)
		r.states(headTwo, 4, k3Passed)
		assertPhase(t, r.pool, phase.Reviewing)
	})

	t.Run("an intermediate synchronize does not leave the tested head", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = false
		r.states(headThree, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Waiting)
		r.complete(headThree, 3)
		r.waitsFor(headThree, coreworkflow.WaitsForHead, "k3")
		for _, move := range []struct{ before, after string }{
			{headOne, headTwo}, {headTwo, headThree},
		} {
			r.synchronize(move.before, move.after)
			assertPhase(t, r.pool, phase.Testing)
		}
		r.synchronize(headThree, headEarlier)
		assertPhase(t, r.pool, phase.Testing)
		r.read(headEarlier, r.afterCompletion(time.Second))
		failing := failingOf("k3", "no", "no_result")
		failing.MovedTo = headEarlier
		r.movedBackFailing(headThree, failing)
	})

	t.Run("the tested head is replaced while the move waits", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = false
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, coreworkflow.WaitsForChecks, "k3")

		r.synchronize(headOne, headTwo)
		assertPhase(t, r.pool, phase.Testing)
		r.read(headTwo, r.afterCompletion(time.Second))
		movedBack(r)

		r.states(headTwo, 4, k3Passed)
		assertPhase(t, r.pool, phase.Implementing)
		if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleImplementer)); starts != 1 {
			t.Fatalf("after the pass at %s the implementer started %d times, want once", headTwo, starts)
		}
	})
}

// The architect's one phase-finished notice of either testing move is the tester's, of testing,
// carrying the summary the tester's report gave, which the testing move's notice of a move back
// carries beside the head and the failing checks. A pass starts the reviewer once.
func TestTheTestersNoticeOfEitherMoveCarriesItsSummary(t *testing.T) {
	t.Parallel()
	tellsTheTester := func(r *statesRig) {
		r.t.Helper()
		if notices := noticesOf(r.t, r.pool, "LEGION-208", "phase-finished"); len(notices) != 1 || notices[0].Role != claim.RoleTester || notices[0].Phase != phase.Testing ||
			notices[0].Summary != "Every check passes." {
			r.t.Fatalf("phase-finished notices = %+v, want the tester's one of testing with its summary", notices)
		}
	}
	t.Run("a pass", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.states(headOne, 1, passOf("k1", "tester"))
		r.complete(headOne, 1)
		assertPhase(t, r.pool, phase.Reviewing)
		if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleReviewer)); starts != 1 {
			t.Fatalf("the pass started the reviewer %d times, want once", starts)
		}
		tellsTheTester(r)
	})
	t.Run("a fail", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.states(headOne, 1, passOf("k1", "tester"), stateOf("k2", "no", "fail"))
		r.complete(headOne, 2)
		r.movedBackFailing(headOne, failingOf("k2", "no", "fail"))
		tellsTheTester(r)
	})
}

// A fail state that arrives while the tester has not reported is held and starts nothing: the
// issue stays in testing, and no implementer is started.
func TestAFailStateBeforeTheTesterCompletesStartsNothing(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 1, stateOf("k1", "no", "fail"))
	if k1 := r.held(headOne).States["k1"]; k1.State != "no" || k1.Reason != "fail" {
		t.Fatalf("the daemon holds k1 at %s as %+v, want no for fail", headOne, k1)
	}
	assertPhase(t, r.pool, phase.Testing)
	if task := startTask(t, r.pool, claim.RoleImplementer); task != "" || len(superviseRowsOf(t, r.pool, "LEGION-208", "start")) != 0 {
		t.Fatalf("the early fail started a worker (the implementer's task %q), want none", task)
	}
	if notices := noticesOf(t, r.pool, "LEGION-208", "phase-finished"); len(notices) != 0 {
		t.Fatalf("the early fail wrote %v, want no notice", notices)
	}
}

// stepsPlanRows is the plan rows of the steps of task a of key's run generation that seedStepsPlan
// writes: one step for each of words, each `role` or `role:key`, by place from 1, with the type
// plan.BuiltinRoles gives its role.
func stepsPlanRows(key string, generation uint64, words ...string) []record.PlanStep {
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, agent, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: "a", Position: i + 1, Role: role,
			AgentKey: agent, Type: roles[role].Type})
	}
	return steps
}

// assertEndOf is assertEnd in task: the task default of a run with no plan rows, or the task of a
// run's plan rows.
func assertEndOf(t *testing.T, w record.StepRecord, task, kind string, step int, generation uint64, result string, returned *int) {
	t.Helper()
	if !isEnd(w) || w.Kind != kind || w.Step != step || w.Generation != generation || resultOf(w) != result || w.Task != task {
		t.Fatalf("write = %+v (result %q), want the end of %s %d of task %s of generation %d, %s", w, resultOf(w), kind, step, task, generation, result)
	}
	if (returned == nil) != (w.ReturnedTo == nil) || returned != nil && *returned != *w.ReturnedTo {
		t.Fatalf("the end of %s %d returns to %v, want %v", kind, step, w.ReturnedTo, returned)
	}
}

// Each step of the type testing among the steps the issue runs passes when each check it reads
// reads yes at its head, and its run ends passed, moving the task on to its next step; a check that
// reads no ends it failed, returning the work to the step a failed step returns to, the step of the
// type implementation before it. A check that a CI job runs, k3 here, counts too while the engine
// reads every check (TestingLeavesCI false); leaving those checks out, a fail of k3 fails no
// testing step. Each case runs under both values, on the default steps and on the owner's plan
// `implementer tester acceptance:owner`. The plan's pass moves to the owner's acceptance, and
// the task stands where its plan rows say it moved.
func TestATestingStepPassesWhenItsChecksPass(t *testing.T) {
	t.Parallel()
	owners := []string{"implementer", "tester", "acceptance:owner"}
	ownersSteps := stepsPlanRows("LEGION-208", 1, owners...)
	k3Failed := []intake.DispatchCheckState{passOf("k1", "tester"), passOf("k2", "tester"), inCI(stateOf("k3", "no", "fail", "ci"), "failure")}
	for _, walk := range []struct {
		name string
		// plan is the steps the owner picked for the issue's plan rows, nil for no plan rows.
		plan []string
		w    Walk
		// passTo is the phase of the step after the testing step, where its pass moves the task.
		passTo phase.Phase
	}{
		{"no plan rows, today's default steps", nil, todaysWalk(), phase.Reviewing},
		{"plan rows, the owner's steps " + strings.Join(owners, " "), owners,
			Walk{Stored: true, Task: "a", Steps: ownersSteps, Line: record.Line(ownersSteps, true), Merges: true}, phase.Accepting},
	} {
		w := walk.w
		implementing, _ := w.PlaceOf(phase.Implementing)
		tested := 0
		for i, step := range w.Steps {
			if step.Type != plan.TypeTesting {
				continue
			}
			p, place := w.Line[i], i+1
			tested++
			for _, tc := range []struct {
				name    string
				leaveCI bool
				states  []intake.DispatchCheckState
				want    phase.Phase
				result  string
				back    *int
			}{
				{"each check reads yes", false, []intake.DispatchCheckState{passOf("k1", "tester"), passOf("k2", "tester")}, walk.passTo, string(ResultPassed), nil},
				{"each check reads yes", true, []intake.DispatchCheckState{passOf("k1", "tester"), passOf("k2", "tester")}, walk.passTo, string(ResultPassed), nil},
				{"a check that a CI job runs reads no", false, k3Failed, phase.Implementing, string(ResultFailed), &implementing.Position},
				{"a check that a CI job runs reads no", true, k3Failed, walk.passTo, string(ResultPassed), nil},
				{"a check reads no", false, []intake.DispatchCheckState{passOf("k1", "tester"), stateOf("k2", "no", "fail")}, phase.Implementing, string(ResultFailed), &implementing.Position},
				{"a check reads no", true, []intake.DispatchCheckState{passOf("k1", "tester"), stateOf("k2", "no", "fail")}, phase.Implementing, string(ResultFailed), &implementing.Position},
			} {
				t.Run(fmt.Sprintf("%s, step %d (%s): %s (TestingLeavesCI %t)", walk.name, place, p, tc.name, tc.leaveCI), func(t *testing.T) {
					pool := migratedPool(t)
					engine := stepEngine(nil)
					engine.cfg.TestingLeavesCI = tc.leaveCI
					if walk.plan == nil {
						seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
					} else {
						root := stepRoot(t, pool, phase.Admitted)
						seedStepsPlan(t, pool, root.Key, root.Generation, walk.plan...)
						move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
					}
					move(t, pool, engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
					assertPhase(t, pool, p)
					applyStates(t, pool, engine, "LEGION-208", statesRepo, headOne, 1, tc.states...)
					applyFactOf(t, pool, engine, "api", "tested", intake.HandoffComplete{
						Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Summary: "tested",
						Verdict: "pass", Commit: headOne, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(len(tc.states))),
					})
					assertPhase(t, pool, tc.want)
					if walk.plan != nil {
						at, _ := w.PlaceOf(tc.want)
						assertWalksAt(t, pool, engine, "LEGION-208", tc.want, at)
					}
					_, end := runOf(stepWrites(t, pool, "LEGION-208"), record.PlaceStep, place)
					assertEndOf(t, end, w.Task, record.PlaceStep, place, 1, tc.result, tc.back)
				})
			}
		}
		if tested == 0 {
			t.Fatalf("the steps %v of the walk %s hold no step of the type testing, so nothing was tested", w.Steps, walk.name)
		}
	}
}
