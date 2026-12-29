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
	Status   *string `json:"status,omitempty"`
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
	Followers []model.AskFollower              `json:"followers"`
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

func inboxRowsQuery(atCut bool) string {
	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	scopeParam := 5
	if !atCut {
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $5`
		scopeParam = 6
	}
	listed := inboxsql.InboxListedAsks("$1", inboxViewer)
	return `
		with recursive ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$4") + ` as arg), subjects as (
			select distinct i.key
			from asks a
			join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where ` + listed + `
		), ` + refs.IssuePriorityTerms + `
		select ` + inboxsql.AskReadColumns + `,
		       i.key, i.title, i.status::text, i.assignee, i.priority, ` + refs.IssuePriorityColumns + `,
		       ar.project_key, ar.slug, ar.name, ` + snoozeColumn + `, ` + askReaderScopeColumn(scopeParam) + `
		` + inboxsql.AskReadFrom + `
		` + refs.IssuePriorityJoin + snoozeJoin + `
		where ` + listed + `
		  and ($2 = ''
		       or ($2 = 'unassigned' and ` + inboxsql.AskedOfPersonExpression + ` is null)
		       or ($2 = 'login' and ` + inboxsql.AskedOfPersonExpression + ` = $3))
		order by ` + refs.IssuePriorityResolved + ` asc nulls last, waiting_on desc,
		         coalesce(lr.created_at, a.created_at) desc, a.id desc
	`
}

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
	ctx := r.Context()
	trees := wantsDisplayTrees(r)
	reader := s.readDisplayTrees(ctx, trees)
	reads, err := s.readInboxAsks(ctx, caller, credential, project, assigneeMode, assigneeLogin, trees, reader)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks := shapeInboxAsks(reads, func(*askReach) {}, reader)
	reader.resolve()
	if _, atCut := asof.CutFrom(ctx); atCut {
		at := elementsOf("")
		for index := range asks {
			leaveOutInboxEntryAtTheCut(ctx, asks[index].ApprovalGate, at(index))
		}
	}
	gated := 0
	for index := range asks {
		if len(asks[index].ApprovalGate) > 0 {
			gated++
		}
	}
	accesslog.NoteInboxGated(ctx, gated)
	accesslog.NoteInboxQuoted(ctx, 0)
	WriteJSON(w, http.StatusOK, asks)
}

type inboxAskRead struct {
	ask    inboxAsk
	thread askThreadParts
}

func shapeInboxAsks(reads []inboxAskRead, resolveRoute func(*askReach), reader *displayTreeReader) []inboxAsk {
	asks := make([]inboxAsk, len(reads))
	for index := range reads {
		asks[index] = reads[index].ask
		asks[index].Thread = shapeAskThread(reads[index].thread, reader)
		resolveRoute(&asks[index].Thread.askReach)
	}
	for index := range asks {
		asks[index].shape(reader)
	}
	return asks
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, project, assigneeMode, assigneeLogin string, trees bool, reader *displayTreeReader) ([]inboxAskRead, error) {
	var reads []inboxAskRead
	err := againWithoutRefusedRoutes(func(routesRefused error) error {
		var err error
		reads, err = s.readInboxSnapshot(ctx, caller, credential, project, assigneeMode, assigneeLogin, trees, reader, routesRefused)
		return err
	})
	return reads, err
}

func (s *server) readInboxSnapshot(ctx context.Context, caller model.Actor, credential []byte, project, assigneeMode, assigneeLogin string, trees bool, reader *displayTreeReader, routesRefused error) ([]inboxAskRead, error) {
	_, atCut := asof.CutFrom(ctx)
	args := []any{project, assigneeMode, assigneeLogin, string(credential), caller.ID}
	if atCut {
		args = args[:4]
	}
	args = append(args, refs.VisibilityArg(caller))
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var b pgx.Batch
	asks := []inboxAsk{}
	b.Queue(inboxRowsQuery(atCut), args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var scope *string
			ask, err := scanInboxAsk(rows, &scope)
			if err != nil {
				return err
			}
			if atCut && assigneeMode != "" && ask.WaitingOnPerson == "" {
				continue
			}
			ask.Scope = model.ScopeNamed(scope)
			asks = append(asks, ask)
		}
		return rows.Err()
	})
	if err := s.sendStage(ctx, tx, &b).Close(); err != nil {
		return nil, err
	}
	askPointers := make([]*model.Ask, len(asks))
	var issueKeys []string
	for index := range asks {
		askPointers[index] = &asks[index].Ask
		if issue := asks[index].Issue; issue != nil {
			issueKeys = append(issueKeys, issue.Key)
		}
	}
	threads := listedAskThreadRows{routesRefused: routesRefused}
	var gates map[string][]displaymodel.ApprovalGateLine
	if len(asks) != 0 {
		ids := distinctAskIDs(askPointers)
		var details pgx.Batch
		apply := queueAskListDetails(ctx, &details, caller, ids, &threads, trees)
		gates = queueApprovalGates(ctx, &details, issueKeys)
		if err := s.sendStage(ctx, tx, &details).Close(); err != nil {
			return nil, err
		}
		if err := apply(askPointers); err != nil {
			return nil, err
		}
		if err := s.completeListedAskThreads(ctx, tx, caller, ids, &threads, trees); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil && !threads.routes.failed() {
		return nil, err
	}
	threads.routes.resolve(ctx, s)
	for _, gate := range gates {
		registerApprovalGateTrees(reader, gate)
	}
	reads := make([]inboxAskRead, len(asks))
	for index := range asks {
		if issue := asks[index].Issue; issue != nil {
			asks[index].ApprovalGate = gates[issue.Key]
		}
		reads[index] = inboxAskRead{ask: asks[index], thread: threads.parts(asks[index].ID)}
	}
	return reads, nil
}

func scanInboxAsk(scanned pgx.Row, extra ...any) (inboxAsk, error) {
	var ask inboxAsk
	var issueKey, issueTitle, issueStatus, issueAssignee, documentProject, documentSlug, documentName *string
	var snoozedUntil *time.Time
	row, reply, err := scanAskRead(scanned, append([]any{&issueKey, &issueTitle, &issueStatus, &issueAssignee, &ask.Priority,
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
		ask.Issue = &inboxIssue{Key: *issueKey, Title: *issueTitle, Status: issueStatus, Assignee: issueAssignee}
	}
	if documentProject != nil {
		ask.Document = &inboxDocument{Project: *documentProject, Slug: *documentSlug, Name: *documentName}
	}
	return ask, nil
}
