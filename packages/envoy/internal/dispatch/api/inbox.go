package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

type inboxAskKey struct {
	ID           string            `json:"id"`
	IssueKey     *string           `json:"issue_key"`
	ArtifactID   *string           `json:"artifact_id"`
	ArtifactSlug string            `json:"artifact_slug,omitempty"`
	Project      string            `json:"project"`
	Kind         string            `json:"kind" enum:"approval,question"`
	CreatedAt    time.Time         `json:"created_at"`
	EditedAt     *string           `json:"edited_at" format:"date-time"`
	Revision     int               `json:"revision"`
	Approval     *inboxApprovalKey `json:"approval,omitempty"`
}

type inboxEmpty struct {
	Status string `json:"status" enum:"none_waiting"`
}

type inboxApprovalKey struct {
	ArtifactID string                     `json:"artifact_id"`
	Version    int                        `json:"version"`
	Documents  []inboxApprovalDocumentKey `json:"documents"`
}

type inboxApprovalDocumentKey struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	Slug       string `json:"slug,omitempty"`
}

var inboxApprovalKeysSQL = `case when a.approval is not null then jsonb_build_object(
	'artifact_id', a.approval->'artifact_id',
	'version', a.approval->'version',
	'documents', ` + approvalDocumentSlugsSQL("a.approval", inboxsql.AskOwnerProject, `jsonb_build_object(
		'artifact_id', requested.document->'artifact_id', 'version', requested.document->'version')`) + `
) end`

func approvalDocumentSlugsSQL(approval, project, document string) string {
	return `(select coalesce(jsonb_agg(` + document + ` || jsonb_strip_nulls(jsonb_build_object('slug', d.slug))
			order by requested.position), '[]'::jsonb)
		from jsonb_array_elements(coalesce(` + approval + `->'documents', jsonb_build_array(` + approval + `)))
			with ordinality as requested(document, position)
		left join artifacts d on d.id = ` + store.CastableUUID(`requested.document->>'artifact_id'`) + `
			and d.project_key = ` + project + `)`
}

type askProjectScope struct {
	Project               []string `query:"project"`
	ExcludeProject        []string `query:"exclude_project"`
	ExcludeQuestionPrefix string   `query:"exclude_question_prefix"`
}

func projectScopeValues(values []string) []string {
	keys := make([]string, 0, len(values))
	for _, value := range values {
		if key := strings.TrimSpace(value); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

func askProjectScopePredicate(project, included, excluded string) string {
	return `(cardinality(` + included + `::text[]) = 0 or ` + project + ` = any(` + included + `))
		and not (coalesce(` + project + `, '') = any(` + excluded + `::text[]))`
}

func inboxAskKind(kind string) (string, error) {
	switch kind {
	case "", "approval":
		return kind, nil
	case "ask":
		return "question", nil
	default:
		return "", errorf(apicode.InvalidQuery, "kind must be approval or ask")
	}
}

type inboxFilters struct {
	askProjectScope
	assigneeMode, assigneeLogin string
	kind, waitingOn             string
	keys, confirmEmpty          bool
}

func (filters inboxFilters) narrowed() bool {
	return len(filters.Project) > 1 || len(filters.ExcludeProject) > 0 ||
		filters.ExcludeQuestionPrefix != "" || filters.kind != "" || filters.waitingOn != ""
}

func (s *server) inboxFilters(r *http.Request, query url.Values, caller model.Actor) (inboxFilters, error) {
	filters := inboxFilters{askProjectScope: askProjectScope{
		Project: projectScopeValues(query["project"]), ExcludeProject: projectScopeValues(query["exclude_project"]),
		ExcludeQuestionPrefix: query.Get("exclude_question_prefix"),
	}, waitingOn: query.Get("waiting_on")}
	switch view := query.Get("view"); view {
	case "keys":
		filters.keys = true
	case "":
	default:
		return filters, errorf(apicode.InvalidQuery, "view must be keys")
	}
	switch query.Get("confirm_empty") {
	case "true":
		filters.confirmEmpty = true
	case "", "false":
	default:
		return filters, errorf(apicode.InvalidQuery, "confirm_empty must be true or false")
	}
	switch filters.waitingOn {
	case "", "human", "agent":
	default:
		return filters, errorf(apicode.InvalidQuery, "waiting_on must be human or agent")
	}
	var err error
	filters.kind, err = inboxAskKind(query.Get("kind"))
	if err != nil {
		return filters, err
	}
	filters.assigneeMode, filters.assigneeLogin, err = s.inboxAssigneeFilter(r.Context(), query.Get("assignee"), caller)
	return filters, err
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
	return inboxListStatement(atCut, false, false)
}

func inboxListStatement(atCut, keys, narrowed bool) string {
	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	scopeParam := 5
	if !atCut {
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $5`
		scopeParam = 6
	}
	if keys {
		scopeParam = 4
	}
	listed := inboxsql.InboxListedAsks("$1", inboxViewer)
	waitingFilter := ""
	if narrowed {
		included := "$" + strconv.Itoa(scopeParam+1)
		excluded := "$" + strconv.Itoa(scopeParam+2)
		kind := "$" + strconv.Itoa(scopeParam+3)
		waiting := "$" + strconv.Itoa(scopeParam+4)
		prefix := "$" + strconv.Itoa(scopeParam+5)
		listed += ` and ` + askProjectScopePredicate(inboxsql.AskOwnerProject, included, excluded) + `
			and (` + kind + ` = '' or a.kind = ` + kind + `)
			and (` + prefix + ` = '' or a.kind <> 'question' or not starts_with(a.question, ` + prefix + `))`
		waitingFilter = `and (` + waiting + ` = '' or ` + inboxsql.WaitingOnExpression + ` = ` + waiting + `)`
	}
	orderTurn := "waiting_on"
	columns := inboxsql.AskReadColumns + `,
		i.key, i.title, i.assignee, i.priority, ` + refs.IssuePriorityColumns + `,
		ar.project_key, ar.slug, ar.name, ` + snoozeColumn + `, ` + askReaderScopeColumn(scopeParam)
	from := inboxsql.AskReadFrom + "\n" + refs.IssuePriorityJoin + snoozeJoin
	if keys {
		orderTurn = inboxsql.WaitingOnExpression
		revision := "0"
		from = inboxsql.AskReadFrom + "\n" + refs.IssuePriorityJoin
		if atCut {
			waitingFilter += ` and ($2 = '' or ` + inboxsql.AskedOfPersonExpression + ` is not null)`
		} else {
			revision = "coalesce(parts.revision, 0)"
			from += ` left join ask_block_state parts on parts.ask_id = a.id`
		}
		columns = `a.id::text, a.issue_key, a.artifact_id::text,
			case when a.kind = 'question' then coalesce(ar.slug, ba.slug, aa.slug, '') else '' end,
			coalesce(` + inboxsql.AskOwnerProject + `, ''), a.kind, a.created_at, a.edited_at, ` + revision + `, ` + inboxApprovalKeysSQL
	}
	return `
		with recursive ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$4") + ` as arg), subjects as (
			select distinct i.key
			from asks a
			join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where ` + listed + `
		), ` + refs.IssuePriorityTerms + `
		select ` + columns + `
		` + from + `
		where ` + listed + `
		  and ($2 = ''
		       or ($2 = 'unassigned' and ` + inboxsql.AskedOfPersonExpression + ` is null)
		       or ($2 = 'login' and ` + inboxsql.AskedOfPersonExpression + ` = $3))
		` + waitingFilter + `
		order by ` + refs.IssuePriorityResolved + ` asc nulls last, ` + orderTurn + ` desc,
		         coalesce(lr.created_at, a.created_at) desc, a.id desc
	`
}

func (s *server) listInbox(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	filters, err := s.inboxFilters(r, r.URL.Query(), caller)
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
	if filters.keys {
		asks, err := s.readInboxKeys(ctx, caller, credential, filters)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		writeInboxResult(w, asks, filters.confirmEmpty)
		return
	}
	trees := wantsDisplayTrees(r)
	reader := s.readDisplayTrees(ctx, trees)
	reads, err := s.readInboxAsks(ctx, caller, credential, filters, trees, reader)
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
	writeInboxResult(w, asks, filters.confirmEmpty)
}

func writeInboxResult[T any](w http.ResponseWriter, asks []T, confirmEmpty bool) {
	if confirmEmpty && len(asks) == 0 {
		WriteJSON(w, http.StatusOK, inboxEmpty{Status: "none_waiting"})
		return
	}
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

func inboxArguments(atCut, keys bool, caller model.Actor, credential []byte, filters inboxFilters) []any {
	var project string
	if len(filters.Project) == 1 {
		project = filters.Project[0]
	}
	args := []any{project, filters.assigneeMode, filters.assigneeLogin, string(credential), caller.ID}
	if atCut || keys {
		args = args[:4]
	}
	if !keys {
		args = append(args, refs.VisibilityArg(caller))
	}
	if filters.narrowed() {
		args = append(args, filters.Project, filters.ExcludeProject, filters.kind, filters.waitingOn, filters.ExcludeQuestionPrefix)
	}
	return args
}

func (s *server) readInboxKeys(ctx context.Context, caller model.Actor, credential []byte, filters inboxFilters) ([]inboxAskKey, error) {
	_, atCut := asof.CutFrom(ctx)
	rows, err := s.deps.Store.Pool.Query(ctx, inboxListStatement(atCut, true, filters.narrowed()), inboxArguments(atCut, true, caller, credential, filters)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (inboxAskKey, error) {
		var ask inboxAskKey
		var editedAt *time.Time
		if err := row.Scan(&ask.ID, &ask.IssueKey, &ask.ArtifactID, &ask.ArtifactSlug, &ask.Project, &ask.Kind,
			&ask.CreatedAt, &editedAt, &ask.Revision, &ask.Approval); err != nil {
			return inboxAskKey{}, err
		}
		ask.CreatedAt = ask.CreatedAt.UTC()
		if editedAt != nil {
			ask.EditedAt = new(timestampValue(*editedAt))
		}
		return ask, nil
	})
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, filters inboxFilters, trees bool, reader *displayTreeReader) ([]inboxAskRead, error) {
	_, atCut := asof.CutFrom(ctx)
	args := inboxArguments(atCut, false, caller, credential, filters)
	statement := inboxRowsQuery(atCut)
	if filters.narrowed() {
		statement = inboxListStatement(atCut, false, true)
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var b pgx.Batch
	asks := []inboxAsk{}
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var scope *string
			ask, err := scanInboxAsk(rows, &scope)
			if err != nil {
				return err
			}
			if atCut && filters.assigneeMode != "" && ask.WaitingOnPerson == "" {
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
		if issue := asks[index].Issue; issue != nil && !filters.narrowed() {
			issueKeys = append(issueKeys, issue.Key)
		}
	}
	var threads listedAskThreadRows
	var gates map[string][]displaymodel.ApprovalGateLine
	if len(asks) != 0 {
		ids := distinctAskIDs(askPointers)
		var details pgx.Batch
		apply := queueAskListDetails(ctx, &details, caller, ids, &threads, trees)
		if !filters.narrowed() {
			gates = queueApprovalGates(ctx, &details, issueKeys)
		}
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
