package activitytimeline

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// Members answers which sessions belong to the issues of the scope inside the window: each tie of
// a session to an issue with its periods, its role and the way it was found, where FoundByParent
// makes the session a subagent of the issue. The source gives the sessions this reader may show.
type Members interface {
	Members(ctx context.Context, scope activity.Scope, window activity.Window) ([]activity.SessionTie, error)
}

// ActiveMinutes answers when each of the sessions was active inside the window: one row for each
// minute in which the session recorded something, with the first and the last instant of it.
type ActiveMinutes interface {
	ActiveMinutes(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]ActiveMinute, error)
}

// Subagents answers the sessions below the sessions: each child with the session it runs under.
type Subagents interface {
	Subagents(ctx context.Context, scope activity.Scope, sessions []SessionKey) ([]Subagent, error)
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

// ActiveMinute is one minute in which one session recorded something: the minute, and the first
// and the last instant the session recorded in it.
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
