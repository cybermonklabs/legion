package intake

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

var capturedWriter = dispatch.Actor{Kind: "user", ID: "alice"}

func TestTheNewestStatusChangeOfALogPage(t *testing.T) {
	t.Parallel()
	events := resolvedEventLog(t, "write-id.json")
	marked := &StatusChange{Seq: 2, Changed: true, Actor: capturedWriter}
	for _, tc := range []struct {
		name string
		page []json.RawMessage
		upTo int64
		want *StatusChange
	}{
		{name: "the whole page", page: events, upTo: 4, want: &StatusChange{Seq: 3, Changed: true, Actor: capturedWriter}},
		{name: "the whole page up to the marked write", page: events, upTo: 2, want: marked},
		{name: "the page that ends at the marked write", page: events[:1], upTo: 4, want: marked},
		{name: "the page of the comment alone", page: events[2:], upTo: 4},
		{name: "an empty page", upTo: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewestStatusChange(tc.page, tc.upTo)
			if err != nil {
				t.Fatalf("read the page: %v", err)
			}
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Fatalf("NewestStatusChange = %+v, want %+v", got, tc.want)
			}
		})
	}

	unreadable := json.RawMessage(`{not json`)
	undecodable := json.RawMessage(`{"id":5,"issue_key":"ACME-1","seq":5,"type":"issue.updated","actor":{"kind":"user","id":"alice"},"notify":true,"payload":"todo"}`)
	for _, tc := range []struct {
		name  string
		page  []json.RawMessage
		upTo  int64
		event int
		seq   int64
		says  string
	}{
		{name: "an unreadable event before the changes", page: append([]json.RawMessage{unreadable}, events...), upTo: 4, event: 1},
		{name: "an unreadable event after the changes", page: append(append([]json.RawMessage{}, events...), unreadable), upTo: 4, event: 4},
		{name: "an undecodable event at the sequence", page: append(append([]json.RawMessage{}, events...), undecodable), upTo: 5, event: 4, seq: 5,
			says: "decode the issue payload of Dispatch event 5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewestStatusChange(tc.page, tc.upTo)
			var unread *dispatch.EventLogError
			if got != nil || !errors.As(err, &unread) || unread.Event != tc.event || unread.Seq != tc.seq ||
				!strings.Contains(err.Error(), "decode Dispatch event") || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("NewestStatusChange = %+v, %v; want nil and an event log error naming event %d at sequence %d and saying %q",
					got, err, tc.event, tc.seq, tc.says)
			}
		})
	}
	t.Run("an undecodable event past the sequence", func(t *testing.T) {
		got, err := NewestStatusChange(append(append([]json.RawMessage{}, events...), undecodable), 4)
		if err != nil || got == nil || *got != (StatusChange{Seq: 3, Changed: true, Actor: capturedWriter}) {
			t.Fatalf("NewestStatusChange = %+v, %v; want the PATCH at 3, and the event at 5 past the sequence unread", got, err)
		}
	})
}
