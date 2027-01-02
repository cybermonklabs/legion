//go:build linux

package sim

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestCheckpointKeepsPairs(t *testing.T) {
	makeEvent := func(seq int64, kind event.Kind, body string) event.Event {
		return event.Event{Seq: seq, Kind: kind, Author: event.AuthorDriver, Body: json.RawMessage(body)}
	}
	reply := makeEvent(3, event.KindModelReply, `{"turn":1,"items":[{"type":"function_call","call_id":"a"}]}`)
	plan := makeEvent(4, event.KindToolPlanned, `{"turn":1,"call_id":"a"}`)
	result := makeEvent(5, event.KindToolResult, `{"call_id":"a","status":"ok"}`)
	checkpoint := func(seq, covers int64) event.Event {
		return makeEvent(seq, event.KindCheckpoint, fmt.Sprintf(`{"covers_to_seq":%d}`, covers))
	}
	for _, tc := range []struct {
		name   string
		events []event.Event
		want   int
		call   string
	}{
		{"reply boundary splits pair", []event.Event{reply, plan, result, checkpoint(6, 3)}, 1, "a"},
		{"before reply", []event.Event{reply, plan, result, checkpoint(6, 2)}, 0, ""},
		{"after result", []event.Event{reply, plan, result, checkpoint(6, 5)}, 0, ""},
		{"interleaved calls", []event.Event{
			makeEvent(2, event.KindModelReply, `{"turn":1,"items":[{"type":"function_call","call_id":"b"}]}`),
			reply, plan,
			makeEvent(5, event.KindToolPlanned, `{"turn":1,"call_id":"b"}`),
			makeEvent(6, event.KindToolResult, `{"call_id":"a","status":"ok"}`),
			makeEvent(7, event.KindToolResult, `{"call_id":"b","status":"ok"}`),
			checkpoint(8, 2),
		}, 1, "b"},
		{"two calls in one reply", []event.Event{
			makeEvent(3, event.KindModelReply, `{"turn":1,"items":[{"type":"function_call","call_id":"a"},{"type":"function_call","call_id":"b"}]}`),
			plan, result, checkpoint(6, 5),
		}, 1, "b"},
		{"all inline outputs", []event.Event{
			makeEvent(3, event.KindModelReply, `{"turn":1,"items":[{"type":"function_call","call_id":"a"},{"type":"function_call_output","call_id":"a"}]}`),
			checkpoint(4, 3),
		}, 0, ""},
		{"inline output before call", []event.Event{
			makeEvent(3, event.KindModelReply, `{"turn":1,"items":[{"type":"function_call_output","call_id":"a"},{"type":"function_call","call_id":"a"}]}`),
			checkpoint(4, 3),
		}, 0, ""},
		{"mixed inline and pending", []event.Event{
			makeEvent(3, event.KindModelReply, `{"turn":1,"items":[{"type":"function_call","call_id":"a"},{"type":"function_call_output","call_id":"a"},{"type":"function_call","call_id":"b"}]}`),
			makeEvent(4, event.KindToolPlanned, `{"turn":1,"call_id":"b"}`),
			makeEvent(5, event.KindToolResult, `{"call_id":"b","status":"ok"}`),
			checkpoint(6, 3),
		}, 1, "b"},
		{"checkpoint before plan", []event.Event{reply, checkpoint(4, 3)}, 1, "a"},
		{"checkpoint replay", []event.Event{reply, plan, result, checkpoint(6, 3), checkpoint(7, 3)}, 2, "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := 0
			for _, v := range checkTrace(tc.events, newObserved()) {
				if v.property == "CheckpointKeepsPairs" {
					if !strings.Contains(v.detail, "splits call "+tc.call+" (") {
						t.Errorf("wrong split call: %s", v.detail)
					}
					got++
				}
			}
			if got != tc.want {
				t.Fatalf("CheckpointKeepsPairs: got %d violations, want %d", got, tc.want)
			}
		})
	}
}
