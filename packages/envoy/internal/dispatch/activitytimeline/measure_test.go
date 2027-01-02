package activitytimeline

import (
	"reflect"
	"testing"
	"time"
)

func handCountedSpans() []Span {
	cost := func(s Span, usd *float64, tokens int64) Span {
		s.Cost, s.TotalTokens = usd, &tokens
		return s
	}
	late := span("A", "late", SpanTool, "bash", 50, 55)
	late.CreatedAt = at(24*60 + 10)
	dup := span("A", "t2", SpanTool, "read", 5, 6)
	dup.CreatedAt = at(6.5)
	t2 := span("A", "t2", SpanTool, "read", 5, 7)
	t2.Async = "false"
	t3 := span("A", "t3", SpanTool, "bash", 11, 41)
	t3.WaitKind, t3.Async, t3.IsError, t3.ErrorType = "sleep", "false", true, "exit"
	return []Span{
		span("A", "m1", SpanModel, "claude", 0, 2),
		span("A", "t1", SpanTool, "bash", 2, 10),
		t2,
		dup,
		span("A", "m2", SpanModel, "claude", 10, 11),
		t3,
		span("A", "c1", SpanCompaction, "compaction_native", 20, 20.5),
		span("A", "m3", SpanModel, "claude", 41, 43),
		cost(span("A", "g1", SpanGateway, "", 0, 2), new(0.5), 100),
		cost(span("A", "g2", SpanGateway, "", 10, 11), nil, 80),
		cost(span("A", "g3", SpanGateway, "", 41, 43), new(0.0), 50),
		late,
	}
}

func TestAWaitToolWaitsAndAShellCallWithNoWaitKindIsUnknown(t *testing.T) {
	f := measure([]Span{span("A", "w1", SpanTool, "wait", 0, 10), span("A", "s1", SpanTool, "bash", 10, 20)}, activityWindow(8*time.Hour))
	min := func(m float64) int64 { return int64(m * 60000) }
	if f.time.WaitingMs != min(10) || f.time.UnknownMs != min(10) || f.time.WorkMs != 0 || f.time.ActiveMs != min(20) {
		t.Errorf("time = %+v, want waiting 10 minutes, unknown 10 minutes, no work, 20 minutes active", f.time)
	}
	var waiting, unknown int64
	for _, b := range f.activity {
		waiting, unknown = waiting+b.WaitingMs, unknown+b.UnknownMs
	}
	if waiting != min(10) || unknown != min(10) {
		t.Errorf("buckets hold waiting %d and unknown %d, want 10 minutes each", waiting, unknown)
	}
}

func TestEachToolCallHasOneStateOfTheHour(t *testing.T) {
	call := func(name, waitKind, async string, minutes float64) Span {
		s := span("A", name+waitKind+async, SpanTool, name, 0, minutes)
		s.WaitKind, s.Async = waitKind, async
		return s
	}
	for _, tc := range []struct {
		span Span
		want string
	}{
		{call("bash", "", "false", 0.1), "unknown_tool_kind"},
		{call("bash", "poll", "", 10), "unknown_async"},
		{call("bash", "mixed_poll", "true", 10), "stalled"},
		{call("bash", "mixed_poll", "", 10), "unknown_async"},
		{call("bash", "mixed_poll", "false", 10), "tool_work"},
		{call("bash", "sleep", "false", 10), "poll_loop"},
		{call("bash", "poll_loop", "", 10), "unknown_async"},
		{call("bash", "sleep", "true", 10), "stalled"},
		{call("read", "", "true", 10), "stalled"},
		{call("wait", "", "", 10), "poll_loop"},
		{call("read", "", "", 10), "unknown_async"},
		{call("read", "", "", 0.1), "tool_work"},
		{call("read", "poll", "false", 10), "poll_loop"},
		{call("read", "", "false", 10), "tool_work"},
	} {
		if got := stateOf(tc.span); got != tc.want {
			t.Errorf("%s wait kind %q async %q over %v: state %q, want %q", tc.span.Name, tc.span.WaitKind, tc.span.Async,
				spanEnd(tc.span).Sub(tc.span.StartTime), got, tc.want)
		}
	}
}

func TestAStalledCallIsNeitherWorkNorWaiting(t *testing.T) {
	long := span("A", "l1", SpanTool, "read", 0, 10)
	long.Async = "true"
	f := measure([]Span{long, span("A", "w1", SpanTool, "wait", 5, 15)}, activityWindow(8*time.Hour))
	min := func(m float64) int64 { return int64(m * 60000) }
	if f.time.StalledMs != min(10) || f.time.WaitingMs != min(5) || f.time.WorkMs != 0 || f.time.UnknownMs != 0 || f.time.ActiveMs != min(15) {
		t.Errorf("time = %+v, want stalled 10 minutes, waiting the 5 after it, no work or unknown, 15 active", f.time)
	}
}

func TestThePartsOfASessionSumToItsActiveTimeAtSubMillisecondEdges(t *testing.T) {
	ms := func(n float64) time.Time { return t0.Add(time.Duration(n * float64(time.Millisecond))) }
	model := Span{SessionID: "A", SpanID: "m", Kind: SpanModel, Name: "claude", StartTime: ms(0), EndTime: new(ms(1000.5))}
	wait := Span{SessionID: "A", SpanID: "w", Kind: SpanTool, Name: "wait", StartTime: ms(1000.5), EndTime: new(ms(2001))}
	f := measure([]Span{model, wait}, activityWindow(8*time.Hour))
	if parts := f.time.WorkMs + f.time.WaitingMs + f.time.StalledMs + f.time.UnknownMs; parts != f.time.ActiveMs {
		t.Errorf("the parts sum to %d ms and active is %d ms: %+v", parts, f.time.ActiveMs, f.time)
	}
	for _, b := range f.activity {
		if parts := b.WorkMs + b.WaitingMs + b.StalledMs + b.UnknownMs; parts != b.ActiveMs {
			t.Errorf("bucket %d: the parts sum to %d ms and active is %d ms", b.Bucket, parts, b.ActiveMs)
		}
	}
}

func TestMeasureMatchesAHandCount(t *testing.T) {
	f := measure(latestSpans(handCountedSpans(), t0.Add(24*time.Hour)), activityWindow(8*time.Hour))
	min := func(m float64) int64 { return int64(m * 60000) }
	wantTime := SpanTime{ActiveMs: min(43), WorkMs: min(7), ModelMs: min(5), ToolMs: min(38), WaitingMs: min(30), UnknownMs: min(6), SpanMs: min(43),
		ByTool: map[string]ToolTime{"bash": {Ms: min(38), Calls: 2}, "read": {Ms: min(2), Calls: 1}}}
	if !reflect.DeepEqual(f.time, wantTime) {
		t.Errorf("time = %+v, want %+v", f.time, wantTime)
	}
	wantBuckets := []SpanBucket{
		{Bucket: 0, At: at(0), ActiveMs: min(5), WorkMs: min(2), ModelMs: min(2), ToolMs: min(3), UnknownMs: min(3)},
		{Bucket: 1, At: at(5), ActiveMs: min(5), WorkMs: min(2), ToolMs: min(5), UnknownMs: min(3)},
		{Bucket: 2, At: at(10), ActiveMs: min(5), WorkMs: min(1), ModelMs: min(1), ToolMs: min(4), WaitingMs: min(4)},
		{Bucket: 3, At: at(15), ActiveMs: min(5), ToolMs: min(5), WaitingMs: min(5)},
		{Bucket: 4, At: at(20), ActiveMs: min(5), ToolMs: min(5), WaitingMs: min(5), Compactions: 1},
		{Bucket: 5, At: at(25), ActiveMs: min(5), ToolMs: min(5), WaitingMs: min(5)},
		{Bucket: 6, At: at(30), ActiveMs: min(5), ToolMs: min(5), WaitingMs: min(5)},
		{Bucket: 7, At: at(35), ActiveMs: min(5), ToolMs: min(5), WaitingMs: min(5)},
		{Bucket: 8, At: at(40), ActiveMs: min(3), WorkMs: min(2), ModelMs: min(2), ToolMs: min(1), WaitingMs: min(1)},
	}
	if !reflect.DeepEqual(f.activity, wantBuckets) {
		t.Errorf("activity = %+v, want %+v", f.activity, wantBuckets)
	}
	if f.errors != 1 || !f.startedAt.Equal(at(0)) || !f.lastEventAt.Equal(at(43)) {
		t.Errorf("errors %d, started %v, last %v; want 1, %v, %v", f.errors, f.startedAt, f.lastEventAt, at(0), at(43))
	}
	if want := (SessionStep{Kind: "model", Name: "claude", At: at(43)}); f.lastStep == nil || *f.lastStep != want {
		t.Errorf("last step = %+v, want %+v", f.lastStep, want)
	}
	var longest []string
	for _, call := range f.longest {
		longest = append(longest, call.CallID)
	}
	if want := []string{"t3", "t1", "t2"}; !reflect.DeepEqual(longest, want) {
		t.Errorf("longest = %v, want %v (the stored-last copy of t2 ends at 7)", longest, want)
	}
	if f.longest[0].DurationMs != min(30) || f.longest[0].WaitKind != "sleep" || !f.longest[0].IsError || f.longest[0].ErrorType != "exit" {
		t.Errorf("longest call = %+v", f.longest[0])
	}
	if want := []SessionCompaction{{ID: "c1", At: at(20)}}; !reflect.DeepEqual(f.compactions, want) {
		t.Errorf("compactions = %+v, want %+v", f.compactions, want)
	}
	if want := (SessionCost{USDRecorded: 0.5, Calls: 3, UnpricedCalls: 2}); f.cost == nil || *f.cost != want || f.costUnknown != nil {
		t.Errorf("cost = %+v (%+v), want %+v", f.cost, f.costUnknown, want)
	}
}

func TestMeasureFallsBackToGatewayCallsAndKeepsNoCostOfASubagent(t *testing.T) {
	g := span("S", "g", SpanGateway, "", 0, 4)
	tool := sub(span("S", "t", SpanTool, "bash", 4, 5), "scout", "")
	f := measure([]Span{g, tool}, day)
	if f.time.ModelMs != 4*60000 || f.agentName != "scout" {
		t.Errorf("model ms %d, agent %q; want 240000 from the gateway call and scout", f.time.ModelMs, f.agentName)
	}
	if f.cost != nil || f.costUnknown == nil || f.costUnknown.Reason != ReasonCostInAgent {
		t.Errorf("cost %+v, unknown %+v; want none beside %s", f.cost, f.costUnknown, ReasonCostInAgent)
	}
	empty := measure(nil, day)
	if empty.startedAt != nil || empty.costUnknown == nil || empty.costUnknown.Reason != ReasonNoSpans {
		t.Errorf("no spans: started %v, cost unknown %+v", empty.startedAt, empty.costUnknown)
	}
}

func TestBucketOfTheWindow(t *testing.T) {
	for _, tc := range []struct {
		length  time.Duration
		ms      int64
		buckets int
	}{
		{8 * time.Hour, 5 * 60000, 96},
		{8*time.Hour + time.Minute, 60 * 60000, 9},
		{7 * 24 * time.Hour, 60 * 60000, 168},
		{20 * time.Minute, 5 * 60000, 4},
	} {
		ms, buckets := BucketOf(activityWindow(tc.length))
		if ms != tc.ms || buckets != tc.buckets {
			t.Errorf("%s: %d ms x %d, want %d x %d", tc.length, ms, buckets, tc.ms, tc.buckets)
		}
	}
}

func TestAnEventFallsInTheBucketOfTheSpans(t *testing.T) {
	for _, tc := range []struct {
		length time.Duration
		after  time.Duration
		bucket int
	}{
		{8 * time.Hour, 7*time.Hour + 59*time.Minute, 95},
		{24 * time.Hour, 23*time.Hour + 30*time.Minute, 23},
		{20 * time.Minute, 12 * time.Minute, 2},
	} {
		window := activityWindow(tc.length)
		if got := bucketIn(window, window.From.Add(tc.after)); got != tc.bucket {
			t.Errorf("%s into a window of %s: bucket %d, want %d", tc.after, tc.length, got, tc.bucket)
		}
	}
}
