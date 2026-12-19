package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/oauth2call/oauth2calltest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// sendOwnWrite keeps the row of a write whose answer is a 5xx or was lost, since that write may
// have landed (own_status_write.go). The route's log and answer must keep that uncertainty, as they
// do for KEY_COMMITTED: neither may say that Dispatch refused the write or that nothing was written.
// So it is for every other answer whose row sendOwnWrite keeps: a 4xx that names no key back, a
// 408 or a 429, KEY_IN_FLIGHT, an ISSUE_CHANGED that names no key back, which the route answers 409
// as Dispatch's own, KEY_REUSED, and a fresh refusal of the same write sent again under the key of
// its standing row, which proves nothing of that row's first request.
func TestAStatusWriteThatMayHaveLandedClaimsNeitherARefusalNorNoWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(*statusRecorder)
		status  int
		code    string
		cause   string
		written bool
		// standing, when set, records the same write's row at the reading before the call, as an
		// earlier request whose answer settled nothing left it, so the call sends it again under
		// that row's key.
		standing bool
	}{
		{name: "an answer lost after Dispatch wrote the status", set: func(s *statusRecorder) {
			s.lostStatusAnswer = errors.New("read the status write answer: unexpected EOF")
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED", cause: "unexpected EOF", written: true},
		{name: "a 5xx of Dispatch", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusInternalServerError, Code: oauth2calltest.Said("INTERNAL"), Message: "the server failed after its commit"}
		}, status: http.StatusBadGateway, code: "INTERNAL", cause: "the server failed after its commit"},
		// writeBackErr is the fake's answer to every status write that is no acceptance write, given
		// as it is: it names no key back.
		{name: "a 4xx that names no key back", set: func(s *statusRecorder) {
			s.writeBackErr = &dispatch.Error{Status: http.StatusNotFound, Code: oauth2calltest.Said("NOT_FOUND"), Message: "issue not found"}
		}, status: http.StatusBadGateway, code: "NOT_FOUND", cause: "issue not found"},
		{name: "KEY_IN_FLIGHT", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusConflict, Code: oauth2calltest.Said(dispatch.IdempotencyKeyInFlight), Message: "the first request under this key still runs"}
		}, status: http.StatusBadGateway, code: dispatch.IdempotencyKeyInFlight, cause: "the first request under this key still runs"},
		{name: "a 429 of Dispatch", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusTooManyRequests, Code: oauth2calltest.Said("RATE_LIMITED"), Message: "too many requests; try again in 1s"}
		}, status: http.StatusBadGateway, code: "RATE_LIMITED", cause: "too many requests; try again in 1s"},
		{name: "an ISSUE_CHANGED that names no key back", set: func(s *statusRecorder) {
			s.writeBackErr = &dispatch.Error{Status: http.StatusConflict, Code: oauth2calltest.Said("ISSUE_CHANGED"), Message: "the issue changed since the sequence you read"}
		}, status: http.StatusConflict, code: "ISSUE_CHANGED", cause: "the issue changed since the sequence you read"},
		{name: "KEY_REUSED", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: oauth2calltest.Said(dispatch.IdempotencyKeyReused), Message: "the key names another request"}
		}, status: http.StatusBadGateway, code: dispatch.IdempotencyKeyReused, cause: "the key names another request"},
		{name: "a fresh refusal of the write sent again under its standing row's key", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusConflict, Code: oauth2calltest.Said(dispatch.ParentStatusConflict), Message: "the parent's status forbids it"}
		}, status: http.StatusBadGateway, code: dispatch.ParentStatusConflict, cause: "the parent's status forbids it", standing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			tc.set(statuses)
			if tc.standing {
				standingAsker(t, h, record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "todo", Requester: claim.RoleController,
					Operation: "legion:set_status:" + statusChild + ":earlier"})
			}
			answer := refused(t, setStatusOfChild(h, h.controllerSession(), "todo", 4), tc.status, tc.code)
			if tc.written {
				if got := statuses.issues[statusChild]; got.Status != "todo" || got.LastSeq != 5 {
					t.Fatalf("Dispatch shows %+v, want the todo written at sequence 5", got)
				}
			}
			if strings.Contains(answer, "refused") {
				t.Fatalf("the answer says %q: it claims Dispatch refused a write that may have landed", answer)
			}
			if lines := statusLines(t, h, statusNotWrittenLine); len(lines) != 0 {
				t.Fatalf("the log claims that a write which may have landed was not written: %v", lines)
			}
			if lines := statusLines(t, h, statusWrittenLine); len(lines) != 0 {
				t.Fatalf("the log claims that a write of unknown outcome was written: %v", lines)
			}
			line := oneStatusLine(t, h, statusWriteUnsettled)
			if line["code"] != tc.code || line["issue"] != statusChild || line["sequence"] != "4" || !strings.Contains(line["error"], tc.cause) {
				t.Fatalf("the line of the unsettled write = %v, want code %s, issue %s, sequence 4 and the cause %q", line, tc.code, statusChild, tc.cause)
			}
			if got := askerRows(t, h, statusChild); !slices.Equal(got, []string{`(4,todo,controller,"")`}) {
				t.Fatalf("the askers of %s = %q, want the controller's row kept", statusChild, got)
			}
		})
	}
}

// writeBackUnsettledLine is the line an acceptance leaves where its fact did not take and Dispatch
// left the write of its status back unsettled, held whole.
const writeBackUnsettledLine = "api: an acceptance's fact did not take, and Dispatch did not settle the write of its status back, which may have landed; the act's set-back stands for the outbox"

// The other answers of the daemon's own status writes keep to the same rule: an answer whose write
// may have landed says so and claims no refusal, and an answer whose write was never sent names
// what failed in its place, not the write. rerun_child's and release_children's write that a 5xx
// answers is answered as set_status's (the test above), with the line of a write whose outcome
// the daemon cannot tell; release_children's also names the children the request wrote before it,
// and so does its write that KEY_COMMITTED answers, with that answer's own words and the same next
// step.
// set_status's read before its write that fails sent no write: its answer names that read, with
// the read's code, and its line is the one of a write that did not land. A sign_off whose fact
// fails and whose write back a 5xx answers names that write back as one that may have landed,
// with a line of its own, and its set-back stands for the outbox. A sign_off whose reading
// another status write holds names the fence of that write, or the read after it, that failed,
// under DISPATCH_FAILED whatever code that call carries: Dispatch refused no write of it.
func TestTheOtherAnswersOfTheDaemonsOwnStatusWritesClaimOnlyWhatTheDaemonKnows(t *testing.T) {
	failedAfterCommit := &dispatch.Error{Status: http.StatusInternalServerError, Code: oauth2calltest.Said("INTERNAL"), Message: "the server failed after its commit"}
	starting := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: oauth2calltest.Said("UNAVAILABLE"), Message: "Dispatch is starting"}
	// heldAcceptance is another status write's row standing at the issue's reading, which the
	// sign-off's request finds there.
	heldAcceptance := record.OwnWriteAsker{Issue: "LEGION-208", ReadingSeq: 7, Status: "backlog", Operation: "legion:outbox:7"}
	committed := &dispatch.Error{Status: http.StatusConflict, Code: oauth2calltest.Said(dispatch.IdempotencyKeyCommitted), Message: "the request under this key already ran"}
	// unsettledRoute is the named route of statusRoutes whose status write answer leaves
	// unsettled, and the line it must leave.
	unsettledRoute := func(route string, answer *dispatch.Error) func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
		return func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, handlers, statuses := statusHarness(t)
			statuses.err = answer
			call := statusRouteNamed(t, route)(t, h, handlers, statuses)
			return h, call.answer, call.line(answer.Code.String())
		}
	}
	for _, tc := range []struct {
		name string
		// run makes the call on a harness of its own, and answers it with the attributes its line
		// names.
		run    func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string)
		status int
		code   string
		says   []string
		// line is the message of the one line the call leaves, holding cause in its error; none
		// where it is empty. notLines are messages the log must not hold.
		line, cause string
		notLines    []string
	}{
		{name: "rerun_child's write that a 5xx answers", run: unsettledRoute("rerun_child", failedAfterCommit),
			status: http.StatusBadGateway, code: "INTERNAL",
			says: []string{"Dispatch's answer to the status write of " + statusChild + " to todo at sequence 5 leaves it unsettled (INTERNAL: the server failed after its commit), so the write may have landed.",
				"Read " + statusChild + " again before you decide again; the same rerun_child call at the same reading, where Dispatch still shows that reading, sends the same write again under its key."},
			line: statusWriteUnsettled, cause: "the server failed after its commit", notLines: []string{statusNotWrittenLine, statusWrittenLine}},
		{name: "release_children's write that a 5xx answers", run: unsettledRoute("release_children", failedAfterCommit),
			status: http.StatusBadGateway, code: "INTERNAL",
			says: []string{"Dispatch's answer to the status write of " + firstReleased + " to todo at sequence 6 leaves it unsettled (INTERNAL: the server failed after its commit), so the write may have landed.",
				"This request wrote no child todo before it.",
				"release_children of the same wave at the same reading sends the same write again under its key."},
			line: statusWriteUnsettled, cause: "the server failed after its commit", notLines: []string{statusNotWrittenLine, statusWrittenLine}},
		{name: "release_children's write that KEY_COMMITTED answers", run: unsettledRoute("release_children", committed),
			status: http.StatusBadGateway, code: dispatch.IdempotencyKeyCommitted,
			says: []string{"Dispatch answered the status write of " + firstReleased + " to todo KEY_COMMITTED: an earlier request under its key committed, " +
				"which alone does not show whether the status was written: the request under this key already ran.",
				"This request wrote no child todo before it.",
				"release_children of the same wave at the same reading sends the same write again under its key."},
			line: statusWriteUnsettled, cause: "the request under this key already ran", notLines: []string{statusNotWrittenLine, statusWrittenLine}},
		{name: "set_status's read before its write that fails", run: func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, _, statuses := statusHarness(t)
			statuses.readFails = map[string]error{statusChild: starting}
			answer := setStatusOfChild(h, h.controllerSession(), "todo", 4)
			if len(statuses.statusKeys) != 0 || len(askerRows(t, h, statusChild)) != 0 {
				t.Fatalf("Dispatch was sent %v and the askers of %s are %q, want no write and no row", statuses.statusKeys, statusChild, askerRows(t, h, statusChild))
			}
			return h, answer, statusCall{route: "set_status", issue: statusChild, status: "todo", caller: "controller session " + controllerSession, sequence: 4}.line("UNAVAILABLE")
		}, status: http.StatusBadGateway, code: "UNAVAILABLE",
			says: []string{"the Dispatch read of " + statusChild + " before its status write to todo failed, so nothing was written: UNAVAILABLE: Dispatch is starting"},
			line: statusNotWrittenLine, cause: "Dispatch is starting", notLines: []string{statusWriteUnsettled, statusWrittenLine}},
		{name: "a sign_off whose fact fails and whose write back a 5xx answers", run: func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, facts, statuses := loggedAcceptanceHarness(t, nil)
			facts.err = errors.New("the apply of the fact failed")
			statuses.writeBackErr = failedAfterCommit
			answer := signOffOf(t, h)
			setBackQueued(t, h, "LEGION-208", "retro", "needs_review", 7)
			return h, answer, map[string]string{"issue": "LEGION-208", "act": "sign_off", "wrote": "retro", "back": "needs_review"}
		}, status: http.StatusInternalServerError, code: "FACT_APPLY_FAILED",
			says: []string{"Dispatch may still show LEGION-208 retro, which the daemon does not record: Dispatch did not settle the write of needs_review back " +
				"(INTERNAL: the server failed after its commit), so it may have landed; the set-back stands, and the outbox writes needs_review back where Dispatch still shows retro"},
			line: writeBackUnsettledLine, cause: "the server failed after its commit",
			notLines: []string{"api: an acceptance's fact did not take, and the status it wrote in Dispatch could not be written back"}},
		{name: "a sign_off whose reading another write holds, and whose fence of it cannot be posted", run: func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, _, statuses := loggedAcceptanceHarness(t, func(fake *statusRecorder) dispatch.Client { return &retryingWriteFence{Client: fake, err: starting} })
			standingAsker(t, h, heldAcceptance)
			answer := signOffOf(t, h)
			if len(statuses.acceptanceCalls) != 0 {
				t.Fatalf("Dispatch was sent the acceptance writes %+v, want none", statuses.acceptanceCalls)
			}
			return h, answer, nil
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			says: []string{"another status write holds the reading of LEGION-208 that the retro write of its sign_off is due at, and the daemon could not post the message that fences that write, " +
				"so nothing was written or recorded", "UNAVAILABLE: Dispatch is starting", "retry sign_off"}},
		{name: "a sign_off whose reading another write holds, and whose read after its fence fails", run: func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, _, statuses := loggedAcceptanceHarness(t, nil)
			standingAsker(t, h, heldAcceptance)
			// Every read after the fence is posted fails.
			statuses.beforeRead = func(context.Context, string) {
				if len(statuses.taken) > 0 {
					statuses.readFails = map[string]error{"LEGION-208": starting}
				}
			}
			answer := signOffOf(t, h)
			if want := []string{"PostMessage LEGION-208"}; !slices.Equal(statuses.taken, want) || len(statuses.acceptanceCalls) != 0 {
				t.Fatalf("Dispatch took %q and was sent the acceptance writes %+v, want the held write's fence alone", statuses.taken, statuses.acceptanceCalls)
			}
			return h, answer, nil
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			says: []string{"the Dispatch read of LEGION-208 after another status write held the reading that the retro write of its sign_off was due at failed, " +
				"so nothing was written or recorded", "UNAVAILABLE: Dispatch is starting", "retry sign_off"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, recorder, named := tc.run(t)
			answer := refused(t, recorder, tc.status, tc.code)
			if strings.Contains(answer, "refused") {
				t.Fatalf("the answer says %q: it claims a refusal Dispatch did not make", answer)
			}
			for _, want := range tc.says {
				if !strings.Contains(answer, want) {
					t.Errorf("the answer says %q, want it to say %q", answer, want)
				}
			}
			for _, msg := range tc.notLines {
				if lines := statusLines(t, h, msg); len(lines) != 0 {
					t.Errorf("the log holds %d lines %q, want none: %v", len(lines), msg, lines)
				}
			}
			if tc.line == "" {
				return
			}
			line := oneStatusLine(t, h, tc.line)
			wantLineNames(t, line, named)
			if !strings.Contains(line["error"], tc.cause) {
				t.Errorf("the line's error = %q, want it to hold %q: %v", line["error"], tc.cause, line)
			}
		})
	}
}

// statusRouteNamed is the call of statusRoutes' row named name.
func statusRouteNamed(t *testing.T, name string) statusCaller {
	t.Helper()
	for _, row := range statusRoutes {
		if row.name == name {
			return row.call
		}
	}
	t.Fatalf("statusRoutes has no row %q", name)
	return nil
}

// line is what the log line of c's write names, with code.
func (c statusCall) line(code string) map[string]string {
	named := c.named()
	named["code"] = code
	return named
}

// loggedAcceptanceHarness is newAcceptanceHarness, with no judgement, whose server logs to the
// harness's serverLog and takes its Dispatch from over, which is given the harness's fake; a nil
// over serves the fake itself.
func loggedAcceptanceHarness(t *testing.T, over func(*statusRecorder) dispatch.Client) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	var served dispatch.Client = statuses
	if over != nil {
		served = over(statuses)
	}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(), Handlers: []intake.Handler{facts}, Dispatch: served,
		AcceptanceRetryWait: time.Millisecond, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}).Handler
	return h, facts, statuses
}

// signOffOf is the sign_off of the issue by the architect of its tree.
func signOffOf(t *testing.T, h *harness) *httptest.ResponseRecorder {
	t.Helper()
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	return h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil)
}
