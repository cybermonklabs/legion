package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// Two of the lines a status write of a route leaves in the daemon's log: one for a write Dispatch
// took, and one for a write that never lands, because Dispatch's refusal settled it or the route
// sent none. A write whose answer settles nothing leaves the third, statusWriteUnsettled. The
// production check reads the first by its message, so each is held whole.
const (
	statusWrittenLine    = "api: a route wrote an issue status in Dispatch for its caller"
	statusNotWrittenLine = "api: a route did not write an issue status in Dispatch for its caller"
)

// statusCall is one call of a route that writes an issue's status in Dispatch for its caller, as
// it was made: the route, the issue and the status it writes, the caller and the sequence its log
// line names, the grant it was made with and the daemon's answer.
type statusCall struct {
	route, issue, status, caller string
	sequence                     int64
	grant                        string
	answer                       *httptest.ResponseRecorder
}

// statusCaller makes one call of a route that writes a status for its caller, on statusHarness.
type statusCaller func(t *testing.T, h *harness, handlers []intake.Handler, statuses *statusRecorder) statusCall

// statusRoutes is each member of the class of routes that write a status for a caller, by the
// callers the daemon tells apart: set_status under a controller session's grant and under the
// operator's, release_children and rerun_child, each under an architect's grant.
var statusRoutes = []struct {
	name string
	call statusCaller
}{
	{"set_status under a controller session's grant", func(t *testing.T, h *harness, _ []intake.Handler, _ *statusRecorder) statusCall {
		return setStatusCall(h, h.controllerSession(), "controller session "+controllerSession)
	}},
	{"set_status under the operator's grant", func(t *testing.T, h *harness, _ []intake.Handler, _ *statusRecorder) statusCall {
		return setStatusCall(h, controllerGrant(t, h).GrantID, "operator")
	}},
	{"release_children", func(t *testing.T, h *harness, _ []intake.Handler, statuses *statusRecorder) statusCall {
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		statuses.issues[firstReleased] = childOfStatusRoot(firstReleased, "backlog", 6)
		grant := architect.grant(t)
		answer := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": grant, "issues": []string{firstReleased}}, nil)
		return statusCall{route: "release_children", issue: firstReleased, status: "todo", caller: "architect claim " + string(architect.token),
			sequence: 6, grant: grant, answer: answer}
	}},
	{"rerun_child", func(t *testing.T, h *harness, handlers []intake.Handler, statuses *statusRecorder) statusCall {
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		ownersBacklog(t, h, handlers, statuses, architect, statusChild)
		grant := architect.grant(t)
		answer := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": grant, "issue": statusChild}, nil)
		return statusCall{route: "rerun_child", issue: statusChild, status: "todo", caller: "architect claim " + string(architect.token),
			sequence: 5, grant: grant, answer: answer}
	}},
}

// setStatusCall is set_status of statusChild to backlog under grant, at the sequence 4 Dispatch
// shows it at, which the route writes for caller.
func setStatusCall(h *harness, grant, caller string) statusCall {
	answer := h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
		"grantId": grant, "issue": statusChild, "status": "backlog", "expectedSequence": 4,
	}, nil)
	return statusCall{route: "set_status", issue: statusChild, status: "backlog", caller: caller, sequence: 4, grant: grant, answer: answer}
}

// childOfStatusRoot is an issue under statusRoot that Dispatch shows at status and seq.
func childOfStatusRoot(key, status string, seq int64) dispatch.Issue {
	root := statusRoot
	return dispatch.Issue{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: status, Parent: &root, Rank: "C", LastSeq: seq}
}

// named is what the log line of c's write names: its route, issue, status, caller and sequence.
func (c statusCall) named() map[string]string {
	return map[string]string{"route": c.route, "issue": c.issue, "status": c.status, "caller": c.caller, "sequence": strconv.FormatInt(c.sequence, 10)}
}

// wantNamedBy holds line to the route, issue, status, caller and sequence of the call.
func (c statusCall) wantNamedBy(t *testing.T, line map[string]string) {
	t.Helper()
	wantLineNames(t, line, c.named())
}

// wantLineNames holds line to each attribute of want.
func wantLineNames(t *testing.T, line, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if line[key] != value {
			t.Errorf("the line's %s = %q, want %q: %v", key, line[key], value, line)
		}
	}
}

// oneStatusLine is the one line of the server's log whose message is msg; a log with no such line,
// or more than one, fails the test.
func oneStatusLine(t *testing.T, h *harness, msg string) map[string]string {
	t.Helper()
	lines := statusLines(t, h, msg)
	if len(lines) != 1 {
		t.Fatalf("the log holds %d lines %q, want one:\n%s", len(lines), msg, h.serverLog)
	}
	return lines[0]
}

// statusLines is every line of the server's log whose message is msg, each as its attributes by
// key (textLogAttributes).
func statusLines(t *testing.T, h *harness, msg string) []map[string]string {
	t.Helper()
	var found []map[string]string
	for line := range strings.Lines(h.serverLog.String()) {
		attributes, err := textLogAttributes(strings.TrimSuffix(line, "\n"))
		if err != nil {
			t.Fatalf("the log line %q is not in slog's text format: %v", line, err)
		}
		if attributes["msg"] == msg {
			found = append(found, attributes)
		}
	}
	return found
}

// textLogAttributes reads one line of slog's text format (slog.TextHandler, the harness's log) as
// its attributes by key: `key=value` pairs parted by a space, a value quoted as Go quotes a string
// where it holds a space, a quote, an equals sign or a character that does not print.
func textLogAttributes(line string) (map[string]string, error) {
	attributes := map[string]string{}
	for line != "" {
		key, rest, found := strings.Cut(line, "=")
		if !found || key == "" || strings.Contains(key, " ") {
			return nil, fmt.Errorf("%q is no key=value pair", line)
		}
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return nil, fmt.Errorf("the value of %s: %w", key, err)
			}
			if value, err = strconv.Unquote(quoted); err != nil {
				return nil, fmt.Errorf("the value of %s: %w", key, err)
			}
			rest = strings.TrimPrefix(rest[len(quoted):], " ")
		} else {
			value, rest, _ = strings.Cut(rest, " ")
		}
		attributes[key] = value
		line = rest
	}
	return attributes, nil
}
