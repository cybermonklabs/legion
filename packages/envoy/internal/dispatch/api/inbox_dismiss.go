package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

var inboxDismissNamedThreads = `
	with reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
	select t.thread_id::text, t.issue_key, t.artifact_id::text, t.version
	from user_threads t
	where t.login = $1 and t.thread_id = any($2::uuid[])
	  and ` + inboxsql.ThreadVisible("t.project_key", "(select arg from reply_visibility)") + `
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
	inboxMuteAgentByID = inboxAgentRootsQuery(inboxsql.MyAgentMarks+`
		roots as (
			select m.id as root_id from messages m
			where `+inboxsql.MyAgentRootFilter("m")+`
		)`, inboxAgentUnreadReplies, inboxDismissNamedRoots)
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
	  and agent.unread_reply_ids <@ coalesce(
		$5::text[], array(select jsonb_array_elements_text($6::jsonb -> r.root_id::text)))`

const inboxDismissMarkThreads = `
	update user_threads t
	set dismissed_at = least($2::text::timestamptz, now()),
	    read_through = greatest(t.read_through, least($2::text::timestamptz, now()))
	from unnest($3::uuid[], $4::bigint[]) as seen(thread_id, version)
	where t.login = $1 and t.thread_id = seen.thread_id and t.dismissed_at is null
	  and t.version = seen.version
	returning t.project_key, true`

var inboxMuteThreads = `
	update user_threads t
	set dismissed_at = coalesce(t.dismissed_at, least($2::text::timestamptz, now())),
	    read_through = greatest(t.read_through, t.replied_at, now()),
	    muted = true
	from unnest($3::uuid[], $4::bigint[]) as seen(thread_id, version)
	join user_threads prior on prior.login = $1 and prior.thread_id = seen.thread_id
	where t.login = $1 and t.thread_id = seen.thread_id and not t.muted and t.version = seen.version
	  and (t.replied_at is not null or t.dismissed_at is not null)
	  and ` + inboxsql.ReplyIsNotOpenAskFor("t.thread_id", "$1") + `
	returning t.project_key, prior.dismissed_at is null`

const inboxRestoreThreads = `
	update user_threads set dismissed_at = null
	where login = $1 and thread_id = any($2::uuid[]) and dismissed_at is not null
	returning project_key, false`

const (
	inboxDismissMarkAgentThreads = `
	insert into user_agent_thread_dismissed (login, message_id, dismissed_at)
	select $1, named.root, least($2::text::timestamptz, now())
	from unnest($3::uuid[]) with ordinality as named(root, position)
	order by named.position
	on conflict (login, message_id) do update
	  set dismissed_at = excluded.dismissed_at
	  where not user_agent_thread_dismissed.muted
	    and user_agent_thread_dismissed.dismissed_at < excluded.dismissed_at
	returning message_id::text, xmax = 0 as inserted`
	inboxMuteAgentThreads = `
	insert into user_agent_thread_dismissed (login, message_id, dismissed_at, muted)
	select $1, named.root, least($2::text::timestamptz, now()), true
	from unnest($3::uuid[]) with ordinality as named(root, position)
	order by named.position
	on conflict (login, message_id) do update set muted = true
	  where not user_agent_thread_dismissed.muted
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
	seenUnread   map[string][]string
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

func inboxMutePlan() inboxDismissPlan {
	return inboxDismissPlan{
		agentByID:        inboxMuteAgentByID,
		markThreads:      inboxMuteThreads,
		markAgentThreads: inboxMuteAgentThreads,
	}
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
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), events...)
	core.WriteJSON(w, http.StatusOK, inboxDismissResponse{Dismissed: dismissed})
}

func (s *server) dismissInboxThreads(
	r *http.Request, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (int, []model.Event, error) {
	ctx := r.Context()
	if len(rows.threads) > 0 || (!rows.named() && scope.wantsReplyThreads()) {
		credential, err := s.RequestCredentialArgument(r)
		if err != nil {
			return 0, nil, err
		}
		scope.replyCredential = credential
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return 0, nil, fmt.Errorf("bound the dismissal's statements: %w", err)
	}
	if err := core.LockPersonMarks(ctx, tx, model.CanonicalLogin(actor.ID), core.MarksBesideTheInbox); err != nil {
		return 0, nil, err
	}
	changed, dismissed, events, err := s.dismissInboxThreadsIn(ctx, tx, actor, plan, rows, scope)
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
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (int, int, []model.Event, error) {
	login := model.CanonicalLogin(actor.ID)
	read, err := readInboxDismissThreads(ctx, tx, actor, login, plan, rows, scope)
	if err != nil {
		return 0, 0, nil, err
	}
	if err := lockInboxReadOwners(ctx, tx, read, store.LockOwnersShared); err != nil {
		return 0, 0, nil, err
	}
	if !plan.restore && len(read.agentRoots) > 0 {
		if err := lockInboxAgentRoots(ctx, tx, read.agentRoots); err != nil {
			return 0, 0, nil, err
		}
	}
	if len(read.threads) > 0 {
		if err := lockInboxThreads(ctx, tx, login, read.threads); err != nil {
			return 0, 0, nil, err
		}
	}

	changed, dismissed, events, err := s.dismissInboxAgentThreads(ctx, tx, actor, plan, read)
	if err != nil {
		return 0, 0, nil, err
	}
	if err := lockMarkProjects(ctx, tx, login, nil, nil, read.threads); err != nil {
		return 0, 0, nil, err
	}
	read.threads, err = visibleInboxMarkThreads(ctx, tx, login, read.threads, scope.replyCredential)
	if err != nil {
		return 0, 0, nil, err
	}
	marked, newlyDismissed, announced, err := dismissInboxReplyThreads(ctx, tx, actor, plan, read)
	if err != nil {
		return 0, 0, nil, err
	}
	return changed + marked, dismissed + newlyDismissed, append(announced, events...), nil
}

func visibleInboxMarkThreads(ctx context.Context, tx pgx.Tx, login string, threads []string, credential []byte) ([]string, error) {
	if len(threads) == 0 {
		return nil, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	read := newInboxReadThreads()
	err := readInboxReplyRows(ctx, tx, &read, inboxDismissNamedThreads, login, threads, credential)
	return read.threads, err
}

func dismissInboxReplyThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, read inboxReadThreads,
) (int, int, []model.Event, error) {
	if len(read.threads) == 0 {
		return 0, 0, nil, nil
	}
	login := model.CanonicalLogin(actor.ID)
	moved, err := writeLockedInboxThreadMarks(
		ctx, tx, login, read.threads, plan.markThreads, plan.writeMark(), plan.seenReplies(read)...)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("dismiss the inbox's threads: %w", err)
	}
	events := make([]model.Event, 0, len(moved.keys))
	for _, project := range moved.keys {
		events = append(events, model.UserThreadStateUpdated.New(
			model.Event{ProjectKey: &project}, actor, model.UserThreadStateEventPayload{Login: login},
		))
	}
	return moved.marked, moved.dismissed, events, nil
}

func readInboxDismissThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string,
	plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (inboxReadThreads, error) {
	if !rows.named() {
		return readInboxReadThreads(ctx, tx, actor, login, plan.replyThreads, plan.agentThreads, plan.through, scope)
	}
	read := newInboxReadThreads()
	if threads := slices.DeleteFunc(slices.Clone(rows.threads), func(id string) bool { return access.HidesID(ctx, id) }); len(threads) > 0 {
		if err := readInboxReplyRows(ctx, tx, &read, inboxDismissNamedThreads,
			login, threads, scope.replyCredential); err != nil {
			return read, err
		}
	}
	if len(rows.roots) > 0 {
		args := append(core.UnreadDirectRepliesArgs(actor.ID, nil), rows.roots)
		if err := readInboxAgentRows(ctx, tx, &read, plan.agentByID, args); err != nil {
			return read, err
		}
	}
	maps.Copy(read.replyVersions, rows.seenVersions)
	maps.Copy(read.rootVersions, rows.seenNewest)
	read.drawnUnread = rows.seenUnread
	return read, nil
}

func checkInboxDismissAgentRoots(
	ctx context.Context, tx pgx.Tx, actor model.Actor, read *inboxReadThreads,
) error {
	marks := core.UnreadDirectRepliesArgs(actor.ID, nil)
	newest := inboxDismissSeenOf(read.rootVersions, read.agentRoots)
	var listUnread []string
	if read.drawnUnread == nil {
		listUnread = read.replies
	}
	args := append(marks[:2:2], read.agentRoots, newest, listUnread, read.drawnUnread)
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
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, read inboxReadThreads,
) (int, int, []model.Event, error) {
	if len(read.agentRoots) == 0 {
		return 0, 0, nil, nil
	}
	if !plan.restore {
		if err := checkInboxDismissAgentRoots(ctx, tx, actor, &read); err != nil {
			return 0, 0, nil, err
		}
		if len(read.agentRoots) == 0 {
			return 0, 0, nil, nil
		}
	}
	login := model.CanonicalLogin(actor.ID)
	if err := lockInboxAgentThreads(ctx, tx, login, read.agentRoots); err != nil {
		return 0, 0, nil, err
	}
	args := inboxMarkArgs(login, plan.writeMark(), read.agentRoots)
	rows, err := tx.Query(ctx, plan.markAgentThreads, args...)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("dismiss the inbox's agent threads: %w", err)
	}
	defer rows.Close()
	changed := map[string]struct{}{}
	dismissed := 0
	for rows.Next() {
		var root string
		var inserted bool
		if err := rows.Scan(&root, &inserted); err != nil {
			return 0, 0, nil, fmt.Errorf("scan a dismissed agent thread: %w", err)
		}
		changed[root] = struct{}{}
		if inserted {
			dismissed++
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, nil, err
	}
	sessions := map[string]struct{}{}
	for root := range changed {
		sessions[read.rootSessions[root]] = struct{}{}
	}
	if len(read.replies) > 0 {
		marked, _, err := s.markInboxReadAgentReplies(ctx, tx, login, read)
		if err != nil {
			return 0, 0, nil, err
		}
		for _, session := range marked {
			sessions[session] = struct{}{}
		}
	}
	events := make([]model.Event, 0, len(sessions))
	for _, session := range slices.Sorted(maps.Keys(sessions)) {
		events = append(events, userAgentStateEvent(actor, session))
	}
	return len(changed), dismissed, events, nil
}
