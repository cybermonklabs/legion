package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

const (
	statusWrittenLine    = "api: a route wrote an issue status in Dispatch for its caller"
	statusNotWrittenLine = "api: a route did not write an issue status in Dispatch for its caller"
)

type statusCall struct {
	route, issue, status, caller string
	sequence                     int64
	grant                        string
	answer                       *httptest.ResponseRecorder
}

type statusCaller func(t *testing.T, h *harness, handlers []intake.Handler, statuses *statusRecorder) statusCall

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

func setStatusCall(h *harness, grant, caller string) statusCall {
	answer := h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
		"grantId": grant, "issue": statusChild, "status": "backlog", "expectedSequence": 4,
	}, nil)
	return statusCall{route: "set_status", issue: statusChild, status: "backlog", caller: caller, sequence: 4, grant: grant, answer: answer}
}

func childOfStatusRoot(key, status string, seq int64) dispatch.Issue {
	root := statusRoot
	return dispatch.Issue{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: status, Parent: &root, Rank: "C", LastSeq: seq}
}

func (c statusCall) named() map[string]string {
	return map[string]string{"route": c.route, "issue": c.issue, "status": c.status, "caller": c.caller, "sequence": strconv.FormatInt(c.sequence, 10)}
}

func (c statusCall) wantNamedBy(t *testing.T, line map[string]string) {
	t.Helper()
	wantLineNames(t, line, c.named())
}

func wantLineNames(t *testing.T, line, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if line[key] != value {
			t.Errorf("the line's %s = %q, want %q: %v", key, line[key], value, line)
		}
	}
}

func oneStatusLine(t *testing.T, h *harness, msg string) map[string]string {
	t.Helper()
	lines := statusLines(t, h, msg)
	if len(lines) != 1 {
		t.Fatalf("the log holds %d lines %q, want one:\n%s", len(lines), msg, h.serverLog)
	}
	return lines[0]
}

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
