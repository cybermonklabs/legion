package activitytimeline

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// SpanSource reads the spans the store records of sessions. Spans answers one row for each stored
// span of the sessions that starts inside the window, and nothing for an empty session list.
// IssueSessions answers, for each issue and each session and agent whose spans name it inside the
// window, the agent's name, the role, the first start and the newest end, and nothing for an empty
// issue list. Neither checks a viewer: the store gives only sessions its visibility lookup admits,
// and the reader asks only for sessions and issues of the viewer's scope. The store may hold a span
// twice; the reader keeps, for each span ID, the row stored last.
type SpanSource interface {
	Spans(ctx context.Context, sessions []string, window activity.Window) ([]Span, error)
	IssueSessions(ctx context.Context, issues []string, window activity.Window) ([]IssueSpanSession, error)
}

// Span is one span of a session as the store records it: the session, the agent of a subagent
// (AgentName empty for an agent of Legion), the span's ID and its parent's, its kind (SpanGateway, SpanModel,
// SpanTool, SpanAgent or SpanCompaction), the model's, tool's or agent's name, when it started and
// ended, when the store stored it, whether it ended in an error and of which type, the kind of wait
// of a tool call and whether it ran as a background job (Async: "true", "false", or "" where the
// harness did not say), the issue and role the session worked on, and what the gateway recorded of a
// model call it carried: its cost in dollars and its tokens, each nil where it recorded none.
type Span struct {
	SessionID    string
	AgentName    string
	SpanID       string
	ParentSpanID string
	Kind         string
	Name         string
	StartTime    time.Time
	EndTime      *time.Time
	CreatedAt    time.Time
	IsError      bool
	ErrorType    string
	WaitKind     string
	Async        string
	Issue        string
	Role         string
	Cost         *float64
	TotalTokens  *int64
}

// IssueSpanSession is one session and agent whose spans name an issue inside the window: the issue,
// the session, the agent's name (empty for an agent of Legion), the role, the start of its first
// span and the end of its newest, and how many spans it has.
type IssueSpanSession struct {
	Issue     string
	SessionID string
	AgentName string
	Role      string
	FirstAt   time.Time
	LastAt    time.Time
	Spans     int
}

const (
	// SpanGateway is the kind of a span the model gateway records of a model call.
	SpanGateway = "gateway"
	// SpanModel is the kind of a span the agent's harness records of a model call.
	SpanModel = "model"
	// SpanTool is the kind of a tool call's span.
	SpanTool = "tool"
	// SpanAgent is the kind of the span of an agent's run.
	SpanAgent = "agent"
	// SpanCompaction is the kind of a compaction's span.
	SpanCompaction = "compaction"
)

func latestSpans(spans []Span, cut time.Time) []Span {
	kept := map[string]Span{}
	for _, span := range spans {
		if span.CreatedAt.After(cut) {
			continue
		}
		held, ok := kept[span.SpanID]
		if !ok || span.CreatedAt.After(held.CreatedAt) {
			kept[span.SpanID] = span
		}
	}
	out := make([]Span, 0, len(kept))
	for _, span := range kept {
		out = append(out, span)
	}
	slices.SortFunc(out, func(a, b Span) int {
		return cmp.Or(a.StartTime.Compare(b.StartTime), cmp.Compare(a.SpanID, b.SpanID))
	})
	return out
}

func spanEnd(span Span) time.Time {
	if span.EndTime == nil || span.EndTime.Before(span.StartTime) {
		return span.StartTime
	}
	return *span.EndTime
}

func spansBySession(spans []Span) map[string][]Span {
	out := map[string][]Span{}
	for _, span := range spans {
		out[span.SessionID] = append(out[span.SessionID], span)
	}
	return out
}
