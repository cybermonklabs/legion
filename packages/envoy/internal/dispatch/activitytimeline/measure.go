package activitytimeline

import (
	"cmp"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const (
	shortBucket = 5 * time.Minute
	longBucket  = time.Hour
	shortWindow = 8 * time.Hour
	longCall    = 15 * time.Second
)

var (
	shellTools = []string{"bash", "Bash", "exec_command", "shell"}
	waitTools  = []string{"wait", "collab.wait", "clock.sleep", "Monitor"}
)

func stateOf(span Span) string {
	long := spanEnd(span).Sub(span.StartTime) > longCall
	polled := span.WaitKind == "poll"
	stalled := long && span.Async == "true"
	unsure := long && span.Async != "true" && span.Async != "false"
	shell := slices.Contains(shellTools, span.Name) && !polled
	switch {
	case shell && span.WaitKind == "":
		return "unknown_tool_kind"
	case shell && span.WaitKind == "mixed_poll":
		switch {
		case stalled:
			return "stalled"
		case unsure:
			return "unknown_async"
		}
		return "tool_work"
	case shell && (span.WaitKind == "sleep" || span.WaitKind == "poll_loop") && !stalled:
		if unsure {
			return "unknown_async"
		}
		return "poll_loop"
	case stalled:
		return "stalled"
	case slices.Contains(waitTools, span.Name):
		return "poll_loop"
	case unsure:
		return "unknown_async"
	case polled:
		return "poll_loop"
	}
	return "tool_work"
}

// BucketOf is the bucket a detail page divides its window into, in milliseconds, and how many
// buckets the window holds: 5 minutes for a window of at most 8 hours, an hour for a longer one.
// The last bucket may end after the window.
func BucketOf(window activity.Window) (int64, int) {
	step := shortBucket
	length := window.To.Sub(window.From)
	if length > shortWindow {
		step = longBucket
	}
	return step.Milliseconds(), int((length + step - 1) / step)
}

func bucketIn(window activity.Window, at time.Time) int {
	ms, _ := BucketOf(window)
	return int(at.Sub(window.From) / (time.Duration(ms) * time.Millisecond))
}

type interval struct{ from, to time.Time }

type figures struct {
	start       time.Time
	step        time.Duration
	spans       int
	agentName   string
	role        string
	startedAt   *time.Time
	lastEventAt *time.Time
	lastStep    *SessionStep
	errors      int
	time        SpanTime
	activity    []SpanBucket
	active      map[int]bool
	compactions []SessionCompaction
	longest     []SessionToolCall
	cost        *SessionCost
	costUnknown *activity.Unknown
}

func measure(spans []Span, window activity.Window) figures {
	f := figures{spans: len(spans), compactions: []SessionCompaction{}, longest: []SessionToolCall{}, activity: []SpanBucket{},
		active: map[int]bool{}, time: SpanTime{ByTool: map[string]ToolTime{}}}
	if len(spans) == 0 {
		f.costUnknown = activity.NewUnknown(ReasonNoSpans, "This session has no span in the window, so no cost is recorded for it.")
		return f
	}
	spans = slices.Clone(spans)
	for i := range spans {
		spans[i].StartTime = spans[i].StartTime.Truncate(time.Millisecond)
		if spans[i].EndTime != nil {
			end := spans[i].EndTime.Truncate(time.Millisecond)
			spans[i].EndTime = &end
		}
	}
	ms, _ := BucketOf(window)
	step := time.Duration(ms) * time.Millisecond
	f.start, f.step = window.From, step
	modelKind := SpanGateway
	if slices.ContainsFunc(spans, func(span Span) bool { return span.Kind == SpanModel }) {
		modelKind = SpanModel
	}
	var model, tool, waiting, stalled, unknown, work, all []interval
	byTool := map[string][]interval{}
	buckets := map[int]*SpanBucket{}
	bucket := func(at time.Time) *SpanBucket {
		return bucketAt(buckets, window.From, step, int(at.Sub(window.From)/step))
	}
	first, last := spans[0].StartTime, spanEnd(spans[0])
	for _, span := range spans {
		end := spanEnd(span)
		if span.StartTime.Before(first) {
			first = span.StartTime
		}
		if end.After(last) {
			last = end
		}
		if span.IsError {
			f.errors++
		}
		if f.agentName == "" && span.Kind != SpanGateway {
			f.agentName = span.AgentName
		}
		if f.role == "" {
			f.role = span.Role
		}
		if clipped, ok := clip(span.StartTime, end, window); ok {
			all = append(all, clipped)
		}
		held := window.Holds(span.StartTime)
		switch span.Kind {
		case modelKind:
			if clipped, ok := clip(span.StartTime, end, window); ok {
				model = append(model, clipped)
			}
			f.lastOf(span, "model")
		case SpanTool:
			clipped, ok := clip(span.StartTime, end, window)
			if ok {
				tool = append(tool, clipped)
				byTool[span.Name] = append(byTool[span.Name], clipped)
				switch activity.StateGroup(stateOf(span)) {
				case activity.GroupWork:
					work = append(work, clipped)
				case activity.GroupWaiting:
					waiting = append(waiting, clipped)
				case activity.GroupStalled:
					stalled = append(stalled, clipped)
				default:
					unknown = append(unknown, clipped)
				}
			}
			calls := f.time.ByTool[span.Name]
			if held {
				calls.Calls++
			}
			f.time.ByTool[span.Name] = calls
			f.lastOf(span, "tool")
			if span.EndTime != nil && !span.EndTime.Before(span.StartTime) {
				f.longest = append(f.longest, SessionToolCall{CallID: span.SpanID, Tool: span.Name, StartedAt: span.StartTime,
					EndedAt: *span.EndTime, DurationMs: span.EndTime.Sub(span.StartTime).Milliseconds(), IsError: span.IsError,
					ErrorType: span.ErrorType, WaitKind: span.WaitKind})
			}
		case SpanCompaction:
			if held {
				f.compactions = append(f.compactions, SessionCompaction{ID: span.SpanID, At: span.StartTime})
				bucket(span.StartTime).Compactions++
			}
		}
		if held {
			f.active[int(span.StartTime.Sub(window.From)/step)] = true
		}
	}
	f.startedAt, f.lastEventAt = &first, &last
	model, tool, work = union(model), union(tool), union(work)
	unknown = minus(union(unknown), work)
	stalled = minus(minus(union(stalled), work), unknown)
	waiting = minus(minus(minus(union(waiting), work), unknown), stalled)
	work = union(append(work, minus(minus(minus(model, unknown), stalled), waiting)...))
	f.time.ModelMs, f.time.ToolMs, f.time.WorkMs = total(model), total(tool), total(work)
	f.time.WaitingMs, f.time.StalledMs, f.time.UnknownMs = total(waiting), total(stalled), total(unknown)
	active := union(append(slices.Clone(model), tool...))
	f.time.ActiveMs = total(active)
	if clipped, ok := clip(first, last, window); ok {
		f.time.SpanMs = clipped.to.Sub(clipped.from).Milliseconds()
	}
	for name, calls := range byTool {
		held := f.time.ByTool[name]
		held.Ms = total(union(calls))
		f.time.ByTool[name] = held
	}
	spread(model, window.From, step, func(n int, ms int64) { bucketAt(buckets, window.From, step, n).ModelMs += ms })
	spread(tool, window.From, step, func(n int, ms int64) { bucketAt(buckets, window.From, step, n).ToolMs += ms })
	spread(waiting, window.From, step, func(n int, ms int64) { bucketAt(buckets, window.From, step, n).WaitingMs += ms })
	spread(stalled, window.From, step, func(n int, ms int64) { bucketAt(buckets, window.From, step, n).StalledMs += ms })
	spread(unknown, window.From, step, func(n int, ms int64) { bucketAt(buckets, window.From, step, n).UnknownMs += ms })
	spread(work, window.From, step, func(n int, ms int64) { bucketAt(buckets, window.From, step, n).WorkMs += ms })
	spread(active, window.From, step, func(n int, ms int64) { bucketAt(buckets, window.From, step, n).ActiveMs += ms })
	spread(union(all), window.From, step, func(n int, _ int64) { f.active[n] = true })
	for _, held := range buckets {
		f.activity = append(f.activity, *held)
	}
	slices.SortFunc(f.activity, func(a, b SpanBucket) int { return cmp.Compare(a.Bucket, b.Bucket) })
	slices.SortFunc(f.compactions, func(a, b SessionCompaction) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	slices.SortFunc(f.longest, func(a, b SessionToolCall) int {
		return cmp.Or(cmp.Compare(b.DurationMs, a.DurationMs), a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.CallID, b.CallID))
	})
	if len(f.longest) > LongestToolCallsShown {
		f.longest = f.longest[:LongestToolCallsShown]
	}
	f.measureCost(spans)
	return f
}

func (f figures) bucketStart(n int) time.Time { return f.start.Add(time.Duration(n) * f.step) }

func (f *figures) lastOf(span Span, kind string) {
	at := spanEnd(span)
	if held := f.lastStep; held != nil && !at.After(held.At) {
		return
	}
	f.lastStep = &SessionStep{Kind: kind, Name: span.Name, At: at, IsError: span.IsError, ErrorType: span.ErrorType}
}

func (f *figures) measureCost(spans []Span) {
	if f.agentName != "" {
		f.costUnknown = activity.NewUnknown(ReasonCostInAgent, "The gateway records a subagent's model calls under its agent's session, so its own cost is not known.")
		return
	}
	cost := SessionCost{}
	for _, span := range spans {
		if span.Kind != SpanGateway {
			continue
		}
		cost.Calls++
		switch {
		case span.Cost == nil, *span.Cost == 0 && span.TotalTokens != nil && *span.TotalTokens > 0:
			cost.UnpricedCalls++
		default:
			cost.USDRecorded += *span.Cost
		}
	}
	f.cost = &cost
}

func clip(from, to time.Time, window activity.Window) (interval, bool) {
	if from.Before(window.From) {
		from = window.From
	}
	if to.After(window.To) {
		to = window.To
	}
	return interval{from: from, to: to}, to.After(from)
}

func union(intervals []interval) []interval {
	slices.SortFunc(intervals, func(a, b interval) int { return cmp.Or(a.from.Compare(b.from), a.to.Compare(b.to)) })
	out := []interval{}
	for _, next := range intervals {
		if n := len(out); n > 0 && !next.from.After(out[n-1].to) {
			if next.to.After(out[n-1].to) {
				out[n-1].to = next.to
			}
			continue
		}
		out = append(out, next)
	}
	return out
}

func minus(from, taken []interval) []interval {
	out := []interval{}
	next := 0
	for _, held := range from {
		for next < len(taken) && !taken[next].to.After(held.from) {
			next++
		}
		start := held.from
		for i := next; i < len(taken) && taken[i].from.Before(held.to); i++ {
			if taken[i].from.After(start) {
				out = append(out, interval{from: start, to: taken[i].from})
			}
			if taken[i].to.After(start) {
				start = taken[i].to
			}
		}
		if held.to.After(start) {
			out = append(out, interval{from: start, to: held.to})
		}
	}
	return out
}

func total(intervals []interval) int64 {
	var ms int64
	for _, held := range intervals {
		ms += held.to.Sub(held.from).Milliseconds()
	}
	return ms
}

func spread(intervals []interval, start time.Time, step time.Duration, add func(bucket int, ms int64)) {
	for _, held := range intervals {
		for n := int(held.from.Sub(start) / step); ; n++ {
			piece, ok := clip(held.from, held.to, activity.Window{From: start.Add(time.Duration(n) * step), To: start.Add(time.Duration(n+1) * step)})
			if !ok {
				break
			}
			add(n, piece.to.Sub(piece.from).Milliseconds())
		}
	}
}

func bucketAt(buckets map[int]*SpanBucket, start time.Time, step time.Duration, n int) *SpanBucket {
	held, ok := buckets[n]
	if !ok {
		held = &SpanBucket{Bucket: n, At: start.Add(time.Duration(n) * step)}
		buckets[n] = held
	}
	return held
}
