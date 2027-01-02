package activitytimeline

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// Members answers which sessions belong to the issues of the scope inside the window: each tie of
// a session to an issue with its periods, its role and the way it was found, which Dispatch's own
// record gives as a launch or a claim. The source gives the sessions this reader may show.
type Members interface {
	Members(ctx context.Context, scope activity.Scope, window activity.Window) ([]activity.SessionTie, error)
}

// ActiveMinutes answers when each of the sessions was active inside the window: one row for each
// minute in which a span of the session started, with the first and the last start in it.
type ActiveMinutes interface {
	ActiveMinutes(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]ActiveMinute, error)
}

// Subagents answers the sessions below the sessions: each child with the session it runs under.
type Subagents interface {
	Subagents(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]Subagent, error)
}

// Compactions answers the compactions of the sessions inside the window.
type Compactions interface {
	Compactions(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]Compaction, error)
}

// RowSource is every read of sessions that the Timeline's rows take, one interface for each
// question, so that where the sessions come from is this one file.
type RowSource interface {
	Members
	ActiveMinutes
	Subagents
	Compactions
}

// SpanReader reads the store's public activity spans of the sessions whose spans start inside
// the window: one row for each span, of the sessions the viewer may see. A span exists only once
// it ends, so work still running has no span, and activity after a session's newest span is not
// known.
type SpanReader interface {
	Spans(ctx context.Context, scope activity.Scope, sessions []string, window activity.Window) ([]Span, error)
}

// Span is one span of the store's public activity spans.
type Span struct {
	HostRef      string    `json:"host_ref"`
	SessionID    string    `json:"session_id"`
	TraceID      string    `json:"trace_id"`
	SpanID       string    `json:"span_id"`
	ParentSpanID string    `json:"parent_span_id"`
	Kind         string    `json:"kind"`
	NameTail     string    `json:"name_tail"`
	StartTime    time.Time `json:"start_time"`
	EndTime      time.Time `json:"end_time"`
	CreatedAt    time.Time `json:"created_at"`
	IsError      bool      `json:"is_error"`
	ErrorType    *string   `json:"error_type"`
	WaitKind     *string   `json:"wait_kind"`
	Async        bool      `json:"async"`
	AgentID      *string   `json:"agent_id"`
	AgentName    *string   `json:"agent_name"`
	Issue        *string   `json:"issue"`
	Role         *string   `json:"role"`
	ResponseID   *string   `json:"response_id"`
	Cost         *float64  `json:"cost"`
	TotalTokens  *int64    `json:"total_tokens"`
}

// The kinds of a span.
const (
	SpanGateway    = "gateway"
	SpanModel      = "model"
	SpanTool       = "tool"
	SpanAgent      = "agent"
	SpanCompaction = "compaction"
)

// TaskToolName is the name of the tool span under which a session starts a subagent.
const TaskToolName = "task"

// ActiveMinute is one minute in which spans of one session started: the minute, and the first
// and the last start in it.
type ActiveMinute struct {
	HostRef   string    `json:"host_ref"`
	SessionID string    `json:"session_id"`
	Minute    time.Time `json:"minute"`
	FirstAt   time.Time `json:"first_at"`
	LastAt    time.Time `json:"last_at"`
}

// Subagent is one session below another: the child and the session it runs under.
type Subagent struct {
	HostRef       string `json:"host_ref"`
	SessionID     string `json:"session_id"`
	ParentSession string `json:"parent_session"`
}

// Compaction is one compaction of one session: its identity and when it happened.
type Compaction struct {
	HostRef   string    `json:"host_ref"`
	SessionID string    `json:"session_id"`
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
}

// SpanSource answers ActiveMinutes, Subagents and Compactions from the store's spans, and Members
// from Dispatch's own record of launches and claims.
type SpanSource struct {
	Spans   SpanReader
	Members Members
}

var _ RowSource = SpanSource{}

// Members answers the ties Dispatch records.
func (s SpanSource) Members(ctx context.Context, scope activity.Scope, window activity.Window) ([]activity.SessionTie, error) {
	return s.Members.Members(ctx, scope, window)
}

func (s SpanSource) spans(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]Span, error) {
	ids := make([]string, 0, len(sessions))
	for _, key := range sessions {
		ids = append(ids, key.SessionID)
	}
	slices.Sort(ids)
	spans, err := s.Spans.Spans(ctx, scope, slices.Compact(ids), window)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(spans, func(span Span) bool {
		return !slices.Contains(sessions, SessionKey{HostRef: span.HostRef, SessionID: span.SessionID}) || !window.Holds(span.StartTime)
	}), nil
}

// ActiveMinutes counts the model calls and the tool starts of each session by the minute they
// start in: a session's model calls are its model spans, or its gateway spans when it has no
// model span, never both.
func (s SpanSource) ActiveMinutes(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]ActiveMinute, error) {
	spans, err := s.spans(ctx, scope, sessions, window)
	if err != nil {
		return nil, err
	}
	modelled := map[SessionKey]bool{}
	for _, span := range spans {
		if span.Kind == SpanModel {
			modelled[SessionKey{HostRef: span.HostRef, SessionID: span.SessionID}] = true
		}
	}
	type minuteKey struct {
		key    SessionKey
		minute time.Time
	}
	minutes := map[minuteKey]*ActiveMinute{}
	for _, span := range spans {
		key := SessionKey{HostRef: span.HostRef, SessionID: span.SessionID}
		counted := span.Kind == SpanTool || span.Kind == SpanModel || span.Kind == SpanGateway && !modelled[key]
		if !counted {
			continue
		}
		at := minuteKey{key: key, minute: span.StartTime.UTC().Truncate(time.Minute)}
		m := minutes[at]
		if m == nil {
			minutes[at] = &ActiveMinute{HostRef: key.HostRef, SessionID: key.SessionID, Minute: at.minute,
				FirstAt: span.StartTime, LastAt: span.StartTime}
			continue
		}
		if span.StartTime.Before(m.FirstAt) {
			m.FirstAt = span.StartTime
		}
		if span.StartTime.After(m.LastAt) {
			m.LastAt = span.StartTime
		}
	}
	out := make([]ActiveMinute, 0, len(minutes))
	for _, m := range minutes {
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b ActiveMinute) int {
		return cmp.Or(compareKeys(SessionKey{HostRef: a.HostRef, SessionID: a.SessionID}, SessionKey{HostRef: b.HostRef, SessionID: b.SessionID}),
			a.Minute.Compare(b.Minute))
	})
	return out, nil
}

// Subagents answers each session whose agent span runs under a task tool span of another of the
// sessions in the same trace.
func (s SpanSource) Subagents(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]Subagent, error) {
	spans, err := s.spans(ctx, scope, sessions, window)
	if err != nil {
		return nil, err
	}
	type spanKey struct{ trace, span string }
	tasks := map[spanKey]Span{}
	for _, span := range spans {
		if span.Kind == SpanTool && strings.EqualFold(span.NameTail, TaskToolName) {
			tasks[spanKey{trace: span.TraceID, span: span.SpanID}] = span
		}
	}
	var out []Subagent
	for _, span := range spans {
		if span.Kind != SpanAgent || span.ParentSpanID == "" {
			continue
		}
		task, held := tasks[spanKey{trace: span.TraceID, span: span.ParentSpanID}]
		if !held || task.SessionID == span.SessionID {
			continue
		}
		child := Subagent{HostRef: span.HostRef, SessionID: span.SessionID, ParentSession: task.SessionID}
		if !slices.Contains(out, child) {
			out = append(out, child)
		}
	}
	slices.SortFunc(out, func(a, b Subagent) int {
		return cmp.Or(strings.Compare(a.HostRef, b.HostRef), strings.Compare(a.SessionID, b.SessionID), strings.Compare(a.ParentSession, b.ParentSession))
	})
	return out, nil
}

// Compactions answers the compaction spans of the sessions.
func (s SpanSource) Compactions(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]Compaction, error) {
	spans, err := s.spans(ctx, scope, sessions, window)
	if err != nil {
		return nil, err
	}
	var out []Compaction
	for _, span := range spans {
		if span.Kind == SpanCompaction {
			out = append(out, Compaction{HostRef: span.HostRef, SessionID: span.SessionID, ID: span.SpanID, At: span.StartTime})
		}
	}
	slices.SortFunc(out, func(a, b Compaction) int { return cmp.Or(a.At.Compare(b.At), strings.Compare(a.ID, b.ID)) })
	return out, nil
}
