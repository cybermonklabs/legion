package core

import (
	"bytes"
	"context"

	"encoding/json"

	"fmt"

	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	MaxEventPage   = 200
	MaxEventReplay = 1000
)

const eventColumns = `select e.id, e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''), e.seq, e.type, e.actor, e.notify, e.created_at, e.payload`

const eventFrom = `
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id`

const EventSelect = eventColumns + eventFrom

// EventLogSelect is EventSelect with the access that chose each recorded plan, in
// access.VisibilityArgument's form. The statement names that access record_visibility.
const EventLogSelect = eventColumns + `, case when e.type = '` + model.PlanRecordedEventType + `' then (select arg from record_visibility) end` + eventFrom

// NoRecordVisibility begins a statement of EventLogSelect that holds no workflow record to its
// reader's access.
const NoRecordVisibility = `with record_visibility as (select null::jsonb as arg) `

func ParseEventListOptions(r *http.Request) (EventListOptions, error) {
	query := r.URL.Query()
	hasBefore := query.Has("before")
	if hasBefore && strings.TrimSpace(query.Get("before")) == "" {
		return EventListOptions{}, Errorf(apicode.InvalidQuery, "before must be an integer from 0 to %d", MaxIntegerColumn)
	}
	after, err := parseEventPosition(query.Get("after"), "after")
	if err != nil {
		return EventListOptions{}, err
	}
	before, err := parseEventPosition(query.Get("before"), "before")
	if err != nil {
		return EventListOptions{}, err
	}
	ids, err := parseEventIDs(query.Get("ids"))
	if err != nil {
		return EventListOptions{}, err
	}
	descending, err := parseEventOrder(query.Get("order"))
	if err != nil {
		return EventListOptions{}, err
	}
	limit, err := ParseEventLimit(query.Get("limit"), MaxEventPage)
	if err != nil {
		return EventListOptions{}, err
	}
	excludeTypes, err := parseEventExcludeTypes(strings.Split(query.Get("exclude_types"), ","))
	if err != nil {
		return EventListOptions{}, err
	}
	if query.Has("after") && (hasBefore || descending) {
		return EventListOptions{}, Errorf(apicode.InvalidQuery, "after cannot be combined with before or order=desc")
	}
	return EventListOptions{
		After:        after,
		Before:       before,
		HasBefore:    hasBefore,
		Descending:   descending || hasBefore,
		Ids:          ids,
		Limit:        limit,
		ExcludeTypes: excludeTypes,
	}, nil
}

type EventListOptions struct {
	After        int64    `json:"-" dispatch:"private"`
	Before       int64    `json:"-" dispatch:"private"`
	HasBefore    bool     `json:"-" dispatch:"private"`
	Descending   bool     `json:"-" dispatch:"private"`
	Ids          []int64  `json:"-" dispatch:"private"`
	Limit        int      `json:"-" dispatch:"private"`
	ExcludeTypes []string `json:"-" dispatch:"private"`
	Criteria     bool     `json:"-" dispatch:"private"`
}

// EventIncludeCriteria is the include of an event list that answers each node.changed as it is
// stored, with the criteria it names.
const EventIncludeCriteria = "criteria"

// NoCriterionOnlyNodeChangeSQL is a condition over the events e that leaves out each node.changed
// whose nodes are all criteria, for an event list read without include=criteria. An event that
// names no criterion, or any node of another kind, passes it.
const NoCriterionOnlyNodeChangeSQL = `not (e.type = '` + model.NodeChangedEventType + `'
	and jsonb_path_exists(e.payload, '$.nodes[*] ? (@.kind == "` + graphstore.KindCriterion + `")')
	and not jsonb_path_exists(e.payload, '$.nodes[*] ? (!(@.kind == "` + graphstore.KindCriterion + `"))'))`

// EventCriteriaText is what an event list says of include=criteria.
const EventCriteriaText = " Without include=criteria, a node.changed lists no criterion among its nodes, and a node.changed whose nodes " +
	"are all criteria is not in the answer, and no limit or total counts it; include=criteria answers each node.changed as it is stored."

// CriteriaAskedV1 reads the include of an /api/v1 event list: include=criteria once, or no include.
func CriteriaAskedV1(r *http.Request) (bool, error) {
	values := r.URL.Query()["include"]
	switch {
	case len(values) == 0:
		return false, nil
	case len(values) == 1 && values[0] == EventIncludeCriteria:
		return true, nil
	}
	return false, Errorf(apicode.InvalidQuery, "include must be given once, as %s", EventIncludeCriteria)
}

func criteriaCondition(owner Owner, criteria bool) string {
	if criteria || owner.IssueKey == nil {
		return ""
	}
	return " and " + NoCriterionOnlyNodeChangeSQL
}

// WithoutCriteria takes each criterion out of the nodes of each node.changed of events, as an event
// list answers a reader who did not ask for include=criteria. The stored event keeps them.
func WithoutCriteria(events []model.Event) error {
	for index := range events {
		if events[index].Type != model.NodeChangedEventType {
			continue
		}
		payload, err := withoutCriterionNodes(events[index].Payload)
		if err != nil {
			return fmt.Errorf("leave the criteria out of event %d: %w", events[index].ID, err)
		}
		events[index].Payload = payload
	}
	return nil
}

func withoutCriterionNodes(payload any) (any, error) {
	stored, raw := payload.(json.RawMessage)
	if !raw {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		stored = encoded
	}
	start, end, found := TopLevelMember(stored, "nodes")
	if !found {
		return payload, nil
	}
	var nodes []json.RawMessage
	if err := json.Unmarshal(stored[start:end], &nodes); err != nil {
		return payload, nil
	}
	kept := make([][]byte, 0, len(nodes))
	for _, node := range nodes {
		var named struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(node, &named) == nil && named.Kind == graphstore.KindCriterion {
			continue
		}
		kept = append(kept, node)
	}
	if len(kept) == len(nodes) {
		return payload, nil
	}
	list := slices.Concat([]byte("["), bytes.Join(kept, []byte(", ")), []byte("]"))
	return json.RawMessage(slices.Concat(stored[:start], list, stored[end:])), nil
}

func (options EventListOptions) excludeTypesCondition(ctx context.Context, arguments ...any) (string, []any) {
	if len(options.ExcludeTypes) == 0 {
		return "", arguments
	}
	kept, arguments := keptTypesSQL(ctx, options.ExcludeTypes, arguments)
	return " and " + kept, arguments
}

func keptTypesSQL(ctx context.Context, excluded []string, arguments []any) (string, []any) {
	arguments = append(arguments, excluded)
	place := len(arguments)
	shown, arguments := ShownEventTypeSQL(ctx, arguments)
	return fmt.Sprintf("not (%s = any($%d))", shown, place), arguments
}

var childEventIssueKeyPattern = "^(" + keyshape.ProjectKeyShape + ")-" + keyshape.IssueNumberShape + "$"

// ShownEventTypeSQL is the type that an issue's event list shows the reader of ctx for the event e: contracts.DispatchWithheldEvent for
// a child event whose child they may not see and for one that tells what became of a delivery that they may not hear of
// (access.ReadsDelivery), and else the event's own.
func ShownEventTypeSQL(ctx context.Context, arguments []any) (string, []any) {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return "e.type", arguments
	}
	arguments = append(arguments, contracts.DispatchReceiptEventTypes(), contracts.DispatchChildEventTypes(), childEventIssueKeyPattern, access.VisibilityArgument(viewer))
	childProject := `substring(e.payload->>'` + contracts.DispatchChildKeyField + `' from $` + strconv.Itoa(len(arguments)-1) + `::text)`
	return `(case when e.type = any($` + strconv.Itoa(len(arguments)-2) + `::text[]) and not coalesce(` +
		access.ProjectClause(childProject, "$"+strconv.Itoa(len(arguments))) + `, false)
		or e.type = any($` + strconv.Itoa(len(arguments)-3) + `::text[]) and not ` + receiptSightSQL("$"+strconv.Itoa(len(arguments))) + `
		then '` + contracts.DispatchWithheldEvent + `' else e.type end)`, arguments
}

func EventPage(ctx context.Context, owner Owner, options EventListOptions) (string, []any, error) {
	var predicate, ownerValue string
	switch {
	case owner.IssueKey != nil:
		predicate, ownerValue = "e.issue_key = $1", *owner.IssueKey
	case owner.ArtifactID != nil:
		predicate, ownerValue = "e.artifact_id = $1", *owner.ArtifactID
	default:
		return "", nil, Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	criteria := criteriaCondition(owner, options.Criteria)
	if len(options.Ids) > 0 {
		exclude, arguments := options.excludeTypesCondition(ctx, ownerValue, options.Ids)
		return `
			where ` + predicate + ` and e.id = any($2)` + exclude + criteria + `
			order by e.seq asc
		`, arguments, nil
	}
	if options.Descending {
		if options.HasBefore {
			exclude, arguments := options.excludeTypesCondition(ctx, ownerValue, options.Before, options.Limit)
			return `
				where ` + predicate + ` and e.seq < $2` + exclude + criteria + `
				order by e.seq desc limit $3
			`, arguments, nil
		}
		exclude, arguments := options.excludeTypesCondition(ctx, ownerValue, options.Limit)
		return `
			where ` + predicate + exclude + criteria + `
			order by e.seq desc limit $2
		`, arguments, nil
	}
	exclude, arguments := options.excludeTypesCondition(ctx, ownerValue, options.After, options.Limit)
	return `
		where ` + predicate + ` and e.seq > $2` + exclude + criteria + `
		order by e.seq asc limit $3
	`, arguments, nil
}

func (s *Server) ReadEvents(ctx context.Context, who model.Actor, owner Owner, options EventListOptions) ([]model.Event, error) {
	page, arguments, err := EventPage(ctx, owner, options)
	if err != nil {
		return nil, err
	}
	arguments = append(arguments, refs.VisibilityArg(who))
	events, err := AnswerEvents(s.ReadEventPage(ctx, who, scopedEventRows, eventScopedSelect.At(len(arguments))+page, arguments...))
	if err == nil && !options.Criteria {
		err = WithoutCriteria(events)
	}
	if err != nil {
		return nil, err
	}
	return events, nil
}

func AnswerEvents(events []model.Event, err error) ([]model.Event, error) {
	if err != nil {
		return nil, err
	}
	for index := range events {
		if events[index].Payload, err = EventAnswerPayload(events[index]); err != nil {
			return nil, err
		}
	}
	return events, nil
}

func EventAnswerPayload(event model.Event) (any, error) {
	stored, ok := event.Payload.(json.RawMessage)
	if !ok {
		return event.Payload, nil
	}
	payload, err := contracts.WithoutReferenceProjects(stored)
	if err != nil {
		return nil, fmt.Errorf("answer event %d: %w", event.ID, err)
	}
	return payload, nil
}

// EventsAfterIDSQL is a statement for ReadEventLog: the events after $1 through $2 that condition
// passes, at most $3 of them. prefix begins it with the query record_visibility.
func EventsAfterIDSQL(prefix, condition string) string {
	return prefix + `, picked as materialized (
		select e.id from events e
		where e.id > $1 and e.id <= $2` + condition + `
		order by e.id limit $3
	) ` + EventLogSelect + `
		where e.id = any(array(select id from picked))
		order by e.id
	`
}

func (s *Server) readEventsAfterIDOnLog(ctx context.Context, who model.Actor, after, through int64, limit int) (page, stored []model.Event, log string, err error) {
	stored, planViewer, err := readStoredEvents(ctx, s.Deps.Store.Pool, eventLogRows, &log, events.OnLog(EventsAfterIDSQL(NoRecordVisibility, "")), after, through, limit)
	if err != nil {
		return nil, nil, "", err
	}
	page = slices.Clone(stored)
	if err := s.fillEventPage(ctx, s.eventReads(), who, page, planViewer); err != nil {
		return nil, nil, "", err
	}
	return page, stored, log, nil
}

func (s *Server) readEventsAhead(ctx, lifetime context.Context, after int64, ids []int64, limit int) (found []model.Event, log string, err error) {
	conn, err := s.Deps.Store.Pool.AcquireJudged(ctx)
	if err != nil {
		return nil, "", err
	}
	ctx, unmark := poolguard.HoldsConnection(ctx)
	defer unmark()
	defer func() {
		closing := conn.Closing()
		conn.Release()
		if closing == nil {
			return
		}
		select {
		case <-closing:
		case <-lifetime.Done():
		}
	}()
	found, _, err = readStoredEvents(ctx, conn, PlainEventRows, &log, events.OnLog(`with picked as materialized (
		(select e.id from events e where e.id > $1 order by e.id limit $2)
		union all
		select e.id from events e where e.id = any($3::bigint[])
	) `+EventSelect+`
		where e.id = any(array(select id from picked))
	`), after, limit, ids)
	return found, log, err
}

// ReadEventLog is ReadEventRows for a statement that selects EventLogSelect. The access that chose
// the page's recorded plans also decides what their reader sees of them.
func (s *Server) ReadEventLog(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
	return s.ReadEventPage(ctx, who, eventLogRows, query, arguments...)
}

type eventRows int

const (
	PlainEventRows eventRows = iota
	scopedEventRows
	eventLogRows
)

func readStoredEvents(ctx context.Context, q store.Queryer, kind eventRows, log *string, query string, arguments ...any) ([]model.Event, *model.Viewer, error) {
	rows, err := q.Query(ctx, query, arguments...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	events := []model.Event{}
	actors := [][]byte{}
	var event model.Event
	var actor, payload []byte
	var scope, askScope *string
	var quotesAsk bool
	var planAccess []byte
	var planViewer *model.Viewer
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
	switch kind {
	case scopedEventRows:
		destinations = append(destinations, &scope, &quotesAsk, &askScope)
	case eventLogRows:
		destinations = append(destinations, &planAccess)
	}
	if log != nil {
		destinations = append(destinations, log)
	}
	for rows.Next() {
		if log != nil && rows.RawValues()[0] == nil {
			alone := make([]any, len(destinations))
			alone[len(alone)-1] = log
			if err := rows.Scan(alone...); err != nil {
				return nil, nil, err
			}
			continue
		}
		event = model.Event{}
		if err := rows.Scan(destinations...); err != nil {
			return nil, nil, err
		}
		event.Payload = json.RawMessage(payload)
		if _, ofPost := eventSourceKinds[event.Type]; kind == scopedEventRows && ofPost {
			event.Scope = model.ScopeNamed(scope)
		}
		if quotesAsk {
			event.QuotedAskScope = model.ScopeNamed(askScope)
		}
		if planAccess != nil && planViewer == nil {
			viewer, err := access.ArgumentViewer(planAccess)
			if err != nil {
				return nil, nil, err
			}
			planViewer = &viewer
		}
		events = append(events, event)
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for index, actor := range actors {
		if err := json.Unmarshal(actor, &events[index].Actor); err != nil {
			return nil, nil, fmt.Errorf("decode event actor: %w", err)
		}
	}
	return events, planViewer, nil
}

type eventReads struct {
	rows  store.Queryer
	posts store.Queryer
	asks  *asks.Reads
}

func (s *Server) eventReads() eventReads {
	return eventReads{rows: s.Deps.Store.Pool, posts: s.Deps.Store.Pool, asks: s.AskReads()}
}

func (s *Server) ReadEventPage(ctx context.Context, who model.Actor, kind eventRows, query string, arguments ...any) ([]model.Event, error) {
	return s.readEventPage(ctx, s.eventReads(), who, kind, query, arguments...)
}

// ReadEventRowsFor reads the rows of query, a statement of EventSelect, on the request pool, as viewer. Each event comes as the log
// holds it, with what every page adds to an event, and its thread_logins names to a limited member only the people that a list of events
// names to them. Its caller still cuts the rest for its reader. Three facts are read as the tables' owner: which event opened an ask, how
// many things refer to the ask, and whether the post of an event was edited or deleted.
func (s *Server) ReadEventRowsFor(ctx context.Context, viewer model.Viewer, query string, arguments ...any) ([]model.Event, error) {
	reading := store.WithViewer(WithHeldViewer(ctx, *model.ServerViewer), StoreViewerOf(viewer))
	var read []model.Event
	if err := s.Deps.Requests.Pool.InSnapshot(reading, func(tx pgx.Tx) error {
		return store.AsOwnerIn(reading, tx, store.OwnerReadsPostMarks, func(owner store.Queryer) (err error) {
			reads := eventReads{rows: tx, posts: owner, asks: s.AskReads().InRead(tx)}
			read, err = s.readEventPage(reading, reads, model.Actor{}, PlainEventRows, query, arguments...)
			return err
		})
	}); err != nil {
		return nil, err
	}
	return read, s.filterEventThreadLogins(WithHeldViewer(ctx, viewer), read)
}

func (s *Server) readEventPage(ctx context.Context, reads eventReads, who model.Actor, kind eventRows, query string, arguments ...any) ([]model.Event, error) {
	events, planViewer, err := readStoredEvents(ctx, reads.rows, kind, nil, query, arguments...)
	if err != nil {
		return nil, err
	}
	if err := s.fillEventPage(ctx, reads, who, events, planViewer); err != nil {
		return nil, err
	}
	return events, nil
}

func (s *Server) fillEventPage(ctx context.Context, reads eventReads, who model.Actor, events []model.Event, planViewer *model.Viewer) error {
	if err := reads.attachAskEventFields(ctx, who, events); err != nil {
		return err
	}
	if err := reads.attachPostMarks(ctx, events); err != nil {
		return err
	}
	if err := s.filterEventThreadLogins(ctx, events); err != nil {
		return err
	}
	if viewer, held := ViewerFrom(ctx); held {
		if planViewer == nil {
			planViewer = &viewer
		}
		if err := s.projectEventPage(ctx, events, viewer, *planViewer); err != nil {
			return err
		}
	}
	if route, mounted := MountedRoute(ctx); mounted && route.Version == ApiV1 {
		return dropIssueEligibility(events)
	}
	return nil
}

type ScopedEvent struct {
	model.Event
	model.NamedDocument
	AskQuestionDocument model.TextScope `json:"ask_question_document,omitzero"`
}

func ScopedEvents(events []model.Event) []ScopedEvent {
	reads := make([]ScopedEvent, len(events))
	for index := range events {
		reads[index] = ScopedEvent{
			Event:               events[index],
			NamedDocument:       model.NamedDocumentOf(events[index].Scope),
			AskQuestionDocument: events[index].QuotedAskScope,
		}
	}
	return reads
}

func ScopedEventPage(events Page[model.Event]) Page[ScopedEvent] {
	return Page[ScopedEvent]{Items: ScopedEvents(events.Items), Total: events.Total, Limit: events.Limit, Offset: events.Offset}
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

func EventSourceKind(alias string) string {
	var arms strings.Builder
	for _, kind := range slices.Sorted(maps.Keys(eventSourceKinds)) {
		arms.WriteString(` when '` + kind + `' then '` + eventSourceKinds[kind] + `'`)
	}
	return `(case ` + alias + `.type` + arms.String() + ` end)`
}

func eventScopeColumns(alias, param string) string {
	quotesAsk := EventQuotesAsk(alias)
	return refs.ScopeColumnByKind(EventSourceKind(alias), store.CastableUUID(alias+`.payload->>'id'`), param) +
		`, ` + quotesAsk +
		`, case when ` + quotesAsk + ` then ` + refs.ScopeColumn("ask", store.CastableUUID(alias+`.payload->>'ask_id'`), param) + ` end`
}

var eventScopedSelect = newReaderSQL(func(param string) string {
	return eventColumns + `, ` + eventScopeColumns("e", param) + eventFrom
})

func EventQuotesAsk(alias string) string {
	var types []string
	for _, kind := range slices.Sorted(maps.Keys(eventSourceKinds)) {
		if eventSourceKinds[kind] == string(refs.ItemComment) {
			types = append(types, `'`+kind+`'`)
		}
	}
	return `(` + alias + `.type in (` + strings.Join(types, ", ") + `) and coalesce(` + alias + `.payload->>'ask_question', '') <> '')`
}

var askEventKinds = func() map[string]bool {
	kinds := map[string]bool{}
	for _, kind := range asof.AskStateTypes() {
		kinds[kind] = true
	}
	return kinds
}()

func (reads eventReads) attachPostMarks(ctx context.Context, events []model.Event) error {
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
	marks, err := refs.ReadEventPostMarks(ctx, reads.posts, ids)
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

type storedAskEvent struct {
	event   *model.Event
	ask     model.Ask
	members map[string]json.RawMessage
}

func (reads eventReads) attachAskEventFields(ctx context.Context, who model.Actor, events []model.Event) error {
	stored := []storedAskEvent{}
	for index := range events {
		event := &events[index]
		if !askEventKinds[event.Type] {
			continue
		}
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("decode %s payload: expected raw JSON", event.Type)
		}
		payload, err := model.DecodeEventPayload(event.Type, raw)
		if err != nil {
			slog.Warn("dispatch: decode event payload", "event_id", event.ID, "event_type", event.Type, "error", err)
			if event.Payload, err = withoutAskMembersOfAReader(raw); err != nil {
				return fmt.Errorf("withhold members of event %d (%s): %w", event.ID, event.Type, err)
			}
			continue
		}
		read := model.Event{Type: event.Type, Payload: payload}
		ask, _ := model.AskOf(read)
		if ask.ID == "" {
			return fmt.Errorf("decode %s payload: ask id missing", event.Type)
		}
		sorted, err := model.SortedMembers(raw)
		if err != nil {
			return fmt.Errorf("decode %s payload: %w", event.Type, err)
		}
		members := model.StoredPayloadMembers(sorted)
		if event.Type == model.AskAnswered.Type() {
			answered, err := model.AskAnswered.Payload(read)
			if err != nil {
				return err
			}
			if err := attachAnsweredSelected(members, answered); err != nil {
				return err
			}
		}
		stored = append(stored, storedAskEvent{event: event, ask: ask, members: members})
	}
	described := make([]*asks.Ask, len(stored))
	for index, one := range stored {
		described[index] = &asks.Ask{ID: one.ask.ID, Options: one.ask.Options, Answer: one.ask.Answer}
	}
	if err := reads.asks.Describe(ctx, who, described); err != nil {
		return err
	}
	for index, one := range stored {
		if err := model.SetStoredMember(one.members, "opened_event_id", *described[index].OpenedEventID); err != nil {
			return err
		}
		if count := described[index].ReferencedByCount; count != nil {
			if err := model.SetStoredMember(one.members, model.ReferencedByCountKey, *count); err != nil {
				return err
			}
		}
		if err := attachAskEventPartIDs(one.members, *described[index]); err != nil {
			return err
		}
	}
	if err := reads.attachAskDocumentArtifacts(ctx, stored); err != nil {
		return err
	}
	for _, one := range stored {
		encoded, err := json.Marshal(one.members)
		if err != nil {
			return fmt.Errorf("encode %s payload: %w", one.event.Type, err)
		}
		one.event.Payload = json.RawMessage(encoded)
	}
	return nil
}

func withoutAskMembersOfAReader(stored json.RawMessage) (json.RawMessage, error) {
	members := model.StoredPayloadMembers(stored)
	if members == nil {
		return stored, nil
	}
	for _, member := range []string{model.ReferencedByCountKey, "anchor_artifact", "approval_artifact"} {
		delete(members, member)
	}
	return json.Marshal(members)
}

func setAnswerMember(members map[string]json.RawMessage, answer, name string, value any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(members[answer], &fields); err != nil {
		return fmt.Errorf("decode payload member %s: %w", answer, err)
	}
	if err := model.SetStoredMember(fields, name, value); err != nil {
		return err
	}
	return model.SetStoredMember(members, answer, fields)
}

func attachAskEventPartIDs(members map[string]json.RawMessage, ask asks.Ask) error {
	if ask.Revision > 0 {
		if err := model.SetStoredMember(members, "revision", ask.Revision); err != nil {
			return err
		}
	}
	if len(ask.Options) > 0 {
		var options []map[string]json.RawMessage
		if err := json.Unmarshal(members["options"], &options); err != nil {
			return fmt.Errorf("decode the options of ask %s: %w", ask.ID, err)
		}
		for index, option := range options {
			if option == nil || ask.Options[index].ID == "" {
				continue
			}
			if err := model.SetStoredMember(option, "id", ask.Options[index].ID); err != nil {
				return err
			}
		}
		if err := model.SetStoredMember(members, "options", options); err != nil {
			return err
		}
	}
	if ask.Answer == nil || ask.Answer.ID == "" {
		return nil
	}
	return setAnswerMember(members, "answer", "id", ask.Answer.ID)
}

func attachAnsweredSelected(members map[string]json.RawMessage, answered model.AskAnsweredEventPayload) error {
	if answered.Answer != nil {
		if err := setAnswerMember(members, "answer", "selected", answered.Answer.Selected); err != nil {
			return err
		}
	}
	if answered.PreviousAnswer != nil {
		return setAnswerMember(members, "previous_answer", "selected", answered.PreviousAnswer.Selected)
	}
	return nil
}

func (reads eventReads) attachAskDocumentArtifacts(ctx context.Context, stored []storedAskEvent) error {
	byAsk := map[string][]storedAskEvent{}
	for _, one := range stored {
		if one.ask.Anchor != nil || one.ask.Approval != nil {
			byAsk[one.ask.ID] = append(byAsk[one.ask.ID], one)
		}
	}
	if len(byAsk) == 0 {
		return nil
	}
	named, err := asks.NamedDocumentsUnchecked(ctx, reads.rows, slices.Collect(maps.Keys(byAsk)))
	if err != nil {
		return err
	}
	for askID, those := range byAsk {
		for _, one := range those {
			delete(one.members, "anchor_artifact")
			delete(one.members, "approval_artifact")
			if anchor := named[askID].Anchor; anchor != nil {
				if err := model.SetStoredMember(one.members, "anchor_artifact", *anchor); err != nil {
					return err
				}
			}
			if request := named[askID].Request; request != nil {
				if err := model.SetStoredMember(one.members, "approval_artifact", *request); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func ParseNonNegativeInt(raw, field string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, Errorf(apicode.InvalidQuery, "%s must be a non-negative integer", field)
	}
	return value, nil
}

func parseEventPosition(raw, field string) (int64, error) {
	value, err := ParseNonNegativeInt(raw, field)
	if err != nil || !FitsIntegerColumn(value) {
		return 0, Errorf(apicode.InvalidQuery, "%s must be an integer from 0 to %d", field, MaxIntegerColumn)
	}
	return value, nil
}

func ParseEventLimit(raw string, most int) (int, error) {
	if strings.TrimSpace(raw) == "" {
		return most, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > most {
		return 0, Errorf(apicode.InvalidQuery, "limit must be between 1 and %d", most)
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
		return false, Errorf(apicode.InvalidQuery, "order must be asc or desc")
	}
}

func parseEventIDs(raw string) ([]int64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 50 {
		return nil, Errorf(apicode.InvalidQuery, "ids must include at most 50 values")
	}
	ids := make([]int64, len(parts))
	for index, part := range parts {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id < 1 {
			return nil, Errorf(apicode.InvalidQuery, "ids must be positive integers")
		}
		ids[index] = id
	}
	return ids, nil
}

func parseEventExcludeTypes(parts []string) ([]string, error) {
	if len(parts) == 0 || len(parts) == 1 && strings.TrimSpace(parts[0]) == "" {
		return nil, nil
	}
	if len(parts) > 50 {
		return nil, Errorf(apicode.InvalidQuery, "exclude_types must include at most 50 values")
	}
	kinds := make([]string, len(parts))
	for index, part := range parts {
		kind := strings.TrimSpace(part)
		if kind == "" {
			return nil, Errorf(apicode.InvalidQuery, "exclude_types must not hold an empty value")
		}
		if _, known := slices.BinarySearch(contracts.DispatchEventTypes, kind); !known && kind != contracts.DispatchWithheldEvent {
			return nil, Errorf(apicode.InvalidQuery, "exclude_types must be event types Dispatch writes: %q is not one", kind)
		}
		kinds[index] = kind
	}
	slices.Sort(kinds)
	return slices.Compact(kinds), nil
}
