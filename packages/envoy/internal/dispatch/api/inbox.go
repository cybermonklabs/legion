package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type inboxIssue struct {
	Key      string  `json:"key"`
	Title    string  `json:"title"`
	Assignee *string `json:"assignee"`
}

type inboxDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

type askThread struct {
	Replies   []shapedComment                  `json:"replies"`
	Edits     []askEditRead                    `json:"edits"`
	Answers   []displaymodel.AskAnswerWithTree `json:"answers"`
	Followers []model.AskFollower              `json:"followers" description:"Ask followers the caller can see."`
	askReach
}

type askReach struct {
	Claimant *string `json:"claimant"`
	Route    *string `json:"route"`
	model.IssueRouteReach
}

type inboxAsk struct {
	shapedAsk
	Issue            *inboxIssue                     `json:"issue,omitempty"`
	Document         *inboxDocument                  `json:"document,omitempty"`
	Priority         *int                            `json:"priority"`
	ResolvedPriority *int                            `json:"resolved_priority"`
	PriorityFrom     *string                         `json:"priority_from"`
	LastReply        *model.AskLastReply             `json:"last_reply"`
	ApprovalGate     []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	SnoozedUntil     *string                         `json:"snoozed_until"`
	Thread           askThread                       `json:"thread"`
}

func (s *server) inboxAssigneeFilter(ctx context.Context, raw string, caller model.Actor) (mode, login string, err error) {
	switch value := strings.TrimSpace(raw); value {
	case "":
		return "", "", nil
	case "unassigned":
		return "unassigned", "", nil
	case "me":
		return "login", model.CanonicalLogin(caller.ID), nil
	default:
		login, err := s.allowedLogin(ctx, value)
		if err != nil {
			return "", "", err
		}
		return "login", login, nil
	}
}

const inboxViewer = "(select arg from ask_visibility)"

func (s *server) listInbox(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	assigneeMode, assigneeLogin, err := s.inboxAssigneeFilter(r.Context(), r.URL.Query().Get("assignee"), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	credential, err := s.requestCredentialArgument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := wantsDisplayTrees(r)
	reader := s.readDisplayTrees(r.Context(), trees)
	reads, err := s.readInboxAsks(r.Context(), caller, credential, project, assigneeMode, assigneeLogin, reader)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks, err := s.shapeInboxAsks(r.Context(), reads, reader, func(context.Context) (model.Viewer, error) { return s.callerViewer(r) })
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader.resolve()
	if err := s.inboxAtTheCut(r.Context(), asks, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	gated := 0
	for index := range asks {
		if len(asks[index].ApprovalGate) > 0 {
			gated++
		}
	}
	accesslog.NoteInboxGated(r.Context(), gated)
	accesslog.NoteInboxQuoted(r.Context(), 0)
	WriteJSON(w, http.StatusOK, asks)
}

type inboxAskRead struct {
	ask    inboxAsk
	thread askThreadParts
}

func (s *server) shapeInboxAsks(ctx context.Context, reads []inboxAskRead, reader *displayTreeReader, viewer func(context.Context) (model.Viewer, error)) ([]inboxAsk, error) {
	resolveRoute := s.askRouteReachReader(ctx)
	asks := make([]inboxAsk, len(reads))
	var followers []*[]model.AskFollower
	for index := range reads {
		asks[index] = reads[index].ask
		asks[index].Thread = shapeAskThread(reads[index].thread, reader)
		if len(asks[index].Thread.Followers) > 0 {
			followers = append(followers, &asks[index].Thread.Followers)
		}
		resolveRoute(&asks[index].Thread.askReach)
	}
	if err := s.filterAskFollowers(ctx, viewer, followers...); err != nil {
		return nil, err
	}
	for index := range asks {
		asks[index].shape(reader)
	}
	return asks, nil
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, project, assigneeMode, assigneeLogin string, reader *displayTreeReader) ([]inboxAskRead, error) {
	_, atCut := asof.CutFrom(ctx)
	args := []any{project, assigneeMode, assigneeLogin, credential}
	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	if !atCut {
		args = append(args, caller.ID)
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $5`
	}
	args = append(args, refs.VisibilityArg(caller))
	scopeColumn := askReaderScopeColumn(len(args))
	listed := inboxsql.InboxListedAsks("$1", inboxViewer)
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		with recursive ask_visibility as materialized (select `+access.ResolveArgumentSQL("$4")+` as arg), subjects as (
			select distinct i.key
			from asks a
			join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where `+listed+`
		), `+refs.IssuePriorityTerms+`
		select `+inboxsql.AskReadColumns+`,
		       i.key, i.title, i.assignee, i.priority, `+refs.IssuePriorityColumns+`,
		       ar.project_key, ar.slug, ar.name, `+snoozeColumn+`, `+scopeColumn+`
		`+inboxsql.AskReadFrom+`
		`+refs.IssuePriorityJoin+snoozeJoin+`
		where `+listed+`
		  and ($2 = ''
		       or ($2 = 'unassigned' and `+inboxsql.AskedOfPersonExpression+` is null)
		       or ($2 = 'login' and `+inboxsql.AskedOfPersonExpression+` = $3))
		order by `+refs.IssuePriorityResolved+` asc nulls last, waiting_on desc,
		         coalesce(lr.created_at, a.created_at) desc, a.id desc
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	asks := []inboxAsk{}
	for rows.Next() {
		var scope *string
		ask, err := scanInboxAsk(rows, &scope)
		if err != nil {
			return nil, err
		}
		if atCut && assigneeMode != "" && ask.WaitingOnPerson == "" {
			continue
		}
		ask.Scope = model.ScopeNamed(scope)
		asks = append(asks, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	askPointers := make([]*model.Ask, len(asks))
	askIDs := make([]string, len(asks))
	var issueKeys []string
	for index := range asks {
		askPointers[index] = &asks[index].Ask
		askIDs[index] = asks[index].ID
		if issue := asks[index].Issue; issue != nil {
			issueKeys = append(issueKeys, issue.Key)
		}
	}
	batch := &pgx.Batch{}
	applyAskDetails := queueAskReadDetails(ctx, batch, caller, askPointers)
	gates := queueApprovalGates(ctx, batch, issueKeys)
	if batch.Len() != 0 {
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return nil, err
		}
	}
	if err := applyAskDetails(); err != nil {
		return nil, err
	}
	parts, err := s.readAskThreadParts(ctx, tx, caller, askIDs)
	if err != nil {
		return nil, err
	}
	for _, gate := range gates {
		registerApprovalGateTrees(reader, gate)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	reads := make([]inboxAskRead, len(asks))
	for index := range asks {
		if issue := asks[index].Issue; issue != nil {
			asks[index].ApprovalGate = gates[issue.Key]
		}
		reads[index] = inboxAskRead{ask: asks[index], thread: parts[asks[index].ID]}
	}
	return reads, nil
}

func scanInboxAsk(scanned pgx.Row, extra ...any) (inboxAsk, error) {
	var ask inboxAsk
	var issueKey, issueTitle, issueAssignee, documentProject, documentSlug, documentName *string
	var snoozedUntil *time.Time
	row, reply, err := scanAskRead(scanned, append([]any{&issueKey, &issueTitle, &issueAssignee, &ask.Priority,
		&ask.ResolvedPriority, &ask.PriorityFrom, &documentProject, &documentSlug, &documentName, &snoozedUntil}, extra...)...)
	if err != nil {
		return inboxAsk{}, err
	}
	ask.Ask = row
	ask.LastReply = reply
	if snoozedUntil != nil {
		stamp := timestampValue(*snoozedUntil)
		ask.SnoozedUntil = &stamp
	}
	if issueKey != nil {
		ask.Issue = &inboxIssue{Key: *issueKey, Title: *issueTitle, Assignee: issueAssignee}
	}
	if documentProject != nil {
		ask.Document = &inboxDocument{Project: *documentProject, Slug: *documentSlug, Name: *documentName}
	}
	return ask, nil
}
