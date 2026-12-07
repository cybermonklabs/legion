package intake

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// capturedWriteID is the UUID of the marked status write of testdata/dispatch-resolved/write-id.json,
// and capturedWriter the person who made each of its events (the header of resolved_decode_test.go
// says how the log was captured).
const capturedWriteID = "d9e0bd5c-a681-40bf-9f41-f18232c0e366"

var capturedWriter = dispatch.Actor{Kind: "user", ID: "alice"}

// withEventType is raw, one event of a log, with its type written as typ.
func withEventType(t *testing.T, raw json.RawMessage, typ string) json.RawMessage {
	t.Helper()
	var event map[string]json.RawMessage
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	event["type"] = json.RawMessage(`"` + typ + `"`)
	written, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode the event as %s: %v", typ, err)
	}
	return written
}

// A marked status write's issue event carries the UUID its caller sent (`write_id` on its issue),
// and no other event does: the decoder the consumer and the boot catch-up share
// (DecodeDispatchEvent) and the outbox's reader of the log (StatusChangeOf) both read it on the
// captured marked write, and read none on the PATCH after it, nor on the comment after that. Dispatch
// writes it on the issue.closed of a marked close too, where both read it as well.
func TestAnIssueEventCarriesTheWriteIDOfTheWriteThatMadeIt(t *testing.T) {
	t.Parallel()
	events := resolvedEventLog(t, "write-id.json")
	want := []struct {
		typ, status, writeID string
		changed              bool
	}{
		{typ: "issue.updated", status: "todo", writeID: capturedWriteID, changed: true},
		{typ: "issue.updated", status: "in_progress", changed: true},
		{typ: "comment.created"},
	}
	if len(events) != len(want) {
		t.Fatalf("write-id.json holds %d events, want %d: the table no longer describes the fixture", len(events), len(want))
	}
	for i, want := range want {
		raw, seq := events[i], int64(i+2)
		if typ := eventType(t, raw); typ != want.typ {
			t.Fatalf("the captured event #%d is %q, want %q: the table no longer describes the fixture", seq, typ, want.typ)
		}
		change, err := StatusChangeOf(raw)
		if err != nil {
			t.Fatalf("read event #%d: %v", seq, err)
		}
		if got := (StatusChange{Seq: seq, Changed: want.changed, Actor: capturedWriter, WriteID: want.writeID}); change != got {
			t.Errorf("event #%d (%s) reads %+v, want %+v", seq, want.typ, change, got)
		}
		if !isIssueEvent(want.typ) {
			continue
		}
		if issue := decodeIssueEvent(t, raw); issue.Seq != seq || issue.Status != want.status || issue.WriteID != want.writeID {
			t.Errorf("event #%d decodes to sequence %d at %q with write id %q, want sequence %d at %q with write id %q",
				seq, issue.Seq, issue.Status, issue.WriteID, seq, want.status, want.writeID)
		}
	}

	closed := withEventType(t, events[0], "issue.closed")
	if change, err := StatusChangeOf(closed); err != nil || change.WriteID != capturedWriteID || !change.Changed {
		t.Errorf("the marked write as an issue.closed reads %+v (%v), want a change carrying write id %q", change, err, capturedWriteID)
	}
	if issue := decodeIssueEvent(t, closed); issue.WriteID != capturedWriteID {
		t.Errorf("the marked write as an issue.closed decodes with write id %q, want %q", issue.WriteID, capturedWriteID)
	}
}

// The newest status change of a page of an issue's event log is its last event that changed the
// status, whoever made it, past the events after it that changed none: on the captured log, the
// PATCH after the marked write, with no write id, though a comment follows it; on the page that
// ends at the marked write, that write, with its UUID. A page with no status change has none. An
// event it cannot read is an error wherever it stands, since the change it hides may be the newest.
func TestTheNewestStatusChangeOfALogPage(t *testing.T) {
	t.Parallel()
	events := resolvedEventLog(t, "write-id.json")
	for _, tc := range []struct {
		name string
		page []json.RawMessage
		want *StatusChange
	}{
		{name: "the whole page", page: events, want: &StatusChange{Seq: 3, Changed: true, Actor: capturedWriter}},
		{name: "the page that ends at the marked write", page: events[:1],
			want: &StatusChange{Seq: 2, Changed: true, Actor: capturedWriter, WriteID: capturedWriteID}},
		{name: "the page of the comment alone", page: events[2:]},
		{name: "an empty page"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewestStatusChange(tc.page)
			if err != nil {
				t.Fatalf("read the page: %v", err)
			}
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Fatalf("NewestStatusChange = %+v, want %+v", got, tc.want)
			}
		})
	}

	unreadable := json.RawMessage(`{not json`)
	for name, page := range map[string][]json.RawMessage{
		"an unreadable event before the changes": append([]json.RawMessage{unreadable}, events...),
		"an unreadable event after the changes":  append(append([]json.RawMessage{}, events...), unreadable),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := NewestStatusChange(page); got != nil || err == nil || !strings.Contains(err.Error(), "decode Dispatch event") {
				t.Fatalf("NewestStatusChange = %+v, %v; want nil and StatusChangeOf's error", got, err)
			}
		})
	}
}
