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
