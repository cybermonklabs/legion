package sim

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolwrap"
)

func TestTraceInvariants(t *testing.T) {
	ev := func(seq int64, kind event.Kind, author event.Author, body string) event.Event {
		return event.Event{Seq: seq, Kind: kind, Author: author, Body: json.RawMessage(body)}
	}
	reply := ev(1, event.KindModelReply, event.AuthorDriver, `{"turn":1,"items":[{"type":"function_call","call_id":"a"}]}`)
	plan := ev(2, event.KindToolPlanned, event.AuthorDriver, `{"turn":1,"call_id":"a","args":{"token":"tok"}}`)
	started := ev(3, event.KindToolStarted, event.AuthorExecutor, `{"call_id":"a"}`)
	result := ev(4, event.KindToolResult, event.AuthorExecutor, `{"call_id":"a","status":"ok"}`)
	for _, tc := range []struct {
		name    string
		events  []event.Event
		observe func(*observed)
		want    []string
	}{
		{name: "missing acknowledged input", observe: func(o *observed) {
			o.acks["u"] = 1
		}, want: []string{"NoLostInput"}},
		{name: "cancel without end", events: []event.Event{
			ev(1, event.KindCancelApplied, event.AuthorDriver, `{"turn":1}`),
		}, want: []string{"CancelEndsTurn"}},
		{name: "plan without reply", events: []event.Event{plan}, want: []string{"SavedBeforeActed"}},
		{name: "duplicate result", events: []event.Event{
			reply, plan, result, ev(5, event.KindToolResult, event.AuthorExecutor, `{"call_id":"a","status":"ok"}`),
		}, want: []string{"OneResultPerCall"}},
		{name: "repeated run", observe: func(o *observed) {
			o.runsSent = []runSent{{epoch: 1, call: "a"}, {epoch: 1, call: "a"}}
		}, want: []string{"OneRunPerEpoch"}},
		{name: "write before reconcile", events: []event.Event{
			{Seq: 1, Kind: event.KindDocRevision, Author: event.AuthorDriver, Epoch: 1, Body: json.RawMessage(`{}`)},
		}, observe: func(o *observed) {
			o.loadStarted[1] = []string{"a"}
		}, want: []string{"NoWriteBeforeReconcile"}},
		{name: "may-have-run with live record", events: []event.Event{
			reply, plan, ev(3, event.KindToolResult, event.AuthorDriver, `{"call_id":"a","status":"may_have_run"}`),
		}, observe: func(o *observed) {
			o.marked["a"] = markView{rec: &toolwrap.Record{State: toolwrap.StateRunning}}
		}, want: []string{"MayHaveRunOnlyWithoutRecord"}},
		{name: "not-started after start", events: []event.Event{
			reply, plan, started, ev(4, event.KindToolResult, event.AuthorExecutor, `{"call_id":"a","status":"not_started"}`),
		}, observe: func(o *observed) {
			o.starts = []string{"tok"}
			o.startedAt["a"] = startView{}
		}, want: []string{"NotStartedOnlyWithoutStart"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newObserved()
			if tc.observe != nil {
				tc.observe(o)
			}
			var got []string
			for _, v := range checkTrace(tc.events, o) {
				got = append(got, v.property)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("violations %v, want %v", got, tc.want)
			}
		})
	}
}
