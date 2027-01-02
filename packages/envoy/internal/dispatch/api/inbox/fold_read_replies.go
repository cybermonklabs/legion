package inbox

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	foldedConversationsBatch = 500
	foldStatementTimeout     = 10 * time.Minute
)

// FoldedReplies counts what FoldReadReplies did.
type FoldedReplies struct {
	People int
	// Conversations are those whose time moved.
	Conversations int
	// UnreadAgain are the replies of the list that are later than the time of their conversation after the move.
	UnreadAgain int
	// SecondAgent are the conversations with a missed reply of a second agent that is older than a reply of the first agent
	// in the list.
	SecondAgent int
}

var (
	foldListedConversations = `
	select distinct listed.login, root.id::text
	from user_agent_reply_read listed
	join comments reply on reply.id = listed.reply_id
	join comments root on root.id = reply.reply_to
	where root.direct_session_id is not null and root.reply_to is null
	  and root.author->>'kind' = 'user' and lower(root.author->>'id') = listed.login
	order by 1, 2`

	foldListedReplies = `
	with person as materialized (select ` + access.RecordedPersonSQL("$1::text") + ` as arg),
	root as (
		select root.id, root.direct_session_id as session_id, held.read_through,
		       greatest(agent.read_through, agent.cleared_before) as agent_at
		from comments root
		left join user_threads held on held.login = $1 and held.thread_id = root.id
		left join user_agents agent on agent.login = $1 and agent.session_id = root.direct_session_id
		where root.id = any($2::uuid[])
	), written as (
		select root.id as root_id, root.session_id, reply.created_at, listed.reply_id is not null as listed,
		       reply.author->>'id' = root.session_id as own,
		       listed.reply_id is null and reply.created_at > coalesce(root.agent_at, '-infinity'::timestamptz)
		         and ` + inboxsql.ReplyRead("reply", "root.session_id", "(select arg from person)") + ` as missed
		from root join comments reply on reply.reply_to = root.id
		left join user_agent_reply_read listed on listed.login = $1 and listed.reply_id = reply.id
		where reply.author->>'kind' = 'session'
		  and reply.created_at > coalesce(root.read_through, '-infinity'::timestamptz)
	), walked as (
		select root_id, session_id, created_at, listed, own,
		       bool_or(missed) over moment as after_missed, bool_or(missed and not own) over moment as after_second
		from written
		window moment as (partition by root_id order by created_at)
	)
	select root_id::text, session_id, max(created_at) filter (where listed and not after_missed),
	       count(*) filter (where listed and after_missed), bool_or(listed and own and after_second)
	from walked
	group by root_id, session_id
	order by root_id`

	foldReads = marks.ReadConversationsSQL(
		`select root_id, session_id, at from unnest($2::uuid[], $3::text[], $4::timestamptz[]) as walked (root_id, session_id, at)`)
)

// FoldReadReplies moves the time up to which each person read a conversation with an agent as far as the list
// user_agent_reply_read reaches: to the newest reply of the list before the first one that the person missed. They missed a
// reply that the list lacks, that they may read at their own sign-in and that their time on the agent does not cover,
// whichever agent wrote it. It passes over a conversation that another person began. Where the list does not exist it does
// nothing, and a second run moves nothing.
//
// One transaction takes at most foldedConversationsBatch conversations of one person. It holds that person's marks and then
// the first posts, as every writer of these rows does, so a mark or a reply waits for one such transaction at most.
func FoldReadReplies(ctx context.Context, pool *store.Pool) (FoldedReplies, error) {
	var folded FoldedReplies
	var listed bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.user_agent_reply_read') is not null`).Scan(&listed); err != nil {
		return folded, fmt.Errorf("look for the list of read replies: %w", err)
	}
	if !listed {
		return folded, nil
	}
	people, err := listedConversations(ctx, pool)
	if err != nil {
		return folded, err
	}
	for _, person := range people {
		for roots := range slices.Chunk(person.roots, foldedConversationsBatch) {
			if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
				done, err := foldConversations(ctx, tx, person.login, roots)
				folded.Conversations += done.Conversations
				folded.UnreadAgain += done.UnreadAgain
				folded.SecondAgent += done.SecondAgent
				return err
			}); err != nil {
				return folded, fmt.Errorf("fold the read replies of a person: %w", err)
			}
		}
		folded.People++
	}
	return folded, nil
}

type listedPerson struct {
	login string
	roots []string
}

func listedConversations(ctx context.Context, pool *store.Pool) ([]listedPerson, error) {
	var people []listedPerson
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(foldStatementTimeout)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, foldListedConversations)
		if err != nil {
			return err
		}
		var login, root string
		_, err = pgx.ForEachRow(rows, []any{&login, &root}, func() error {
			if len(people) == 0 || people[len(people)-1].login != login {
				people = append(people, listedPerson{login: login})
			}
			last := &people[len(people)-1]
			last.roots = append(last.roots, root)
			return nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the conversations of the list of read replies: %w", err)
	}
	return people, nil
}

func foldConversations(ctx context.Context, tx pgx.Tx, login string, roots []string) (FoldedReplies, error) {
	var folded FoldedReplies
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(foldStatementTimeout)); err != nil {
		return folded, err
	}
	if err := core.LockPersonMarks(ctx, tx, login); err != nil {
		return folded, err
	}
	if err := lockInboxAgentRoots(ctx, tx, roots); err != nil {
		return folded, err
	}
	rows, err := tx.Query(ctx, foldListedReplies, login, roots)
	if err != nil {
		return folded, err
	}
	var (
		moved, sessions []string
		times           []time.Time
		root, session   string
		at              *time.Time
		unread          int
		second          bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&root, &session, &at, &unread, &second}, func() error {
		folded.UnreadAgain += unread
		if second {
			folded.SecondAgent++
		}
		if at != nil {
			moved, sessions, times = append(moved, root), append(sessions, session), append(times, *at)
		}
		return nil
	}); err != nil {
		return folded, err
	}
	written, err := tx.Exec(ctx, foldReads, login, moved, sessions, times)
	if err != nil {
		return folded, err
	}
	folded.Conversations = int(written.RowsAffected())
	return folded, nil
}
