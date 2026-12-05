package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The two lines a status write of a route leaves in the daemon's log, one for a write Dispatch
// took and one for a write that was not made (intake.StatusWriteLanded, StatusWriteNotLanded). The
// production check reads the first by its message, so each is held whole. A write the route
// queued leaves its line where its row's write ends (the daemon's outbox); a write the route
// refused before it queued it leaves the second here.
const (
	statusWrittenLine    = "api: a route wrote an issue status in Dispatch for its caller"
	statusNotWrittenLine = "api: a route did not write an issue status in Dispatch for its caller"
)

// statusCall is one call of a route that writes an issue's status in Dispatch for its caller, as
// it was made: the route, the issue and the status it writes, the caller and the sequence its log
// line and its queued row name, the grant it was made with and the daemon's answer.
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
// shows it at, which the route queues for caller.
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

// copyAhead is a test's seam (Options.StatusWriteRead) that has the daemon's copy of Dispatch's
// issues show key one event past the reading the route made of it, where the route reads it at
// seq and before its status call is applied: a comment or a person's move that the Dispatch
// consumer delivered between the two. *h is the harness the seam writes the copy of.
func copyAhead(h **harness, key, status string, seq int64) func(*Options) {
	return func(opts *Options) {
		opts.StatusWriteRead = func(ctx context.Context, _, issue string) {
			if issue != key {
				return
			}
			if err := store.Transact(ctx, (*h).store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testDispatchProject, Seq: seq + 1,
					Status: record.Carry(status)})
			}); err != nil {
				panic(fmt.Sprintf("write the copy of %s at %d: %v", key, seq+1, err))
			}
		}
	}
}

// Each status write that set_status, release_children or rerun_child queues names its call: the
// row carries the route, the caller and the sequence of the reading it is fenced on
// (record.StatusWrite.Call, Caller, ObservedSeq), which its log line names where its write ends in
// the outbox (the daemon's logCallWrite): the controller session that minted a controller grant,
// `operator` for one the operator's bearer minted, and the claim an architect's grant was minted
// for. The caller is built from who minted the grant, never from the grant's id, which is the
// bearer of its calls and is never logged (credential.Grant.ID). The route leaves no line of a
// write it did not make.
func TestStatusCallsQueueWritesNamingTheirCaller(t *testing.T) {
	for _, row := range statusRoutes {
		t.Run(row.name, func(t *testing.T) {
			h, handlers, statuses := statusHarness(t)
			call := row.call(t, h, handlers, statuses)
			if call.answer.Code != http.StatusOK {
				t.Fatalf("%s = %d %s, want 200", call.route, call.answer.Code, call.answer.Body)
			}
			queued := callRow(t, h, call.issue, call.route)
			if queued.Call != call.route || queued.Caller != call.caller || queued.ObservedSeq != call.sequence {
				t.Errorf("the queued row names call %q, caller %q and sequence %d, want %q, %q and %d", queued.Call, queued.Caller, queued.ObservedSeq,
					call.route, call.caller, call.sequence)
			}
			if len(statuses.writes) != 0 {
				t.Errorf("Dispatch took the writes %#v in the request, want none: the write is queued", statuses.writes)
			}
			if lines := statusLines(t, h, statusNotWrittenLine); len(lines) != 0 {
				t.Errorf("the log holds %d lines %q for a write that was queued, want none: %v", len(lines), statusNotWrittenLine, lines)
			}
			wantNoGrantID(t, h, call.grant)
		})
	}
}

// A status write of set_status, release_children or rerun_child that the route refuses because
// the daemon's copy of Dispatch shows its issue past the reading it was decided on leaves one line
// naming the route, the issue, the status, the sequence, the caller, the code and the error, and
// the route answers 409 ISSUE_CHANGED and queues nothing. The copy is moved past the reading
// between the route's read and its call (copyAhead), as the Dispatch consumer's delivery of a
// comment would; set_status's reading is the caller's, which Dispatch's read has passed already.
func TestRefusedStatusWritesRecordTheirCause(t *testing.T) {
	// ahead is the issue each row's copy is moved past and the reading it is moved past, for the
	// architect routes, which read the issue themselves; set_status's caller read statusChild at
	// 4, and Dispatch has an event past it before the route reads it.
	ahead := map[string]struct {
		issue, status string
		seq           int64
	}{"release_children": {firstReleased, "backlog", 6}, "rerun_child": {statusChild, "backlog", 5}}
	for _, row := range statusRoutes {
		t.Run(row.name, func(t *testing.T) {
			var h *harness
			var configure []func(*Options)
			if move, ok := ahead[row.name]; ok {
				configure = append(configure, copyAhead(&h, move.issue, move.status, move.seq))
			}
			h, handlers, statuses := statusHarness(t, configure...)
			if _, ok := ahead[row.name]; !ok {
				statuses.eventWithoutStatus(statusChild)
			}
			call := row.call(t, h, handlers, statuses)
			if text := refused(t, call.answer, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, call.issue) {
				t.Errorf("the ISSUE_CHANGED answer says %q, want it to name %s", text, call.issue)
			}
			line := oneStatusLine(t, h, statusNotWrittenLine)
			call.wantNamedBy(t, line)
			if line["code"] != "ISSUE_CHANGED" || !strings.Contains(line["error"], call.issue) {
				t.Errorf("the line of the refused write has code %q and error %q, want ISSUE_CHANGED and the refusal's text", line["code"], line["error"])
			}
			if rows := statusRows(t, h, call.issue); len(rows) != 0 {
				t.Errorf("the outbox holds the status rows %v of %s, want none", rows, call.issue)
			}
			wantNoGrantID(t, h, call.grant)
		})
	}
}

// wantNamedBy holds line to the route, issue, status, caller and sequence of the call.
func (c statusCall) wantNamedBy(t *testing.T, line map[string]string) {
	t.Helper()
	for key, want := range map[string]string{
		"route": c.route, "issue": c.issue, "status": c.status, "caller": c.caller, "sequence": strconv.FormatInt(c.sequence, 10),
	} {
		if line[key] != want {
			t.Errorf("the line's %s = %q, want %q: %v", key, line[key], want, line)
		}
	}
}

// wantNoGrantID holds the whole of the server's log to never naming grant, the id of the grant a
// call was made with, which is the bearer of every call made with it.
func wantNoGrantID(t *testing.T, h *harness, grant string) {
	t.Helper()
	if grant == "" {
		t.Fatal("the call names no grant id to look for")
	}
	if strings.Contains(h.serverLog.String(), grant) {
		t.Errorf("the log names the grant's id %q, the bearer of its calls:\n%s", grant, h.serverLog)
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
