package core

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
)

type threadFollowState struct {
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

const threadFollowStateQuery = `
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
	select f.follows, f.since, (select at from written)
	from (select 1) one
	left join comment_thread_follows f on f.comment_id = $1 and f.session_id = $2
`

func ReadThreadFollowState(ctx context.Context, q Queryer, root, sessionID string) (threadFollowState, error) {
	var state threadFollowState
	var follows *bool
	var since *time.Time
	if err := q.QueryRow(ctx, threadFollowStateQuery, root, sessionID, threadreach.MaxDepth).
		Scan(&follows, &since, &state.lastWritten); err != nil {
		return threadFollowState{}, fmt.Errorf("read session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	if follows != nil && since != nil {
		state.recorded, state.follows, state.since = true, *follows, *since
	}
	return state, nil
}

const threadWritersQuery = `
	with recursive thread as (
		select id, 0 as depth from comments where id = $1
		union
		select c.id, t.depth + 1
		from thread t
		join comments c on c.reply_to = t.id
		where t.depth < $3
	)
	select c.author - 'origin', max(c.created_at)
	from thread t
	join comments c on c.id = t.id
	where c.author->>'kind' = 'session' and c.author->>'id' = $2
	group by c.author - 'origin'
`

func knownThreadFollowState(ctx context.Context, q Queryer, stored threadFollowState, root, sessionID string) (threadFollowState, error) {
	if ViewerFrom(ctx).Session == sessionID {
		return stored, nil
	}
	if every, err := SeesEveryWriter(ctx, q); err != nil || every {
		return stored, err
	}
	type entry struct {
		follows bool
		at      time.Time
		by      model.Actor
	}
	failed := func(err error) (threadFollowState, error) {
		return threadFollowState{}, fmt.Errorf("read who wrote session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	var writers []model.Actor
	read := func(columns func(*entry) []any, statement string, arguments ...any) ([]entry, error) {
		rows, err := q.Query(ctx, statement, arguments...)
		if err != nil {
			return nil, err
		}
		var entries []entry
		var next entry
		_, err = pgx.ForEachRow(rows, columns(&next), func() error {
			entries, writers = append(entries, next), append(writers, next.by)
			next.by = model.Actor{}
			return nil
		})
		return entries, err
	}
	comments, err := read(func(next *entry) []any { return []any{&next.by, &next.at} }, threadWritersQuery, root, sessionID, threadreach.MaxDepth)
	if err != nil {
		return failed(err)
	}
	var choices []entry
	if stored.recorded {
		choices, err = read(func(next *entry) []any { return []any{&next.follows, &next.at, &next.by} }, threadreach.ChoicesQuery, root, sessionID)
		if err != nil {
			return failed(err)
		}
	}
	hides, err := HiddenActorsOf(ctx, q, writers...)
	if err != nil {
		return failed(err)
	}
	var known threadFollowState
	for _, comment := range comments {
		if !hides(comment.by) && (known.lastWritten == nil || comment.at.After(*known.lastWritten)) {
			known.lastWritten = &comment.at
		}
	}
	for index, choice := range choices {
		if AgentsOwn(choice.by, sessionID) && hides(choice.by) {
			continue
		}
		known.recorded, known.follows, known.since = true, choice.follows, choice.at
		if index == len(choices)-1 {
			known.since = stored.since
		}
	}
	return known, nil
}

// SetThreadFollow makes a session follow the thread of the comment root, or leave it, and says whether that changed
// anything that ctx's caller can tell. A write that changed something, and wrote its event, by an entry whose writer the
// caller sees as Dispatch would tell them who wrote it.
func SetThreadFollow(ctx context.Context, tx pgx.Tx, root, sessionID string, follow bool) (bool, error) {
	stored, err := ReadThreadFollowState(ctx, tx, root, sessionID)
	if err != nil {
		return false, err
	}
	known, err := knownThreadFollowState(ctx, tx, stored, root, sessionID)
	if err != nil {
		return false, err
	}
	if follow && stored.Following() && known.Following() || !follow && known.LeaveStands() {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		insert into comment_thread_follows (comment_id, session_id, follows, since)
		values ($1, $2, $3, clock_timestamp())
		on conflict (comment_id, session_id) do update set follows = excluded.follows, since = excluded.since
	`, root, sessionID, follow); err != nil {
		return false, fmt.Errorf("record session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	return true, nil
}
