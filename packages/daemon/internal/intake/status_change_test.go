package intake

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const dispatchEventsDir = "testdata/dispatch-events"

const (
	capturedParentArchitect  = "01a1b4c8-6677-7524-b42e-6cff930d6286"
	capturedController       = "01a1bcac-dd96-74fc-9a20-4fc75e8968ca"
	capturedLaterController  = "01a1de41-6350-7124-a481-cdf23be15a2b"
	capturedOtherArchitect   = "01a1db45-7f94-7519-998f-4556d50e219a"
	capturedDaemonOfTheIssue = "legion-daemon:ACME"
)

func readDispatchEvents(t *testing.T, name string) []json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dispatchEventsDir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var events []json.RawMessage
	if err := json.Unmarshal(data, &events); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return events
}

func TestStatusChangeOfReadsTheEventsDispatchWrites(t *testing.T) {
	t.Parallel()
	session := func(id string) dispatch.Actor { return dispatch.Actor{Kind: "session", ID: id} }
	type read struct {
		typ     string
		changed bool
		actor   dispatch.Actor
		daemon  bool
	}
	for _, log := range []struct {
		file  string
		first int64
		want  []read
	}{
		{file: "acme-3021-after-11.json", first: 12, want: []read{
			{"message.created", false, session(capturedParentArchitect), false},
			{"issue.closed", true, session(capturedParentArchitect), false},
			{"issue.updated", true, session(capturedDaemonOfTheIssue), true},
			{"comment.created", false, session(capturedParentArchitect), false},
			{"message.created", false, session(capturedController), false},
			{"issue.closed", true, session(capturedController), false},
		}},
		{file: "acme-2766-after-21.json", first: 22, want: []read{
			{"message.created", false, session(capturedLaterController), false},
			{"issue.closed", true, session(capturedLaterController), false},
			{"issue.updated", true, session(capturedDaemonOfTheIssue), true},
			{"artifact.version", false, session(capturedOtherArchitect), false},
			{"artifact.version", false, session(capturedOtherArchitect), false},
			{"artifact.version", false, session(capturedOtherArchitect), false},
		}},
		{file: "acme-2766-after-40.json", first: 41, want: []read{
			{"issue.updated", false, session(capturedOtherArchitect), false},
		}},
	} {
		events := readDispatchEvents(t, log.file)
		if len(events) != len(log.want) {
			t.Fatalf("%s holds %d events, want %d", log.file, len(events), len(log.want))
		}
		for i, raw := range events {
			want, seq := log.want[i], log.first+int64(i)
			t.Run(fmt.Sprintf("%s #%d %s", log.file, seq, want.typ), func(t *testing.T) {
				var envelope struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Type != want.typ {
					t.Fatalf("the captured event #%d is %q (%v), want %q: the table no longer describes the fixture", seq, envelope.Type, err, want.typ)
				}
				got, err := StatusChangeOf(raw)
				if err != nil {
					t.Fatalf("read the event: %v", err)
				}
				if wantChange := (StatusChange{Seq: seq, Changed: want.changed, Actor: want.actor, DaemonActor: want.daemon}); got != wantChange {
					t.Fatalf("the event reads %+v, want %+v", got, wantChange)
				}
			})
		}
	}

	t.Run("a write of the status the issue already shows", func(t *testing.T) {
		var event map[string]any
		if err := json.Unmarshal(readDispatchEvents(t, "acme-2766-after-40.json")[0], &event); err != nil {
			t.Fatalf("decode event #41: %v", err)
		}
		delete(event["payload"].(map[string]any), "changed")
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("encode event #41 without changed: %v", err)
		}
		got, err := StatusChangeOf(raw)
		if err != nil {
			t.Fatalf("read the event: %v", err)
		}
		if want := (StatusChange{Seq: 41, Actor: session(capturedOtherArchitect)}); got != want {
			t.Fatalf("the event reads %+v, want %+v: it changed no status", got, want)
		}
	})
}

func TestControllerStatusAuthorSurvivesLiveAndHistoryReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, actor, changed, role string
		want                       claim.Role
	}{
		{"controller status", "session-controller", "status", "controller", claim.RoleController},
		{"unmarked status", "session-controller", "status", "", ""},
		{"non-status edit", "session-controller", "title", "controller", ""},
		{"the daemon's own session", dispatch.DaemonSession("LEGION-208"), "status", "controller", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := json.RawMessage(fmt.Sprintf(`{"type":"issue.updated","issue_key":"LEGION-208","seq":2,
				"actor":{"kind":"session","id":%q},
				"payload":{"key":"LEGION-208","status":"backlog","changed":[%q],"status_role":%q}}`, tc.actor, tc.changed, tc.role))
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			var unread []string
			live, err := decodeDispatchEvent(event, &unread)
			if err != nil {
				t.Fatal(err)
			}
			history, err := StatusChangeOf(raw)
			if err != nil {
				t.Fatal(err)
			}
			var wantMove int64
			if tc.want != "" {
				wantMove = 2
			}
			if got := live.(DispatchIssue); got.Requester != tc.want || got.StatusMoveSeq != wantMove {
				t.Errorf("live requester = %q at move %d, want %q at move %d", got.Requester, got.StatusMoveSeq, tc.want, wantMove)
			}
			if history.Requester != tc.want {
				t.Errorf("history requester = %q, want %q", history.Requester, tc.want)
			}
		})
	}
}

func TestStatusChangeOfRefusesAnEventItCannotDecode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, event, want string
	}{
		{"an event that is not JSON", `{not json`, "decode Dispatch event"},
		{"an issue.updated whose payload is not an issue", `{"seq":7,"type":"issue.updated","actor":{"kind":"user","id":"a"},"payload":"a string"}`,
			"decode the issue payload of Dispatch event 7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := StatusChangeOf(json.RawMessage(tc.event)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("StatusChangeOf(%s) = %v, want an error naming %q", tc.event, err, tc.want)
			}
		})
	}
}

func statusLogEvent(seq int, typ, status, title string) json.RawMessage {
	return logEvent(seq, typ, "user", fmt.Sprintf(`{"key":"LEGION-755","status":%q,"title":%q,"labels":["legion"]}`, status, title))
}

func approvalLogEvent(seq int) json.RawMessage {
	return logEvent(seq, "artifact.approved", "user", `{"artifact_id":"art-1","version":1}`)
}

// TestNewestParkUpToReadsTheStatusTheIssueWasCreatedAt: an issue created at triage stands parked from
// its creation, so its move to backlog is a move between two parked statuses and no park (Dispatch's
// stopCauseOf), as existingHoldOf reads the log. An issue created at todo and moved to backlog is the
// control: that move is the park.
func TestNewestParkUpToReadsTheStatusTheIssueWasCreatedAt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, created string
		want          int64
	}{
		{name: "created at triage, then moved to backlog", created: "triage"},
		{name: "control: created at todo, then moved to backlog", created: "todo", want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := []json.RawMessage{
				statusLogEvent(1, "issue.created", tc.created, "an issue"),
				logEvent(2, "issue.updated", "user", `{"key":"LEGION-755","status":"backlog","title":"an issue","labels":["legion"],"changed":["status"]}`),
			}
			park, _, err := NewestParkUpTo(events, "", 2)
			if err != nil {
				t.Fatal(err)
			}
			var got int64
			if park != nil {
				got = park.Seq
			}
			if got != tc.want {
				t.Errorf("NewestParkUpTo of an issue %s = a park at %d, want %d (0 is none)", tc.name, got, tc.want)
			}
		})
	}
}

func TestStatusChangedAfterIsTheFirstLaterIssueEventOfAnotherStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		seq    int64
		want   int64
	}{
		{
			name: "a park before the approval and a rename after it",
			events: []json.RawMessage{
				statusLogEvent(1, "issue.created", "triage", "root"),
				statusLogEvent(5, "issue.updated", "icebox", "root"),
				approvalLogEvent(9),
				statusLogEvent(11, "issue.updated", "icebox", "the root, renamed"),
			},
			seq: 9,
		},
		{
			name: "a todo after the approval, then a park again in the same status",
			events: []json.RawMessage{
				statusLogEvent(1, "issue.created", "triage", "root"),
				statusLogEvent(5, "issue.updated", "icebox", "root"),
				approvalLogEvent(9),
				statusLogEvent(10, "issue.updated", "todo", "root"),
				statusLogEvent(11, "issue.updated", "icebox", "root"),
			},
			seq:  9,
			want: 10,
		},
		{
			name: "a close after the approval",
			events: []json.RawMessage{
				statusLogEvent(1, "issue.created", "triage", "root"),
				statusLogEvent(5, "issue.updated", "icebox", "root"),
				approvalLogEvent(9),
				statusLogEvent(12, "issue.closed", "done", "root"),
			},
			seq:  9,
			want: 12,
		},
		{
			name: "claims, comments and reviews after the approval",
			events: []json.RawMessage{
				statusLogEvent(1, "issue.created", "triage", "root"),
				statusLogEvent(5, "issue.updated", "icebox", "root"),
				approvalLogEvent(9),
				logEvent(10, "issue.claimed", "session", `{"session":"session-10"}`),
				logEvent(11, "comment.created", "user", `{"id":"c-1","body":"Looks right."}`),
				logEvent(12, "artifact.changes_requested", "user", `{"artifact_id":"art-1","version":1,"reason":"Say why."}`),
				logEvent(13, "issue.released", "session", `{"session":"session-10"}`),
			},
			seq: 9,
		},
		{
			name: "no issue event at or before the approval, and later ones of one status",
			events: []json.RawMessage{
				approvalLogEvent(9),
				statusLogEvent(10, "issue.updated", "icebox", "root"),
				statusLogEvent(11, "issue.updated", "icebox", "the root, renamed"),
			},
			seq: 9,
		},
		{
			name: "no issue event at or before the approval, and a change between later ones",
			events: []json.RawMessage{
				approvalLogEvent(9),
				statusLogEvent(10, "issue.updated", "icebox", "root"),
				statusLogEvent(11, "issue.updated", "todo", "root"),
			},
			seq:  9,
			want: 11,
		},
		{name: "an empty log", seq: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := statusChangedAfter(tc.events, tc.seq)
			if err != nil {
				t.Fatalf("statusChangedAfter: %v", err)
			}
			if got != tc.want {
				t.Fatalf("statusChangedAfter(%d) = %d, want %d", tc.seq, got, tc.want)
			}
		})
	}
}

func TestStatusChangedAfterRefusesAnEventItCannotDecode(t *testing.T) {
	t.Parallel()
	const want = "decode Dispatch issue payload of event 2 of 2"
	_, err := statusChangedAfter([]json.RawMessage{approvalLogEvent(9), payloadlessLogEvent(10, "issue.updated")}, 9)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("statusChangedAfter error = %v, want one containing %q", err, want)
	}
}

// An issue event past the scan's upper bound whose payload is no JSON object stops no scan of the
// events up to that bound: Dispatch's event reads answer events past the reading the caller holds.
func TestStatusReachedBetweenDecodesNoEventPastItsUpperBound(t *testing.T) {
	t.Parallel()
	event := func(seq int64, payload string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":"ACME-1","seq":%d,"type":"issue.updated","actor":{"kind":"user","id":"a-person"},"payload":%s}`,
			seq, seq, payload))
	}
	events := []json.RawMessage{event(3, `{"status":"triage"}`), event(4, `{"status":"todo"}`), event(5, `"not an object"`)}
	if reached, err := StatusReachedBetween(events, 2, 4, "todo"); err != nil || reached != 4 {
		t.Fatalf("StatusReachedBetween(after 2, up to 4, todo) = %d, %v; want 4 and no error", reached, err)
	}
	if reached, err := StatusReachedBetween(events, 2, 3, "todo"); err != nil || reached != 0 {
		t.Fatalf("StatusReachedBetween(after 2, up to 3, todo) = %d, %v; want 0 and no error: events 4 and 5 are past the bound", reached, err)
	}
	if _, err := StatusReachedBetween(events, 2, 5, "done"); err == nil {
		t.Fatal("StatusReachedBetween(after 2, up to 5, done) read past the malformed event at 5 within its bound, want its decode error")
	}
}

// The scan reads each event's sequence before it decodes the event. It decodes no event at or before
// its lower bound, and it ends at the first event past its upper bound, so a malformed event at the
// lower bound, or one after the first event past the upper bound, stops no scan.
func TestStatusReachedBetweenEndsAtTheFirstEventPastItsUpperBound(t *testing.T) {
	t.Parallel()
	event := func(seq int64, status string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":"ACME-1","seq":%d,"type":"issue.updated","actor":{"kind":"user","id":"a-person"},"payload":{"status":%q}}`,
			seq, seq, status))
	}
	for _, tc := range []struct {
		name    string
		events  []json.RawMessage
		reached int64
	}{
		{name: "a malformed event at the lower bound", reached: 3,
			events: []json.RawMessage{json.RawMessage(`{"id":2,"issue_key":"ACME-1","seq":2,"type":7}`), event(3, "todo")}},
		{name: "a malformed event after the first event past the upper bound",
			events: []json.RawMessage{event(3, "triage"), event(5, "todo"), json.RawMessage(`{"id":6,"issue_key":"ACME-1","seq":"six"}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if reached, err := StatusReachedBetween(tc.events, 2, 4, "todo"); err != nil || reached != tc.reached {
				t.Fatalf("StatusReachedBetween(after 2, up to 4, todo) = %d, %v; want %d and no error", reached, err, tc.reached)
			}
		})
	}
}

// A scan that cannot decode an event within its bounds names the event's place in Dispatch's answer
// and its sequence, and wraps the decode error. An event whose sequence it cannot read has no sequence.
func TestStatusReachedBetweenNamesTheEventItCannotDecode(t *testing.T) {
	t.Parallel()
	triage := json.RawMessage(`{"id":3,"issue_key":"ACME-1","seq":3,"type":"issue.updated","actor":{"kind":"user","id":"a-person"},"payload":{"status":"triage"}}`)
	for _, tc := range []struct {
		name  string
		event json.RawMessage
		seq   int64
	}{
		{name: "an event whose type is no string", event: json.RawMessage(`{"id":4,"issue_key":"ACME-1","seq":4,"type":7}`), seq: 4},
		{name: "an event whose sequence is no number", event: json.RawMessage(`{"id":4,"issue_key":"ACME-1","seq":"four","type":"issue.updated"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := StatusReachedBetween([]json.RawMessage{triage, tc.event}, 2, 4, "todo")
			var logErr *dispatch.EventLogError
			var typeErr *json.UnmarshalTypeError
			if !errors.As(err, &logErr) || logErr.Event != 2 || logErr.Seq != tc.seq || !errors.As(err, &typeErr) {
				t.Fatalf("StatusReachedBetween error = %#v; want an EventLogError for event 2 at sequence %d that wraps the JSON type error", err, tc.seq)
			}
		})
	}
}

func TestLegionLabelAddedAfterIsTheEventThatGaveTheLabel(t *testing.T) {
	t.Parallel()
	labeled := func(seq int, labels string) json.RawMessage {
		return logEvent(seq, "issue.updated", "user", fmt.Sprintf(`{"key":"LEGION-755","status":"todo","title":"an issue","labels":[%s],"changed":["labels"]}`, labels))
	}
	const on, off = `"legion"`, ""
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		want   int64
	}{
		{name: "a label after the todo", events: []json.RawMessage{labeled(4, off), labeled(6, on), labeled(7, on)}, want: 6},
		{name: "no label", events: []json.RawMessage{labeled(4, off), labeled(6, off)}},
		{name: "a label that was taken away", events: []json.RawMessage{labeled(5, on), labeled(6, off)}},
		{name: "a label that was taken away and came back", events: []json.RawMessage{labeled(5, on), labeled(6, off), labeled(7, on)}, want: 7},
		{name: "a label newer than the listing", events: []json.RawMessage{labeled(5, off), labeled(9, on)}},
		{name: "a todo without the label, then the label", events: []json.RawMessage{labeled(3, off), labeled(5, on)}, want: 5},
		{name: "a todo that carried the label, then an edit", events: []json.RawMessage{labeled(2, on), labeled(3, on), labeled(5, on)}},
		{name: "a todo that carried the label, which was taken away and came back", events: []json.RawMessage{labeled(3, on), labeled(5, off), labeled(6, on)}, want: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := LegionLabelAddedAfter(tc.events, 3, 8)
			if err != nil || got != tc.want {
				t.Errorf("LegionLabelAddedAfter(log, 3, 8) = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}
