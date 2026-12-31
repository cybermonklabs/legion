package api

import (
	"context"
	"crypto/sha256"

	"errors"
	"fmt"
	"log/slog"

	"net/http"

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
	access.IssueProjectClause(`coalesce(e.issue_key, e.payload->>'issue')`, `(select arg from record_visibility)`) + `)`

var eventLogSightSQL = `(e.type in ` + workflowRecordTypesSQL + ` or ` +
	core.EventLogSightSQL(`(select arg from record_visibility)`, directConversationEventSQL) + `)`

var ownAgentMarkSQL = `(e.type = '` + model.UserAgentStateUpdatedEventType + `' and user_threads_login(e.payload->>'login') = ` +
	access.ViewerPerson(`(select arg from record_visibility)`) + `)`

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
	var kept core.ListAnswerKey
	issueHeld := false
	if !atCut && !limited {
		page, arguments, err := core.EventPage(r.Context(), core.IssueOwner(key), options)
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
	encoded, err := core.EncodeListAnswer(core.ScopedEvents(events))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if atCut {
		s.WritePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.WriteListAnswer(w, kept, encoded, issueHeld)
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

var childEventFeedDescription = " A child event (" + strings.Join(contracts.DispatchChildEventTypes(), ", ") +
	") of a child whose project the caller cannot see is a row of type " + contracts.DispatchWithheldEvent + ": it keeps the event's id, seq and time, its payload is empty, " +
	"and its actor is the same on each such row. The limit counts it. The ETag for a present read also depends on the projects the caller sees."

// eventLogRecordVisibility is what a read of the event log (GET /api/v1/events/log, GET
// /api/v2/events) adds to its statement for caller: prefix before the statement, with the query
// record_visibility that core.EventLogSelect reads, and condition after its where. A workflow
// record follows the project of its issue (workflowRecordVisibleSQL), and an event of a direct
// conversation the person rule of the conversation's read (directConversationEventVisibleSQL). A
// caller neither judges adds no condition.
func eventLogRecordVisibility(ctx context.Context, caller model.Actor, arguments []any) (prefix, condition string, args []any, err error) {
	prefix, args = core.NoRecordVisibility, arguments
	if viewer, held := core.ViewerFrom(ctx); caller.Credential != nil || held && !viewer.All {
		credential, err := access.CredentialArgument(caller)
		if err != nil {
			return "", "", nil, err
		}
		args = append(args, credential)
		prefix, condition = workflowRecordVisibilitySQL("$"+strconv.Itoa(len(args))), ` and `+workflowRecordVisibleSQL
		if core.ViewerHidesRows(ctx) {
			sight := eventLogSightSQL
			if access.AtOwnSignIn(caller) {
				sight = `(` + sight + ` or ` + ownAgentMarkSQL + `)`
			}
			condition += ` and ` + sight
		}
	}
	if person, judged := directConversationEventVisibleSQL(caller, &args); judged {
		condition += ` and ` + person
	}
	return prefix, condition, args, nil
}

// directConversationEventSQL is true of an event of a direct conversation: a message event
// (message.created, .answered, .edited, .deleted, .delivery, .accepted, .withdrawn) of no issue, or
// a comment event of no issue and no document, which a later build that keeps a direct message as a
// comment writes to the same log. Each names the conversation's session
// (directConversationSessionSQL); .created, .answered and .edited carry its words (a body, and a
// reply the first line of what it answers), and the others what became of a message: its deletion,
// delivery, acceptance or withdrawal.
const directConversationEventSQL = `(e.issue_key is null and (e.type like 'message.%' or e.artifact_id is null and e.type like 'comment.%'))`

func directConversationEvent(event model.Event) bool {
	return event.IssueKey == nil && (strings.HasPrefix(event.Type, "message.") || event.ArtifactID == nil && strings.HasPrefix(event.Type, "comment."))
}

// directConversationEventsText is what the event log's routes say of the person rule they hold a
// reader to (directConversationEventVisibleSQL).
const directConversationEventsText = "A credential that names a person and lacks the person scope - a personal token " +
	"without it, or a secrets-broker token that names a person and holds no person scope - reads no event of a " +
	"direct conversation (a message event on no issue) with a session a secrets-broker token proved last for another " +
	"person, as it may not read the conversation itself (GET /api/v1/messages/{id}), unless its own session took part " +
	"in it: the conversation is with that session, that session wrote the event, or a delivery of the message reached " +
	"it. A credential with the person scope, the shared token and a service-account token read every such event."

// directConversationSessionSQL is the session a direct conversation's event names as the one the
// conversation is with: a comment event's direct_session_id, and of a message event its root's
// target, which a reply's event carries as thread_target and every other event as target,
// `session:<id>`; null for an event that names none.
const directConversationSessionSQL = `coalesce(nullif(e.payload->>'direct_session_id', ''),
	substring(coalesce(nullif(e.payload->>'thread_target', ''), e.payload->>'target') from '^session:(.+)$'))`

// directConversationReader is the person rule of a direct conversation's read
// (RefuseNamedConversationSession) for a reader of the event log or the live socket's events: a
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
	if core.CredentialProvesSession(caller) {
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
			` and d.message_id::text = coalesce(e.payload->>'message_id', e.payload->>'id'))` +
			` or exists (select 1 from comment_deliveries d where d.session_id = ` + session +
			` and d.comment_id::text = coalesce(e.payload->>'comment_id', e.payload->>'id'))`
	}
	// The case keeps the rule's subqueries off every event but a direct conversation's. An event
	// whose target names no session (a role's or a broadcast's) names no person's session, so the
	// rule keeps it. coalesce makes an exception it cannot judge (an actor with no kind or act) a
	// leave-out, false rather than null, which the live socket scans into a bool.
	return `(case when ` + directConversationEventSQL + ` then coalesce((` + kept + `), false) else true end)`, true
}

func (s *server) readEventsAfterID(ctx context.Context, who model.Actor, after, through int64, limit int) ([]model.Event, error) {
	page := eventLogPage{after: after, through: through, limit: limit}
	return s.readEventLogPage(ctx, who, page, func(after, through int64) ([]model.Event, error) {
		prefix, visible, arguments, err := eventLogRecordVisibility(ctx, who, []any{after, through, limit})
		if err != nil {
			return nil, err
		}
		return core.AnswerEvents(s.ReadEventLog(ctx, who, core.EventsAfterIDSQL(prefix, visible), arguments...))
	})
}

type eventLogPage struct {
	after, through int64
	limit          int
	descending     bool
}

func (s *server) readEventLogPage(
	ctx context.Context, who model.Actor, page eventLogPage, read func(after, through int64) ([]model.Event, error),
) ([]model.Event, error) {
	reach := int64(2*page.limit + 64)
	if _, atCut := asof.CutFrom(ctx); atCut || !core.ViewerHidesRows(ctx) || page.through-page.after <= reach {
		return read(page.after, page.through)
	}
	near, rest := page, page
	if page.descending {
		near.after = page.through - reach
		rest.through = near.after
	} else {
		near.through = page.after + reach
		rest.after = near.through
	}
	events, err := read(near.after, near.through)
	if err != nil || len(events) == page.limit {
		return events, err
	}
	prefix, visible, arguments, err := eventLogRecordVisibility(ctx, who, []any{rest.after, rest.through, page.limit - len(events)})
	if err != nil {
		return nil, err
	}
	further, err := core.AnswerEvents(s.ReadEventLog(ctx, who, core.EventsPastHiddenSQL(prefix, visible, page.descending), arguments...))
	if err != nil {
		return nil, err
	}
	return append(events, further...), nil
}

func (s *server) eventLogUnbrokenThrough(ctx context.Context) (int64, error) {
	var through int64
	err := s.Deps.Store.Pool.QueryRow(ctx, `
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
	floor, ok, _, err := s.EventMarks.WriterFloor(ctx, s.Horizon())
	if err != nil || ok || floor > 0 {
		return floor, err
	}
	polls := s.PollClock()
	deadline := polls.Now().Add(eventFeedHeadWait)
	for wait := eventFeedHeadBackoff.Next(0); polls.Now().Before(deadline); wait = eventFeedHeadBackoff.Next(wait) {
		if err := polls.Sleep(ctx, wait); err != nil {
			return 0, err
		}
		if floor, ok, _, err = s.EventMarks.WriterFloor(ctx, s.Horizon()); err != nil || ok || floor > 0 {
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
