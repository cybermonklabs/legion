package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAStatusWriteThatMayHaveLandedClaimsNeitherARefusalNorNoWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		set      func(*statusRecorder)
		status   int
		code     string
		cause    string
		written  bool
		standing bool
	}{
		{name: "an answer lost after Dispatch wrote the status", set: func(s *statusRecorder) {
			s.lostStatusAnswer = errors.New("read the status write answer: unexpected EOF")
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED", cause: "unexpected EOF", written: true},
		{name: "a 5xx of Dispatch", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "the server failed after its commit"}
		}, status: http.StatusBadGateway, code: "INTERNAL", cause: "the server failed after its commit"},
		{name: "a 4xx that names no key back", set: func(s *statusRecorder) {
			s.writeBackErr = &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "issue not found"}
		}, status: http.StatusBadGateway, code: "NOT_FOUND", cause: "issue not found"},
		{name: "KEY_IN_FLIGHT", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyInFlight, Message: "the first request under this key still runs"}
		}, status: http.StatusBadGateway, code: dispatch.IdempotencyKeyInFlight, cause: "the first request under this key still runs"},
		{name: "a 429 of Dispatch", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: "too many requests; try again in 1s"}
		}, status: http.StatusBadGateway, code: "RATE_LIMITED", cause: "too many requests; try again in 1s"},
		{name: "an ISSUE_CHANGED that names no key back", set: func(s *statusRecorder) {
			s.writeBackErr = &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "the issue changed since the sequence you read"}
		}, status: http.StatusConflict, code: "ISSUE_CHANGED", cause: "the issue changed since the sequence you read"},
		{name: "KEY_REUSED", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: dispatch.IdempotencyKeyReused, Message: "the key names another request"}
		}, status: http.StatusBadGateway, code: dispatch.IdempotencyKeyReused, cause: "the key names another request"},
		{name: "a fresh refusal of the write sent again under its standing row's key", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusConflict, Code: "PARENT_STATUS_CONFLICT", Message: "the parent's status forbids it"}
		}, status: http.StatusBadGateway, code: "PARENT_STATUS_CONFLICT", cause: "the parent's status forbids it", standing: true},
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

func TestTheOtherAnswersOfTheDaemonsOwnStatusWritesClaimOnlyWhatTheDaemonKnows(t *testing.T) {
	t.Parallel()
	failedAfterCommit := &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "the server failed after its commit"}
	starting := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is starting"}
	committed := &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Message: "the request under this key already ran"}
	unsettledRoute := func(route string, answer *dispatch.Error) func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
		return func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string) {
			h, handlers, statuses := statusHarness(t)
			statuses.err = answer
			call := statusRouteNamed(t, route)(t, h, handlers, statuses)
			return h, call.answer, call.line(answer.Code)
		}
	}
	for _, tc := range []struct {
		name        string
		run         func(t *testing.T) (*harness, *httptest.ResponseRecorder, map[string]string)
		status      int
		code        string
		says        []string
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

func (c statusCall) line(code string) map[string]string {
	named := c.named()
	named["code"] = code
	return named
}
