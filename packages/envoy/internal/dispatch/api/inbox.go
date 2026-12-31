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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
	core.ApprovalRequestKey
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

const approvalRequestColumns = `approval_request.created_at, approval_request.seq`

const approvalRequestKeyDescription = " When an approval request event matches the document versions, approval_requested_at gives its time and approval_request_seq gives its sequence in the issue or project document."

var approvalRequestJoin = `
	left join lateral (
		select e.created_at, e.seq
		from events e
		cross join lateral (
			select coalesce(e.payload->'approval'->'documents', jsonb_build_array(e.payload->'approval')) as event_documents,
			       coalesce(a.approval->'documents', jsonb_build_array(a.approval)) as current_documents
		) versions
		where a.kind = 'approval'
		  and e.payload->>'id' = a.id::text
		  and e.payload->>'kind' = 'approval'
		  and e.issue_key is not distinct from a.issue_key
		  and e.artifact_id is not distinct from a.artifact_id
		  and e.type in ('` + strings.Join(asof.AskStateTypes(), `', '`) + `')
		  and e.created_at > '-infinity'
		  and e.type in ('ask.opened', 'ask.handed_back', 'ask.edited', 'ask.asked_of')
		  and case jsonb_typeof(versions.event_documents)
			when 'array' then
				jsonb_array_length(versions.event_documents) = jsonb_array_length(versions.current_documents)
				and not exists (
					select from jsonb_array_elements(versions.current_documents) as current_document(doc)
					where not exists (
						select from jsonb_array_elements(versions.event_documents) as event_document(doc)
						where event_document.doc->'artifact_id' = current_document.doc->'artifact_id'
						  and event_document.doc->'version' = current_document.doc->'version'
						  and (event_document.doc->'requested_version' = current_document.doc->'version'
						       or (e.payload->'approval'->'documents' is null and not (event_document.doc ? 'requested_version')))
					)
				)
			else false end
		order by e.id desc
		limit 1
	) approval_request on true`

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
		return "", core.Errorf(apicode.InvalidQuery, "kind must be approval or ask")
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
		return filters, core.Errorf(apicode.InvalidQuery, "view must be keys")
	}
	switch query.Get("confirm_empty") {
	case "true":
		filters.confirmEmpty = true
	case "", "false":
	default:
		return filters, core.Errorf(apicode.InvalidQuery, "confirm_empty must be true or false")
	}
	switch filters.waitingOn {
	case "", "human", "agent":
	default:
		return filters, core.Errorf(apicode.InvalidQuery, "waiting_on must be human or agent")
	}
	var err error
	filters.kind, err = inboxAskKind(query.Get("kind"))
	if err != nil {
		return filters, err
	}
	filters.assigneeMode, filters.assigneeLogin, err = s.InboxAssigneeFilter(r.Context(), query.Get("assignee"), caller)
	return filters, err
}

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
	listed := inboxsql.InboxListedAsks("$1", core.InboxViewer)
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
		i.key, i.title, i.status::text, i.assignee, i.priority, ` + refs.IssuePriorityColumns + `,
		ar.project_key, ar.slug, ar.name, ` + snoozeColumn + `, ` + core.AskReaderScopeColumn(scopeParam)
	from := inboxsql.AskReadFrom + "\n" + refs.IssuePriorityJoin + snoozeJoin
	if keys {
		orderTurn = inboxsql.WaitingOnExpression
		revision := "0"
		from = inboxsql.AskReadFrom + "\n" + refs.IssuePriorityJoin + approvalRequestJoin
		if atCut {
			waitingFilter += ` and ($2 = '' or ` + inboxsql.AskedOfPersonExpression + ` is not null)`
		} else {
			revision = "coalesce(parts.revision, 0)"
			from += ` left join ask_block_state parts on parts.ask_id = a.id`
		}
		columns = `a.id::text, a.issue_key, a.artifact_id::text,
			case when a.kind = 'question' then coalesce(ar.slug, ba.slug, aa.slug, '') else '' end,
			coalesce(` + inboxsql.AskOwnerProject + `, ''), a.kind, a.created_at, a.edited_at, ` + revision + `, ` + inboxApprovalKeysSQL + `, ` + approvalRequestColumns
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
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	filters, err := s.inboxFilters(r, r.URL.Query(), caller)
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
	if filters.keys {
		asks, err := s.readInboxKeys(ctx, caller, credential, filters)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		writeInboxResult(w, asks, filters.confirmEmpty)
		return
	}
	trees := core.WantsDisplayTrees(r)
	reader := s.ReadDisplayTrees(ctx, trees)
	reads, err := s.readInboxAsks(ctx, caller, credential, filters, trees, reader)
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
	writeInboxResult(w, asks, filters.confirmEmpty)
}

func writeInboxResult[T any](w http.ResponseWriter, asks []T, confirmEmpty bool) {
	if confirmEmpty && len(asks) == 0 {
		core.WriteJSON(w, http.StatusOK, inboxEmpty{Status: "none_waiting"})
		return
	}
	core.WriteJSON(w, http.StatusOK, asks)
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
	rows, err := s.Deps.Store.Pool.Query(ctx, inboxListStatement(atCut, true, filters.narrowed()), inboxArguments(atCut, true, caller, credential, filters)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (inboxAskKey, error) {
		var ask inboxAskKey
		var editedAt, requestedAt *time.Time
		if err := row.Scan(&ask.ID, &ask.IssueKey, &ask.ArtifactID, &ask.ArtifactSlug, &ask.Project, &ask.Kind,
			&ask.CreatedAt, &editedAt, &ask.Revision, &ask.Approval, &requestedAt, &ask.ApprovalRequestSeq); err != nil {
			return inboxAskKey{}, err
		}
		ask.CreatedAt = ask.CreatedAt.UTC()
		if editedAt != nil {
			ask.EditedAt = new(core.TimestampValue(*editedAt))
		}
		ask.ApprovalRequestedAt = core.TimestampPtr(requestedAt)
		return ask, nil
	})
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, filters inboxFilters, trees bool, reader *core.DisplayTreeReader) ([]core.InboxAskRead, error) {
	_, atCut := asof.CutFrom(ctx)
	args := inboxArguments(atCut, false, caller, credential, filters)
	statement := inboxRowsQuery(atCut)
	if filters.narrowed() {
		statement = inboxListStatement(atCut, false, true)
	}
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var b pgx.Batch
	asks := []core.InboxAsk{}
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var scope *string
			ask, err := core.ScanInboxAsk(rows, &scope)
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
	if err := s.SendStage(ctx, tx, &b).Close(); err != nil {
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
	var threads core.ListedAskThreadRows
	var gates map[string][]displaymodel.ApprovalGateLine
	if len(asks) != 0 {
		ids := core.DistinctAskIDs(askPointers)
		var details pgx.Batch
		apply := core.QueueAskListDetails(ctx, &details, caller, ids, &threads, trees)
		if !filters.narrowed() {
			gates = core.QueueApprovalGates(ctx, &details, issueKeys)
		}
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
