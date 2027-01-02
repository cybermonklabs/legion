package conversationkit

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

type threadFollowState struct {
	At          time.Time
	recorded    bool
	follows     bool
	since       time.Time
	lastWritten *time.Time
}

func (state threadFollowState) Following() bool {
	if state.recorded && state.follows {
		return true
	}
	return state.lastWritten != nil && (!state.recorded || state.lastWritten.After(state.since))
}

func (state threadFollowState) LeaveStands() bool {
	return state.recorded && !state.follows &&
		(state.lastWritten == nil || !state.lastWritten.After(state.since))
}

// Changes reports whether a command to follow the thread, or to leave it, changes the place of the
// session. The comments of the session count: one that wrote in the thread follows it with no link,
// and a comment after a leave ends the leave.
func (state threadFollowState) Changes(follow bool) bool {
	if follow {
		return !state.Following()
	}
	return !state.LeaveStands()
}

var threadFollowStateQuery = `
	with recursive thread as (
		select id, 0 as depth from comments where id = $1
		union
		select c.id, t.depth + 1
		from thread t
		join comments c on c.reply_to = t.id
		where t.depth < $3
	),
	written as (
		select max(c.created_at) as at
		from thread t
		join comments c on c.id = t.id
		where c.author->>'kind' = 'session' and c.author->>'id' = $2
	)
	select f.follows, f.since, (select at from written), clock_timestamp()
	from (select 1) one
	left join lateral (` + recipients.ThreadFollows("$1::uuid::text") + `) f on f.session_id = $2
`

// ReadThreadFollowState reads the place of a session in the thread of root. Its At is the time of the read, which a follow
// and a leave take as their own. So each of them reads the state under the lock of the comment's owner: At then comes after
// each comment, follow and leave that the lock let by.
func ReadThreadFollowState(ctx context.Context, q core.Queryer, root, sessionID string) (threadFollowState, error) {
	var state threadFollowState
	var follows *bool
	var since *time.Time
	if err := q.QueryRow(ctx, threadFollowStateQuery, root, sessionID, recipients.MaxDepth).
		Scan(&follows, &since, &state.lastWritten, &state.At); err != nil {
		return threadFollowState{}, fmt.Errorf("read session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	if follows != nil && since != nil {
		state.recorded, state.follows, state.since = true, *follows, *since
	}
	return state, nil
}

func ThreadRootOf(ctx context.Context, q core.Queryer, commentID string) (root, askID string, err error) {
	var rootID, ask *string
	if err := q.QueryRow(ctx, `
		with recursive up as (
			select id, reply_to, ask_id, 0 as depth from comments where id = $1
			union
			select c.id, c.reply_to, c.ask_id, u.depth + 1
			from up u
			join comments c on c.id = u.reply_to
			where u.depth < $2
		)
		select (select id::text from up where reply_to is null order by depth limit 1),
		       (select ask_id::text from up where ask_id is not null order by depth limit 1)
	`, commentID, recipients.MaxDepth).Scan(&rootID, &ask); err != nil {
		return "", "", fmt.Errorf("find the thread of comment %s: %w", commentID, err)
	}
	if ask != nil {
		return "", *ask, nil
	}
	if rootID == nil {
		return "", "", nil
	}
	return *rootID, "", nil
}
