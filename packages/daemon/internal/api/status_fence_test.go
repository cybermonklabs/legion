package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// fencedIssue is the issue the controller's fenced writes name: a child of statusRoot the record
// does not hold yet, which Dispatch shows todo at sequence 10.
const fencedIssue = "LEGION-213"

// fencedRow is one Dispatch the controller's set_status reads through: the fake, or the real
// client (dispatch.HTTPClient) against wireDispatch, which is what shows the wire.
type fencedRow struct {
	name string
	// serve builds the harness over its Dispatch, holding fencedIssue todo at sequence 10.
	serve func(t *testing.T) fencedDispatch
}

// fencedDispatch is a harness and the Dispatch it reads through, as the rows read it after the call.
type fencedDispatch struct {
	h *harness
	// move is a person's move of the issue to status, made after the controller's reading at
	// sequence 10 and before its set_status reaches the daemon.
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
		return fencedDispatch{h: h, move: statuses.moved,
			shows:  func(key string) dispatch.Issue { return statuses.issues[key] },
			writes: func() []statusWrite { return statuses.writes },
		}
	}},
	{"the wire", func(t *testing.T) fencedDispatch {
		wire := newWireDispatch(t, childOfStatusRoot(fencedIssue, "todo", 10))
		h, _, _ := statusHarnessOver(t, func(*statusRecorder) dispatch.Client { return wire.client() })
		return fencedDispatch{h: h, move: wire.moved, shows: wire.shows, sent: wire.sentSequences}
	}},
}

// noWrites holds d to taking no status write in the request: a status call queues its writes, and
// the outbox writes each at the sequence of its caller's reading (the daemon's callFence).
func (d fencedDispatch) noWrites(t *testing.T) {
	t.Helper()
	if d.writes != nil {
		if writes := d.writes(); len(writes) != 0 {
			t.Errorf("Dispatch took the writes %#v in the request, want none", writes)
		}
	}
	if d.sent != nil {
		if sent := d.sent(); len(sent) != 0 {
			t.Errorf("the request sent status writes at the sequences %v, want none", sent)
		}
	}
}

// The controller's set_status carries the sequence of the reading it decided on, and the daemon
// queues its write at that sequence: a person's icebox that lands between the controller's reading
// and its todo, which the route's own read of Dispatch brings into the daemon's copy, is kept, the
// route answers 409 ISSUE_CHANGED naming the issue and both sequences, and the record and the
// outbox take nothing. The wire row reads through the real client.
func TestAControllerStatusWriteOverAPersonsNewerMoveIsRefusedIssueChanged(t *testing.T) {
	for _, row := range fencedRows {
		t.Run(row.name, func(t *testing.T) {
			d := row.serve(t)
			grant := d.h.controllerSession()
			d.move(fencedIssue, "icebox")
			recorder := d.h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
				"grantId": grant, "issue": fencedIssue, "status": "todo", "expectedSequence": 10,
			}, nil)
			refusedSaying(t, recorder, http.StatusConflict, "ISSUE_CHANGED", intake.StatusCallChanged(intake.SetStatusCall, fencedIssue, 10, 11))
			if got := d.shows(fencedIssue); got.Status != "icebox" || got.LastSeq != 11 {
				t.Errorf("Dispatch shows %s %s at %d, want the person's icebox at 11 kept", fencedIssue, got.Status, got.LastSeq)
			}
			d.noWrites(t)
			if got := recordedChild(t, d.h, fencedIssue); got != nil {
				t.Errorf("the record of %s = %#v, want none, as before the refused call", fencedIssue, got)
			}
			if rows := outboxRows(t, d.h, fencedIssue); len(rows) != 0 {
				t.Errorf("the outbox rows of %s = %v, want none", fencedIssue, rows)
			}
		})
	}
}

// The same write with no move between the reading and the call is queued at the reading's
// sequence: its row names set_status and the sequence 10 the outbox writes it at, and nothing is
// written to Dispatch in the request.
func TestAControllerStatusWriteWithNoMoveBetweenIsQueuedAtItsReading(t *testing.T) {
	for _, row := range fencedRows {
		t.Run(row.name, func(t *testing.T) {
			d := row.serve(t)
			recorder := d.h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
				"grantId": d.h.controllerSession(), "issue": fencedIssue, "status": "todo", "expectedSequence": 10,
			}, nil)
			if recorder.Code != http.StatusOK {
				t.Fatalf("set_status = %d %s, want 200", recorder.Code, recorder.Body)
			}
			if queued := queuedWrite(t, d.h, recorder, fencedIssue, "todo"); queued.ObservedSeq != 10 || queued.Call != "set_status" {
				t.Errorf("the queued row = %+v, want set_status's write fenced at 10", queued)
			}
			d.noWrites(t)
		})
	}
}

// A set_status whose expectedSequence the daemon's copy of Dispatch shows overtaken, one below the
// issue's last_seq, is refused 409 ISSUE_CHANGED saying both sequences, and nothing is queued:
// Dispatch shows the issue as before the call, and the record and the outbox take nothing of it.
// One above the issue's last_seq is no reading the copy can hold past, so it is queued at that
// sequence, and Dispatch refuses the row's write (the daemon's callFence).
func TestASetStatusAtASequenceNotTheIssuesLastSeq(t *testing.T) {
	t.Run("a sequence below the issue's last_seq", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		shown := childOfStatusRoot(fencedIssue, "todo", 10)
		statuses.issues[fencedIssue] = shown
		recorder := h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
			"grantId": h.controllerSession(), "issue": fencedIssue, "status": "backlog", "expectedSequence": 7,
		}, nil)
		refusedSaying(t, recorder, http.StatusConflict, "ISSUE_CHANGED", intake.StatusCallChanged(intake.SetStatusCall, fencedIssue, 7, 10))
		if len(statuses.writes) != 0 {
			t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
		}
		if got := statuses.issues[fencedIssue]; !reflect.DeepEqual(got, shown) {
			t.Errorf("Dispatch shows %#v, want %#v as before the refused call", got, shown)
		}
		if got := recordedChild(t, h, fencedIssue); got != nil {
			t.Errorf("the record of %s = %#v, want none", fencedIssue, got)
		}
		if rows := outboxRows(t, h, fencedIssue); len(rows) != 0 {
			t.Errorf("the outbox rows of %s = %v, want none", fencedIssue, rows)
		}
	})
	t.Run("a sequence above the issue's last_seq", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		statuses.issues[fencedIssue] = childOfStatusRoot(fencedIssue, "todo", 10)
		recorder := h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
			"grantId": h.controllerSession(), "issue": fencedIssue, "status": "backlog", "expectedSequence": 12,
		}, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("set_status = %d %s, want 200", recorder.Code, recorder.Body)
		}
		if queued := queuedWrite(t, h, recorder, fencedIssue, "backlog"); queued.ObservedSeq != 12 {
			t.Errorf("the queued row = %+v, want it fenced at the caller's 12", queued)
		}
		if len(statuses.writes) != 0 {
			t.Errorf("Dispatch took the writes %#v in the request, want none", statuses.writes)
		}
	})
}

// A set_status that carries no sequence, or one below 1, is a request with a blank field, refused
// first as every blank field is: 400 MISSING_FIELD naming expectedSequence, before anything is
// read or queued. Go's int64 cannot tell an absent member from 0, and Dispatch takes a write with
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
				if rows := statusRows(t, h, statusChild); len(rows) != 0 {
					t.Errorf("the outbox holds the status rows %v of %s, want none", rows, statusChild)
				}
			})
		}
	}
}

// A status write an architect route would queue at a reading with no sequence, below 1, is
// refused 500 STATUS_WRITE_UNFENCED and nothing is queued: Dispatch takes a write with no
// expected_sequence as unfenced, and would write it over a person's move. Its one line names the
// route, the issue, the caller and the sequence it had. set_status refuses such a request before
// (TestASetStatusWithNoSequenceWritesNothing); release_children and rerun_child reach it with the
// reading their own Dispatch read answered, which here carries no sequence.
func TestAStatusWriteWithNoSequenceIsRefusedUnfenced(t *testing.T) {
	unfenced := func(t *testing.T, h *harness, statuses *statusRecorder, answer *httptest.ResponseRecorder, want statusCall) {
		t.Helper()
		refused(t, answer, http.StatusInternalServerError, "STATUS_WRITE_UNFENCED")
		if len(statuses.writes) != 0 {
			t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
		}
		line := oneStatusLine(t, h, statusNotWrittenLine)
		want.wantNamedBy(t, line)
		if line["code"] != "STATUS_WRITE_UNFENCED" {
			t.Errorf("the line of the refused write has code %q, want STATUS_WRITE_UNFENCED: %v", line["code"], line)
		}
		if rows := statusRows(t, h, want.issue); len(rows) != 0 {
			t.Errorf("the outbox holds the status rows %v of %s, want none", rows, want.issue)
		}
	}
	t.Run("release_children of a child Dispatch read at no sequence", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		statuses.issues[firstReleased] = childOfStatusRoot(firstReleased, "backlog", 0)
		statuses.readFails = map[string]error{firstReleased: errors.New("the detail read is down")}
		answer := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": architect.grant(t), "issues": []string{firstReleased}}, nil)
		unfenced(t, h, statuses, answer, statusCall{route: "release_children", issue: firstReleased, status: "todo", caller: "architect claim " + string(architect.token)})
		if got := recordedChild(t, h, firstReleased); got != nil {
			t.Errorf("the record of %s = %#v, want none: nothing was queued", firstReleased, got)
		}
	})
	t.Run("rerun_child of a child Dispatch read at no sequence", func(t *testing.T) {
		h, statuses, architect, before := rerunHarness(t)
		shown := statuses.issues[statusChild]
		shown.LastSeq = 0
		statuses.issues[statusChild] = shown
		statuses.readFails = map[string]error{statusChild: errors.New("the detail read is down")}
		answer := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
		unfenced(t, h, statuses, answer, statusCall{route: "rerun_child", issue: statusChild, status: "todo", caller: "architect claim " + string(architect.token)})
		if got := recordedChild(t, h, statusChild); got == nil || !reflect.DeepEqual(*got, before) {
			t.Errorf("the child's record = %#v, want it as before the rerun, %#v", got, before)
		}
	})
}

// The first and second children of the release rows, under statusRoot: Dispatch shows the first at
// sequence 6 and the second at 8.
const (
	firstReleased  = "LEGION-301"
	secondReleased = "LEGION-302"
)

// release_children queues each child at the sequence of its own reading in the request, the one
// it judged the child on. A change of the second child of a wave that the daemon's copy holds
// after the release read it, delivered between the read and the call (copyAhead), refuses the
// whole wave: the release answers 409 ISSUE_CHANGED naming that child, and queues nothing, the
// first child's todo included, so the architect's call of the same wave again finishes it. The
// same wave with no change queues both children at their own readings.
func TestReleaseChildrenOverAMoveAfterItsReadIsRefusedIssueChanged(t *testing.T) {
	t.Run("the second child changed, and nothing is queued", func(t *testing.T) {
		var h *harness
		h, _, statuses := statusHarness(t, copyAhead(&h, secondReleased, "icebox", 8))
		statuses.issues[firstReleased] = childOfStatusRoot(firstReleased, "backlog", 6)
		statuses.issues[secondReleased] = childOfStatusRoot(secondReleased, "backlog", 8)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{
			"grantId": architect.grant(t), "issues": []string{firstReleased, secondReleased},
		}, nil)
		refusedSaying(t, recorder, http.StatusConflict, "ISSUE_CHANGED", intake.StatusCallChanged(intake.ReleaseChildrenCall, secondReleased, 8, 9))
		for _, key := range []string{firstReleased, secondReleased} {
			if rows := statusRows(t, h, key); len(rows) != 0 {
				t.Errorf("the outbox holds the status rows %v of %s, want none: the wave is refused whole", rows, key)
			}
			if got := recordedChild(t, h, key); got != nil {
				t.Errorf("the record of %s = %#v, want none", key, got)
			}
		}
		if len(statuses.writes) != 0 {
			t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
		}
	})
	t.Run("with no change both children are queued at their own readings", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		statuses.issues[firstReleased] = childOfStatusRoot(firstReleased, "backlog", 6)
		statuses.issues[secondReleased] = childOfStatusRoot(secondReleased, "backlog", 8)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{
			"grantId": architect.grant(t), "issues": []string{firstReleased, secondReleased},
		}, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("release_children = %d %s, want 200", recorder.Code, recorder.Body)
		}
		for key, seq := range map[string]int64{firstReleased: 6, secondReleased: 8} {
			if row := callRow(t, h, key, "release_children"); row.Status != "todo" || row.ObservedSeq != seq {
				t.Errorf("the status row of %s = %+v, want release_children's todo fenced at %d", key, row, seq)
			}
		}
		if len(statuses.writes) != 0 {
			t.Errorf("Dispatch took the writes %#v, want none in the request", statuses.writes)
		}
	})
}

// callRow is the one status row the status call call queued of issue (record.StatusWrite.Call),
// among the rows the outbox holds of it: the workflow's own rows of its moves are not the call's.
func callRow(t *testing.T, h *harness, issue, call string) record.StatusWrite {
	t.Helper()
	var found []record.StatusWrite
	for _, row := range statusRows(t, h, issue) {
		if row.Call == call {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the outbox holds %d status rows of %s that %s queued (%+v), want one", len(found), issue, call, found)
	}
	return found[0]
}

// rerunHarness is statusHarness with statusChild out of the workflow by its owning architect's
// backlog, which the record took: Dispatch status backlog, at sequence 5. configure sets an option
// of the server, a test's seam among them. It answers the tree's architect and the child's record
// as it stands before the rerun.
func rerunHarness(t *testing.T, configure ...func(*Options)) (*harness, *statusRecorder, liveClaim, record.Issue) {
	t.Helper()
	h, handlers, statuses := statusHarness(t, configure...)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	ownersBacklog(t, h, handlers, statuses, architect, statusChild)
	return h, statuses, architect, *recordedChild(t, h, statusChild)
}

// rerun_child reads the child from Dispatch in its request. A person's icebox that Dispatch shows
// and the record has not taken yet stops the rerun: the reading shows another status than the
// record's, so the route answers 409 ISSUE_CHANGED naming both statuses and queues nothing. The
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
	if rows := statusRows(t, h, statusChild); len(rows) != 0 {
		t.Errorf("the outbox holds the status rows %v of %s, want none", rows, statusChild)
	}
}

// rerun_child queues its todo at the sequence of its own reading of the child, so a change the
// daemon's copy holds after that reading, delivered between the read and the call (copyAhead),
// refuses it: the route answers 409 ISSUE_CHANGED naming the child, and the record takes nothing.
func TestRerunChildOverAMoveAfterItsReadIsRefusedIssueChanged(t *testing.T) {
	var h *harness
	h, statuses, architect, before := rerunHarness(t, copyAhead(&h, statusChild, "backlog", 5))

	recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
	refusedSaying(t, recorder, http.StatusConflict, "ISSUE_CHANGED", intake.StatusCallChanged(intake.RerunChildCall, statusChild, 5, 6))
	if len(statuses.writes) != 0 {
		t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
	}
	if got := recordedChild(t, h, statusChild); got == nil || !reflect.DeepEqual(*got, before) || got.Generation != 1 {
		t.Errorf("the child's record = %#v, want it as before the rerun (generation 1), %#v", got, before)
	}
	if rows := statusRows(t, h, statusChild); len(rows) != 0 {
		t.Errorf("the outbox holds the status rows %v of %s, want none", rows, statusChild)
	}
}

// A comment on a stopped child, and a role-holder change, move its Dispatch sequence and no
// status event follows them, so the record's sequence stays at its last status event. The rerun
// fences on its own reading in the request, not on the record's sequence, so its todo is queued
// at the reading's sequence and the child's next run is counted. A fence on the record's sequence
// would be refused with no retry that clears it.
func TestRerunChildAfterACommentOnTheChildIsQueuedAtItsReading(t *testing.T) {
	h, statuses, architect, _ := rerunHarness(t)
	statuses.eventWithoutStatus(statusChild)
	statuses.eventWithoutStatus(statusChild)
	statuses.reads = nil

	recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("rerun_child = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if !slices.Contains(statuses.reads, "issue:"+statusChild) {
		t.Errorf("the rerun read %v from Dispatch, want its reading of the child in the request", statuses.reads)
	}
	if queued := queuedWrite(t, h, recorder, statusChild, "todo"); queued.ObservedSeq != 7 || queued.Call != "rerun_child" {
		t.Errorf("the queued row = %+v, want rerun_child's todo fenced at the reading's 7", queued)
	}
	if len(statuses.writes) != 0 {
		t.Errorf("Dispatch took the writes %#v, want none in the request", statuses.writes)
	}
	if got := recordedChild(t, h, statusChild); got == nil || got.Generation != 2 || got.Phase != phase.Planning {
		t.Errorf("the child's record = %#v, want its next run (generation 2) counted in planning", got)
	}
}

// wireDispatch is Dispatch's issue routes over HTTP, for the real client (dispatch.HTTPClient):
// GET /api/v2/issues/<KEY>?exclude=artifacts, the issue row read, answers the issue it holds, and
// PATCH /api/v1/issues/<KEY> answers 409 ISSUE_CHANGED where the body's expected_sequence is absent
// or is not the issue's last_seq, and otherwise the issue as the write left it, its sequence moved
// on by the write's one event. It keeps the expected_sequence each PATCH carried, -1 for one that
// carried none. It holds its state under its own lock, since its handler runs on the server's
// goroutines.
type wireDispatch struct {
	server *httptest.Server
	mu     sync.Mutex
	issues map[string]dispatch.Issue
	sent   []int64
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

// moved is a person's move of key to status: the one event it makes moves the sequence on by one.
func (d *wireDispatch) moved(key, status string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	issue := d.issues[key]
	issue.Status, issue.LastSeq = status, issue.LastSeq+1
	d.issues[key] = issue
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
