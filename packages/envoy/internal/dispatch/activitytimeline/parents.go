package activitytimeline

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const spanChunk = 200

var errTooManySpans = errors.New("the read holds too many spans")

type sessionSpans struct {
	bySession map[string][]Span
	figures   map[string]figures
	parent    map[string]string
}

func readSessionSpans(ctx context.Context, source SpanSource, sessions []string, window activity.Window, cut time.Time, scope map[string]bool) (sessionSpans, error) {
	var spans []Span
	sessions = slices.Compact(slices.Sorted(slices.Values(sessions)))
	if len(sessions) > MaxSpanSessions {
		return sessionSpans{}, errTooManySpans
	}
	for start := 0; start < len(sessions); start += spanChunk {
		read, err := source.Spans(ctx, sessions[start:min(start+spanChunk, len(sessions))], window)
		if err != nil {
			return sessionSpans{}, err
		}
		if spans = append(spans, read...); len(spans) > MaxSpans {
			return sessionSpans{}, errTooManySpans
		}
	}
	spans = slices.DeleteFunc(spans, func(span Span) bool {
		return strings.TrimSpace(span.SessionID) == "" || span.Issue != "" && !scope[span.Issue]
	})
	out := sessionSpans{bySession: spansBySession(latestSpans(spans, cut)), figures: map[string]figures{}}
	for _, session := range sessions {
		out.figures[session] = measure(out.bySession[session], window)
	}
	subagent := map[string]bool{}
	for session, f := range out.figures {
		subagent[session] = f.agentName != ""
	}
	out.parent = resolveParents(out.bySession, subagent)
	return out, nil
}

func resolveParents(bySession map[string][]Span, subagent map[string]bool) map[string]string {
	owner := map[string]string{}
	for session, spans := range bySession {
		for _, span := range spans {
			owner[span.SpanID] = session
		}
	}
	parent := map[string]string{}
	for session, spans := range bySession {
		if !subagent[session] || len(spans) == 0 || spans[0].ParentSpanID == "" {
			continue
		}
		if held, ok := owner[spans[0].ParentSpanID]; ok && held != session {
			parent[session] = held
		}
	}
	for _, session := range slices.Sorted(maps.Keys(parent)) {
		seen := map[string]bool{}
		for at := session; ; {
			if seen[at] {
				for c := at; ; {
					next, ok := parent[c]
					delete(parent, c)
					if !ok || next == at {
						break
					}
					c = next
				}
				break
			}
			seen[at] = true
			next, ok := parent[at]
			if !ok {
				break
			}
			at = next
		}
	}
	return parent
}

func topOf(parent map[string]string, session string) string {
	for {
		next, ok := parent[session]
		if !ok {
			return session
		}
		session = next
	}
}

func (s sessionSpans) below(session string) []string {
	var out []string
	for child := range s.parent {
		for at, ok := s.parent[child], true; ok; at, ok = s.parent[at] {
			if at == session {
				out = append(out, child)
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int { return s.order(a, b) })
	return out
}

func (s sessionSpans) order(a, b string) int {
	fa, fb := s.figures[a], s.figures[b]
	switch {
	case fa.startedAt == nil && fb.startedAt != nil:
		return 1
	case fa.startedAt != nil && fb.startedAt == nil:
		return -1
	case fa.startedAt != nil && fb.startedAt != nil:
		if c := fa.startedAt.Compare(*fb.startedAt); c != 0 {
			return c
		}
	}
	return cmp.Compare(a, b)
}

func subagentSum(sessions []string, figuresOf map[string]figures) SubagentSum {
	sum := SubagentSum{ByName: map[string]int{}, Activity: []SubagentBucket{}, TimeByPart: SpanTime{ByTool: map[string]ToolTime{}}}
	buckets := map[int]*SubagentBucket{}
	at := func(n int, b SpanBucket) *SubagentBucket {
		held, ok := buckets[n]
		if !ok {
			held = &SubagentBucket{Bucket: n, At: b.At}
			buckets[n] = held
		}
		return held
	}
	for _, session := range sessions {
		f := figuresOf[session]
		sum.Count++
		sum.ByName[f.agentName]++
		if f.lastStep != nil && (sum.LastStepAt == nil || f.lastStep.At.After(*sum.LastStepAt)) {
			sum.LastStepAt = new(f.lastStep.At)
		}
		sum.Compactions += len(f.compactions)
		sum.TimeByPart.ActiveMs += f.time.ActiveMs
		sum.TimeByPart.ModelMs += f.time.ModelMs
		sum.TimeByPart.ToolMs += f.time.ToolMs
		sum.TimeByPart.WaitingMs += f.time.WaitingMs
		sum.TimeByPart.StalledMs += f.time.StalledMs
		sum.TimeByPart.UnknownMs += f.time.UnknownMs
		sum.TimeByPart.WorkMs += f.time.WorkMs
		sum.TimeByPart.SpanMs += f.time.SpanMs
		for name, tool := range f.time.ByTool {
			held := sum.TimeByPart.ByTool[name]
			held.Ms += tool.Ms
			held.Calls += tool.Calls
			sum.TimeByPart.ByTool[name] = held
		}
		starts := map[int]SpanBucket{}
		for _, b := range f.activity {
			starts[b.Bucket] = b
			at(b.Bucket, b).Compactions += b.Compactions
		}
		for n := range f.active {
			b, ok := starts[n]
			if !ok {
				b = SpanBucket{Bucket: n, At: f.bucketStart(n)}
			}
			at(n, b).Active++
		}
	}
	for _, held := range buckets {
		sum.Activity = append(sum.Activity, *held)
	}
	slices.SortFunc(sum.Activity, func(a, b SubagentBucket) int { return cmp.Compare(a.Bucket, b.Bucket) })
	return sum
}
