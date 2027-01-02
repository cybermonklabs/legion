package activitytimeline

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

type fakeSpans []Span

func (f fakeSpans) Spans(_ context.Context, _ activity.Scope, sessions []string, _ activity.Window) ([]Span, error) {
	var out []Span
	for _, span := range f {
		if slices.Contains(sessions, span.SessionID) {
			out = append(out, span)
		}
	}
	return out, nil
}

// TestTheSpanSourceDerivesEachAnswerFromTheSpans holds the span source to the map's rules: model
// calls count model spans, or gateway spans only where a session has no model span; tool starts
// count; a subagent is an agent span under another session's task tool span in the same trace; a
// compaction is a compaction span; a span that starts outside the window counts nowhere.
func TestTheSpanSourceDerivesEachAnswerFromTheSpans(t *testing.T) {
	t.Parallel()
	w := activity.Window{From: window, To: window.Add(hourSpan)}
	at := func(minutes, seconds int) time.Time {
		return w.From.Add(time.Duration(minutes)*time.Minute + time.Duration(seconds)*time.Second)
	}
	span := func(session, id, kind, name string, start time.Time) Span {
		return Span{HostRef: testHostRef, SessionID: session, TraceID: "trace", SpanID: id, Kind: kind, NameTail: name,
			StartTime: start, EndTime: start.Add(time.Second)}
	}
	child := span("child", "agent-1", SpanAgent, "", at(2, 0))
	child.ParentSpanID = "task-1"
	source := SpanSource{Spans: fakeSpans{
		span("parent", "m-1", SpanModel, "", at(1, 10)),
		span("parent", "g-1", SpanGateway, "", at(1, 50)),
		span("parent", "t-1", SpanTool, "bash", at(1, 40)),
		span("parent", "task-1", SpanTool, "task", at(2, 5)),
		span("parent", "c-1", SpanCompaction, "", at(3, 0)),
		span("parent", "late", SpanModel, "", w.To),
		span("gatewayed", "g-2", SpanGateway, "", at(4, 30)),
		child,
	}}
	keys := []SessionKey{{HostRef: testHostRef, SessionID: "parent"}, {HostRef: testHostRef, SessionID: "gatewayed"},
		{HostRef: testHostRef, SessionID: "child"}}
	minutes, err := source.ActiveMinutes(t.Context(), activity.Scope{}, keys, w)
	if err != nil {
		t.Fatalf("read the minutes: %v", err)
	}
	want := []ActiveMinute{
		{HostRef: testHostRef, SessionID: "gatewayed", Minute: at(4, 0), FirstAt: at(4, 30), LastAt: at(4, 30)},
		{HostRef: testHostRef, SessionID: "parent", Minute: at(1, 0), FirstAt: at(1, 10), LastAt: at(1, 40)},
		{HostRef: testHostRef, SessionID: "parent", Minute: at(2, 0), FirstAt: at(2, 5), LastAt: at(2, 5)},
	}
	if !slices.Equal(minutes, want) {
		t.Errorf("the minutes:\n got %+v\nwant %+v", minutes, want)
	}
	subagents, err := source.Subagents(t.Context(), activity.Scope{}, keys, w)
	if err != nil {
		t.Fatalf("read the subagents: %v", err)
	}
	if want := []Subagent{{HostRef: testHostRef, SessionID: "child", ParentSession: "parent"}}; !slices.Equal(subagents, want) {
		t.Errorf("the subagents: got %+v, want %+v", subagents, want)
	}
	compactions, err := source.Compactions(t.Context(), activity.Scope{}, keys, w)
	if err != nil {
		t.Fatalf("read the compactions: %v", err)
	}
	if want := []Compaction{{HostRef: testHostRef, SessionID: "parent", ID: "c-1", At: at(3, 0)}}; !slices.Equal(compactions, want) {
		t.Errorf("the compactions: got %+v, want %+v", compactions, want)
	}
}
