package api

import (
	"context"
	"crypto/sha256"

	"errors"
	"fmt"
	"log/slog"

	"net/http"
	"slices"

	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const workflowRecordTypesSQL = `('` + model.StepRecordedEventType + `', '` + model.PlanRecordedEventType + `')`

func workflowRecordVisibilitySQL(parameter string) string {
	return `with record_visibility as materialized (select ` + access.ResolveArgumentSQL(parameter) + ` as arg) `
}

var workflowRecordVisibleSQL = `(` + `e.type not in ` + workflowRecordTypesSQL + ` or ` +
	access.IssueProjectClause(`(select coalesce(e.issue_key, e.payload->>'issue'))`, `(select arg from record_visibility)`) + `)`

func (s *server) listIssueEvents(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	options, err := core.ParseEventListOptions(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	trees := texttrees.Wanted(r)
	cut, atCut := asof.CutFrom(r.Context())
	_, limited := core.RestrictedPersonViewer(r.Context())
	projected := core.ViewerHidesRows(r.Context())
	var kept core.ListAnswerKey
	issueHeld := false
	if !atCut && !projected {
		page, arguments, err := core.EventPage(core.IssueOwner(key), options)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		basis, err := s.issueEventBasis(r.Context(), page, arguments)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		kept = core.ListAnswerKeyFor(r, eventFeedRoute, key, "")
		kept.Etag = s.eventFeedETag(who, basis, options, kept.Sight, trees)
		if core.AnswerNotModified(w, r, kept.Etag) {
			return
		}
		if s.ListAnswers.Answer(w, kept) {
			return
		}
		issueHeld = basis.held
	}
	events, err := s.ReadEvents(r.Context(), who, core.IssueOwner(key), options)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.EventPageAtTheCut(r.Context(), events); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	if limited {
		w.Header().Set("Cache-Control", "private, no-store")
		core.WriteJSON(w, http.StatusOK, core.ScopedEvents(events))
		return
	}
	encoded, err := s.EncodeListAnswer(r.Context(), core.ScopedEvents(events))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if atCut {
		s.WritePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	if projected {
		s.writeProjectedEvents(w, r, eventFeedRoute, key, encoded, trees)
		return
	}
	s.WriteListAnswer(w, kept, encoded, issueHeld)
}

func (s *server) writeProjectedEvents(w http.ResponseWriter, r *http.Request, route, issue string, encoded core.ListAnswerBytes, trees bool) {
	hash := sha256.New()
	_, _ = hash.Write(encoded)
	key := core.ListAnswerKeyFor(r, route, issue, s.ListETag(hash, trees))
	if core.AnswerNotModified(w, r, key.Etag) {
		return
	}
	s.WriteListAnswer(w, key, encoded, false)
}

func (s *server) eventFeedETag(who model.Actor, basis eventFeedBasis, options core.EventListOptions, sight string, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "created=%d\nlast_seq=%d\nafter=%d\nbefore=%d\nhas_before=%t\ndescending=%t\nlimit=%d\n",
		basis.createdAt.UnixMicro(), basis.lastSeq, options.After, options.Before, options.HasBefore, options.Descending, options.Limit)
	if sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", sight)
	}
	for _, id := range options.Ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	for _, kind := range options.ExcludeTypes {
		_, _ = fmt.Fprintf(hash, "exclude_type=%s\n", kind)
	}
	writeReaderScopes(hash, who, basis.scopes)
	return s.ListETag(hash, trees)
}

type eventFeedBasis struct {
	lastSeq   int
	createdAt time.Time
	scopes    string
	held      bool
}

func (s *server) issueEventBasis(ctx context.Context, page string, arguments []any) (eventFeedBasis, error) {
	query := issueEventBasisNoPage
	if page != "" {
		query = issueEventBasisHead + page + issueEventBasisTail
	}
	var basis eventFeedBasis
	err := s.Deps.Store.Pool.QueryRow(ctx, query, arguments...).Scan(&basis.lastSeq, &basis.createdAt, &basis.scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return eventFeedBasis{}, nil
	}
	if err != nil {
		return eventFeedBasis{}, fmt.Errorf("read the issue's event sequence: %w", err)
	}
	basis.held = true
	return basis, nil
}

var (
	issueEventBasisHead = `select i.last_seq, i.created_at, coalesce((select md5(string_agg(` + eventScopeEvidence("p") + `, ',' order by p.seq))
			from (select e.seq, e.type, e.payload from events e`
	issueEventBasisTail   = `) p), '') from issues i where i.key = $1`
	issueEventBasisNoPage = `select i.last_seq, i.created_at, ''::text from issues i where i.key = $1`
)

func (s *server) listEventLog(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	after, err := core.ParseNonNegativeInt(query.Get("after"), "after")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	limit, err := core.ParseEventLimit(query.Get("limit"), core.MaxEventReplay)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	through, err := s.SinceHorizon(asof.WithoutCut(r.Context()), core.ReferencesSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		newest, err := s.newestEventIDAtTheCut(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		through = min(through, newest)
	}
	events, err := s.readEventsAfterID(r.Context(), who, after, through, limit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.EventPageAtTheCut(r.Context(), events); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, events)
}

var childEventFeedDescription = " The feed leaves out child events (" + strings.Join(contracts.DispatchChildEventTypes(), ", ") +
	") when the caller cannot see the child's project. The limit counts only visible events. The ETag for a present read also depends on the projects the caller sees."

func eventLogRecordVisibility(ctx context.Context, caller model.Actor, arguments []any, othersSessions []string) (prefix, condition string, args []any, err error) {
	args = arguments
	if caller.Credential != nil || !core.ViewerFrom(ctx).All {
		credential, err := access.CredentialArgument(caller)
		if err != nil {
			return "", "", nil, err
		}
		args = append(args, credential)
		prefix, condition = workflowRecordVisibilitySQL("$"+strconv.Itoa(len(args))), ` and `+workflowRecordVisibleSQL
	}
	if person, judged := directConversationEventVisibleSQL(caller, &args, othersSessions); judged {
		condition += ` and ` + person
	}
	if marks, judged := ownAgentMarkVisibleSQL(core.ViewerFrom(ctx), caller, &args); judged {
		condition += ` and ` + marks
	}
	if projects, judged := projectEventVisibleSQL(core.ViewerFrom(ctx), &args); judged {
		condition += ` and ` + projects
	}
	return prefix, condition, args, nil
}

func ownAgentMarkVisibleSQL(viewer model.Viewer, caller model.Actor, arguments *[]any) (string, bool) {
	if access.SeesEveryRow(viewer) || caller.Credential.Holds(model.ScopePerson) {
		return "", false
	}
	*arguments = append(*arguments, access.VisibilityArgument(viewer))
	param := "$" + strconv.Itoa(len(*arguments))
	return `(e.type <> '` + core.AgentMarkEvent + `' or e.payload->>'login' is distinct from (` + access.ViewerPerson(param) + `)
		or ` + access.SessionClause("e.payload->>'session_id'", param) + `)`, true
}

func projectEventVisibleSQL(viewer model.Viewer, arguments *[]any) (string, bool) {
	if viewer.Open || access.SeesEveryRow(viewer) {
		return "", false
	}
	*arguments = append(*arguments, core.LimitedProjectEvents, viewer.Person)
	types, person := "$"+strconv.Itoa(len(*arguments)-1), "$"+strconv.Itoa(len(*arguments))
	return `(e.project_key is null or e.type = any(` + types + `::text[])
		or (` + person + `::text <> '' and e.payload->>'login' = ` + person + `::text))`, true
}

const directConversationEventSQL = `(e.issue_key is null and e.type like 'message.%')`

const directConversationEventsText = "A credential that names a person and lacks the person scope - a personal token " +
	"without it, or a secrets-broker token that names a person and holds no person scope - reads no event of a " +
	"direct conversation (a message event on no issue) with a session a secrets-broker token proved last for another " +
	"person, as it may not read the conversation itself (GET /api/v1/messages/{id}), unless its own session took part " +
	"in it: the conversation is with that session, that session wrote the event, or a delivery of the message reached " +
	"it. A credential with the person scope, the shared token and a service-account token read every such event."

const directConversationSessionSQL = `substring(coalesce(nullif(e.payload->>'thread_target', ''), e.payload->>'target') from '^session:(.+)$')`

func directConversationReader(caller model.Actor) (login, own string, judged bool) {
	if caller.Owner == nil || caller.Credential.Holds(model.ScopePerson) {
		return "", "", false
	}
	login = model.CanonicalLogin(*caller.Owner)
	if login == "" {
		return "", "", false
	}
	if core.CredentialProvesSession(caller) {
		own = caller.ID
	}
	return login, own, true
}

func directConversationEventVisibleSQL(caller model.Actor, arguments *[]any, othersSessions []string) (string, bool) {
	login, own, judged := directConversationReader(caller)
	if !judged {
		return "", false
	}
	argument := func(value string) string {
		*arguments = append(*arguments, value)
		return "$" + strconv.Itoa(len(*arguments)) + "::text"
	}
	kept := `not ` + access.SessionOfAnotherPersonSQL(directConversationSessionSQL, argument(login))
	if len(othersSessions) > 0 {
		*arguments = append(*arguments, othersSessions)
		kept = `(` + kept + ` and (` + directConversationSessionSQL + ` <> all($` + strconv.Itoa(len(*arguments)) + `::text[])) is not false)`
	}
	if own != "" {
		session := argument(own)
		kept += ` or ` + directConversationSessionSQL + ` = ` + session +
			` or (e.actor->>'kind' = 'session' and e.actor->>'id' = ` + session + `)` +
			` or (e.actor->'act'->>'session' = ` + session + ` and e.actor->'act'->'session_proven' = 'true'::jsonb)` +
			` or exists (select 1 from message_deliveries d where d.session_id = ` + session +
			` and d.message_id::text = coalesce(e.payload->>'message_id', e.payload->>'id'))`
	}
	return `(case when ` + directConversationEventSQL + ` then coalesce((` + kept + `), false) else true end)`, true
}

type eventLogPage struct {
	within, order, reaches string
	arguments              []any
	statement              func(prefix, visible string) string
}

func (s *server) readEventsAfterID(ctx context.Context, who model.Actor, after, through int64, limit int) ([]model.Event, error) {
	return s.readEventLogPage(ctx, who, eventLogPage{
		within: `e.id > $1 and e.id <= $2`, order: "asc", reaches: `$3`, arguments: []any{after, through, limit},
		statement: core.EventsAfterIDSQL,
	})
}

const conversationsOnPageSQL = `select count(*), coalesce(array_agg(distinct named.session) filter (where named.session is not null), '{}')
	from events e cross join lateral (select ` + directConversationSessionSQL + ` as session) named
	where e.id = any($1::bigint[])`

type conversationAgents struct {
	login         string
	asked, others []string
}

func (s *server) readEventLogPage(ctx context.Context, caller model.Actor, page eventLogPage) ([]model.Event, error) {
	login, _, judged := directConversationReader(caller)
	judged = judged && core.ViewerHidesRows(ctx)
	agents := conversationAgents{login: login}
	for more := judged; more; {
		sessions, err := s.conversationsUpTo(ctx, caller, page, agents.others)
		if err != nil {
			return nil, err
		}
		if more, err = s.findOthersAgents(ctx, &agents, sessions); err != nil {
			return nil, err
		}
	}
	for {
		prefix, visible, arguments, err := eventLogRecordVisibility(ctx, caller, slices.Clone(page.arguments), agents.others)
		if err != nil {
			return nil, err
		}
		events, err := s.ReadEventRows(ctx, caller, page.statement(prefix, visible), arguments...)
		if err != nil || !judged {
			return core.AnswerEvents(events, err)
		}
		sessions, whole, err := s.conversationsOn(ctx, events)
		if err != nil {
			return nil, err
		}
		if found, err := s.findOthersAgents(ctx, &agents, sessions); err != nil || (whole && !found) {
			return core.AnswerEvents(events, err)
		}
	}
}

func (s *server) findOthersAgents(ctx context.Context, agents *conversationAgents, sessions []string) (bool, error) {
	sessions = slices.DeleteFunc(sessions, func(session string) bool { return slices.Contains(agents.asked, session) })
	if len(sessions) == 0 {
		return false, nil
	}
	found, err := access.SessionsOfAnotherPerson(asof.WithoutCut(ctx), s.Deps.Store.Pool, sessions, agents.login)
	agents.asked, agents.others = append(agents.asked, sessions...), append(agents.others, found...)
	return len(found) != 0, err
}

func (s *server) conversationsUpTo(ctx context.Context, caller model.Actor, page eventLogPage, others []string) ([]string, error) {
	prefix, visible, arguments, err := eventLogRecordVisibility(ctx, caller, slices.Clone(page.arguments), others)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, prefix+` select distinct reached.session from (
		select case when `+directConversationEventSQL+` then `+directConversationSessionSQL+` end as session
		from events e where `+page.within+visible+` order by e.id `+page.order+` limit `+page.reaches+`
	) reached where reached.session is not null`, arguments...)
	if err != nil {
		return nil, fmt.Errorf("read the sessions of the conversations up to the page's end: %w", err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the sessions of the conversations up to the page's end: %w", err)
	}
	return sessions, nil
}

func (s *server) conversationsOn(ctx context.Context, events []model.Event) (sessions []string, whole bool, err error) {
	var ids []int64
	for _, event := range events {
		if event.IssueKey == nil && strings.HasPrefix(event.Type, "message.") {
			ids = append(ids, event.ID)
		}
	}
	if len(ids) == 0 {
		return nil, true, nil
	}
	var seen int
	if err := s.Deps.Store.Pool.QueryRow(ctx, conversationsOnPageSQL, ids).Scan(&seen, &sessions); err != nil {
		return nil, false, fmt.Errorf("read the sessions of the conversations on the page: %w", err)
	}
	return sessions, seen == len(ids), nil
}

func (s *server) eventLogUnbrokenThrough(ctx context.Context) (int64, error) {
	var through int64
	err := s.Deps.System.Pool.QueryRow(ctx, `
		select coalesce(
			(select min(n) - 1 from (select id, row_number() over (order by id) as n from events) numbered where id <> n),
			(select max(id) from events),
			0)
	`).Scan(&through)
	return through, err
}

const (
	eventFeedHeadWait        = 2 * time.Second
	eventFeedHeadFirstWait   = 10 * time.Millisecond
	eventFeedHeadLongestWait = 250 * time.Millisecond
)

var eventFeedHeadBackoff = retry.Backoff{Base: eventFeedHeadFirstWait, Cap: eventFeedHeadLongestWait}

var ErrEventHeadUnproven = errors.New("no event id is proven final yet: an event insert has been open since before every mark")

func (s *server) eventFeedHead(ctx context.Context) (int64, error) {
	floor, ok, _, err := s.WriterFloor(ctx)
	if err != nil || ok || floor > 0 {
		return floor, err
	}
	polls := s.PollClock()
	deadline := polls.Now().Add(eventFeedHeadWait)
	for wait := eventFeedHeadBackoff.Next(0); polls.Now().Before(deadline); wait = eventFeedHeadBackoff.Next(wait) {
		if err := polls.Sleep(ctx, wait); err != nil {
			return 0, err
		}
		if floor, ok, _, err = s.WriterFloor(ctx); err != nil || ok || floor > 0 {
			return floor, err
		}
	}
	slog.Warn("dispatch: whoami has no event_head to answer: no horizon is proven yet and an event insert of this database has been open since before every mark", "wait", eventFeedHeadWait)
	return 0, ErrEventHeadUnproven
}

func eventScopeEvidence(alias string) string {
	return `concat_ws('|', ` + refs.ScopeEvidenceByKind(core.EventSourceKind(alias), store.CastableUUID(alias+`.payload->>'id'`)) +
		`, case when ` + core.EventQuotesAsk(alias) + ` then ` + refs.ScopeEvidence("ask", store.CastableUUID(alias+`.payload->>'ask_id'`)) + ` end)`
}
