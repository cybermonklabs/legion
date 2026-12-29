package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	maxEventPage   = 200
	maxEventReplay = 1000
)

const eventColumns = `select e.id, e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''), e.seq, e.type, e.actor, e.notify, e.created_at, e.payload`

const eventFrom = `
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id`

const eventSelect = eventColumns + eventFrom

const workflowRecordTypesSQL = `('` + model.StepRecordedEventType + `', '` + model.PlanRecordedEventType + `')`

func workflowRecordVisibilitySQL(parameter string) string {
	return `with record_visibility as materialized (select ` + access.ResolveArgumentSQL(parameter) + ` as arg) `
}

var workflowRecordVisibleSQL = `(` + `e.type not in ` + workflowRecordTypesSQL + ` or ` +
	access.IssueProjectClause(`coalesce(e.issue_key, e.payload->>'issue')`, `(select arg from record_visibility)`) + `)`

func (s *server) listIssueEvents(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	options, err := parseEventListOptions(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	trees := wantsDisplayTrees(r)
	cut, atCut := asof.CutFrom(r.Context())
	query := r.URL.Query()
	if !atCut && query.Get("coverage") == "1" && query.Has("after") &&
		!options.descending && len(options.ids) == 0 && len(options.excludeTypes) == 0 &&
		s.answerCoveredIssueEvents(w, r, who, key, options, trees) {
		return
	}
	_, limited := restrictedPersonViewer(r.Context())
	var kept listAnswerKey
	issueHeld := false
	if !atCut && !limited {
		page, arguments, err := eventPage(r.Context(), issueOwner(key), options)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		basis, err := s.issueEventBasis(r.Context(), page, arguments)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		kept = listAnswerKeyFor(r, eventFeedRoute, key, "")
		kept.etag = s.eventFeedETag(who, basis, options, kept.sight, trees)
		if answerNotModified(w, r, kept.etag) {
			return
		}
		if s.listAnswers.answer(w, kept) {
			return
		}
		issueHeld = basis.held
	}
	events, err := s.readEvents(r.Context(), who, issueOwner(key), options)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	attachEventTrees(events, reader)
	reader.resolve()
	if limited {
		w.Header().Set("Cache-Control", "private, no-store")
		WriteJSON(w, http.StatusOK, scopedEvents(events))
		return
	}
	encoded, err := encodeListAnswer(scopedEvents(events))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if atCut {
		s.writePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.writeListAnswer(w, kept, encoded, issueHeld)
}

func (s *server) answerCoveredIssueEvents(w http.ResponseWriter, r *http.Request, who model.Actor, key string, options eventListOptions, trees bool) bool {
	daemonProject, broker, err := s.callerProject(r)
	if err != nil || !broker {
		return false
	}
	writer := issueWriter{actor: who, credential: who.Credential, callerProject: daemonProject}
	if !writer.provesProjectDaemon(daemonProject) {
		return false
	}
	ctx := r.Context()
	var ownIssue bool
	var covered int64
	var events []model.Event
	err = s.inReadSnapshot(ctx, func(tx pgx.Tx) error {
		project, _, err := issueProject(ctx, tx, key)
		if err != nil || project != daemonProject {
			return err
		}
		ownIssue = true
		covered, err = issueEventCoveredThrough(ctx, tx, key, options.after, options.limit)
		if err != nil {
			return err
		}
		visible, args := childEventVisibility(ctx, []any{key, options.after, covered})
		args = append(args, refs.VisibilityArg(who))
		events, err = loadEventPage(ctx, tx, true, eventScopedSelect.at(len(args))+`
			where e.issue_key = $1 and e.seq > $2 and e.seq <= $3`+visible+`
			order by e.seq asc`, args...)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if !ownIssue {
		return false
	}
	if err := s.prepareEventPage(ctx, who, events); err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	reader := s.readDisplayTrees(ctx, trees)
	attachEventTrees(events, reader)
	reader.resolve()
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Dispatch-Events-Covered-Through", strconv.FormatInt(covered, 10))
	WriteJSON(w, http.StatusOK, scopedEvents(events))
	return true
}

func issueEventCoveredThrough(ctx context.Context, tx pgx.Tx, key string, after int64, limit int) (int64, error) {
	var through int64
	err := tx.QueryRow(ctx, `
		with bounded as (
			select seq from events where issue_key = $1 and seq > $2::bigint order by seq limit $3
		), numbered as (
			select seq, $2 + row_number() over (order by seq) as expected from bounded
		)
		select coalesce(min(expected - 1) filter (where seq <> expected), max(seq), $2)
		from numbered`, key, after, limit).Scan(&through)
	return through, err
}

func (s *server) eventFeedETag(who model.Actor, basis eventFeedBasis, options eventListOptions, sight string, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "created=%d\nlast_seq=%d\nafter=%d\nbefore=%d\nhas_before=%t\ndescending=%t\nlimit=%d\n",
		basis.createdAt.UnixMicro(), basis.lastSeq, options.after, options.before, options.hasBefore, options.descending, options.limit)
	if sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", sight)
	}
	for _, id := range options.ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	for _, kind := range options.excludeTypes {
		_, _ = fmt.Fprintf(hash, "exclude_type=%s\n", kind)
	}
	writeReaderScopes(hash, who, basis.scopes)
	return s.listETag(hash, trees)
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
	err := s.deps.Store.Pool.QueryRow(ctx, query, arguments...).Scan(&basis.lastSeq, &basis.createdAt, &basis.scopes)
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
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	after, err := parseNonNegativeInt(query.Get("after"), "after")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	limit, err := parseEventLimit(query.Get("limit"), maxEventReplay)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	through, err := s.sinceHorizon(asof.WithoutCut(r.Context()), referencesSinceWait)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		newest, err := s.newestEventIDAtTheCut(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		through = min(through, newest)
	}
	events, err := s.readEventsAfterID(r.Context(), who, after, through, limit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	attachEventTrees(events, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, events)
}

func parseEventListOptions(r *http.Request) (eventListOptions, error) {
	query := r.URL.Query()
	hasBefore := query.Has("before")
	if hasBefore && strings.TrimSpace(query.Get("before")) == "" {
		return eventListOptions{}, errorf(apicode.InvalidQuery, "before must be an integer from 0 to %d", maxIntegerColumn)
	}
	after, err := parseEventPosition(query.Get("after"), "after")
	if err != nil {
		return eventListOptions{}, err
	}
	before, err := parseEventPosition(query.Get("before"), "before")
	if err != nil {
		return eventListOptions{}, err
	}
	ids, err := parseEventIDs(query.Get("ids"))
	if err != nil {
		return eventListOptions{}, err
	}
	descending, err := parseEventOrder(query.Get("order"))
	if err != nil {
		return eventListOptions{}, err
	}
	limit, err := parseEventLimit(query.Get("limit"), maxEventPage)
	if err != nil {
		return eventListOptions{}, err
	}
	excludeTypes, err := parseEventExcludeTypes(query.Get("exclude_types"))
	if err != nil {
		return eventListOptions{}, err
	}
	if query.Has("after") && (hasBefore || descending) {
		return eventListOptions{}, errorf(apicode.InvalidQuery, "after cannot be combined with before or order=desc")
	}
	return eventListOptions{
		after:        after,
		before:       before,
		hasBefore:    hasBefore,
		descending:   descending || hasBefore,
		ids:          ids,
		limit:        limit,
		excludeTypes: excludeTypes,
	}, nil
}

type eventListOptions struct {
	after        int64
	before       int64
	hasBefore    bool
	descending   bool
	ids          []int64
	limit        int
	excludeTypes []string
}

func (options eventListOptions) excludeTypesCondition(arguments ...any) (string, []any) {
	if len(options.excludeTypes) == 0 {
		return "", arguments
	}
	arguments = append(arguments, options.excludeTypes)
	return fmt.Sprintf(" and not (e.type = any($%d))", len(arguments)), arguments
}

var childEventIssueKeyPattern = "^(" + strings.TrimSuffix(strings.TrimPrefix(contracts.ProjectKeyPattern, "^"), "$") + ")-[0-9]+$"

var childEventFeedDescription = " The feed leaves out child events (" + strings.Join(contracts.DispatchChildEventTypes(), ", ") +
	") when the caller cannot see the child's project. The limit counts only visible events. The ETag for a present read also depends on the projects the caller sees."

func childEventVisibility(ctx context.Context, arguments []any) (string, []any) {
	viewer, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return "", arguments
	}
	arguments = append(arguments, contracts.DispatchChildEventTypes(), childEventIssueKeyPattern, access.VisibilityArgument(viewer))
	childProject := `substring(e.payload->>'` + contracts.DispatchChildKeyField + `' from $` + strconv.Itoa(len(arguments)-1) + `::text)`
	return ` and (not (e.type = any($` + strconv.Itoa(len(arguments)-2) + `::text[])) or ` +
		access.ProjectClause(childProject, "$"+strconv.Itoa(len(arguments))) + `)`, arguments
}

func eventPage(ctx context.Context, owner owner, options eventListOptions) (string, []any, error) {
	var predicate, ownerValue string
	switch {
	case owner.IssueKey != nil:
		predicate, ownerValue = "e.issue_key = $1", *owner.IssueKey
	case owner.ArtifactID != nil:
		predicate, ownerValue = "e.artifact_id = $1", *owner.ArtifactID
	default:
		return "", nil, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	conditions := func(arguments ...any) (string, []any) {
		exclude, arguments := options.excludeTypesCondition(arguments...)
		if owner.IssueKey == nil {
			return exclude, arguments
		}
		visible, arguments := childEventVisibility(ctx, arguments)
		return exclude + visible, arguments
	}
	if len(options.ids) > 0 {
		exclude, arguments := conditions(ownerValue, options.ids)
		return `
			where ` + predicate + ` and e.id = any($2)` + exclude + `
			order by e.seq asc
		`, arguments, nil
	}
	if options.descending {
		if options.hasBefore {
			exclude, arguments := conditions(ownerValue, options.before, options.limit)
			return `
				where ` + predicate + ` and e.seq < $2` + exclude + `
				order by e.seq desc limit $3
			`, arguments, nil
		}
		exclude, arguments := conditions(ownerValue, options.limit)
		return `
			where ` + predicate + exclude + `
			order by e.seq desc limit $2
		`, arguments, nil
	}
	exclude, arguments := conditions(ownerValue, options.after, options.limit)
	return `
		where ` + predicate + ` and e.seq > $2` + exclude + `
		order by e.seq asc limit $3
	`, arguments, nil
}

func (s *server) readEvents(ctx context.Context, who model.Actor, owner owner, options eventListOptions) ([]model.Event, error) {
	page, arguments, err := eventPage(ctx, owner, options)
	if err != nil {
		return nil, err
	}
	arguments = append(arguments, refs.VisibilityArg(who))
	return s.readEventPage(ctx, who, true, eventScopedSelect.at(len(arguments))+page, arguments...)
}

// eventLogRecordVisibility is what a read of the event log (GET /api/v1/events/log, GET
// /api/v2/events) adds to its statement for caller: prefix before the statement and condition
// after its where. A workflow record follows the project of its issue (workflowRecordVisibleSQL),
// and an event of a direct conversation the person rule of the conversation's read
// (directConversationEventVisibleSQL). A caller neither judges adds nothing.
func eventLogRecordVisibility(ctx context.Context, caller model.Actor, arguments []any) (prefix, condition string, args []any, err error) {
	args = arguments
	if viewer, held := viewerFrom(ctx); caller.Credential != nil || held && !viewer.All {
		credential, err := access.CredentialArgument(caller)
		if err != nil {
			return "", "", nil, err
		}
		args = append(args, credential)
		prefix, condition = workflowRecordVisibilitySQL("$"+strconv.Itoa(len(args))), ` and `+workflowRecordVisibleSQL
	}
	if person, judged := directConversationEventVisibleSQL(caller, &args); judged {
		condition += ` and ` + person
	}
	return prefix, condition, args, nil
}

// directConversationEventSQL is true of an event of a direct conversation: a message event
// (message.created, .answered, .edited, .deleted, .delivery, .accepted, .withdrawn) of no issue.
// Each names the conversation's session (directConversationSessionSQL); message.created,
// .answered and .edited carry its words (a body, and a reply the first line of what it answers),
// and the others what became of a message: its deletion, delivery, acceptance or withdrawal.
const directConversationEventSQL = `(e.issue_key is null and e.type like 'message.%')`

// directConversationEventsText is what the event log's routes say of the person rule they hold a
// reader to (directConversationEventVisibleSQL).
const directConversationEventsText = "A credential that names a person and lacks the person scope - a personal token " +
	"without it, or a secrets-broker token that names a person and holds no person scope - reads no event of a " +
	"direct conversation (a message event on no issue) with a session a secrets-broker token proved last for another " +
	"person, as it may not read the conversation itself (GET /api/v1/messages/{id}), unless its own session took part " +
	"in it: the conversation is with that session, that session wrote the event, or a delivery of the message reached " +
	"it. A credential with the person scope, the shared token and a service-account token read every such event."

// directConversationSessionSQL is the session a direct conversation's event names as the one the
// conversation is with: its root's target, which a reply's event carries as thread_target and every
// other event as target, `session:<id>`; null for an event that names none.
const directConversationSessionSQL = `substring(coalesce(nullif(e.payload->>'thread_target', ''), e.payload->>'target') from '^session:(.+)$')`

// directConversationReader is the person rule of a direct conversation's read
// (refuseNamedConversationSession) for a reader of the event log or the live socket's events: a
// credential that names a person and lacks the person scope - a personal token without it, or a
// broker-issued token that names a person and holds no person scope - is judged, as login, the
// canonical login of its person. own is the session the credential proved, a broker-issued
// token's, "" for any other. A credential with the person scope, a browser's and a person-scoped
// broker token's among them, reads every direct conversation, and the shared token and a
// service-account token name no person: none of them is judged.
func directConversationReader(caller model.Actor) (login, own string, judged bool) {
	if caller.Owner == nil || caller.Credential.Holds(model.ScopePerson) {
		return "", "", false
	}
	login = model.CanonicalLogin(*caller.Owner)
	if login == "" {
		return "", "", false
	}
	if credentialProvesSession(caller) {
		own = caller.ID
	}
	return login, own, true
}

// directConversationEventVisibleSQL is the condition, over events e, that holds a judged reader
// (directConversationReader) to the person rule: an event of a direct conversation whose session
// acts for another person (access.SessionOfAnotherPersonSQL) is left out, unless the reader's own
// session took part in it - the conversation is with that session, the event's writer is that
// session, or that session took a delivery of the event's message. Every other event, and every
// conversation with a session no broker token proved, is kept. It appends the condition's
// arguments to arguments and answers false, adding nothing, for a reader the rule does not judge.
func directConversationEventVisibleSQL(caller model.Actor, arguments *[]any) (string, bool) {
	login, own, judged := directConversationReader(caller)
	if !judged {
		return "", false
	}
	argument := func(value string) string {
		*arguments = append(*arguments, value)
		return "$" + strconv.Itoa(len(*arguments)) + "::text"
	}
	kept := `not ` + access.SessionOfAnotherPersonSQL(directConversationSessionSQL, argument(login))
	if own != "" {
		session := argument(own)
		kept += ` or ` + directConversationSessionSQL + ` = ` + session +
			` or (e.actor->>'kind' = 'session' and e.actor->>'id' = ` + session + `)` +
			` or (e.actor->'act'->>'session' = ` + session + ` and e.actor->'act'->'session_proven' = 'true'::jsonb)` +
			` or exists (select 1 from message_deliveries d where d.session_id = ` + session +
			` and d.message_id::text = coalesce(e.payload->>'message_id', e.payload->>'id'))`
	}
	// The case keeps the rule's subqueries off every event but a direct conversation's. An event
	// whose target names no session (a role's or a broadcast's) names no person's session, so the
	// rule keeps it. coalesce makes an exception it cannot judge (an actor with no kind or act) a
	// leave-out, false rather than null, which the live socket scans into a bool.
	return `(case when ` + directConversationEventSQL + ` then coalesce((` + kept + `), false) else true end)`, true
}

func eventsAfterIDSQL(prefix, condition string) string {
	return `with picked as materialized (` + prefix + `
		select e.id from events e
		where e.id > $1 and e.id <= $2` + condition + `
		order by e.id limit $3
	) ` + eventSelect + `
		where e.id = any(array(select id from picked))
		order by e.id
	`
}

func (s *server) readEventsAfterID(ctx context.Context, who model.Actor, after, through int64, limit int) ([]model.Event, error) {
	prefix, visible, arguments, err := eventLogRecordVisibility(ctx, who, []any{after, through, limit})
	if err != nil {
		return nil, err
	}
	return s.readEventRows(ctx, who, eventsAfterIDSQL(prefix, visible), arguments...)
}

func (s *server) readEventsAfterIDOnLog(ctx context.Context, who model.Actor, after int64, afterAt time.Time, through int64, limit int) ([]model.Event, error) {
	return s.readEventRows(ctx, who, eventsAfterIDSQL("", `
		  and ($1 = 0 or exists (select 1 from events c where c.id = $1 and c.created_at = $4))`),
		after, through, limit, afterAt)
}

func (s *server) eventLogUnbrokenThrough(ctx context.Context) (int64, error) {
	var through int64
	err := s.deps.Store.Pool.QueryRow(ctx, `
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
	floor, ok, _, err := s.writerFloor(ctx)
	if err != nil || ok || floor > 0 {
		return floor, err
	}
	polls := s.pollClock()
	deadline := polls.Now().Add(eventFeedHeadWait)
	for wait := eventFeedHeadBackoff.Next(0); polls.Now().Before(deadline); wait = eventFeedHeadBackoff.Next(wait) {
		if err := polls.Sleep(ctx, wait); err != nil {
			return 0, err
		}
		if floor, ok, _, err = s.writerFloor(ctx); err != nil || ok || floor > 0 {
			return floor, err
		}
	}
	slog.Warn("dispatch: whoami has no event_head to answer: no horizon is proven yet and an event insert of this database has been open since before every mark", "wait", eventFeedHeadWait)
	return 0, ErrEventHeadUnproven
}

func (s *server) readEventRows(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
	return s.readEventPage(ctx, who, false, query, arguments...)
}

func (s *server) readEventPage(ctx context.Context, who model.Actor, scoped bool, query string, arguments ...any) ([]model.Event, error) {
	events, err := loadEventPage(ctx, s.deps.Store.Pool, scoped, query, arguments...)
	if err != nil {
		return nil, err
	}
	if err := s.prepareEventPage(ctx, who, events); err != nil {
		return nil, err
	}
	return events, nil
}

func loadEventPage(ctx context.Context, source store.Queryer, scoped bool, query string, arguments ...any) ([]model.Event, error) {
	rows, err := source.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []model.Event{}
	actors := [][]byte{}
	var event model.Event
	var actor, payload []byte
	var scope, askScope *string
	var quotesAsk bool
	destinations := []any{
		&event.ID,
		&event.IssueKey,
		&event.ArtifactID,
		&event.Project,
		&event.Seq,
		&event.Type,
		&actor,
		&event.Notify,
		&event.CreatedAt,
		&payload,
	}
	if scoped {
		destinations = append(destinations, &scope, &quotesAsk, &askScope)
	}
	for rows.Next() {
		event = model.Event{}
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
		}
		event.Payload = json.RawMessage(payload)
		if _, ofPost := eventSourceKinds[event.Type]; scoped && ofPost {
			event.Scope = model.ScopeNamed(scope)
		}
		if quotesAsk {
			event.QuotedAskScope = model.ScopeNamed(askScope)
		}
		events = append(events, event)
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for index, actor := range actors {
		if err := json.Unmarshal(actor, &events[index].Actor); err != nil {
			return nil, fmt.Errorf("decode event actor: %w", err)
		}
	}
	return events, nil
}

func (s *server) prepareEventPage(ctx context.Context, who model.Actor, events []model.Event) error {
	if err := s.attachAskEventFields(ctx, who, events); err != nil {
		return err
	}
	if err := s.attachPostMarks(ctx, events); err != nil {
		return err
	}
	if err := s.filterEventThreadLogins(ctx, events); err != nil {
		return err
	}
	if viewer, held := viewerFrom(ctx); held && !access.SeesEveryRow(viewer) {
		return s.projectEventPage(ctx, events, viewer)
	}
	return nil
}

type scopedEvent struct {
	model.Event
	model.NamedDocument
	AskQuestionDocument model.TextScope `json:"ask_question_document,omitzero"`
}

func scopedEvents(events []model.Event) []scopedEvent {
	reads := make([]scopedEvent, len(events))
	for index := range events {
		reads[index] = scopedEvent{
			Event:               events[index],
			NamedDocument:       model.NamedDocumentOf(events[index].Scope),
			AskQuestionDocument: events[index].QuotedAskScope,
		}
	}
	return reads
}

func scopedEventPage(events page[model.Event]) page[scopedEvent] {
	return page[scopedEvent]{Items: scopedEvents(events.Items), Total: events.Total, Limit: events.Limit, Offset: events.Offset}
}

var eventSourceKinds = func() map[string]string {
	kinds := map[string]string{
		"ask.rewriting":      string(refs.ItemAsk),
		"ask.rewrite_failed": string(refs.ItemAsk),
	}
	for kind := range askEventKinds {
		kinds[kind] = string(refs.ItemAsk)
	}
	for kind, item := range refs.EventPostKinds {
		kinds[kind] = string(item)
	}
	return kinds
}()

func eventSourceKind(alias string) string {
	var arms strings.Builder
	for _, kind := range slices.Sorted(maps.Keys(eventSourceKinds)) {
		arms.WriteString(` when '` + kind + `' then '` + eventSourceKinds[kind] + `'`)
	}
	return `(case ` + alias + `.type` + arms.String() + ` end)`
}

func eventScopeColumns(alias, param string) string {
	quotesAsk := eventQuotesAsk(alias)
	return refs.ScopeColumnByKind(eventSourceKind(alias), store.CastableUUID(alias+`.payload->>'id'`), param) +
		`, ` + quotesAsk +
		`, case when ` + quotesAsk + ` then ` + refs.ScopeColumn("ask", store.CastableUUID(alias+`.payload->>'ask_id'`), param) + ` end`
}

var eventScopedSelect = newReaderSQL(func(param string) string {
	return eventColumns + `, ` + eventScopeColumns("e", param) + eventFrom
})

func eventQuotesAsk(alias string) string {
	var types []string
	for _, kind := range slices.Sorted(maps.Keys(eventSourceKinds)) {
		if eventSourceKinds[kind] == string(refs.ItemComment) {
			types = append(types, `'`+kind+`'`)
		}
	}
	return `(` + alias + `.type in (` + strings.Join(types, ", ") + `) and coalesce(` + alias + `.payload->>'ask_question', '') <> '')`
}

func eventScopeEvidence(alias string) string {
	return `concat_ws('|', ` + refs.ScopeEvidenceByKind(eventSourceKind(alias), store.CastableUUID(alias+`.payload->>'id'`)) +
		`, case when ` + eventQuotesAsk(alias) + ` then ` + refs.ScopeEvidence("ask", store.CastableUUID(alias+`.payload->>'ask_id'`)) + ` end)`
}

var askEventKinds = func() map[string]bool {
	kinds := map[string]bool{}
	for _, kind := range asof.AskStateTypes() {
		kinds[kind] = true
	}
	return kinds
}()

func (s *server) attachPostMarks(ctx context.Context, events []model.Event) error {
	ids := map[refs.ItemKind][]string{}
	keys := make([]refs.EventPost, len(events))
	raws := make([]json.RawMessage, len(events))
	asked := map[refs.EventPost]bool{}
	for index := range events {
		if _, carriesBody := refs.EventPostKinds[events[index].Type]; !carriesBody {
			continue
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("decode %s payload: expected raw JSON", events[index].Type)
		}
		key, named := refs.EventPostOf(events[index].Type, raw)
		if !named {
			continue
		}
		keys[index], raws[index] = key, raw
		if asked[key] {
			continue
		}
		asked[key] = true
		ids[key.Kind] = append(ids[key.Kind], key.ID)
	}
	marks, err := refs.ReadEventPostMarks(ctx, s.deps.Store.Pool, ids)
	if err != nil {
		return err
	}
	if len(marks) == 0 {
		return nil
	}
	for index := range events {
		if raws[index] == nil {
			continue
		}
		post, found := marks[keys[index]]
		if !found {
			continue
		}
		encoded, err := refs.MarkEventPayload(events[index].Type, raws[index], post)
		if err != nil {
			return err
		}
		events[index].Payload = json.RawMessage(encoded)
	}
	return nil
}

type decodedAskEventPayload struct {
	event   *model.Event
	payload map[string]any
}

func (s *server) attachAskEventFields(ctx context.Context, who model.Actor, events []model.Event) error {
	asks := []model.Ask{}
	payloads := []decodedAskEventPayload{}
	for index := range events {
		if !askEventKinds[events[index].Type] {
			continue
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("decode %s payload: expected raw JSON", events[index].Type)
		}
		payload := map[string]any{}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return fmt.Errorf("decode %s payload: %w", events[index].Type, err)
		}
		if events[index].Type == "ask.answered" {
			if err := normalizeAnsweredSelected(raw, payload); err != nil {
				return err
			}
		}
		askID, ok := payload["id"].(string)
		if !ok || askID == "" {
			return fmt.Errorf("decode %s payload: ask id missing", events[index].Type)
		}
		shell, err := askEventShell(askID, raw)
		if err != nil {
			return err
		}
		asks = append(asks, shell)
		payloads = append(payloads, decodedAskEventPayload{event: &events[index], payload: payload})
	}
	askPointers := make([]*model.Ask, len(asks))
	for index := range asks {
		askPointers[index] = &asks[index]
	}
	if err := loadAskDetails(ctx, s.deps.Store.Pool, who, askPointers); err != nil {
		return err
	}
	for index := range payloads {
		payloads[index].payload["opened_event_id"] = *asks[index].OpenedEventID
		if count := asks[index].ReferencedByCount; count != nil {
			payloads[index].payload[model.ReferencedByCountKey] = *count
		}
		attachAskEventPartIDs(payloads[index].payload, asks[index])
	}
	if err := s.attachAskDocumentArtifacts(ctx, payloads); err != nil {
		return err
	}
	for _, payload := range payloads {
		encoded, err := json.Marshal(payload.payload)
		if err != nil {
			return fmt.Errorf("encode %s payload: %w", payload.event.Type, err)
		}
		payload.event.Payload = json.RawMessage(encoded)
	}
	return nil
}

func askEventShell(askID string, raw json.RawMessage) (model.Ask, error) {
	var shell struct {
		Options []model.AskOption `json:"options"`
		Answer  *model.AskAnswer  `json:"answer"`
	}
	if err := json.Unmarshal(raw, &shell); err != nil {
		return model.Ask{}, fmt.Errorf("decode the options and answer of ask %s: %w", askID, err)
	}
	return model.Ask{ID: askID, Options: shell.Options, Answer: shell.Answer}, nil
}

func attachAskEventPartIDs(payload map[string]any, ask model.Ask) {
	if ask.Revision > 0 {
		payload["revision"] = ask.Revision
	}
	options, _ := payload["options"].([]any)
	for index, option := range options {
		entry, decoded := option.(map[string]any)
		if !decoded || ask.Options[index].ID == "" {
			continue
		}
		entry["id"] = ask.Options[index].ID
	}
	if ask.Answer == nil || ask.Answer.ID == "" {
		return
	}
	if answer, carried := payload["answer"].(map[string]any); carried {
		answer["id"] = ask.Answer.ID
	}
}

func normalizeAnsweredSelected(raw json.RawMessage, payload map[string]any) error {
	var answers struct {
		Answer         *model.AskAnswer `json:"answer"`
		PreviousAnswer *model.AskAnswer `json:"previous_answer"`
	}
	if err := json.Unmarshal(raw, &answers); err != nil {
		return fmt.Errorf("decode ask.answered answers: %w", err)
	}
	setSelected := func(key string, answer *model.AskAnswer) {
		if fields, ok := payload[key].(map[string]any); ok && answer != nil {
			fields["selected"] = answer.Selected
		}
	}
	setSelected("answer", answers.Answer)
	setSelected("previous_answer", answers.PreviousAnswer)
	return nil
}

func (s *server) attachAskDocumentArtifacts(ctx context.Context, eventPayloads []decodedAskEventPayload) error {
	payloads := map[string][]decodedAskEventPayload{}
	for _, eventPayload := range eventPayloads {
		payload := eventPayload.payload
		_, hasAnchor := payload["anchor"].(map[string]any)
		_, hasApproval := payload["approval"].(map[string]any)
		if !hasAnchor && !hasApproval {
			if payload["anchor"] != nil {
				return fmt.Errorf("decode %s payload: anchor must be an object", eventPayload.event.Type)
			}
			continue
		}
		askID, ok := payload["id"].(string)
		if !ok || askID == "" {
			return fmt.Errorf("decode %s payload: ask id missing", eventPayload.event.Type)
		}
		payloads[askID] = append(payloads[askID], eventPayload)
	}
	if len(payloads) == 0 {
		return nil
	}
	askIDs := make([]string, 0, len(payloads))
	for askID := range payloads {
		askIDs = append(askIDs, askID)
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select a.id::text, aa.project_key, aa.slug, aa.name, aa.is_primary,
			pa.project_key, pa.slug, pa.name, pa.is_primary
		from asks a
		left join artifacts aa on aa.id = `+inboxsql.AskAnchorArtifactID+`
		left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid
		where a.id::text = any($1)
	`, askIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	anchorArtifacts := make(map[string]model.AskAnchorArtifact, len(payloads))
	approvalArtifacts := make(map[string]model.AskAnchorArtifact, len(payloads))
	for rows.Next() {
		var askID string
		var anchor, approval nullableAskArtifactRef
		if err := rows.Scan(
			&askID,
			&anchor.project, &anchor.slug, &anchor.name, &anchor.primary,
			&approval.project, &approval.slug, &approval.name, &approval.primary,
		); err != nil {
			return err
		}
		if artifact := anchor.artifact(); artifact != nil {
			anchorArtifacts[askID] = *artifact
		}
		if artifact := approval.artifact(); artifact != nil {
			approvalArtifacts[askID] = *artifact
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for askID, asks := range payloads {
		anchorArtifact, anchorFound := anchorArtifacts[askID]
		approvalArtifact, approvalFound := approvalArtifacts[askID]
		for _, ask := range asks {
			delete(ask.payload, "anchor_artifact")
			delete(ask.payload, "approval_artifact")
			if anchorFound {
				ask.payload["anchor_artifact"] = anchorArtifact
			}
			if approvalFound {
				ask.payload["approval_artifact"] = approvalArtifact
			}
		}
	}
	return nil
}

func parseNonNegativeInt(raw, field string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, errorf(apicode.InvalidQuery, "%s must be a non-negative integer", field)
	}
	return value, nil
}

func parseEventPosition(raw, field string) (int64, error) {
	value, err := parseNonNegativeInt(raw, field)
	if err != nil || !fitsIntegerColumn(value) {
		return 0, errorf(apicode.InvalidQuery, "%s must be an integer from 0 to %d", field, maxIntegerColumn)
	}
	return value, nil
}

func parseEventLimit(raw string, most int) (int, error) {
	if strings.TrimSpace(raw) == "" {
		return most, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > most {
		return 0, errorf(apicode.InvalidQuery, "limit must be between 1 and %d", most)
	}
	return limit, nil
}

func parseEventOrder(raw string) (bool, error) {
	switch strings.TrimSpace(raw) {
	case "", "asc":
		return false, nil
	case "desc":
		return true, nil
	default:
		return false, errorf(apicode.InvalidQuery, "order must be asc or desc")
	}
}

func parseEventIDs(raw string) ([]int64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 50 {
		return nil, errorf(apicode.InvalidQuery, "ids must include at most 50 values")
	}
	ids := make([]int64, len(parts))
	for index, part := range parts {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id < 1 {
			return nil, errorf(apicode.InvalidQuery, "ids must be positive integers")
		}
		ids[index] = id
	}
	return ids, nil
}

func parseEventExcludeTypes(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 50 {
		return nil, errorf(apicode.InvalidQuery, "exclude_types must include at most 50 values")
	}
	kinds := make([]string, len(parts))
	for index, part := range parts {
		kind := strings.TrimSpace(part)
		if kind == "" {
			return nil, errorf(apicode.InvalidQuery, "exclude_types must not hold an empty value")
		}
		if _, known := slices.BinarySearch(contracts.DispatchEventTypes, kind); !known {
			return nil, errorf(apicode.InvalidQuery, "exclude_types must be event types Dispatch writes: %q is not one", kind)
		}
		kinds[index] = kind
	}
	slices.Sort(kinds)
	return slices.Compact(kinds), nil
}
