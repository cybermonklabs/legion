package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	inboxDismissReplyPrefix = "reply:"
	inboxDismissAgentPrefix = "agent:"
	inboxDismissAskPrefix   = "ask:"
)

var (
	inboxDismissReplyThreads = inboxReplyMatchQuery(inboxsql.MyRepliesInbox, "replied_at")
	inboxRestoreReplyThreads = inboxReplyMatchQuery(inboxsql.MyRepliesDismissed, "dismissed_at")
)

const inboxDismissNamedThreads = `
	select t.thread_id::text, t.issue_key, t.artifact_id::text, t.version, t.project_key
	from user_threads t
	where t.login = $1 and t.thread_id = any($2::uuid[])
	order by t.thread_id`

const (
	inboxDismissNoReplies        = `'{}'::text[]`
	inboxDismissNamedRoots       = `r.root_id = any($4::uuid[])`
	inboxRestoreDismissedThrough = `r.dismissed_at <= least($4::text::timestamptz, now())`
)

var (
	inboxDismissAgentThreads = inboxAgentRootsQuery(
		inboxsql.MyAgentInboxRoots, inboxAgentUnreadReplies, inboxAgentRepliedThrough)
	inboxDismissAgentByID = inboxAgentRootsQuery(
		inboxsql.MyAgentInboxRoots, inboxAgentUnreadReplies, inboxDismissNamedRoots)
	inboxRestoreAgentThreads = inboxAgentRootsQuery(
		myAgentDismissedRoots, inboxDismissNoReplies, inboxRestoreDismissedThrough)
	inboxRestoreAgentThreadsByID = inboxAgentRootsQuery(
		myAgentDismissedRoots, inboxDismissNoReplies, inboxDismissNamedRoots)
)

const inboxDismissLockAgentRoots = `
	select 1 from messages
	where id = any($1::uuid[])
	order by id
	for update`

func lockInboxAgentRoots(ctx context.Context, tx pgx.Tx, roots []string) error {
	if err := store.ExecLockWait(ctx, tx, inboxDismissLockAgentRoots, roots); err != nil {
		return fmt.Errorf("lock the agent threads' roots: %w", err)
	}
	return nil
}

var inboxDismissCheckAgentRoots = inboxsql.MyAgentMarks + `
	roots as (
		select drawn.root as root_id, drawn.newest
		from unnest($3::uuid[], $4::uuid[]) as drawn(root, newest)
	)
	select r.root_id::text` + inboxsql.MyAgentRootsWithFacts + `
	where agent.reply_id = r.newest
	  and agent.unread_reply_ids::uuid[] <@ $5::uuid[]`

const (
	inboxDismissMarkThreads = `
	update user_threads t
	set dismissed_at = least($2::text::timestamptz, now()),
	    read_through = greatest(t.read_through, least($2::text::timestamptz, now()))
	from unnest($3::uuid[], $4::text[], $5::bigint[]) as seen(thread_id, project_key, version)
	where t.login = $1 and t.thread_id = seen.thread_id and t.project_key = seen.project_key
	  and t.dismissed_at is null and t.version = seen.version
	returning t.project_key`
	inboxRestoreThreads = `
	update user_threads t set dismissed_at = null
	from unnest($2::uuid[], $3::text[]) as found(thread_id, project_key)
	where t.login = $1 and t.thread_id = found.thread_id and t.project_key = found.project_key
	  and t.dismissed_at is not null
	returning t.project_key`
)

const (
	inboxDismissMarkAgentThreads = `
	insert into user_agent_thread_dismissed (login, message_id, dismissed_at)
	select $1, named.root, least($2::text::timestamptz, now())
	from unnest($3::uuid[]) with ordinality as named(root, position)
	order by named.position
	on conflict (login, message_id) do update
	  set dismissed_at = excluded.dismissed_at
	  where user_agent_thread_dismissed.dismissed_at < excluded.dismissed_at
	returning message_id::text, xmax = 0 as inserted`
	inboxDismissLockAgentThreads = `
	select 1 from user_agent_thread_dismissed
	where login = $1 and message_id = any($2::uuid[])
	order by message_id
	for no key update`
	inboxRestoreAgentThreadRows = `
	delete from user_agent_thread_dismissed
	where login = $1 and message_id = any($2::uuid[])
	returning message_id::text, false`
)

func lockInboxAgentThreads(ctx context.Context, tx pgx.Tx, login string, roots []string) error {
	if err := store.ExecLockWait(ctx, tx, inboxDismissLockAgentThreads, login, roots); err != nil {
		return fmt.Errorf("lock the caller's agent threads: %w", err)
	}
	return nil
}

type inboxDismissRows struct {
	threads      []string
	roots        []string
	seenVersions map[string]int64
	seenNewest   map[string]string
	seenUnread   []string
}

func (rows inboxDismissRows) named() bool {
	return len(rows.threads) > 0 || len(rows.roots) > 0
}

type inboxDismissPlan struct {
	replyThreads     string
	agentThreads     string
	agentByID        string
	markThreads      string
	markAgentThreads string
	through          *string
	restore          bool
}

func inboxDismissPlanOf(input inboxDismissRequest) inboxDismissPlan {
	plan := inboxDismissPlan{
		replyThreads:     inboxDismissReplyThreads,
		agentThreads:     inboxDismissAgentThreads,
		agentByID:        inboxDismissAgentByID,
		markThreads:      inboxDismissMarkThreads,
		markAgentThreads: inboxDismissMarkAgentThreads,
		through:          input.DismissThrough,
	}
	if input.Restore {
		plan.replyThreads = inboxRestoreReplyThreads
		plan.agentThreads = inboxRestoreAgentThreads
		plan.agentByID = inboxRestoreAgentThreadsByID
		plan.markThreads = inboxRestoreThreads
		plan.markAgentThreads = inboxRestoreAgentThreadRows
		plan.restore = true
	}
	return plan
}

func (plan inboxDismissPlan) writeMark() []any {
	if plan.restore {
		return nil
	}
	return []any{plan.through}
}

func (plan inboxDismissPlan) seenReplies(read inboxReadThreads) []any {
	if plan.restore {
		return nil
	}
	return []any{inboxDismissSeenOf(read.replyVersions, read.threads)}
}

func inboxDismissSeenOf[Drawn any](drawn map[string]Drawn, rows []string) []Drawn {
	seen := make([]Drawn, 0, len(rows))
	for _, row := range rows {
		seen = append(seen, drawn[row])
	}
	return seen
}

func (s *server) dismissInboxUnder(
	w http.ResponseWriter, r *http.Request, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) {
	dismissed, events, err := s.dismissInboxThreads(r, actor, plan, rows, scope)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), events...)
	WriteJSON(w, http.StatusOK, inboxDismissResponse{Dismissed: dismissed})
}

func (s *server) dismissInboxThreads(
	r *http.Request, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (int, []model.Event, error) {
	ctx := r.Context()
	if !rows.named() && scope.wantsReplyThreads() {
		credential, err := s.requestCredentialArgument(r)
		if err != nil {
			return 0, nil, err
		}
		scope.replyCredential = credential
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return 0, nil, fmt.Errorf("bound the dismissal's statements: %w", err)
	}
	login := model.CanonicalLogin(actor.ID)
	if err := lockPersonMarks(ctx, tx, login, marksBesideTheInbox); err != nil {
		return 0, nil, err
	}
	read, err := readInboxDismissThreads(ctx, tx, actor, login, plan, rows, scope)
	if err != nil {
		return 0, nil, err
	}
	if err := lockInboxReadOwners(ctx, tx, read, store.LockOwnersShared); err != nil {
		return 0, nil, err
	}
	if err := lockInboxProjects(ctx, tx, read.threadProjects()); err != nil {
		return 0, nil, err
	}
	if !plan.restore && len(read.agentRoots) > 0 {
		if err := lockInboxAgentRoots(ctx, tx, read.agentRoots); err != nil {
			return 0, nil, err
		}
	}
	changed, dismissed, events, err := s.dismissInboxThreadsIn(ctx, tx, actor, plan, read)
	if err != nil {
		return 0, nil, err
	}
	answered, appended, err := s.commitInboxMarks(ctx, tx, changed, events)
	if err != nil {
		return 0, nil, err
	}
	accesslog.NoteInboxDismissed(ctx, dismissed)
	return answered, appended, nil
}

func (s *server) dismissInboxThreadsIn(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, read inboxReadThreads,
) (int, int, []model.Event, error) {
	login := model.CanonicalLogin(actor.ID)
	if !plan.restore && len(read.agentRoots) > 0 {
		if err := checkInboxDismissAgentRoots(ctx, tx, actor, &read); err != nil {
			return 0, 0, nil, err
		}
	}

	events := []model.Event{}
	changed, dismissed := 0, 0
	if len(read.threads) > 0 {
		moved, err := writeInboxThreadMarks(
			ctx, tx, login, read, plan.markThreads, plan.writeMark(), plan.seenReplies(read)...)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("dismiss the inbox's threads: %w", err)
		}
		changed += moved.marked
		if !plan.restore {
			dismissed += moved.marked
		}
		for _, project := range moved.keys {
			events = append(events, projectOwner(project).event(
				"user_thread_state.updated", actor, model.UserThreadStateEventPayload{Login: login},
			))
		}
	}
	if len(read.agentRoots) > 0 {
		sessions, roots, inserted, err := s.dismissInboxAgentThreads(ctx, tx, login, plan, read)
		if err != nil {
			return 0, 0, nil, err
		}
		changed += roots
		dismissed += inserted
		for _, session := range sessions {
			events = append(events, userAgentStateEvent(actor, session))
		}
	}
	return changed, dismissed, events, nil
}

func readInboxDismissThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string,
	plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (inboxReadThreads, error) {
	if !rows.named() {
		read, err := readInboxReadThreads(ctx, tx, actor, login,
			plan.replyThreads, plan.agentThreads, plan.through, scope)
		read.drawnUnread = read.replies
		return read, err
	}
	read := newInboxReadThreads()
	if err := readInboxNamedThreads(ctx, tx, &read, login, rows.threads); err != nil {
		return read, err
	}
	err := readInboxNamedRoots(ctx, tx, actor, plan, rows, &read)
	return read, err
}

func readInboxNamedThreads(ctx context.Context, tx pgx.Tx, read *inboxReadThreads, login string, threads []string) error {
	seen := slices.DeleteFunc(slices.Clone(threads), func(id string) bool { return hidesID(ctx, id) })
	if len(seen) == 0 {
		return nil
	}
	return readInboxReplyRows(ctx, tx, read, inboxDismissNamedThreads, login, seen)
}

func readInboxNamedRoots(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, read *inboxReadThreads,
) error {
	if len(rows.roots) > 0 {
		args := append(unreadDirectRepliesArgs(actor.ID, nil), rows.roots)
		if err := readInboxAgentRows(ctx, tx, read, plan.agentByID, args); err != nil {
			return err
		}
	}
	maps.Copy(read.replyVersions, rows.seenVersions)
	maps.Copy(read.rootVersions, rows.seenNewest)
	read.drawnUnread = rows.seenUnread
	return nil
}

func checkInboxDismissAgentRoots(
	ctx context.Context, tx pgx.Tx, actor model.Actor, read *inboxReadThreads,
) error {
	marks := unreadDirectRepliesArgs(actor.ID, nil)
	newest := inboxDismissSeenOf(read.rootVersions, read.agentRoots)
	drawn := read.drawnUnread
	if drawn == nil {
		drawn = []string{}
	}
	args := append(marks[:2:2], read.agentRoots, newest, drawn)
	rows, err := tx.Query(ctx, inboxDismissCheckAgentRoots, args...)
	if err != nil {
		return fmt.Errorf("check the agent threads' replies: %w", err)
	}
	defer rows.Close()
	keep := map[string]struct{}{}
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return fmt.Errorf("scan a checked agent thread: %w", err)
		}
		keep[root] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("check the agent threads' replies: %w", err)
	}
	read.keepAgentRoots(keep)
	return nil
}

func (read *inboxReadThreads) keepAgentRoots(keep map[string]struct{}) {
	roots := read.agentRoots[:0]
	for _, root := range read.agentRoots {
		if _, kept := keep[root]; !kept {
			delete(read.rootSessions, root)
			delete(read.rootVersions, root)
			continue
		}
		roots = append(roots, root)
	}
	read.agentRoots = roots
	replies, sessions := read.replies[:0], read.sessions[:0]
	for i, reply := range read.replies {
		if _, kept := keep[read.roots[reply]]; !kept {
			delete(read.roots, reply)
			continue
		}
		replies = append(replies, reply)
		sessions = append(sessions, read.sessions[i])
	}
	read.replies, read.sessions = replies, sessions
}

func (s *server) dismissInboxAgentThreads(
	ctx context.Context, tx pgx.Tx, login string, plan inboxDismissPlan, read inboxReadThreads,
) ([]string, int, int, error) {
	if err := lockInboxAgentThreads(ctx, tx, login, read.agentRoots); err != nil {
		return nil, 0, 0, err
	}
	args := inboxMarkArgs(login, plan.writeMark(), read.agentRoots)
	rows, err := tx.Query(ctx, plan.markAgentThreads, args...)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("dismiss the inbox's agent threads: %w", err)
	}
	defer rows.Close()
	changed := map[string]struct{}{}
	dismissed := 0
	for rows.Next() {
		var root string
		var inserted bool
		if err := rows.Scan(&root, &inserted); err != nil {
			return nil, 0, 0, fmt.Errorf("scan a dismissed agent thread: %w", err)
		}
		changed[root] = struct{}{}
		if inserted {
			dismissed++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("dismiss the inbox's agent threads: %w", err)
	}
	sessions := map[string]struct{}{}
	for root := range changed {
		sessions[read.rootSessions[root]] = struct{}{}
	}
	if len(read.replies) > 0 {
		marked, _, err := s.markInboxReadAgentReplies(ctx, tx, login, read)
		if err != nil {
			return nil, 0, 0, err
		}
		for _, session := range marked {
			sessions[session] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(sessions)), len(changed), dismissed, nil
}
