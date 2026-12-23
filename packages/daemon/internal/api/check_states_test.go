package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// statesHarness is newWorkflowHandoffHarness with facts recording every fact the routes apply,
// ahead of the workflow, and the workflow's own handlers, which a test applies its
// check.state_changed events through as the live consumer applies a fact (applyStates). Each of
// adjust changes the server's Options after those two.
func statesHarness(t *testing.T, adjust ...func(*Options)) (*harness, *factRecorder, []intake.Handler) {
	t.Helper()
	facts := &factRecorder{}
	var workflow []intake.Handler
	changes := append([]func(*Options){func(o *Options) {
		workflow = slices.Clone(o.Handlers)
		o.Handlers = append([]intake.Handler{facts}, o.Handlers...)
	}}, adjust...)
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard, changes...)
	return h, facts, workflow
}

// applyStates applies one check.state_changed event of issue at head of repo for each of states,
// the first at serial and each next one at the serial after, through intake.ApplyFact and
// handlers (checkstatetest.Apply).
func applyStates(t *testing.T, h *harness, handlers []intake.Handler, issue, repo, head string, serial int64, states ...intake.DispatchCheckState) {
	t.Helper()
	checkstatetest.Apply(t, h.store.Pool(), issue, repo, head, serial, states, handlers...)
}

// passOf is check's state yes from roles, at a head whose set is checks.
func passOf(check string, checks []string, roles ...string) intake.DispatchCheckState {
	return intake.DispatchCheckState{Check: check, State: "yes", Roles: roles, Checks: checks}
}

// serialIs says whether serial is held and is want.
func serialIs(serial *int64, want int64) bool {
	return serial != nil && *serial == want
}

// testerKey is the key of a tester's completion of LEGION-208's testing on the default plan, at
// entry 0, with commit and verdict as the completion sent them (answerCompletion).
func testerKey(commit, verdict string) string {
	return fmt.Sprintf("handoff:LEGION-208:1:1:1:tester:testing:%s:0:0:%s:%s", plan.DefaultTask, commit, verdict)
}

// A tester's completion carries the check states serial of the test record the daemon wrote for
// it, as Dispatch's answer to that write named it, beside the verdict and the tested head as sent.
func TestATestersCompletionCarriesItsRecordsCheckStatesSerial(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	h.handoffs.testSerial = new(int64(5))
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	report := tester.report("test", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: "pass",
		Commit: headSHA, Report: report}))
	written := h.writtenRecord(report)
	if fact := lastCompletion(t, facts); fact.Role != claim.RoleTester || fact.HandoffRecord != written.ID || !serialIs(fact.StatesSerial, 5) ||
		fact.Commit != headSHA || fact.Verdict != "pass" {
		t.Fatalf("the completion = %+v, want the tester's naming %s at %s with the verdict pass and the record's serial 5", fact, written.ID, headSHA)
	}
}

// The test record decides which source decides a tester's completion of testing, and the
// completion carries pass or fail whatever its record. A record that carries no check states serial
// was written by a Dispatch that publishes no check states, so the tester's verdict decides: a
// completion with no verdict, or one of another word, is refused 400 TESTER_VERDICT_REQUIRED on
// either plugin contract, and a pass naming a return step 400 RETURN_TO_NEEDS_FAIL, each before the
// daemon writes the record, so nothing is recorded and Dispatch holds no record. A pass or a fail
// is taken, its fact carrying the verdict and no serial under the key with that verdict's segment.
// A pass on a record that carries a serial is taken too, under the key with the verdict as sent,
// its fact carrying both.
func TestATestersVerdictDecidesWhereItsTestRecordCarriesNoSerial(t *testing.T) {
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name     string
		before   bool
		serial   bool
		verdict  string
		returnTo *int
		code     string
		says     string
	}{
		{name: "no verdict", code: "TESTER_VERDICT_REQUIRED", says: "tester verdict must be pass or fail"},
		{name: "no verdict from the contract before", before: true, code: "TESTER_VERDICT_REQUIRED", says: "tester verdict must be pass or fail"},
		{name: "a pending", verdict: "pending", code: "TESTER_VERDICT_REQUIRED", says: "tester verdict must be pass or fail"},
		{name: "a pass", verdict: "pass"},
		{name: "a pass from the contract before", before: true, verdict: "pass"},
		{name: "a fail naming its return step", verdict: "fail", returnTo: new(1)},
		{name: "a pass naming a return step", verdict: "pass", returnTo: new(1), code: "RETURN_TO_NEEDS_FAIL", says: "with the verdict fail"},
		{name: "a pass beside a record that carries a serial", serial: true, verdict: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			if tc.serial {
				h.handoffs.testSerial = new(int64(0))
			}
			seedIssueAt(t, h, issue, phase.Testing)
			tester := newLiveClaim(t, h, issue, claim.RoleTester)
			if tc.before {
				h.makeStale(t, tester.token, tester.session, tester.secret, entryNumber(testingCheckStatesContract)-1)
			}
			before := phaseRowOf(t, h, issue, claim.RoleTester)
			report := tester.report("test", 1)
			req := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: tc.verdict, ReturnTo: tc.returnTo,
				Commit: headSHA, Report: report}
			if tc.code != "" {
				message := refused(t, h.complete(req), http.StatusBadRequest, tc.code)
				if !strings.Contains(message, tc.says) {
					t.Fatalf("the refusal = %q, want it to say %q", message, tc.says)
				}
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("facts after the refusal = %#v, want none", got)
				}
				if keys := completionKeys(t, h, issue); len(keys) != 0 {
					t.Fatalf("the completion keys after the refusal = %q, want none", keys)
				}
				if written := h.handoffs.written; len(written) != 0 {
					t.Fatalf("the daemon wrote %+v for the refused completion, want no record", written)
				}
				if after := phaseRowOf(t, h, issue, claim.RoleTester); !reflect.DeepEqual(after, before) {
					t.Fatalf("the tester's row after the refusal = %+v, want it unchanged: %+v", after, before)
				}
				return
			}
			completion(t, h.complete(req))
			written := h.writtenRecord(report)
			fact := lastCompletion(t, facts)
			if fact.Role != claim.RoleTester || fact.HandoffRecord != written.ID || fact.Verdict != tc.verdict || (fact.StatesSerial != nil) != tc.serial {
				t.Fatalf("the completion = %+v, want the tester's naming %s with the verdict %s and a serial only on a record that carries one", fact, written.ID, tc.verdict)
			}
			want := testerKey(headSHA, tc.verdict)
			if tc.returnTo != nil {
				if fact.ReturnTo != *tc.returnTo {
					t.Fatalf("the completion returns to %d, want %d", fact.ReturnTo, *tc.returnTo)
				}
				want += fmt.Sprintf(":%d", *tc.returnTo)
			}
			if keys := completionKeys(t, h, issue); len(keys) != 1 || keys[0] != want {
				t.Fatalf("the completion keys = %q, want [%q]", keys, want)
			}
		})
	}
}

// A test record that carries no serial and names no head is completed with no commit, as
// packages/pi-shared's handoff report sends it. Its verdict decides without a head, so the route
// takes the completion and the verdict moves the issue: a pass to reviewing, a fail back to
// implementing.
func TestATestersVerdictNamingNoHeadMovesTheIssueWhereItsTestRecordCarriesNoSerial(t *testing.T) {
	const issue = "LEGION-208"
	for _, tc := range []struct {
		verdict string
		want    phase.Phase
	}{
		{"pass", phase.Reviewing},
		{"fail", phase.Implementing},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			seedIssueAt(t, h, issue, phase.Testing)
			seedPullRequest(t, h, issue, headSHA)
			tester := newLiveClaim(t, h, issue, claim.RoleTester)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: tc.verdict,
				Report: tester.report("test", 1)}))
			assertIssuePhase(t, h, tc.want)
		})
	}
}

// Where the tester's test record carries no serial and its verdict moved the issue, a repeat moves
// nothing. The same pass sent again keeps its key, since a pass raises no pass of the task, and is
// answered 409 HANDOFF_ALREADY_RECORDED. The same fail sent again carries the pass its own return
// raised in its key, and the route finds it under its key at the pass before, so it is answered
// 409 HANDOFF_ALREADY_RECORDED too. The same report with the other verdict is another completion,
// sent after the phase moved, and is refused 409 HANDOFF_NOT_CURRENT_PHASE.
func TestATestersRepeatAfterItsVerdictMovedTheIssueMovesNothing(t *testing.T) {
	const issue = "LEGION-208"
	for _, tc := range []struct {
		verdict, other, repeat string
		at                     phase.Phase
	}{
		{"pass", "fail", "HANDOFF_ALREADY_RECORDED", phase.Reviewing},
		{"fail", "pass", "HANDOFF_ALREADY_RECORDED", phase.Implementing},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			seedIssueAt(t, h, issue, phase.Testing)
			seedPullRequest(t, h, issue, headSHA)
			tester := newLiveClaim(t, h, issue, claim.RoleTester)
			report := tester.report("test", 1)
			req := func(verdict string) HandoffCompleteRequest {
				return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: verdict, Commit: headSHA, Report: report}
			}
			completion(t, h.complete(req(tc.verdict)))
			assertIssuePhase(t, h, tc.at)

			refused(t, h.complete(req(tc.verdict)), http.StatusConflict, tc.repeat)
			refused(t, h.complete(req(tc.other)), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
			assertIssuePhase(t, h, tc.at)
		})
	}
}

// Where the daemon holds the passing state of the issue's check at the head, a tester's completion
// whose test record carries no serial is still decided by its verdict alone: the route takes no
// serial from the states it holds. With no verdict it is refused 400 TESTER_VERDICT_REQUIRED and
// the issue stays in testing; with the verdict fail it is taken and the issue returns to
// implementing, though the held state passes.
func TestHeldStatesGiveNoSerialToATestRecordThatCarriesNone(t *testing.T) {
	const issue = "LEGION-208"
	h, _, workflow := statesHarness(t)
	seedIssueAt(t, h, issue, phase.Testing)
	seedPullRequest(t, h, issue, headSHA)
	tester := newLiveClaim(t, h, issue, claim.RoleTester)
	checkstatetest.ApplyTested(t, h.store.Pool(), issue, "acme/widgets", headSHA, true, workflow...)
	req := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Commit: headSHA, Report: tester.report("test", 1)}

	refused(t, h.complete(req), http.StatusBadRequest, "TESTER_VERDICT_REQUIRED")
	assertIssuePhase(t, h, phase.Testing)

	req.Verdict, req.GrantID = "fail", tester.grant(t)
	completion(t, h.complete(req))
	assertIssuePhase(t, h, phase.Implementing)
}

// Where the tester's test record carries no serial, its verdict decides, and its failed inputs
// follow the verdict as a review's do: a pass naming one is refused 409 FAILED_TASKS_NEED_FAILURE
// and spends no key, and a fail naming it is taken, its fact carrying both and no serial.
func TestATestersFailedInputsNeedItsFailWhereItsTestRecordCarriesNoSerial(t *testing.T) {
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	req.Verdict, req.FailedTasks, req.GrantID = "pass", []string{"a"}, tester.grant(t)
	refused(t, h.complete(req), http.StatusConflict, "FAILED_TASKS_NEED_FAILURE")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("the completion keys after the refusal = %q, want none", keys)
	}
	req.Verdict, req.GrantID = "fail", tester.grant(t)
	completion(t, h.complete(req))
	if fact := lastCompletion(t, facts); fact.Verdict != "fail" || fact.StatesSerial != nil || !slices.Equal(fact.FailedTasks, []string{"a"}) {
		t.Fatalf("the completion = %+v, want the verdict fail, no serial and the failed input a", fact)
	}
}

// A completion waits for its record's check states serial even when the held check already has a
// result, and its verdict moves nothing. Once that serial arrives, the state decides the move: a
// pass sent beside a failing state sends the issue back, and beside a passing one moves it on.
func TestATestersMoveFollowsTheStatesOfItsCompletion(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  phase.Phase
	}{
		{"no", phase.Implementing},
		{"yes", phase.Reviewing},
	} {
		t.Run(tc.state, func(t *testing.T) {
			h, _, workflow := statesHarness(t)
			h.handoffs.testSerial = new(int64(2))
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			seedPullRequest(t, h, "LEGION-208", headSHA)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			state := intake.DispatchCheckState{Check: "k1", State: tc.state, Roles: []string{"tester"}, Checks: []string{"k1"}}
			applyStates(t, h, workflow, "LEGION-208", "acme/widgets", headSHA, 1, state)
			report := tester.report("test", 1)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: "pass",
				Commit: headSHA, Report: report}))
			assertIssuePhase(t, h, phase.Testing)
			written := h.writtenRecord(report)
			if row := phaseRowOf(t, h, "LEGION-208", claim.RoleTester); row == nil || row.HandoffRecord != written.ID || !serialIs(row.StatesSerial, 2) {
				t.Fatalf("the tester's row = %+v, want its completion naming %s at serial 2", row, written.ID)
			}
			applyStates(t, h, workflow, "LEGION-208", "acme/widgets", headSHA, 2, state)
			assertIssuePhase(t, h, tc.want)
		})
	}
}

// dispatchWire is the stand-in for Dispatch under the daemon's own client: the transport every
// request of a client made with dispatch.New goes through. It logs the method and the route of each
// request the client sends, whatever it answers, so the log holds every request the daemon makes of
// Dispatch, through whichever method of the client it makes it. It answers the write of a handoff
// record (POST /api/v1/issues/{key}/handoffs/{phase}) as Dispatch's keyed layer does, as version 1
// of that phase, written by the daemon's own session for the step session the write names, with
// serial as its check_states_serial on a test record, none where noSerial, as a Dispatch that
// stores no serial answers, and every other request as Dispatch's router answers a route it does
// not serve, 404 NOT_FOUND.
type dispatchWire struct {
	serial   int64
	noSerial bool
	mu       sync.Mutex
	routes   []string
}

// RoundTrip logs request and answers it.
func (d *dispatchWire) RoundTrip(request *http.Request) (*http.Response, error) {
	route := request.Method + " " + request.URL.Path
	d.mu.Lock()
	d.routes = append(d.routes, route)
	d.mu.Unlock()
	var sent struct {
		StepSession string `json:"step_session"`
	}
	if request.Body != nil {
		if err := json.NewDecoder(request.Body).Decode(&sent); err != nil && err != io.EOF {
			return nil, err
		}
		request.Body.Close()
	}
	header := http.Header{"Content-Type": {"application/json"}}
	status, answer := http.StatusNotFound, any(map[string]string{"code": "NOT_FOUND", "error": "no route for " + route})
	parts := strings.Split(strings.TrimPrefix(request.URL.Path, "/api/v1/issues/"), "/")
	if request.Method == http.MethodPost && len(parts) == 3 && parts[1] == "handoffs" {
		issue, word := parts[0], parts[2]
		record := map[string]any{"id": "handoff-" + issue + "-" + word + "-v1", "issue_key": issue, "phase": word, "version": 1,
			"author": map[string]string{"kind": "session", "id": dispatch.DaemonSession(issue)}, "step_session": sent.StepSession}
		if word == "test" && !d.noSerial {
			record["check_states_serial"] = d.serial
		}
		status, answer = http.StatusCreated, record
		header.Set(dispatch.IdempotencyKeyHeader, request.Header.Get(dispatch.IdempotencyKeyHeader))
	}
	body, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: header, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: request}, nil
}

// asked is each request the client sent so far, in order, as `<method> <route>`.
func (d *dispatchWire) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.routes)
}

// The tester's move reads nothing of Dispatch: the one request the daemon makes of it is the write
// of the test handoff record, whose answer carries the record's check states serial. The daemon
// reaches Dispatch through its own client (dispatch.New) over a transport of the test's own, the
// stand-in for Dispatch, which logs the method and the route of each request the client sends and
// answers that write (dispatchWire). The tester completes testing at the head before the state of
// k2 arrives, and the issue waits; the state event of k2 then arrives and moves it to reviewing.
// The log holds the one write of that record, and no read of results, events or a check.
func TestTheTesterMoveReadsNothingOfDispatchButTheHandoff(t *testing.T) {
	wire := &dispatchWire{serial: 1}
	h, _, workflow := statesHarness(t, func(o *Options) { o.Dispatch = dispatch.New("http://dispatch.test", DaemonAPIVersion(), wire) })
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	checks := []string{"k1", "k2"}
	applyStates(t, h, workflow, "LEGION-208", "acme/widgets", headSHA, 1, passOf("k1", checks, "tester"))
	grant := tester.grant(t)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "Every check passes.", Verdict: "pass", Commit: headSHA,
		Report: tester.report("test", 1)}))
	if at, _, _ := handoffRecord(t, h, "LEGION-208"); at != phase.Testing {
		t.Fatalf("after the completion LEGION-208 is in %s, want testing: no state of k2 is held", at)
	}
	applyStates(t, h, workflow, "LEGION-208", "acme/widgets", headSHA, 2, passOf("k2", checks, "tester"))
	if at, _, _ := handoffRecord(t, h, "LEGION-208"); at != phase.Reviewing {
		t.Fatalf("after the state of k2 LEGION-208 is in %s, want reviewing", at)
	}
	if asked, want := wire.asked(), []string{"POST /api/v1/issues/LEGION-208/handoffs/test"}; !slices.Equal(asked, want) {
		t.Fatalf("the daemon asked Dispatch %q, want %q alone", asked, want)
	}
}
