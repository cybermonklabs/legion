package intake

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// scratchStatusWalk is the event log of one issue of a scratch Dispatch, the server the daemon's
// tests start (internal/daemon's startScratchDispatch), as the answer of
// `dispatch api --path /api/v1/issues/<scratch-key>/events` gives it. Its producer is a capture
// run against that scratch server alone, which walks one issue through the events the status
// readers tell apart: a session's creation, a person's rename, a person's write of the status the
// issue already shows, a person's and a session's status changes, and a person's done. The tests
// here require each of those cases to be in it, and the daemon's set-back tests read its moves in
// the order the capture makes them.
const scratchStatusWalk = "scratch-status-walk.json"

// capturedIssueEvent is one issue event of a capture as the test reads it straight from its JSON,
// apart from the decoder and StatusChangeOf: its raw bytes, issue key, type, sequence, actor's
// kind, the status its payload leaves, its changed list and whether Dispatch sent one.
type capturedIssueEvent struct {
	raw        json.RawMessage
	key        string
	typ        string
	seq        int64
	actorKind  string
	status     string
	changed    []string
	hasChanged bool
}

// capturedIssueEvents is every issue event of the capture name under testdata/dispatch-events, in
// the log's order, and the count of its other events.
func capturedIssueEvents(t *testing.T, name string) ([]capturedIssueEvent, int) {
	t.Helper()
	var events []capturedIssueEvent
	others := 0
	for _, raw := range readDispatchEvents(t, name) {
		var event struct {
			IssueKey string `json:"issue_key"`
			Type     string `json:"type"`
			Seq      int64  `json:"seq"`
			Actor    struct {
				Kind string `json:"kind"`
			} `json:"actor"`
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode an event of %s: %v", name, err)
		}
		if event.Type != "issue.created" && event.Type != "issue.updated" && event.Type != "issue.closed" {
			others++
			continue
		}
		captured := capturedIssueEvent{raw: raw, key: event.IssueKey, typ: event.Type, seq: event.Seq, actorKind: event.Actor.Kind}
		if status, ok := event.Payload["status"]; ok {
			if err := json.Unmarshal(status, &captured.status); err != nil {
				t.Fatalf("decode the status of event %d of %s: %v", event.Seq, name, err)
			}
		}
		if changed, ok := event.Payload["changed"]; ok {
			captured.hasChanged = true
			if err := json.Unmarshal(changed, &captured.changed); err != nil {
				t.Fatalf("decode the changed list of event %d of %s: %v", event.Seq, name, err)
			}
		}
		events = append(events, captured)
	}
	return events, others
}

// movedStatus says whether the capture's own JSON shows the event moving the status: an
// issue.closed, or an issue.updated whose changed list holds status. It is the test's statement
// of the rule, written apart from statusChanged.
func (e capturedIssueEvent) movedStatus() bool {
	return e.typ == "issue.closed" || e.typ == "issue.updated" && slices.Contains(e.changed, "status")
}

// A decoded Dispatch issue event says whether it changed the issue's status
// (DispatchIssue.StatusChanged) exactly as StatusChangeOf reads the same event, which the outbox's
// set-back reads: both read the one rule (statusChanged). Every issue event of the captured walk
// is read by both, and the walk holds each case the readers tell apart: the session's creation and
// the person's rename change no status; the person's write of the status the issue already shows
// carries a changed list that names no status (today's Dispatch sends it empty) and changes none;
// a person's and a session's status change, and the person's done, an issue.closed, each change
// it. A listing, a detail read and a route's own write carry no changed list and say false, and
// so does an event of a Dispatch that sent none, captured before Dispatch sent the list; a close
// says true whatever it carries.
func TestADispatchIssueSaysWhetherItsEventChangedTheStatus(t *testing.T) {
	t.Parallel()
	events, _ := capturedIssueEvents(t, scratchStatusWalk)
	seen := map[string]bool{}
	for _, event := range events {
		project, _, _ := strings.Cut(event.key, "-")
		fact, _, err := DecodeDispatchEvent(project, event.key, event.raw)
		if err != nil {
			t.Fatalf("decode event %d (%s): %v", event.seq, event.typ, err)
		}
		issue, ok := fact.(DispatchIssue)
		if !ok {
			t.Fatalf("event %d (%s) decodes to %#v, want an issue fact", event.seq, event.typ, fact)
		}
		change, err := StatusChangeOf(event.raw)
		if err != nil {
			t.Fatalf("read event %d (%s): %v", event.seq, event.typ, err)
		}
		if issue.StatusChanged != change.Changed || change.Seq != event.seq {
			t.Fatalf("event %d (%s by %s, changed %v) decodes with StatusChanged %t, and StatusChangeOf reads %+v: want one answer",
				event.seq, event.typ, event.actorKind, event.changed, issue.StatusChanged, change)
		}
		if want := event.movedStatus(); issue.StatusChanged != want {
			t.Fatalf("event %d (%s by %s, changed %v) decodes with StatusChanged %t, want %t", event.seq, event.typ, event.actorKind, event.changed, issue.StatusChanged, want)
		}
		switch {
		case event.typ == "issue.created":
			seen["a creation"] = true
		case event.typ == "issue.closed":
			seen["a close"] = true
		case slices.Contains(event.changed, "title") && !event.movedStatus():
			seen["a rename"] = true
		case event.typ == "issue.updated" && event.hasChanged && !slices.Contains(event.changed, "status"):
			seen["a write of the status the issue shows, with a changed list that names no status"] = true
		case event.movedStatus() && event.actorKind == "user":
			seen["a person's status change"] = true
		case event.movedStatus() && event.actorKind == "session":
			seen["a session's status change"] = true
		}
	}
	for _, want := range []string{"a creation", "a rename", "a write of the status the issue shows, with a changed list that names no status",
		"a person's status change", "a session's status change", "a close"} {
		if !seen[want] {
			t.Errorf("the captured walk %s holds no issue event of the case %q; the capture no longer covers it", scratchStatusWalk, want)
		}
	}

	t.Run("a listing, a detail read and a route's own write", func(t *testing.T) {
		read := dispatch.Issue{Key: "ACME-1", Status: "retro", Title: "ACME-1", Rank: "A", HandedOver: true, LastSeq: 9, ResolvedRepo: "acme/widgets"}
		closed := dispatch.Issue{Key: "ACME-1", Status: "done", Title: "ACME-1", Rank: "A", LastSeq: 10}
		for _, tc := range []struct {
			name string
			fact DispatchIssue
		}{
			{"a listing", ListedIssue(dispatch.IssueSummary{Key: "ACME-1", Status: "retro", Title: "ACME-1", Rank: "A", LastSeq: 9})},
			{"a detail read", ObservedIssue(read)},
			{"a route's own write", OwnStatusWrite(read, "", "")},
			{"a route's own close", OwnStatusWrite(closed, "", "")},
		} {
			if tc.fact.StatusChanged {
				t.Errorf("%s says StatusChanged, want false: it carries no changed list", tc.name)
			}
		}
	})

	t.Run("an event of a Dispatch that sent no changed list", func(t *testing.T) {
		for file, want := range map[string]bool{"issue-updated.json": false, "issue-created.json": false, "issue-closed.json": true} {
			data, err := os.ReadFile("testdata/dispatch/" + file)
			if err != nil {
				t.Fatalf("read the captured %s: %v", file, err)
			}
			var envelope struct {
				Topic   string `json:"topic"`
				Payload string `json:"payload"`
			}
			if err := json.Unmarshal(data, &envelope); err != nil {
				t.Fatalf("decode the captured %s: %v", file, err)
			}
			if strings.Contains(envelope.Payload, `"changed"`) {
				t.Fatalf("the captured %s carries a changed list, want one from before Dispatch sent it", file)
			}
			decoded, err := decodeMessage(envelope.Topic, "CAPTURE", capturedRepositories, nil, data, nil)
			if err != nil {
				t.Fatalf("decode %s: %v", file, err)
			}
			issue, ok := decoded.Fact.(DispatchIssue)
			if !ok {
				t.Fatalf("%s decodes to %#v, want an issue fact", file, decoded.Fact)
			}
			change, err := StatusChangeOf(json.RawMessage(envelope.Payload))
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			if issue.StatusChanged != want || change.Changed != want {
				t.Errorf("%s decodes with StatusChanged %t and StatusChangeOf reads Changed %t, want %t", file, issue.StatusChanged, change.Changed, want)
			}
		}
	})
}
