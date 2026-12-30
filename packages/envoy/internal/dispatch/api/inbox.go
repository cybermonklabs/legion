package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func inboxRowsQuery(atCut bool) string {
	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	scopeParam := 5
	if !atCut {
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $5`
		scopeParam = 6
	}
	listed := inboxsql.InboxListedAsks("$1", core.InboxViewer)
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
		       ar.project_key, ar.slug, ar.name, ` + snoozeColumn + `, ` + core.AskReaderScopeColumn(scopeParam) + `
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
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	assigneeMode, assigneeLogin, err := s.InboxAssigneeFilter(r.Context(), r.URL.Query().Get("assignee"), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	trees := core.WantsDisplayTrees(r)
	reader := s.ReadDisplayTrees(ctx, trees)
	reads, err := s.readInboxAsks(ctx, caller, credential, project, assigneeMode, assigneeLogin, trees, reader)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	asks := core.ShapeInboxAsks(reads, func(*core.AskReach) {}, reader)
	reader.Resolve()
	if _, atCut := asof.CutFrom(ctx); atCut {
		at := core.ElementsOf("")
		for index := range asks {
			core.LeaveOutInboxEntryAtTheCut(ctx, asks[index].ApprovalGate, at(index))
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
	core.WriteJSON(w, http.StatusOK, asks)
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, project, assigneeMode, assigneeLogin string, trees bool, reader *core.DisplayTreeReader) ([]core.InboxAskRead, error) {
	var reads []core.InboxAskRead
	err := core.AgainWithoutRefusedRoutes(func(routesRefused error) error {
		var err error
		reads, err = s.readInboxSnapshot(ctx, caller, credential, project, assigneeMode, assigneeLogin, trees, reader, routesRefused)
		return err
	})
	return reads, err
}

func (s *server) readInboxSnapshot(ctx context.Context, caller model.Actor, credential []byte, project, assigneeMode, assigneeLogin string, trees bool, reader *core.DisplayTreeReader, routesRefused error) ([]core.InboxAskRead, error) {
	_, atCut := asof.CutFrom(ctx)
	args := []any{project, assigneeMode, assigneeLogin, string(credential), caller.ID}
	if atCut {
		args = args[:4]
	}
	args = append(args, refs.VisibilityArg(caller))
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var b pgx.Batch
	asks := []core.InboxAsk{}
	b.Queue(inboxRowsQuery(atCut), args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var scope *string
			ask, err := core.ScanInboxAsk(rows, &scope)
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
	if err := s.SendStage(ctx, tx, &b).Close(); err != nil {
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
	threads := core.ListedAskThreadRows{RoutesRefused: routesRefused}
	var gates map[string][]displaymodel.ApprovalGateLine
	if len(asks) != 0 {
		ids := core.DistinctAskIDs(askPointers)
		var details pgx.Batch
		apply := core.QueueAskListDetails(ctx, &details, caller, ids, &threads, trees)
		gates = core.QueueApprovalGates(ctx, &details, issueKeys)
		if err := s.SendStage(ctx, tx, &details).Close(); err != nil {
			return nil, err
		}
		if err := apply(askPointers); err != nil {
			return nil, err
		}
		if err := s.CompleteListedAskThreads(ctx, tx, caller, ids, &threads, trees); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil && !threads.Routes.Failed() {
		return nil, err
	}
	threads.Routes.Resolve(ctx, s.Server)
	for _, gate := range gates {
		core.RegisterApprovalGateTrees(reader, gate)
	}
	reads := make([]core.InboxAskRead, len(asks))
	for index := range asks {
		if issue := asks[index].Issue; issue != nil {
			asks[index].ApprovalGate = gates[issue.Key]
		}
		reads[index] = core.InboxAskRead{Ask: asks[index], Thread: threads.Parts(asks[index].ID)}
	}
	return reads, nil
}
