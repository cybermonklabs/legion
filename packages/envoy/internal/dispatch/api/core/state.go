package core

import (
	"context"

	"fmt"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type UserAgentState struct {
	ClearedBefore *string `json:"cleared_before,omitempty"`
	ReadThrough   *string `json:"read_through,omitempty"`
	UnreadReplies int     `json:"unread_replies"`
	PinnedAt      *string `json:"pinned_at,omitempty"`
}

type UserAgentStates map[string]UserAgentState

var everyUserAgentStates, seenUserAgentStates = userAgentStatesQuery(""), userAgentStatesQuery("$4")

func userAgentStatesQuery(viewer string) string {
	return `
	with recursive` + UnreadDirectRepliesCTE(viewer) + `,
	unread as (
		select session_id, count(*)::int as unread from unread_direct_replies group by session_id
	),
	pinned as (
		select session_id, pinned_at from user_agent_pin
		where login = $1 and ($3::text is null or session_id = $3::text)
	)
	select coalesce(direct_marks.session_id, unread.session_id, pinned.session_id),
	       direct_marks.cleared_before, direct_marks.read_through,
	       coalesce(unread.unread, 0), pinned.pinned_at
	from direct_marks
	full join unread on unread.session_id = direct_marks.session_id
	full join pinned on pinned.session_id = coalesce(direct_marks.session_id, unread.session_id)
	order by 1
`
}

func (s *Server) LoadUserAgentStates(ctx context.Context, login string, sessionID *string) (UserAgentStates, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	statement, args := everyUserAgentStates, UnreadDirectRepliesArgs(login, sessionID)
	if !access.SeesEveryRow(viewer) {
		statement, args = seenUserAgentStates, append(args, access.VisibilityArgument(viewer))
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := UserAgentStates{}
	for rows.Next() {
		var session string
		var clearedBefore, readThrough, pinnedAt *time.Time
		var state UserAgentState
		if err := rows.Scan(&session, &clearedBefore, &readThrough, &state.UnreadReplies, &pinnedAt); err != nil {
			return nil, err
		}
		state.ClearedBefore = apiform.TimestampPtr(clearedBefore)
		state.ReadThrough = apiform.TimestampPtr(readThrough)
		state.PinnedAt = apiform.TimestampPtr(pinnedAt)
		states[session] = state
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.LeaveOutUnseenAgents(ctx, states)
}

type personMarksLock int

const (
	MarksAlone personMarksLock = iota
	MarksBesideTheInbox
)

const personMarksLockNamespace int32 = 0x4D41524B

func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string, mode personMarksLock) error {
	var err error
	if mode == MarksBesideTheInbox {
		err = store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`, personMarksLockNamespace, login)
	} else {
		err = store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock($1, hashtext($2::text))`, personMarksLockNamespace, login)
	}
	if err != nil {
		return fmt.Errorf("take the person's marks lock: %w", err)
	}
	return nil
}
