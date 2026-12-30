package core

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type UserIssueState struct {
	Pinned      bool     `json:"pinned"`
	LastReadSeq int      `json:"last_read_seq"`
	Dismissed   []string `json:"dismissed"`
	Seq         int64    `json:"seq"`
}

type UserAgentState struct {
	ClearedBefore *string `json:"cleared_before,omitempty"`
	ReadThrough   *string `json:"read_through,omitempty"`
	UnreadReplies int     `json:"unread_replies"`
	PinnedAt      *string `json:"pinned_at,omitempty"`
}

type UserAgentStates map[string]UserAgentState

const (
	userAgentStatesQuery = userAgentStatesMarks + userAgentStatesClears + userAgentStatesUnread +
		userAgentStatesPinned + userAgentStatesSelect
	userAgentStateOneQuery = userAgentStatesMarks + userAgentStateNarrow + userAgentStatesClears +
		userAgentStateNarrow + userAgentStatesUnread + userAgentStateNarrow + userAgentStatesPinned +
		userAgentStateNarrow + userAgentStatesSelect

	userAgentStateNarrow = ` and session_id = $3`
	userAgentStatesMarks = `
	with direct_marks as (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       marked.read_through, cleared.cleared_before
		from (
			select session_id, read_through from user_agent_read
			where login = $1`
	userAgentStatesClears = `
		) marked
		full join (
			select session_id, cleared_before from user_agent_state
			where login = $2`
	userAgentStatesUnread = `
		) cleared on cleared.session_id = marked.session_id
	),
	unread as (
		select session_id, unread from user_agent_unread
		where login = $1`
	userAgentStatesPinned = `
	),
	pinned as (
		select session_id, pinned_at from user_agent_pin
		where login = $1`
	userAgentStatesSelect = `
	)
	select coalesce(direct_marks.session_id, unread.session_id, pinned.session_id),
	       direct_marks.cleared_before, direct_marks.read_through,
	       coalesce(unread.unread, 0), pinned.pinned_at
	from direct_marks
	full join unread on unread.session_id = direct_marks.session_id
	full join pinned on pinned.session_id = coalesce(direct_marks.session_id, unread.session_id)
	order by 1
`
)

func (s *Server) LoadUserAgentStates(ctx context.Context, login string, sessionID *string) (UserAgentStates, error) {
	canonical := model.CanonicalLogin(login)
	var rows pgx.Rows
	var err error
	if sessionID == nil {
		rows, err = s.Deps.Store.Pool.Query(ctx, userAgentStatesQuery, canonical, login)
	} else {
		rows, err = s.Deps.Store.Pool.Query(ctx, userAgentStateOneQuery, canonical, login, *sessionID)
	}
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
	return states, rows.Err()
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
