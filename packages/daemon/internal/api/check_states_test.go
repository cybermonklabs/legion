package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// applyStates applies one check.state_changed event of issue at head of repo for each of states,
// the first at serial and each next one at the serial after, through intake.ApplyFact and the
// harness's workflow (newWorkflowHandoffHarness), as the live consumer applies a fact
// (checkstatetest.Apply). A harness that records facts rather than deciding them applies the
// events through a workflow of the project's own configuration, which holds them as the daemon's
// does.
func applyStates(t *testing.T, h *harness, issue, repo, head string, serial int64, states ...intake.DispatchCheckState) {
	t.Helper()
	checkstatetest.Apply(t, h.store.Pool(), issue, repo, head, serial, states, statesEngine(h))
}

// statesEngine is the workflow a state event of h applies through: the harness's own, or, for a
// harness that records facts rather than deciding them, one of the project's own configuration.
func statesEngine(h *harness) *workflow.Engine {
	if h.engine != nil {
		return h.engine
	}
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// testedAs applies, ahead of a tester's completion of issue's testing whose record names no
// serial, the state event that decides its move (checkstatetest.Tested): k1, the head's one check,
// yes from the tester where passes, and no for a fail where not, at head, the commit the
// completion names, on acme/widgets where issue has no pull request.
func testedAs(t *testing.T, h *harness, issue, head string, passes bool) {
	t.Helper()
	checkstatetest.ApplyTested(t, h.store.Pool(), issue, "acme/widgets", head, passes, statesEngine(h))
}

// passOf is check's state yes from roles, at a head whose set is checks.
func passOf(check string, checks []string, roles ...string) intake.DispatchCheckState {
	return intake.DispatchCheckState{Check: check, State: "yes", Roles: roles, Checks: checks}
}

// writeTestHandoff is c writing version of its issue's test handoff under its own session, which
// Dispatch stored with serial as the issue's check states serial once the states its results
// changed were published (`check_states_serial`), and returns its id.
func (c liveClaim) writeTestHandoff(version int, serial int64) string {
	id := c.writeHandoff("test", version)
	handoff := c.h.handoffs.handoffs[id]
	handoff.CheckStatesSerial = new(serial)
	c.h.handoffs.handoffs[id] = handoff
	return id
}

// writeUnserialedTestHandoff is c writing version of its issue's test handoff under its own
// session to a Dispatch that stored no check states serial on it, as a Dispatch before the release
// that stores one did, and returns its id.
func (c liveClaim) writeUnserialedTestHandoff(version int) string {
	id := c.writeHandoff("test", version)
	handoff := c.h.handoffs.handoffs[id]
	handoff.CheckStatesSerial = nil
	c.h.handoffs.handoffs[id] = handoff
	return id
}

// serialIs says whether serial is held and is want.
func serialIs(serial *int64, want int64) bool {
	return serial != nil && *serial == want
}

// A tester's completion carries the test record's check state serial and tested head.
func TestATestersCompletionCarriesItsRecordsCheckStatesSerial(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	written := tester.writeTestHandoff(1, 5)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.",
		Commit: headSHA, HandoffID: written, HandoffVersion: 1}))
	if fact := lastCompletion(t, facts); fact.Role != claim.RoleTester || fact.HandoffRecord != written || !serialIs(fact.StatesSerial, 5) || fact.Commit != headSHA {
		t.Fatalf("the completion = %+v, want the tester's naming %s at %s with the record's serial 5", fact, written, headSHA)
	}
}

// A tester must complete testing at the head it tested, even on a contract that still sent
// verdicts. Refusing the headless completion leaves the tester's row and the completion's fact
// key untouched, so the same call with the head can still be taken.
func TestATestersCompletionNamingNoHeadIsRefused(t *testing.T) {
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name   string
		legacy bool
	}{
		{name: "current contract"},
		{name: "previous contract", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := &factRecorder{}
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard, facts)
			seedIssueAt(t, h, issue, phase.Testing)
			seedEntry(t, h, issue, claim.RoleTester, 1)
			tester := newLiveClaim(t, h, issue, claim.RoleTester)
			written := tester.writeTestHandoff(1, 5)
			req := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.",
				HandoffID: written, HandoffVersion: 1}
			if tc.legacy {
				h.makeStale(t, tester.token, tester.session, tester.secret, entryNumber(testingCompletionContract)-1)
				req.Verdict = "pass"
			}
			before := phaseRowOf(t, h, issue, claim.RoleTester)
			if before == nil || before.Completed() {
				t.Fatalf("the tester's row before the completion = %+v, want an open entry", before)
			}

			message := refused(t, h.complete(req), http.StatusBadRequest, "TESTED_HEAD_REQUIRED")
			if !strings.Contains(message, "dispatch handoff-write --issue "+issue+" --phase test --body-file <file>") {
				t.Fatalf("the refusal = %q, want the command that writes the test handoff", message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts after the refusal = %#v, want none", got)
			}
			if after := phaseRowOf(t, h, issue, claim.RoleTester); !reflect.DeepEqual(after, before) {
				t.Fatalf("the tester's row after the refusal = %+v, want it unchanged: %+v", after, before)
			}

			req.Commit = headSHA
			completion(t, h.complete(req))
			if fact := lastCompletion(t, facts); fact.Issue != issue || fact.Role != claim.RoleTester || fact.Commit != headSHA || fact.HandoffRecord != written {
				t.Fatalf("the completion = %+v, want the tester's naming %s at %s", fact, written, headSHA)
			}
			if row := phaseRowOf(t, h, issue, claim.RoleTester); row == nil || !row.Completed() || row.HandoffCommit != headSHA || row.HandoffRecord != written {
				t.Fatalf("the tester's row = %+v, want it completed with handoff %s at %s", row, written, headSHA)
			}
		})
	}
}

// A tester's completion whose test record carries no check states serial, as one written before
// Dispatch stored the serial does, is refused 409 CHECK_STATES_SERIAL_REQUIRED on either contract
// and records nothing: no fact, no key, no change to the tester's row, and the issue stays in
// testing. The route reads the record before it decides the tested head, so a completion that
// names no commit either is refused for its serial. The tester writes its test handoff again,
// which Dispatch stores a serial on, 0 here, for an issue with no state event when it was written,
// and the completion naming it is taken with that serial and moves the issue by the states.
func TestATestersCompletionWhoseRecordCarriesNoSerialIsRefused(t *testing.T) {
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name    string
		legacy  bool
		commit  string
		verdict string
	}{
		{name: "current contract", commit: headSHA},
		{name: "current contract naming no commit"},
		{name: "previous contract", legacy: true, commit: headSHA, verdict: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := &factRecorder{}
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard, facts)
			seedIssueAt(t, h, issue, phase.Testing)
			seedPullRequest(t, h, issue, headSHA)
			seedEntry(t, h, issue, claim.RoleTester, 1)
			tester := newLiveClaim(t, h, issue, claim.RoleTester)
			written := tester.writeUnserialedTestHandoff(1)
			if tc.legacy {
				h.makeStale(t, tester.token, tester.session, tester.secret, entryNumber(testingCompletionContract)-1)
			}
			before := phaseRowOf(t, h, issue, claim.RoleTester)
			if before == nil || before.Completed() {
				t.Fatalf("the tester's row before the completion = %+v, want an open entry", before)
			}

			message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.",
				Verdict: tc.verdict, Commit: tc.commit, HandoffID: written, HandoffVersion: 1}), http.StatusConflict, "CHECK_STATES_SERIAL_REQUIRED")
			for _, want := range []string{"carries no check states serial", "dispatch handoff-write --issue " + issue + " --phase test --body-file <file>", "nothing was recorded"} {
				if !strings.Contains(message, want) {
					t.Fatalf("the refusal = %q, want it to say %q", message, want)
				}
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts after the refusal = %#v, want none", got)
			}
			if keys := completionKeys(t, h, issue); len(keys) != 0 {
				t.Fatalf("the completion keys after the refusal = %q, want none", keys)
			}
			if after := phaseRowOf(t, h, issue, claim.RoleTester); !reflect.DeepEqual(after, before) {
				t.Fatalf("the tester's row after the refusal = %+v, want it unchanged: %+v", after, before)
			}
			assertIssuePhase(t, h, phase.Testing)

			again := tester.writeTestHandoff(2, 0)
			testedAs(t, h, issue, headSHA, true)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.",
				Verdict: tc.verdict, Commit: headSHA, HandoffID: again, HandoffVersion: 2}))
			if fact := lastCompletion(t, facts); fact.HandoffRecord != again || !serialIs(fact.StatesSerial, 0) {
				t.Fatalf("the completion = %+v, want the tester's naming %s with the record's serial 0", fact, again)
			}
			assertIssuePhase(t, h, phase.Reviewing)
		})
	}
}

// When the issue has already left testing, a tester's completion whose test record names no head
// (as packages/pi-shared/src/handoff-record.ts sends for a left phase) must reach the engine's
// left-phase handling rather than being refused 400 TESTED_HEAD_REQUIRED with instructions to
// write a new test handoff and complete again.
func TestATestersCompletionOfALeftPhaseWithoutACommitIsNotRefusedTestedHeadRequired(t *testing.T) {
	const issue = "LEGION-208"

	t.Run("its completion of testing taken, the issue in reviewing", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedIssueAt(t, h, issue, phase.Testing)
		seedPullRequest(t, h, issue, headSHA)
		tester := newLiveClaim(t, h, issue, claim.RoleTester)
		testedAs(t, h, issue, headSHA, true)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass",
			Commit: headSHA, HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}))
		assertIssuePhase(t, h, phase.Reviewing)

		written := tester.writeHandoff("test", 2)
		refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "late note",
			HandoffID: written, HandoffVersion: 2}), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
		assertIssuePhase(t, h, phase.Reviewing)
	})

	t.Run("the issue held from testing", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedIssueAt(t, h, issue, phase.Testing)
		seedPullRequest(t, h, issue, headSHA)
		tester := newLiveClaim(t, h, issue, claim.RoleTester)
		holdFrom(t, h, issue, phase.Testing)
		assertIssuePhase(t, h, phase.Held)

		written := tester.writeHandoff("test", 1)
		refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "late note",
			HandoffID: written, HandoffVersion: 1}), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
		assertIssuePhase(t, h, phase.Held)
	})

	t.Run("unreported testing step after issue moved to implementing", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedIssueAt(t, h, issue, phase.Implementing)
		seedEntry(t, h, issue, claim.RoleTester, 1)
		tester := newLiveClaim(t, h, issue, claim.RoleTester)
		written := tester.writeHandoff("test", 1)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "late report",
			HandoffID: written, HandoffVersion: 1}))
		assertIssuePhase(t, h, phase.Implementing)
	})
}

// A completion waits for its record's check states serial even when the held check already has a
// result. Once that serial arrives, the state decides the move.
func TestATestersMoveFollowsTheStatesOfItsCompletion(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  phase.Phase
	}{
		{"no", phase.Implementing},
		{"yes", phase.Reviewing},
	} {
		t.Run(tc.state, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			seedPullRequest(t, h, "LEGION-208", headSHA)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			state := intake.DispatchCheckState{Check: "k1", State: tc.state, Roles: []string{"tester"}, Checks: []string{"k1"}}
			applyStates(t, h, "LEGION-208", "acme/widgets", headSHA, 1, state)
			written := tester.writeTestHandoff(1, 2)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.",
				Commit: headSHA, HandoffID: written, HandoffVersion: 1}))
			assertIssuePhase(t, h, phase.Testing)
			if row := phaseRowOf(t, h, "LEGION-208", claim.RoleTester); row == nil || row.HandoffRecord != written || !serialIs(row.StatesSerial, 2) {
				t.Fatalf("the tester's row = %+v, want its completion naming %s at serial 2", row, written)
			}
			applyStates(t, h, "LEGION-208", "acme/widgets", headSHA, 2, state)
			assertIssuePhase(t, h, tc.want)
		})
	}
}

// dispatchWire is the stand-in for Dispatch under the daemon's own client: the transport every
// request of a client made with dispatch.New goes through. It logs the method and the route of each
// request the client sends, whatever it answers, so the log holds every read the daemon makes of
// Dispatch, through whichever method of the client it makes it. It answers the read of each
// handoff record records holds (GET /api/v1/handoffs/{id}) as Dispatch serves it, and every other
// request as Dispatch's router answers a route it does not serve, 404 NOT_FOUND.
type dispatchWire struct {
	records *statusRecorder
	mu      sync.Mutex
	routes  []string
}

// RoundTrip logs request and answers it.
func (d *dispatchWire) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body != nil {
		request.Body.Close()
	}
	route := request.Method + " " + request.URL.Path
	d.mu.Lock()
	d.routes = append(d.routes, route)
	d.mu.Unlock()
	status, answer := http.StatusNotFound, any(map[string]string{"code": "NOT_FOUND", "error": "no route for " + route})
	if id, read := strings.CutPrefix(request.URL.Path, "/api/v1/handoffs/"); read && request.Method == http.MethodGet {
		handoff, held := d.records.handoffs[id]
		if !held {
			answer = map[string]string{"code": "HANDOFF_NOT_FOUND", "error": "handoff record " + id + " not found"}
		} else {
			record := map[string]any{"id": handoff.ID, "issue_key": handoff.IssueKey, "phase": handoff.Phase, "version": handoff.Version,
				"author": map[string]string{"kind": handoff.Author.Kind, "id": handoff.Author.ID}}
			// Dispatch answers the member only on a record that stores a serial.
			if handoff.CheckStatesSerial != nil {
				record["check_states_serial"] = *handoff.CheckStatesSerial
			}
			status, answer = http.StatusOK, record
		}
	}
	body, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: request}, nil
}

// asked is each request the client sent so far, in order, as `<method> <route>`.
func (d *dispatchWire) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.routes)
}

// newDispatchWireHarness is newWorkflowHandoffHarness with the daemon reaching Dispatch through its
// own client, dispatch.New over the transport it returns, rather than through a fake of the client:
// a read the daemon makes of Dispatch is a request that client sends, whichever of its methods
// sends it. The transport answers the handoff records writeHandoff fills.
func newDispatchWireHarness(t *testing.T, github *handoffGitHub) (*harness, *dispatchWire) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	h.engine = workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3}, quiet)
	h.handoffs = &statusRecorder{}
	wire := &dispatchWire{records: h.handoffs}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{h.engine}, Dispatch: dispatch.New("http://dispatch.test", wire), Log: quiet,
		Tokens: handoffTokens{}, GitHubAPI: github.url,
	}).Handler
	return h, wire
}

// The tester's move reads nothing of Dispatch but the test handoff record the completion names.
// The daemon reaches Dispatch through its own client (dispatch.New) over a transport of the
// test's own, the stand-in for Dispatch, which logs the method and the route of each request the
// client sends and answers the read of the test handoff record (dispatchWire). The tester
// completes testing at the head before the state of k2 arrives, and the issue waits; the state
// event of k2 then arrives and moves it to reviewing. The log holds the one read of that record,
// and no read of results, events or a check.
func TestTheTesterMoveReadsNothingOfDispatchButTheHandoff(t *testing.T) {
	h, wire := newDispatchWireHarness(t, newHandoffGitHub(t))
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	checks := []string{"k1", "k2"}
	applyStates(t, h, "LEGION-208", "acme/widgets", headSHA, 1, passOf("k1", checks, "tester"))
	written := tester.writeTestHandoff(1, 1)
	grant := tester.grant(t)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "Every check passes.", Commit: headSHA, HandoffID: written, HandoffVersion: 1}))
	if at, _, _ := handoffRecord(t, h, "LEGION-208"); at != phase.Testing {
		t.Fatalf("after the completion LEGION-208 is in %s, want testing: no state of k2 is held", at)
	}
	applyStates(t, h, "LEGION-208", "acme/widgets", headSHA, 2, passOf("k2", checks, "tester"))
	if at, _, _ := handoffRecord(t, h, "LEGION-208"); at != phase.Reviewing {
		t.Fatalf("after the state of k2 LEGION-208 is in %s, want reviewing", at)
	}
	if asked, want := wire.asked(), []string{"GET /api/v1/handoffs/" + written}; !slices.Equal(asked, want) {
		t.Fatalf("the daemon asked Dispatch %q, want %q alone", asked, want)
	}
}
