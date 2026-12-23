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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
// writer is called directly for it and for rerun_child; release_children reaches the writer with
// the reading its own Dispatch read answered, which here carries no sequence.
func TestAStatusWriteWithNoSequenceIsRefusedUnfenced(t *testing.T) {
	t.Parallel()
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
	t.Run("release_children of a child Dispatch read at no sequence", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		shown := childOfStatusRoot(firstReleased, "backlog", 0)
		statuses.issues[firstReleased] = shown
		answer := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": architect.grant(t), "issues": []string{firstReleased}}, nil)
		unfenced(t, h, statuses, answer, statusCall{route: "release_children", issue: firstReleased, status: "todo", caller: "architect claim " + string(architect.token)}, shown)
		if got := recordedChild(t, h, firstReleased); got != nil {
			t.Errorf("the record of %s = %#v, want none: nothing was written", firstReleased, got)
		}
	})
}

// The first and second children of the release rows, under statusRoot: Dispatch shows the first at
// sequence 6 and the second at 8.
const (
	firstReleased  = "LEGION-301"
	secondReleased = "LEGION-302"
)

// release_children writes each child at the sequence of its own reading in the request, the one it
// judged the child on. A person's icebox that lands on the second child of a wave after the release
// read it is kept: the release answers 409 ISSUE_CHANGED naming that child and the child written
// before it, and what the request did before the refused write stands, which the architect's call
// of the same wave again finishes: the first child's write, the record of a child that was already
// todo, and an adoption. The record takes nothing from the refused write. The same wave with no
// move writes both children at their own readings.
func TestReleaseChildrenOverAMoveAfterItsReadIsRefusedIssueChanged(t *testing.T) {
	t.Parallel()
	// refusedSecond releases the wave of the two children, whose second a person moves to icebox
	// as its write begins, and holds the release to the refusal of that write, answering its text.
	refusedSecond := func(t *testing.T, h *harness, statuses *statusRecorder, architect liveClaim) string {
		t.Helper()
		statuses.before = map[string]func(){secondReleased: func() { statuses.moved(secondReleased, "icebox") }}
		recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{
			"grantId": architect.grant(t), "issues": []string{firstReleased, secondReleased},
		}, nil)
		text := refused(t, recorder, http.StatusConflict, "ISSUE_CHANGED")
		if !strings.Contains(text, secondReleased) {
			t.Fatalf("the ISSUE_CHANGED answer says %q, want it to name %s, whose write was refused", text, secondReleased)
		}
		if got := statuses.issues[secondReleased]; got.Status != "icebox" || got.LastSeq != 9 {
			t.Errorf("Dispatch shows %s %s at %d, want the person's icebox at 9 kept", secondReleased, got.Status, got.LastSeq)
		}
		if got := recordedChild(t, h, secondReleased); got != nil {
			t.Errorf("the record of %s = %#v, want none: the record takes nothing from a refused write", secondReleased, got)
		}
		return text
	}

	t.Run("the second child's write is refused and the first's stands", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		statuses.issues[firstReleased] = childOfStatusRoot(firstReleased, "backlog", 6)
		statuses.issues[secondReleased] = childOfStatusRoot(secondReleased, "backlog", 8)
		if text := refusedSecond(t, h, statuses, newLiveClaim(t, h, statusRoot, claim.RoleArchitect)); !strings.Contains(text, firstReleased) {
			t.Errorf("the ISSUE_CHANGED answer says %q, want it to name %s, the child the request wrote before the refused write", text, firstReleased)
		}
		if got := statuses.issues[firstReleased]; got.Status != "todo" || got.LastSeq != 7 {
			t.Errorf("Dispatch shows %s %s at %d, want the release's todo written at 7 standing", firstReleased, got.Status, got.LastSeq)
		}
		if want := []statusWrite{{issue: firstReleased, status: "todo", seq: 6}}; !reflect.DeepEqual(statuses.writes, want) {
			t.Errorf("Dispatch took the writes %#v, want only %#v", statuses.writes, want)
		}
	})

	t.Run("the record of a child already todo stands", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		statuses.issues[firstReleased] = childOfStatusRoot(firstReleased, "todo", 6)
		under := childOfStatusRoot(secondReleased, "backlog", 8)
		parent := firstReleased
		under.Parent = &parent
		statuses.issues[secondReleased] = under
		refusedSecond(t, h, statuses, newLiveClaim(t, h, statusRoot, claim.RoleArchitect))
		if got := recordedChild(t, h, firstReleased); got == nil || got.Tree != statusRoot {
			t.Errorf("the record of %s = %#v, want it recorded in %s's tree by the release before the refused write", firstReleased, got, statusRoot)
		}
		if len(statuses.writes) != 0 {
			t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
		}
	})

	t.Run("an adoption stands", func(t *testing.T) {
		h, handlers, statuses := statusHarness(t)
		queuedRoot(t, h, handlers, firstReleased)
		adopted := childOfStatusRoot(firstReleased, "todo", 2)
		adopted.HandedOver, adopted.Labels = true, []string{"legion"}
		statuses.issues[firstReleased] = adopted
		statuses.issues[secondReleased] = childOfStatusRoot(secondReleased, "backlog", 8)
		refusedSecond(t, h, statuses, newLiveClaim(t, h, statusRoot, claim.RoleArchitect))
		if got := recordedChild(t, h, firstReleased); got == nil || got.Tree != statusRoot {
			t.Errorf("the record of %s = %#v, want it adopted into %s's tree by the release before the refused write", firstReleased, got, statusRoot)
		}
		if len(statuses.writes) != 0 {
			t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
		}
	})

	t.Run("with no move both children are written at their own readings", func(t *testing.T) {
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
		want := []statusWrite{{issue: firstReleased, status: "todo", seq: 6}, {issue: secondReleased, status: "todo", seq: 8}}
		if !reflect.DeepEqual(statuses.writes, want) {
			t.Errorf("Dispatch took the writes %#v, want %#v", statuses.writes, want)
		}
	})
}

// A release that wrote its first child before a held row refuses its second child still discloses
// the first write in its 409. Only the second child has no status request or new intent: the
// daemon fences its earlier writer without changing its row or asker. The same-wave retry guidance
// and the accounting of earlier writes are shared with Dispatch's sequence refusal.
func TestReleaseChildrenDisclosesAnEarlierWriteWhenAHeldChildRefusesTheWave(t *testing.T) {
	t.Parallel()
	h, statuses := releaseHarness(t, true)
	statuses.issues[firstReleased] = childOfStatusRoot(firstReleased, "backlog", 6)
	statuses.issues[secondReleased] = childOfStatusRoot(secondReleased, "backlog", 8)
	standing := record.OwnWriteAsker{Issue: secondReleased, ReadingSeq: 8, Status: "icebox", Requester: record.RequesterPerson,
		Person: "operator", Operation: "legion:set_status:" + secondReleased}
	standingAsker(t, h, standing)
	before := askerRowsWhole(t, h, secondReleased)
	architect := newLiveClaim(t, h, releaseRoot, claim.RoleArchitect)
	recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{
		"grantId": architect.grant(t), "issues": []string{firstReleased, secondReleased},
	}, nil)
	text := refused(t, recorder, http.StatusConflict, "ISSUE_CHANGED")
	if !strings.Contains(text, "wrote "+firstReleased+" todo") || !strings.Contains(text, "those writes stand") {
		t.Errorf("the refusal says %q, want it to disclose %s's earlier successful write and that it stands", text, firstReleased)
	}
	if !strings.Contains(text, "holds "+secondReleased) || !strings.Contains(text, "for "+secondReleased+" at that reading") {
		t.Errorf("the refusal says %q, want the held reading and no-status-request/no-new-intent statement scoped to %s", text, secondReleased)
	}
	if strings.Contains(text, secondReleased+" changed in Dispatch") {
		t.Errorf("the refusal says %q, but the daemon's held row, not a change in Dispatch, refused %s", text, secondReleased)
	}
	if !strings.Contains(text, "release_children again") || !strings.Contains(text, "same wave") {
		t.Errorf("the refusal says %q, want the release's same-wave retry guidance", text)
	}
	if want := []statusWrite{{issue: firstReleased, status: "todo", seq: 6}}; !slices.Equal(statuses.writes, want) || len(statuses.statusKeys) != 1 {
		t.Fatalf("Dispatch took the writes %+v under keys %q, want only %s's status request", statuses.writes, statuses.statusKeys, firstReleased)
	}
	if got := statuses.issues[firstReleased]; got.Status != "todo" || got.LastSeq != 7 {
		t.Errorf("Dispatch shows %s as %+v, want the first child's successful todo standing at 7", firstReleased, got)
	}
	if got := statuses.issues[secondReleased]; got.Status != "backlog" {
		t.Errorf("Dispatch shows %s as %+v, want its status left at backlog: no status was written to it", secondReleased, got)
	}
	if after := askerRowsWhole(t, h, secondReleased); !slices.Equal(after, before) {
		t.Errorf("the second child's rows after the refusal = %q, want its original asker and operation, %q", after, before)
	}
	if want := []string{"PostMessage " + secondReleased}; !slices.Equal(statuses.taken, want) {
		t.Errorf("Dispatch's other writes = %q, want only the second child's held-write fence, %q", statuses.taken, want)
	}
	if got := recordedChild(t, h, secondReleased); got != nil {
		t.Errorf("the refused child's record = %+v, want none", got)
	}
	var requests int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from defects where issue = $1 and kind = 'request'`, secondReleased).Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Errorf("the refused child has %d request rows, want none", requests)
	}
}

// queuedRoot has key queue in admission as a root of its own, as a labelled issue does before a
// person makes it a child of a live tree: the harness's live tree and another tree's issue at work
// hold both of admission's slots, so key waits in the line, never started, which is what the
// release adopts (adoptReleasedChildren, as newAdoptionHarness sets it up).
func queuedRoot(t *testing.T, h *harness, handlers []intake.Handler, key string) {
	t.Helper()
	h.recordIssue(record.Issue{Key: adoptionFiller, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptionFiller, Project: testDispatchProject,
		Title: adoptionFiller, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "0"})
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: adoptionFiller, Index: 9, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
	}); err != nil {
		t.Fatalf("seed the slot of %s: %v", adoptionFiller, err)
	}
	h.openTree(t, testDispatchProject, adoptionFiller)
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", "queued-"+key, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets",
		Seq: 1, Type: "issue.updated", Status: "todo", Title: key, Rank: "C", HandedOver: true}, handlers...); err != nil {
		t.Fatalf("apply %s's todo as a root of its own: %v", key, err)
	}
	settleOwedPasses(t, h.store.Pool(), handlers...)
	if got := recordedChild(t, h, key); got == nil || got.Tree != key || got.Phase != phase.Admitted {
		t.Fatalf("%s = %#v, want it queued in admission as a root of its own, admitted and never started", key, got)
	}
}

// rerunHarness is statusHarness with statusChild out of the workflow by its owning architect's
// backlog, which the record took: phase done, Dispatch status backlog, at sequence 5. It answers
// the tree's architect and the child's record as it stands before the rerun.
func rerunHarness(t *testing.T) (*harness, *statusRecorder, liveClaim, record.Issue) {
	t.Helper()
	h, handlers, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	ownersBacklog(t, h, handlers, statuses, architect, statusChild)
	return h, statuses, architect, *recordedChild(t, h, statusChild)
}

// rerun_child reads the child from Dispatch in its request. A person's icebox that Dispatch shows
// and the record has not taken yet stops the rerun: the reading shows another status than the
// record's, so the route answers 409 ISSUE_CHANGED naming both statuses and writes nothing. The
// answer sends the architect to the child in Dispatch (dispatch read), and not to read_record,
// which withholds the record's Dispatch status.
func TestRerunChildOverAMoveTheRecordHasNotTakenIsRefusedIssueChanged(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	return dispatch.New(d.server.URL, DaemonAPIVersion(), nil)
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
