package intake

import (
	"encoding/json"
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

// TestAnEndedCloseReadsAsAFoldedClose: a managing architect's ended close is a cancelled close with
// no close request, a reason and no folded_into. The live and history reads take it as a folded
// close, as they take a fold and a fold whose target the reader cannot see, and take a malformed
// one as none.
func TestAnEndedCloseReadsAsAFoldedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, requestID, actor, close string
		folded                        bool
	}{
		{"an ended close", "null", "session", `,"reason":"The work ended without delivery."`, true},
		{"a fold", "null", "session", `,"folded_into":"ACME-2","reason":"ACME-2 carries the work."`, true},
		{"a fold whose target the reader cannot see", "null", "session", "", true},
		{"an ended close with a blank reason", "null", "session", `,"reason":"  "`, false},
		{"a fold with a blank reason", "null", "session", `,"folded_into":"ACME-2","reason":"  "`, false},
		{"a fold into no issue key", "null", "session", `,"folded_into":"not a key","reason":"Elsewhere."`, false},
		{"a fold into the issue itself", "null", "session", `,"folded_into":"ACME-1","reason":"Here."`, false},
		{"a reasoned cancellation", `"0b9f6c1e-4d1a-4f7e-9b39-2f1c8f0d7a11"`, "session", `,"reason":"The work ended without delivery."`, false},
		{"a close by a person", "null", "user", `,"reason":"The work ended without delivery."`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := json.RawMessage(fmt.Sprintf(`{"id":9,"seq":5,"type":"issue.closed","issue_key":"ACME-1",
				"actor":{"kind":%[2]q,"id":"architect"},
				"payload":{"key":"ACME-1","status":"done","changed":["status"],
					"close":{"disposition":"cancelled","request_id":%[1]s,"actor":{"kind":%[2]q,"id":"architect"}%[3]s}}}`,
				tc.requestID, tc.actor, tc.close))
			var want int64
			if tc.folded {
				want = 5
			}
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
			if got := live.(DispatchIssue).FoldedCloseSeq; got != want {
				t.Errorf("the live read gives folded close %d, want %d", got, want)
			}
			if history.FoldedCloseSeq != want {
				t.Errorf("the history read gives folded close %d, want %d", history.FoldedCloseSeq, want)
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
