package inbox

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	select t.thread_id::text, t.issue_key, t.artifact_id::text, t.version, t.project_key
	from user_threads t
	where t.login = $1 and t.thread_id = any($2::uuid[]) and ` + store.ProjectThreadPartSQL("t") + `
	order by t.thread_id`

const (
	inboxDismissNoReplies        = `'{}'::text[]`
	inboxDismissNamedRoots       = `r.root_id = any($4::uuid[])`
	inboxRestoreDismissedThrough = `r.dismissed_at <= least($4::text::timestamptz, now())`
)

var (
	inboxDismissAgentThreads = inboxSeenAgentRootsQuery(
		inboxsql.MyAgentInboxRoots(agentVisibility), inboxAgentUnreadReplies, inboxAgentRepliedThrough)
	inboxDismissAgentByID = inboxAgentRootsQuery(
		inboxsql.MyAgentInboxRoots(agentVisibility), inboxAgentUnreadReplies, inboxDismissNamedRoots)
	inboxRestoreAgentThreads = inboxSeenAgentRootsQuery(
		myAgentDismissedRoots(agentVisibility), inboxDismissNoReplies, inboxRestoreDismissedThrough)
	inboxRestoreAgentThreadsByID = inboxAgentRootsQuery(
		myAgentDismissedRoots(agentVisibility), inboxDismissNoReplies, inboxDismissNamedRoots)
)

const inboxDismissLockAgentRoots = `
	select 1 from comments
	where id = any($1::uuid[])
	order by id
	for update`

func lockInboxAgentRoots(ctx context.Context, tx pgx.Tx, roots []string) error {
	if len(roots) == 0 {
		return nil
	}
	if _, err := store.LockRows(ctx, tx, inboxDismissLockAgentRoots, roots); err != nil {
		return fmt.Errorf("lock the agent threads' roots: %w", err)
	}
	return nil
}

var inboxDismissCheckAgentRoots = withAgentVisibility("$6") + `
	select * from (` + inboxsql.MyAgentMarks + `
	roots as (
		select drawn.root as root_id, drawn.newest, held.read_through, held.dismissed_at as dismissal
		from unnest($3::uuid[], $4::uuid[]) as drawn(root, newest)
		left join user_threads held on held.login = $1 and held.thread_id = drawn.root and held.agent_session_id is not null
	)
	select r.root_id::text, ` + inboxsql.UncoveredReplies(agentVisibility) + ` as uncovered` + inboxsql.MyAgentRootsWithFacts(agentVisibility) + `
	where agent.reply_id = r.newest
	  and agent.unread_reply_ids::uuid[] <@ $5::uuid[]
	  and r.root_id not in (select d.thread_id from ` + inboxsql.AgentDismissals(agentVisibility) + ` d)) checked`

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

type inboxThreadMarks func(ctx context.Context, tx pgx.Tx, login string, through *string, read inboxReadThreads) ([]string, error)

func dismissFoundThreads(ctx context.Context, tx pgx.Tx, login string, through *string, read inboxReadThreads) ([]string, error) {
	return marks.DismissThreads(ctx, tx, login, through, read.foundAsSeen())
}

func restoreFoundThreads(ctx context.Context, tx pgx.Tx, login string, through *string, read inboxReadThreads) ([]string, error) {
	return marks.RestoreThreads(ctx, tx, login, through, read.found())
}

type inboxDismissPlan struct {
	replyThreads string
	agentThreads string
	agentByID    string
	markThreads  inboxThreadMarks
	through      *string
	restore      bool
}

func inboxDismissPlanOf(input inboxDismissRequest) inboxDismissPlan {
	plan := inboxDismissPlan{
		replyThreads: inboxDismissReplyThreads,
		agentThreads: inboxDismissAgentThreads,
		agentByID:    inboxDismissAgentByID,
		markThreads:  dismissFoundThreads,
		through:      input.DismissThrough,
	}
	if input.Restore {
		plan.replyThreads = inboxRestoreReplyThreads
		plan.agentThreads = inboxRestoreAgentThreads
		plan.agentByID = inboxRestoreAgentThreadsByID
		plan.markThreads = restoreFoundThreads
		plan.restore = true
	}
	return plan
}

func inboxDismissSeenOf[Drawn any](drawn map[string]Drawn, rows []string) []Drawn {
	seen := make([]Drawn, 0, len(rows))
	for _, row := range rows {
		seen = append(seen, drawn[row])
	}
	return seen
}

func (s *Server) dismissInboxUnder(
	w http.ResponseWriter, r *http.Request, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) {
	dismissed, events, committed, err := s.dismissInboxThreads(r, actor, plan, rows, scope)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), committed, events...)
	routing.WriteJSON(w, http.StatusOK, inboxDismissResponse{Dismissed: dismissed})
}

func (s *Server) dismissInboxThreads(
	r *http.Request, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, scope inboxReadScope,
) (int, []model.Event, time.Time, error) {
	ctx := r.Context()
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		return 0, nil, time.Time{}, err
	}
	scope.credential = credential
	login := model.CanonicalLogin(actor.ID)
	read, tx, err := s.beginInboxMarks(ctx, login, plan.through, func(ctx context.Context, tx pgx.Tx) (inboxReadThreads, error) {
		return readInboxDismissThreads(ctx, tx, actor, login, plan, rows, scope)
	})
	if err != nil {
		return 0, nil, time.Time{}, err
	}
	defer tx.Rollback(ctx)
	changed, events, err := s.dismissInboxThreadsIn(ctx, tx, actor, plan, read, scope.credential)
	if err != nil {
		return 0, nil, time.Time{}, err
	}
	answered, appended, committed, err := s.commitInboxMarks(ctx, tx, changed, events)
	if err != nil {
		return 0, nil, time.Time{}, err
	}
	dismissed := changed
	if plan.restore {
		dismissed = 0
	}
	accesslog.NoteInboxDismissed(ctx, dismissed)
	return answered, appended, committed, nil
}

func (s *Server) dismissInboxThreadsIn(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, read inboxReadThreads, credential []byte,
) (int, []model.Event, error) {
	login := model.CanonicalLogin(actor.ID)
	if !plan.restore && len(read.agentRoots) > 0 {
		if err := checkInboxDismissAgentRoots(ctx, tx, actor, &read, credential); err != nil {
			return 0, nil, err
		}
	}

	events := []model.Event{}
	changed := 0
	if len(read.threads) > 0 {
		moved, err := plan.markThreads(ctx, tx, login, plan.through, read)
		if err != nil {
			return 0, nil, fmt.Errorf("dismiss the inbox's threads: %w", err)
		}
		changed += len(moved)
		for _, project := range distinctProjects(moved) {
			events = append(events, model.UserThreadStateUpdated.New(
				model.Event{ProjectKey: &project}, actor, model.UserThreadStateEventPayload{Login: login},
			))
		}
	}
	if len(read.agentRoots) > 0 {
		sessions, roots, err := dismissInboxAgentThreads(ctx, tx, actor, plan, read, credential)
		if err != nil {
			return 0, nil, err
		}
		changed += roots
		for _, session := range sessions {
			events = append(events, userAgentStateEvent(actor, session))
		}
	}
	return changed, events, nil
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
	err := readInboxNamedRoots(ctx, tx, actor, plan, rows, &read, scope.credential)
	return read, err
}

func readInboxNamedThreads(ctx context.Context, tx pgx.Tx, read *inboxReadThreads, login string, named []string) error {
	threads := seenByCaller(ctx, named)
	if len(threads) == 0 {
		return nil
	}
	return readInboxReplyRows(ctx, tx, read, inboxDismissNamedThreads, login, threads)
}

func readInboxNamedRoots(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, rows inboxDismissRows, read *inboxReadThreads, credential []byte,
) error {
	if roots := seenByCaller(ctx, rows.roots); len(roots) > 0 {
		args := append(unreadDirectRepliesArgs(actor.ID), roots, credential)
		if err := readInboxAgentRows(ctx, tx, read, plan.agentByID, args); err != nil {
			return err
		}
	}
	maps.Copy(read.replyVersions, rows.seenVersions)
	maps.Copy(read.rootVersions, rows.seenNewest)
	read.drawnUnread = rows.seenUnread
	return nil
}

func seenByCaller(ctx context.Context, ids []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return access.HidesID(ctx, id) })
}

func checkInboxDismissAgentRoots(
	ctx context.Context, tx pgx.Tx, actor model.Actor, read *inboxReadThreads, credential []byte,
) error {
	marks := unreadDirectRepliesArgs(actor.ID)
	newest := inboxDismissSeenOf(read.rootVersions, read.agentRoots)
	drawn := read.drawnUnread
	if drawn == nil {
		drawn = []string{}
	}
	args := append(marks[:2:2], read.agentRoots, newest, drawn, credential)
	rows, err := tx.Query(ctx, inboxDismissCheckAgentRoots, args...)
	if err != nil {
		return fmt.Errorf("check the agent threads' replies: %w", err)
	}
	defer rows.Close()
	keep := map[string]struct{}{}
	for rows.Next() {
		var root string
		var uncovered []string
		if err := rows.Scan(&root, &uncovered); err != nil {
			return fmt.Errorf("scan a checked agent thread: %w", err)
		}
		keep[root] = struct{}{}
		for _, answer := range uncovered {
			read.uncoveredRoots, read.uncoveredAnswers = append(read.uncoveredRoots, root), append(read.uncoveredAnswers, answer)
		}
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
	read.replies = slices.DeleteFunc(read.replies, func(reply string) bool {
		_, kept := keep[read.roots[reply]]
		return !kept
	})
}

func dismissInboxAgentThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, read inboxReadThreads, credential []byte,
) ([]string, int, error) {
	login := model.CanonicalLogin(actor.ID)
	var changed []string
	var err error
	if plan.restore {
		changed, err = marks.RestoreConversations(ctx, tx, login, plan.through, read.agentRoots)
	} else {
		changed, err = marks.DismissConversations(ctx, tx, login, plan.through, read.agentRoots, read.uncoveredRoots, read.uncoveredAnswers)
	}
	if err != nil {
		return nil, 0, err
	}
	sessions := map[string]struct{}{}
	for _, root := range changed {
		sessions[read.rootSessions[root]] = struct{}{}
	}
	moved, err := readConversations(ctx, tx, actor, read.replies, credential)
	if err != nil {
		return nil, 0, err
	}
	for _, session := range moved {
		sessions[session] = struct{}{}
	}
	return slices.Sorted(maps.Keys(sessions)), len(changed), nil
}
