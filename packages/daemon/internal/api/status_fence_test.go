package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// fencedIssue is the issue the controller's fenced writes name: a child of statusRoot the record
// does not hold yet, which Dispatch shows todo at sequence 10.
const fencedIssue = "LEGION-213"

// fencedRow is one Dispatch the controller's set_status writes through: the fake, or the real
// client (dispatch.HTTPClient) against wireDispatch, which is what shows the sequence on the wire.
type fencedRow struct {
	name string
	// serve builds the harness over its Dispatch, holding fencedIssue todo at sequence 10.
	serve func(t *testing.T) fencedDispatch
}

// fencedDispatch is a harness and the Dispatch it writes through, as the rows read it after the call.
type fencedDispatch struct {
	h *harness
	// move is a person's move of the issue to status, made between the controller's reading at
	// sequence 10 and the write: the fake's lands as the write begins (statusRecorder.before), the
	// wire's as the PATCH arrives, before Dispatch's fence reads it (wireDispatch.before): both
	// after the route's own read of the issue, and before the write, which carries the reading the
	// controller made before it.
	move func(key, status string)
	// shows is the issue as Dispatch shows it now.
	shows func(key string) dispatch.Issue
	// sent is the expected_sequence each status write carried on the wire, -1 for one that carried
	// none; nil for the fake, which has no wire.
	sent func() []int64
	// writes is every status write the fake took; nil for the wire, whose writes sent reads.
	writes func() []statusWrite
}

var fencedRows = []fencedRow{
	{"the fake", func(t *testing.T) fencedDispatch {
		h, _, statuses := statusHarness(t)
		statuses.issues[fencedIssue] = childOfStatusRoot(fencedIssue, "todo", 10)
		return fencedDispatch{h: h,
			move: func(key, status string) {
				if statuses.before == nil {
					statuses.before = map[string]func(){}
				}
				statuses.before[key] = func() { statuses.moved(key, status) }
			},
			shows:  func(key string) dispatch.Issue { return statuses.issues[key] },
			writes: func() []statusWrite { return statuses.writes },
		}
	}},
	{"the wire", func(t *testing.T) fencedDispatch {
		wire := newWireDispatch(t, childOfStatusRoot(fencedIssue, "todo", 10))
		h, _, _ := statusHarnessOver(t, func(*statusRecorder) dispatch.Client { return wire.client() })
		return fencedDispatch{h: h, move: wire.movedAtWrite, shows: wire.shows, sent: wire.sentSequences}
	}},
}

// The controller's set_status carries the sequence of the reading it decided on, and the daemon
// writes at that sequence: a person's icebox that lands between the controller's reading and its
// todo is kept, the route answers 409 ISSUE_CHANGED naming the issue, and the record and the
// outbox take nothing. The wire row goes through the real client, so the sequence is the member
// Dispatch reads, expected_sequence.
func TestAControllerStatusWriteOverAPersonsNewerMoveIsRefusedIssueChanged(t *testing.T) {
	for _, row := range fencedRows {
		t.Run(row.name, func(t *testing.T) {
			d := row.serve(t)
			grant := d.h.controllerSession()
			d.move(fencedIssue, "icebox")
			recorder := d.h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
				"grantId": grant, "issue": fencedIssue, "status": "todo", "expectedSequence": 10,
			}, nil)
			if text := refused(t, recorder, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, fencedIssue) {
				t.Errorf("the ISSUE_CHANGED answer says %q, want it to name %s", text, fencedIssue)
			}
			if got := d.shows(fencedIssue); got.Status != "icebox" || got.LastSeq != 11 {
				t.Errorf("Dispatch shows %s %s at %d, want the person's icebox at 11 kept", fencedIssue, got.Status, got.LastSeq)
			}
			if d.writes != nil {
				if writes := d.writes(); len(writes) != 0 {
					t.Errorf("Dispatch took the writes %#v, want none", writes)
				}
			}
			if d.sent != nil {
				if sent := d.sent(); !slices.Equal(sent, []int64{10}) {
					t.Errorf("the status writes carried the sequences %v (-1 for none), want the one write at 10", sent)
				}
			}
			if got := recordedChild(t, d.h, fencedIssue); got != nil {
				t.Errorf("the record of %s = %#v, want none, as before the refused write", fencedIssue, got)
			}
			if rows := outboxRows(t, d.h, fencedIssue); len(rows) != 0 {
				t.Errorf("the outbox rows of %s = %v, want none", fencedIssue, rows)
			}
		})
	}
}

// The same write with no move between the reading and the write lands at the reading's sequence,
// and the record takes it in the request, at the sequence of the write's own event.
func TestAControllerStatusWriteWithNoMoveBetweenLands(t *testing.T) {
	for _, row := range fencedRows {
		t.Run(row.name, func(t *testing.T) {
			d := row.serve(t)
			recorder := d.h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
				"grantId": d.h.controllerSession(), "issue": fencedIssue, "status": "todo", "expectedSequence": 10,
			}, nil)
			if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
				t.Fatalf("set_status = %d %s, want 200 {}", recorder.Code, recorder.Body)
			}
			if got := d.shows(fencedIssue); got.Status != "todo" || got.LastSeq != 11 {
				t.Errorf("Dispatch shows %s %s at %d, want the todo written at 11", fencedIssue, got.Status, got.LastSeq)
			}
			if d.writes != nil {
				if writes := d.writes(); !reflect.DeepEqual(writes, []statusWrite{{issue: fencedIssue, status: "todo", seq: 10}}) {
					t.Errorf("Dispatch took the writes %#v, want the todo at 10", writes)
				}
			}
			if d.sent != nil {
				if sent := d.sent(); !slices.Equal(sent, []int64{10}) {
					t.Errorf("the status writes carried the sequences %v (-1 for none), want the one write at 10", sent)
				}
			}
			if got := recordedChild(t, d.h, fencedIssue); got == nil || got.LastDispatchSeq != 11 {
				t.Errorf("the record of %s = %#v, want it to take the write at its sequence 11", fencedIssue, got)
			}
		})
	}
}

// A set_status whose expectedSequence is not the issue's last_seq in Dispatch, one below it or one
// above it, is refused by the route's read of Dispatch, which shows the issue at another sequence,
// before any write: the route answers 409 ISSUE_CHANGED saying that the sequence is not the issue's
// last_seq, because the issue changed after the reading at it or it is no sequence of the issue,
// and nothing is written: Dispatch shows the issue as before the call, and the record and the
// outbox take nothing of it.
func TestASetStatusAtASequenceNotTheIssuesLastSeqIsRefusedIssueChanged(t *testing.T) {
	for _, row := range []struct {
		name     string
		sequence int64
		// says is the whole text of the refusal.
		says string
	}{
		{"a sequence below the issue's last_seq", 7,
			"The status write of LEGION-213 at sequence 7 did not land: 7 is not LEGION-213's last_seq in Dispatch, " +
				"because LEGION-213 changed after the reading at that sequence or 7 is not a sequence of LEGION-213. " +
				"Dispatch showed another sequence before the write, or refused the write, so nothing was written. " +
				"Read LEGION-213 again (dispatch api --path /api/v1/issues/LEGION-213), decide again, and call with its last_seq."},
		{"a sequence above the issue's last_seq", 12,
			"The status write of LEGION-213 at sequence 12 did not land: 12 is not LEGION-213's last_seq in Dispatch, " +
				"because LEGION-213 changed after the reading at that sequence or 12 is not a sequence of LEGION-213. " +
				"Dispatch showed another sequence before the write, or refused the write, so nothing was written. " +
				"Read LEGION-213 again (dispatch api --path /api/v1/issues/LEGION-213), decide again, and call with its last_seq."},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			shown := childOfStatusRoot(fencedIssue, "todo", 10)
			statuses.issues[fencedIssue] = shown
			recorder := h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
				"grantId": h.controllerSession(), "issue": fencedIssue, "status": "backlog", "expectedSequence": row.sequence,
			}, nil)
			refusedSaying(t, recorder, http.StatusConflict, "ISSUE_CHANGED", row.says)
			if len(statuses.writes) != 0 {
				t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
			}
			if got := statuses.issues[fencedIssue]; !reflect.DeepEqual(got, shown) {
				t.Errorf("Dispatch shows %#v, want %#v as before the refused write", got, shown)
			}
			if got := recordedChild(t, h, fencedIssue); got != nil {
				t.Errorf("the record of %s = %#v, want none", fencedIssue, got)
			}
			if rows := outboxRows(t, h, fencedIssue); len(rows) != 0 {
				t.Errorf("the outbox rows of %s = %v, want none", fencedIssue, rows)
			}
		})
	}
}

// A set_status that carries no sequence, or one below 1, is a request with a blank field, refused
// first as every blank field is: 400 MISSING_FIELD naming expectedSequence, before anything is
// read or written. Go's int64 cannot tell an absent member from 0, and Dispatch takes a write with
// no expected_sequence as unfenced, so neither may reach the write.
func TestASetStatusWithNoSequenceWritesNothing(t *testing.T) {
	for _, grant := range controllerGrantMints {
		for _, sequence := range []struct {
			name  string
			value any
		}{{"no sequence", nil}, {"sequence 0", 0}, {"sequence -3", -3}} {
			t.Run(grant.name+", "+sequence.name, func(t *testing.T) {
				h, _, statuses := statusHarness(t)
				body := map[string]any{"grantId": grant.mint(t, h), "issue": statusChild, "status": "backlog"}
				if sequence.value != nil {
					body["expectedSequence"] = sequence.value
				}
				statuses.reads = nil
				refusedSaying(t, h.request(http.MethodPost, "/legion/v1/issues/status", body, nil), http.StatusBadRequest, "MISSING_FIELD",
					"expectedSequence is required")
				if len(statuses.reads) != 0 || len(statuses.writes) != 0 {
					t.Errorf("the refused request read %v and wrote %#v in Dispatch, want nothing", statuses.reads, statuses.writes)
				}
			})
		}
	}
}

// The one status writer of the routes (setDispatchStatus) writes only at the sequence of a reading.
// A reading at no sequence, below 1, is refused 500 STATUS_WRITE_UNFENCED and nothing is written:
// Dispatch takes a write with no expected_sequence as unfenced, and would write it over a person's
// move. Its one line names the route, the issue, the caller and the sequence it had. set_status
// refuses such a request before the writer (TestASetStatusWithNoSequenceWritesNothing), so the
// writer is called directly for it and for rerun_child; set_child_todo reaches the writer with
// the reading its own Dispatch read answered, which here carries no sequence.
func TestAStatusWriteWithNoSequenceIsRefusedUnfenced(t *testing.T) {
	// unfenced holds the answer, Dispatch and the log to a write the writer refused unfenced.
	unfenced := func(t *testing.T, h *harness, statuses *statusRecorder, answer *httptest.ResponseRecorder, want statusCall, shown dispatch.Issue) {
		t.Helper()
		refused(t, answer, http.StatusInternalServerError, "STATUS_WRITE_UNFENCED")
		if len(statuses.writes) != 0 {
			t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
		}
		if got := statuses.issues[want.issue]; !reflect.DeepEqual(got, shown) {
			t.Errorf("Dispatch shows %#v, want %#v as before the refused write", got, shown)
		}
		line := oneStatusLine(t, h, statusNotWrittenLine)
		want.wantNamedBy(t, line)
		if line["code"] != "STATUS_WRITE_UNFENCED" {
			t.Errorf("the line of the refused write has code %q, want STATUS_WRITE_UNFENCED: %v", line["code"], line)
		}
		if lines := statusLines(t, h, statusWrittenLine); len(lines) != 0 {
			t.Errorf("the log holds %d lines %q for a write that was refused, want none: %v", len(lines), statusWrittenLine, lines)
		}
	}
	for _, row := range []struct {
		name     string
		route    statusWriteRoute
		grant    credential.Grant
		asker    claim.Role
		sequence int64
		want     statusCall
	}{
		{name: "set_status's write at sequence 0", route: setStatusRoute, grant: credential.Grant{Controller: true, Session: controllerSession}, asker: claim.RoleController,
			want: statusCall{route: "set_status", issue: statusChild, status: "backlog", caller: "controller session " + controllerSession}},
		{name: "rerun_child's write at sequence -2", route: rerunChildRoute, grant: credential.Grant{Role: claim.RoleArchitect, Claim: "architect-token"}, asker: claim.RoleArchitect,
			sequence: -2, want: statusCall{route: "rerun_child", issue: statusChild, status: "todo", caller: "architect claim architect-token", sequence: -2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			s := &server{log: slog.New(slog.NewTextHandler(h.serverLog, nil)), dispatch: statuses, stopping: context.Background()}
			shown := statuses.issues[row.want.issue]
			answer := httptest.NewRecorder()
			reading := dispatch.Issue{Key: row.want.issue, Status: shown.Status, LastSeq: row.sequence}
			if _, ok := s.setDispatchStatus(answer, httptest.NewRequest(http.MethodPost, "/", nil), row.route, callerOf(row.grant), reading, row.want.status, row.asker, ""); ok {
				t.Fatalf("the writer took the write at sequence %d, want it refused", row.sequence)
			}
			unfenced(t, h, statuses, answer, row.want, shown)
		})
	}
	t.Run("set_child_todo of a child Dispatch read at no sequence", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		shown := childOfStatusRoot(todoChild, "backlog", 0)
		statuses.issues[todoChild] = shown
		answer := h.request(http.MethodPost, "/legion/v1/children/todo", map[string]any{"grantId": architect.grant(t), "issue": todoChild}, nil)
		unfenced(t, h, statuses, answer, statusCall{route: "set_child_todo", issue: todoChild, status: "todo", caller: "architect claim " + string(architect.token)}, shown)
		if got := recordedChild(t, h, todoChild); got != nil {
			t.Errorf("the record of %s = %#v, want none: nothing was written", todoChild, got)
		}
	})
}

// todoChild is a backlog child of statusRoot that set_child_todo sets todo.
const todoChild = "LEGION-301"

// set_child_todo writes the child at the sequence of its own reading in the request, the one it
// judged the child on. A person's icebox that lands on the child after the request read it is
// kept: the call answers 409 ISSUE_CHANGED naming the child, and the record takes nothing from the
// refused write.
func TestSetChildTodoOverAMoveAfterItsReadIsRefusedIssueChanged(t *testing.T) {
	h, _, statuses := statusHarness(t)
	statuses.issues[todoChild] = childOfStatusRoot(todoChild, "backlog", 6)
	statuses.before = map[string]func(){todoChild: func() { statuses.moved(todoChild, "icebox") }}
	recorder := h.request(http.MethodPost, "/legion/v1/children/todo", map[string]any{
		"grantId": newLiveClaim(t, h, statusRoot, claim.RoleArchitect).grant(t), "issue": todoChild,
	}, nil)
	if text := refused(t, recorder, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, todoChild) {
		t.Fatalf("the ISSUE_CHANGED answer says %q, want it to name %s, whose write was refused", text, todoChild)
	}
	if got := statuses.issues[todoChild]; got.Status != "icebox" {
		t.Errorf("Dispatch shows %s %s, want the person's icebox kept", todoChild, got.Status)
	}
	if len(statuses.writes) != 0 {
		t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
	}
	if got := recordedChild(t, h, todoChild); got != nil {
		t.Errorf("the record of %s = %#v, want none: the record takes nothing from a refused write", todoChild, got)
	}
}

// rerunHarness is statusHarness with statusChild out of the workflow by a person's backlog, which
// the record took: phase done, Dispatch status backlog, at sequence 5. It answers the tree's
// architect and the child's record as it stands before the rerun.
func rerunHarness(t *testing.T) (*harness, *statusRecorder, liveClaim, record.Issue) {
	t.Helper()
	h, handlers, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	personsBacklog(t, h, handlers, statuses, statusChild)
	return h, statuses, architect, *recordedChild(t, h, statusChild)
}

// rerun_child reads the child from Dispatch in its request. A person's icebox that Dispatch shows
// and the record has not taken yet stops the rerun: the reading shows another status than the
// record's, so the route answers 409 ISSUE_CHANGED naming both statuses and writes nothing. The
// answer sends the architect to the child in Dispatch (dispatch read), and not to read_record,
// which withholds the record's Dispatch status.
func TestRerunChildOverAMoveTheRecordHasNotTakenIsRefusedIssueChanged(t *testing.T) {
	h, statuses, architect, before := rerunHarness(t)
	statuses.moved(statusChild, "icebox")

	recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
	text := refused(t, recorder, http.StatusConflict, "ISSUE_CHANGED")
	if !strings.Contains(text, statusChild) || !strings.Contains(text, "backlog") || !strings.Contains(text, "icebox") {
		t.Errorf("the ISSUE_CHANGED answer says %q, want it to name %s, the record's backlog and Dispatch's icebox", text, statusChild)
	}
	if !strings.Contains(text, "dispatch read --issue "+statusChild) || strings.Contains(text, "read_record") {
		t.Errorf("the ISSUE_CHANGED answer says %q, want it to send the architect to dispatch read --issue %s and never to read_record", text, statusChild)
	}
	if len(statuses.writes) != 0 {
		t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
	}
	if got := statuses.issues[statusChild]; got.Status != "icebox" || got.LastSeq != 6 {
		t.Errorf("Dispatch shows %s %s at %d, want the person's icebox at 6", statusChild, got.Status, got.LastSeq)
	}
	if got := recordedChild(t, h, statusChild); got == nil || !reflect.DeepEqual(*got, before) {
		t.Errorf("the child's record = %#v, want it as before the rerun, %#v", got, before)
	}
}

// rerun_child writes at the sequence of its own reading of the child, so a person's icebox that
// lands after that reading is kept: Dispatch refuses the write, the route answers 409 ISSUE_CHANGED
// naming the child, and the record takes nothing from the refused write.
func TestRerunChildOverAMoveAfterItsReadIsRefusedIssueChanged(t *testing.T) {
	h, statuses, architect, before := rerunHarness(t)
	statuses.before = map[string]func(){statusChild: func() { statuses.moved(statusChild, "icebox") }}

	recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
	if text := refused(t, recorder, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, statusChild) {
		t.Errorf("the ISSUE_CHANGED answer says %q, want it to name %s", text, statusChild)
	}
	if got := statuses.issues[statusChild]; got.Status != "icebox" || got.LastSeq != 6 {
		t.Errorf("Dispatch shows %s %s at %d, want the person's icebox at 6 kept", statusChild, got.Status, got.LastSeq)
	}
	if len(statuses.writes) != 0 {
		t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
	}
	if got := recordedChild(t, h, statusChild); got == nil || !reflect.DeepEqual(*got, before) || got.Generation != 1 || got.Phase != phase.Done || got.LastDispatchSeq != 5 {
		t.Errorf("the child's record = %#v, want it as before the rerun (generation 1, phase done, at 5), %#v", got, before)
	}
}

// A comment on a done child, and a role-holder change, move its Dispatch sequence and no status
// event follows them, so the record's sequence stays at its last status event. The rerun fences on
// its own reading in the request, not on the record's sequence, so it lands at the reading's
// sequence and starts the child's next run. A fence on the record's sequence would refuse it with
// no retry that clears it.
func TestRerunChildAfterACommentOnTheChildLands(t *testing.T) {
	h, statuses, architect, _ := rerunHarness(t)
	statuses.eventWithoutStatus(statusChild)
	statuses.eventWithoutStatus(statusChild)
	statuses.reads = nil

	recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
	if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("rerun_child = %d %s, want 200 {}", recorder.Code, recorder.Body)
	}
	if want := []string{"issue:" + statusChild}; !slices.Equal(statuses.reads, want) {
		t.Errorf("the rerun read %v from Dispatch, want its one reading of the child in the request, %v", statuses.reads, want)
	}
	if want := []statusWrite{{issue: statusChild, status: "todo", seq: 7}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Errorf("Dispatch took the writes %#v, want %#v", statuses.writes, want)
	}
	if got := recordedChild(t, h, statusChild); got == nil || got.Generation != 2 || got.Phase != phase.Planning || got.LastDispatchSeq != 8 {
		t.Errorf("the child's record = %#v, want its next run (generation 2) planning, at its write's sequence 8", got)
	}
}

// wireDispatch is Dispatch's issue routes over HTTP, for the real client (dispatch.HTTPClient), which
// a fake's SetStatusAt cannot show: GET /api/v2/issues/<KEY>?exclude=artifacts, the issue row read,
// answers the issue it holds, and PATCH /api/v1/issues/<KEY> answers 409 ISSUE_CHANGED where the
// body's expected_sequence is absent or is not the issue's last_seq, and otherwise the issue as the
// write left it, its sequence moved on by the write's one event. Every PATCH answer names the
// request's Idempotency-Key back, as Dispatch's keyed layer does. It keeps the expected_sequence each
// PATCH carried, -1 for one that carried none, and runs before's move of an issue as a PATCH of it
// arrives, before its fence. It holds its state under its own lock, since its handler runs on the
// server's goroutines.
type wireDispatch struct {
	server *httptest.Server
	mu     sync.Mutex
	issues map[string]dispatch.Issue
	sent   []int64
	before map[string]string
}

func newWireDispatch(t *testing.T, issues ...dispatch.Issue) *wireDispatch {
	t.Helper()
	d := &wireDispatch{issues: map[string]dispatch.Issue{}}
	for _, issue := range issues {
		d.issues[issue.Key] = issue
	}
	d.server = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.server.Close)
	return d
}

func (d *wireDispatch) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	route := "/api/v1/issues/"
	if r.Method == http.MethodGet {
		route = "/api/v2/issues/"
	}
	key, found := strings.CutPrefix(r.URL.Path, route)
	issue, known := d.issues[key]
	if !found || !known || (r.Method == http.MethodGet && r.URL.RawQuery != "exclude=artifacts") {
		wireAnswer(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "error": "issue not found"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		wireAnswer(w, http.StatusOK, wireIssue(issue))
	case http.MethodPatch:
		if idempotency := r.Header.Get(dispatch.IdempotencyKeyHeader); idempotency != "" {
			w.Header().Set(dispatch.IdempotencyKeyHeader, idempotency)
		}
		if status, ok := d.before[key]; ok {
			delete(d.before, key)
			issue.Status, issue.LastSeq = status, issue.LastSeq+1
			d.issues[key] = issue
		}
		body, err := io.ReadAll(r.Body)
		var write struct {
			Status           string `json:"status"`
			ExpectedSequence *int64 `json:"expected_sequence"`
		}
		if err == nil {
			err = json.Unmarshal(body, &write)
		}
		if err != nil {
			wireAnswer(w, http.StatusBadRequest, map[string]any{"code": "INVALID_JSON", "error": err.Error()})
			return
		}
		sequence := int64(-1)
		if write.ExpectedSequence != nil {
			sequence = *write.ExpectedSequence
		}
		d.sent = append(d.sent, sequence)
		if write.ExpectedSequence == nil || *write.ExpectedSequence != issue.LastSeq {
			wireAnswer(w, http.StatusConflict, map[string]any{"code": "ISSUE_CHANGED", "error": "the issue changed since the sequence you read"})
			return
		}
		issue.Status, issue.LastSeq = write.Status, issue.LastSeq+1
		d.issues[key] = issue
		wireAnswer(w, http.StatusOK, wireIssue(issue))
	default:
		wireAnswer(w, http.StatusMethodNotAllowed, map[string]any{"code": "METHOD_NOT_ALLOWED", "error": r.Method})
	}
}

// wireIssue is issue as Dispatch's issue routes serve it (internal/dispatch's issueResponse).
func wireIssue(issue dispatch.Issue) map[string]any {
	project, _, _ := strings.Cut(issue.Key, "-")
	return map[string]any{"key": issue.Key, "project": project, "title": issue.Title, "status": issue.Status, "parent": issue.Parent,
		"rank": issue.Rank, "labels": issue.Labels, "last_seq": issue.LastSeq, "resolved_repo": issue.ResolvedRepo, "blocked_by": issue.BlockedBy}
}

func wireAnswer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// client is the daemon's Dispatch client against this Dispatch.
func (d *wireDispatch) client() *dispatch.HTTPClient {
	return dispatch.New(d.server.URL, nil)
}

// movedAtWrite is a person's move of key to status that lands as the next PATCH of key arrives,
// before Dispatch's fence reads the issue: a move after the route's read and before its write.
func (d *wireDispatch) movedAtWrite(key, status string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.before == nil {
		d.before = map[string]string{}
	}
	d.before[key] = status
}

// shows is key as this Dispatch holds it now.
func (d *wireDispatch) shows(key string) dispatch.Issue {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.issues[key]
}

// sentSequences is the expected_sequence of each PATCH this Dispatch took, in order, as the body
// carried it: -1 for a body that carried none.
func (d *wireDispatch) sentSequences() []int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]int64{}, d.sent...)
}
