package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Only a check.state_changed event moves the tester: a result.recorded event, here a fail of k1
// at the head where k1 reads yes from the tester, is no state, and changes nothing the daemon
// holds. The tester's completion then moves the issue to reviewing on the states it holds.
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
		if result, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", "dispatch-event:LEGION-208:1500", fact, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply the result.recorded event: %+v, %v", result.Refusal, err)
		}
	}
	if k1 := r.held(headOne).States["k1"]; k1.State != "yes" || k1.Seq != checkstatetest.Seq(1) {
		t.Fatalf("after the recorded fail the daemon holds k1 at %s as %+v, want yes at the sequence of its own event, %d", headOne, k1, checkstatetest.Seq(1))
	}
	assertPhase(t, r.pool, phase.Testing)

	r.complete(headOne, 2)
	assertPhase(t, r.pool, phase.Reviewing)
}

// The tester completes at H1 naming serial 2 while the daemon holds serial 2 alone: k1 yes and
// the set k1 and k2. The move waits for the fence, since serial 1 is not held. The live event of
// serial 1 then brings k2 yes, which reaches the fence and moves the issue on the states held.
func TestACompletionMissingSerialOneWaitsForItsLiveEvent(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 2, ofSet(passOf("k1", "tester"), "k1", "k2"))
	r.complete(headOne, 2)
	r.waitsFor(headOne, "fence")
	r.states(headOne, 1, passOf("k2", "tester"))
	if held := r.held(headOne); held.States["k2"].State != "yes" || !slices.Equal(held.Checks, []string{"k1", "k2"}) {
		t.Fatalf("after the event of serial 1 the daemon holds %+v at %s, want k2 yes in the set k1 and k2", held, headOne)
	}
	assertPhase(t, r.pool, phase.Reviewing)
}

// An unreadable event whose identity reads holds only serial 3, so the test record decides
// whether it names 3 or a later serial. If the completion is already waiting for 3, the
// unreadable event decides it as soon as it is applied. An otherwise readable event with an
// unknown state word leaves the gap, so the same passing states do not move the issue.
func TestAnUnreadableStateEventStrandsNoTestingMove(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name    string
		head    string
		state   string
		through int64
		want    phase.Phase
	}{
		{"a later record", "not-a-commit", "no", 4, phase.Reviewing},
		{"a record already waiting for the unreadable serial", "not-a-commit", "no", 3, phase.Reviewing},
		{"a new state word", headOne, "pending", 4, phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
			before := r.held(headOne)
			if tc.through == 3 {
				r.complete(headOne, tc.through)
				assertPhase(t, r.pool, phase.Testing)
			}

			seq := checkstatetest.Seq(3)
			state := ofSet(stateOf("k2", tc.state, "fail"), "k1", "k2")
			state.Serial = 3
			event := checkstatetest.Event(t, issue, statesRepo, tc.head, seq, state)
			fact, _, decodeErr := intake.DecodeDispatchEvent("LEGION", issue, event)
			laterWord := tc.state == "pending"
			if decodeErr != nil && !(laterWord && errors.Is(decodeErr, intake.ErrUnknownCheckStateWord)) {
				t.Fatalf("decode the event at serial 3: %v", decodeErr)
			}
			if decodeErr == nil {
				result, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", checkstatetest.EventID(issue, seq), fact, r.engine, admissionStub{})
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply the event at serial 3: %+v, %v", result.Refusal, err)
				}
			}
			if after := r.held(headOne); !reflect.DeepEqual(after, before) {
				t.Fatalf("the event at serial 3 changed the held set or states from %+v to %+v", before, after)
			}

			if tc.through == 4 {
				r.states(headOne, 4, ofSet(passOf("k1", "tester"), "k1", "k2"))
				r.complete(headOne, tc.through)
			}
			assertPhase(t, r.pool, tc.want)

			const warn = "workflow: only the serial of an unreadable check state event is held"
			lines := r.lines(warn)
			if laterWord {
				if !errors.Is(decodeErr, intake.ErrUnknownCheckStateWord) || len(lines) != 0 {
					t.Fatalf("the new state word decoded with %v and logged %v; want ErrUnknownCheckStateWord and no workflow warning", decodeErr, lines)
				}
			} else if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["issue"] != issue ||
				lines[0]["serial"] != float64(3) || !strings.Contains(fmt.Sprint(lines[0]["reason"]), tc.head) {
				t.Fatalf("the unreadable event logged %v; want one warning naming %s, serial 3 and the invalid head %q", lines, issue, tc.head)
			}
		})
	}
}

// An otherwise readable event at serial 1 whose state word this release does not know
// (intake.ErrUnknownCheckStateWord) is held nowhere, as the live consumer terminates it, and stays
// a barrier though later events are applied: with serials 2 and 3 held, k1 and k2 yes from the
// tester, the tester's completion naming serial 3 waits for the fence, tells the architect so
// once and moves nothing, since the unread event may say k1 no longer passes. Control: a fence
// that counts from the lowest serial held passes at 3 and moves the issue to reviewing on the
// states held.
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
	r.waitsFor(headOne, "fence")
}

// The move reads the states at the head the tester's record names, not at the head of the pull
// request on record: k1 and k2 read yes from the tester at H1, and k2 reads no at H2, where the
// pull request now stands. A record of H1 goes to reviewing, and one of H2 goes back to
// implementing naming k2.
// Reading CI checks too, k3 has no result at H1 and its job has not ended, but k3 reads yes at H2.
// At the tester's completion the move waits for k3 while the recorded head is not the tested head,
// even where the pull request already stands at a different head: only a GitHub read answered
// after the completion that finds the pull request at a head other than the tested one sends the
// task back, naming that head, whether the record held that head at the completion or a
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
			seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
				HeadSHA: headTwo, CheckedHead: headTwo, Failing: []string{}})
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
		seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
			HeadSHA: headTwo, CheckedHead: headTwo, Failing: []string{}})
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Waiting)
		r.states(headTwo, 4, passOf("k1", "tester"), passOf("k2", "tester"), k3Passed)
		r.complete(headOne, 6)
		assertPhase(t, r.pool, phase.Testing)
		if reads := r.headReads(); reads != 1 {
			t.Fatalf("after the completion the outbox holds %d reads of the pull request, want one", reads)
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
		// The tester pushes its neutral cleanup commit (headTwo) and hands off there before the
		// daemon applies GitHub's synchronize, so the pull request on record still stands at the
		// pre-cleanup head (headOne, seeded by newStatesRig). A CI check has no result at the
		// cleanup head. The completion must wait for a read of the pull request, not send the
		// task back as a pull request that moved away.
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = false
		r.states(headTwo, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Waiting)
		r.complete(headTwo, 3)
		r.waitsFor(headTwo, waitsForHead, "k3")
		// The synchronize onto the cleanup head keeps the wait, since the recorded head is now the
		// tested head; the CI result there then moves the task on.
		if result, err := intake.ApplyFact(t.Context(), r.pool, "github", "synchronize-to-cleanup", intake.PullRequestSynchronized{
			Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", Before: headOne, HeadSHA: headTwo,
		}, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply the synchronize from %s to %s: %+v, %v", headOne, headTwo, result.Refusal, err)
		}
		assertPhase(t, r.pool, phase.Testing)
		r.states(headTwo, 4, k3Passed)
		assertPhase(t, r.pool, phase.Reviewing)
	})

	t.Run("an intermediate synchronize does not leave the tested head", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = false
		r.states(headThree, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Waiting)
		r.complete(headThree, 3)
		r.waitsFor(headThree, waitsForHead, "k3")
		for _, move := range []struct{ before, after string }{
			{headOne, headTwo}, {headTwo, headThree},
		} {
			if result, err := intake.ApplyFact(t.Context(), r.pool, "github", "sync-"+move.after, intake.PullRequestSynchronized{
				Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", Before: move.before, HeadSHA: move.after,
			}, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("synchronize %s to %s: %+v, %v", move.before, move.after, result.Refusal, err)
			}
			assertPhase(t, r.pool, phase.Testing)
		}
		if result, err := intake.ApplyFact(t.Context(), r.pool, "github", "sync-away", intake.PullRequestSynchronized{
			Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", Before: headThree, HeadSHA: headEarlier,
		}, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("synchronize away from tested head: %+v, %v", result.Refusal, err)
		}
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
		r.waitsFor(headOne, "checks", "k3")

		if result, err := intake.ApplyFact(t.Context(), r.pool, "github", "synchronize-tested-head", intake.PullRequestSynchronized{
			Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", Before: headOne, HeadSHA: headTwo,
		}, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply the synchronize from %s to %s: %+v, %v", headOne, headTwo, result.Refusal, err)
		}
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

// A tester's completion naming a serial and no head, or naming neither a serial nor a verdict,
// which the route refuses, neither moves the issue nor sends a wait notice, and warns once. A
// later state event does not change that; a corrected completion naming a head and a serial does
// move it.
func TestATesterRowMissingItsHeadOrSerialMovesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head, warning string
		serial              *int64
	}{
		{"no head", "", "workflow: the testing move has a check states serial and no tested head; the completion route refuses such a completion", new(int64(2))},
		{"no serial and no verdict", headOne, "workflow: the testing move has neither a check states serial nor a verdict; the completion route refuses such a completion", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
			apply := func(completion intake.HandoffComplete) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), r.pool, "api", completion.HandoffRecord, completion, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("apply tester completion: %+v, %v", result.Refusal, err)
				}
			}
			stays := func(after string) {
				t.Helper()
				assertPhase(t, r.pool, phase.Testing)
				if notices := noticesOf(t, r.pool, "LEGION-208", "phase-finished"); len(notices) != 0 {
					t.Fatalf("after %s, phase-finished notices = %+v, want none", after, notices)
				}
				if starts := len(superviseRowsOf(t, r.pool, "LEGION-208", "start")); starts != 0 {
					t.Fatalf("after %s, %d workers started, want none", after, starts)
				}
				if lines := r.lines(tc.warning); len(lines) != 1 || lines[0]["level"] != "WARN" {
					t.Fatalf("after %s, warning lines = %+v, want one warning", after, lines)
				}
			}
			completion := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester,
				Claim: r.tester, Summary: "Every check passes.", Commit: tc.head, HandoffRecord: "test-1",
				HandoffVersion: 1, StatesSerial: tc.serial}
			apply(completion)
			stays("the incomplete completion")
			r.states(headOne, 3, ofSet(passOf("k1", "tester"), "k1", "k2"))
			stays("the later state event")
			completion.Commit, completion.HandoffRecord, completion.HandoffVersion, completion.StatesSerial = headOne, "test-2", 2, new(int64(3))
			apply(completion)
			assertPhase(t, r.pool, phase.Reviewing)
		})
	}
}

// The architect's one phase-finished notice of either testing move is the tester's, of testing,
// carrying the summary the tester's completion gave, which the testing move's notice of a move back
// carries beside the head and the failing checks (testingMove.notice). A pass starts the reviewer
// once.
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

// A testing move that an open Dispatch child of the issue holds is logged as any testing move is:
// the fail of k2 decides the move back to implementing, the child holds the parent in
// awaiting_children in its place, and the line of the move names implementing, the tested head
// and k2, since it is written before the hold takes the start's place.
func TestATestingMoveAnOpenChildHoldsIsLogged(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	seedMirrorChild(t, r.pool, "LEGION-209", "todo", "LEGION-208")
	r.states(headOne, 1, passOf("k1", "tester"), stateOf("k2", "no", "fail"))
	r.complete(headOne, 2)
	assertPhase(t, r.pool, phase.AwaitingChildren)
	if lines := r.lines(testingMoveDecided); len(lines) != 1 || lines[0]["move"] != string(phase.Implementing) || lines[0]["head"] != headOne ||
		!reflect.DeepEqual(lineStrings(lines[0], "failing"), []string{"k2"}) {
		t.Fatalf("the lines %q = %v, want one with move implementing, the head %s and failing k2", testingMoveDecided, lines, headOne)
	}
}

// A fail state that arrives while the tester has not completed is held and starts nothing: the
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

// Each step of the type testing among the steps the issue runs passes when each check it reads
// reads yes at its head, and its run ends passed, moving the task on to its next step; a check that
// reads no ends it failed, returning the work to the step a failed step returns to, the step of the
// type implementation before it. A check that a CI job runs, k3 here, is left out of the testing
// step of a run that takes a fix, since the end of its task holds it, and of every testing step
// while the engine leaves those checks out (TestingLeavesCI true), so a fail of k3 fails no
// testing step there; a run that takes none, with TestingLeavesCI false, reads it as it reads
// every other check. Each case runs under both values of TestingLeavesCI, on each testing step of
// two walks: the steps of the task default on today's line (todaysWalk),
// for an issue with no plan rows, which takes no fix, since only a plan row holds the mark
// (record.Store.RunFixesCI); and the steps the issue's owner picked in a plan,
// `implementer tester acceptance:owner`, for an issue whose plan rows pick them and whose first
// step (firstStep) marks its run as one that takes a fix (takeFirstPlan). There a pass moves the
// task to the owner's acceptance, which no review comes before, and the task stands where its plan
// rows say it moved.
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
		// A run with no plan rows holds no mark, so its testing step reads k3 as it reads the
		// rest and its fail sends the work back.
		k3Want, k3Result, k3Back := walk.passTo, string(ResultPassed), (*int)(nil)
		if walk.plan == nil {
			k3Want, k3Result, k3Back = phase.Implementing, string(ResultFailed), &implementing.Position
		}
		tested := 0
		for i, step := range w.Steps {
			if step.Type != plan.TypeTesting {
				continue
			}
			p, place := w.Line[i], i+1
			tested++
			for _, leaveCI := range []bool{false, true} {
				// Leaving out every check a CI job runs, the testing step of either walk reads no k3.
				want3, result3, back3 := k3Want, k3Result, k3Back
				if leaveCI {
					want3, result3, back3 = walk.passTo, string(ResultPassed), nil
				}
				for _, tc := range []struct {
					name   string
					states []intake.DispatchCheckState
					want   phase.Phase
					result string
					back   *int
				}{
					{"each check reads yes", []intake.DispatchCheckState{passOf("k1", "tester"), passOf("k2", "tester")}, walk.passTo, string(ResultPassed), nil},
					{"a check that a CI job runs reads no", k3Failed, want3, result3, back3},
					{"a check reads no", []intake.DispatchCheckState{passOf("k1", "tester"), stateOf("k2", "no", "fail")}, phase.Implementing, string(ResultFailed), &implementing.Position},
				} {
					t.Run(fmt.Sprintf("%s, step %d (%s): %s (TestingLeavesCI %t)", walk.name, place, p, tc.name, leaveCI), func(t *testing.T) {
						pool := migratedPool(t)
						engine := stepEngine(nil)
						engine.cfg.TestingLeavesCI = leaveCI
						if walk.plan == nil {
							seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
						} else {
							root := stepRoot(t, pool, phase.Admitted)
							seedStepsPlan(t, pool, root.Key, root.Generation, walk.plan...)
							engine.cfg.FixesCI = new(true)
							firstStep(t, pool, engine, root.Key)
						}
						move(t, pool, engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
						assertPhase(t, pool, p)
						applyStates(t, pool, engine, "LEGION-208", statesRepo, headOne, 1, tc.states...)
						if result, err := intake.ApplyFact(context.Background(), pool, "api", "tested", intake.HandoffComplete{
							Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Summary: "tested",
							Commit: headOne, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(len(tc.states))),
						}, engine, admissionStub{}); err != nil || result.Refusal != nil {
							t.Fatalf("apply the tester's completion: %+v, %v", result.Refusal, err)
						}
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
		}
		if tested == 0 {
			t.Fatalf("the steps %v of the walk %s hold no step of the type testing, so nothing was tested", w.Steps, walk.name)
		}
	}
}

// With only old-name states held, the completed tester waits for the canonical set even though
// its serial fence is reached. The canonical event then decides the move, not the conflicting
// old-name state that is still held.
func TestTheTestingMoveWaitsForCanonicalRepositoryStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		stale, canonical intake.DispatchCheckState
		want             phase.Phase
	}{
		{"an old pass cannot replace a canonical fail", passOf("k1", "tester"), stateOf("k1", "no", "fail"), phase.Implementing},
		{"an old fail cannot replace a canonical pass", stateOf("k1", "no", "fail"), passOf("k1", "tester"), phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			r.engine.cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename("SjAwHaR/LeGiOn", "CyBeRmOnKlAbS/LeGiOn"))
			r.states(headOne, 1, ofSet(tc.stale, "k1"))
			r.complete(headOne, 1)
			r.waitsFor(headOne, "set")

			applyStates(t, r.pool, r.engine, "LEGION-208", "cybermonklabs/legion", headOne, 2, ofSet(tc.canonical, "k1"))
			assertPhase(t, r.pool, tc.want)
			if tc.want == phase.Implementing {
				r.movedBackFailing(headOne, failingOf("k1", "no", "fail"))
			} else if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleReviewer)); starts != 1 {
				t.Fatalf("the canonical pass started the reviewer %d times, want once", starts)
			}
			if held := r.held(headOne).States["k1"]; held.State != tc.stale.State {
				t.Fatalf("the old-name state changed: got %+v, want %q", held, tc.stale.State)
			}
		})
	}
}

// The move reads the key Dispatch publishes for the pull request's recorded repository: a
// configured rename's new name where the record names the old one, lower-cased. Conflicting
// states under the record's spelling, the rename's old name or an unrelated repository decide
// nothing, either way round. The issue and pull request keep their recorded repository names.
func TestTheTestingMoveReadsTheCanonicalRepositoryKey(t *testing.T) {
	t.Parallel()
	renamed := ghrepo.MustRenames(ghrepo.MustRename("SjAwHaR/LeGiOn", "CyBeRmOnKlAbS/LeGiOn"))
	for _, spelling := range []struct {
		name, recorded, canonical string
		// issue is the name the issue's record keeps its repository under, as Repo and GitHubRepo.
		// A pull request of the issue's own repository is kept under the name GitHubRepo keeps
		// (issueNameOf), so a pull request recorded under a rename's new name has its issue there.
		issue string
		// staleUnder is each key a conflicting state is held under before the canonical one, in order.
		staleUnder []string
		renames    ghrepo.Renames
	}{
		{"the record's casing", "SjAwHaR/LeGiOn", statesRepo, statesRepo, []string{"SjAwHaR/LeGiOn"}, ghrepo.Renames{}},
		{"a rename's old name", statesRepo, "cybermonklabs/legion", statesRepo, []string{statesRepo}, renamed},
		{"a rename's old name in another casing", "SjAwHaR/LeGiOn", "cybermonklabs/legion", statesRepo, []string{statesRepo, "SjAwHaR/LeGiOn"}, renamed},
		{"a rename's new name", "cybermonklabs/legion", "cybermonklabs/legion", "cybermonklabs/legion", []string{statesRepo}, renamed},
		{"a rename's new name in another casing", "CyBeRmOnKlAbS/LeGiOn", "cybermonklabs/legion", "CyBeRmOnKlAbS/LeGiOn", []string{statesRepo, "CyBeRmOnKlAbS/LeGiOn"}, renamed},
		{"an unrelated repository", statesRepo, statesRepo, statesRepo, []string{"acme/unrelated"}, ghrepo.Renames{}},
	} {
		for _, tc := range []struct {
			name             string
			stale, canonical intake.DispatchCheckState
			want             phase.Phase
		}{
			{"a stale pass beside a canonical fail", passOf("k1", "tester"), stateOf("k1", "no", "fail"), phase.Implementing},
			{"a stale fail beside a canonical pass", stateOf("k1", "no", "fail"), passOf("k1", "tester"), phase.Reviewing},
		} {
			t.Run(spelling.name+": "+tc.name, func(t *testing.T) {
				r := newStatesRig(t, phase.Testing)
				r.engine.cfg.RepositoryRenames = spelling.renames
				recorded := recordedPR(t, r.pool, "LEGION-208")
				recorded.Repo = spelling.recorded
				if spelling.issue == statesRepo {
					seedPR(t, r.pool, recorded)
				} else {
					// A pull request is the row of its repository and number (record.Store.PutPullRequest),
					// so seedPR under the new name would add a second row beside the rig's. The rig's row
					// is moved instead, as putPullRequest moves it (record.Store.MovePullRequest), and
					// stays the issue's one row. The record's Repo and GitHubRepo then take the new name
					// together, as the rename pass writes it (record.RenameIssueRepository): GitHubRepo is
					// GitHub's spelling of Repo, and the record never holds the two on two names of a pair.
					seedRecord(t, r.pool, func(tx pgx.Tx) error {
						if err := record.NewStore().MovePullRequest(t.Context(), tx, statesRepo, recorded.Number, recorded.Repo); err != nil {
							return err
						}
						_, err := record.RenameIssueRepository(t.Context(), tx, "LEGION-208", statesRepo, spelling.issue)
						return err
					})
				}
				serial := int64(1)
				for _, stale := range spelling.staleUnder {
					applyStates(t, r.pool, r.engine, "LEGION-208", stale, headOne, serial, ofSet(tc.stale, "k1"))
					serial++
				}
				applyStates(t, r.pool, r.engine, "LEGION-208", spelling.canonical, headOne, serial, ofSet(tc.canonical, "k1"))
				r.complete(headOne, serial)
				if tc.want == phase.Implementing {
					r.movedBackFailing(headOne, failingOf("k1", "no", "fail"))
				} else {
					assertPhase(t, r.pool, phase.Reviewing)
					if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleReviewer)); starts != 1 {
						t.Fatalf("the canonical pass started the reviewer %d times, want once", starts)
					}
				}
				if pr := recordedPR(t, r.pool, "LEGION-208"); pr.Repo != recorded.Repo || pr.Number != recorded.Number || pr.Branch != recorded.Branch || pr.HeadSHA != recorded.HeadSHA {
					t.Fatalf("the testing move changed the recorded pull request: got %+v, want %s#%d on %s at %s", pr, recorded.Repo, recorded.Number, recorded.Branch, recorded.HeadSHA)
				}
				if issue := issueOf(t, r.pool, r.engine, "LEGION-208"); issue.Repo != spelling.issue || issue.GitHubRepo != spelling.issue {
					t.Fatalf("the testing move changed the recorded issue repositories: got %q and %q, want %q", issue.Repo, issue.GitHubRepo, spelling.issue)
				}
			})
		}
	}
}

// An issue with no before_merge check goes to reviewing when its tester completes: the first
// event of its head is the set form, with no check.
func TestAnIssueWithNoCheckGoesToReview(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 1)
	if held := r.held(headOne); held.Checks == nil || len(held.Checks) != 0 {
		t.Fatalf("the daemon holds the set %v at %s, want the empty set", held.Checks, headOne)
	}
	r.complete(headOne, 1)
	assertPhase(t, r.pool, phase.Reviewing)
}

// The first events at a new head can be check events alone, with no set form: each carries the
// head's whole set, so the daemon holds the set from them, and the tester's completion moves on
// them.
func TestTheFirstEventsOfAHeadGiveItsSet(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
	if held := r.held(headOne); !reflect.DeepEqual(held.Checks, []string{"k1", "k2"}) {
		t.Fatalf("the daemon holds the set %v at %s, want [k1 k2] from the check events", held.Checks, headOne)
	}
	r.complete(headOne, 2)
	assertPhase(t, r.pool, phase.Reviewing)
}

// An event whose `checks` is absent or null tells no set of its head: k1 yes from the tester in
// such an event is held, but the head holds no set, so the tester's completion waits for the set
// rather than going to reviewing as for a head with no check. The set-form event that names k1
// then moves the issue on k1's held state.
func TestAStateEventWithNoSetLeavesTheMoveWaitingForTheSet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		checks json.RawMessage // nil: the payload has no checks
	}{
		{"no checks", nil},
		{"checks null", json.RawMessage("null")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			state := passOf("k1", "tester")
			state.Serial = 1
			seq := checkstatetest.Seq(1)
			event := eventWithSet(t, checkstatetest.Event(t, "LEGION-208", statesRepo, headOne, seq, state), tc.checks)
			fact, _, err := intake.DecodeDispatchEvent("LEGION", "LEGION-208", event)
			if err != nil {
				t.Fatalf("decode the event with %s: %v", tc.name, err)
			}
			result, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", checkstatetest.EventID("LEGION-208", seq), fact, r.engine, admissionStub{})
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply the event with %s: %+v, %v", tc.name, result.Refusal, err)
			}

			r.complete(headOne, 1)
			r.waitsFor(headOne, "set")
			if held := r.held(headOne); held.Checks != nil || held.States["k1"].State != "yes" {
				t.Fatalf("the daemon holds %+v at %s, want no set and k1 yes", held, headOne)
			}

			r.states(headOne, 2, intake.DispatchCheckState{Checks: []string{"k1"}})
			assertPhase(t, r.pool, phase.Reviewing)
		})
	}
}

// eventWithSet is event with its payload's checks set to checks, or taken out where checks is nil.
func eventWithSet(t *testing.T, event []byte, checks json.RawMessage) []byte {
	t.Helper()
	var fields, payload map[string]json.RawMessage
	if err := json.Unmarshal(event, &fields); err != nil {
		t.Fatalf("decode the event: %v", err)
	}
	if err := json.Unmarshal(fields["payload"], &payload); err != nil {
		t.Fatalf("decode the event's payload: %v", err)
	}
	if checks == nil {
		delete(payload, "checks")
	} else {
		payload["checks"] = checks
	}
	var err error
	if fields["payload"], err = json.Marshal(payload); err != nil {
		t.Fatalf("encode the event's payload: %v", err)
	}
	changed, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the event: %v", err)
	}
	return changed
}
