package core

import (
	"context"

	"encoding/json"

	"fmt"

	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	excludeTypes, err := parseEventExcludeTypes(query.Get("exclude_types"))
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
}

func (options EventListOptions) excludeTypesCondition(ctx context.Context, arguments ...any) (string, []any) {
	if len(options.ExcludeTypes) == 0 {
		return "", arguments
	}
	arguments = append(arguments, options.ExcludeTypes)
	excluded := len(arguments)
	shown, arguments := ShownEventTypeSQL(ctx, arguments)
	return fmt.Sprintf(" and not (%s = any($%d))", shown, excluded), arguments
}

var childEventIssueKeyPattern = "^(" + strings.TrimSuffix(strings.TrimPrefix(contracts.ProjectKeyPattern, "^"), "$") + ")-[0-9]+$"

// ShownEventTypeSQL is the type that an issue's event list shows the reader of ctx for the event e: contracts.DispatchWithheldEvent for
// a child event whose child they may not see, and else the event's own.
func ShownEventTypeSQL(ctx context.Context, arguments []any) (string, []any) {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return "e.type", arguments
	}
	arguments = append(arguments, contracts.DispatchChildEventTypes(), childEventIssueKeyPattern, access.VisibilityArgument(viewer))
	childProject := `substring(e.payload->>'` + contracts.DispatchChildKeyField + `' from $` + strconv.Itoa(len(arguments)-1) + `::text)`
	return `(case when e.type = any($` + strconv.Itoa(len(arguments)-2) + `::text[]) and not coalesce(` +
		access.ProjectClause(childProject, "$"+strconv.Itoa(len(arguments))) + `, false) then '` + contracts.DispatchWithheldEvent + `' else e.type end)`, arguments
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
	if len(options.Ids) > 0 {
		exclude, arguments := options.excludeTypesCondition(ctx, ownerValue, options.Ids)
		return `
			where ` + predicate + ` and e.id = any($2)` + exclude + `
			order by e.seq asc
		`, arguments, nil
	}
	if options.Descending {
		if options.HasBefore {
			exclude, arguments := options.excludeTypesCondition(ctx, ownerValue, options.Before, options.Limit)
			return `
				where ` + predicate + ` and e.seq < $2` + exclude + `
				order by e.seq desc limit $3
			`, arguments, nil
		}
		exclude, arguments := options.excludeTypesCondition(ctx, ownerValue, options.Limit)
		return `
			where ` + predicate + exclude + `
			order by e.seq desc limit $2
		`, arguments, nil
	}
	exclude, arguments := options.excludeTypesCondition(ctx, ownerValue, options.After, options.Limit)
	return `
		where ` + predicate + ` and e.seq > $2` + exclude + `
		order by e.seq asc limit $3
	`, arguments, nil
}

func (s *Server) ReadEvents(ctx context.Context, who model.Actor, owner Owner, options EventListOptions) ([]model.Event, error) {
	page, arguments, err := EventPage(ctx, owner, options)
	if err != nil {
		return nil, err
	}
	arguments = append(arguments, refs.VisibilityArg(who))
	return AnswerEvents(s.readEventPage(ctx, who, scopedEventRows, eventScopedSelect.at(len(arguments))+page, arguments...))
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

// EventLogProjectSQL is the key under which the index events_log_project holds the event e, word for word as its migration writes
// it: the project that decides who reads e, or the empty text where the row does not hold that project for good. An event that
// EventLogSightSQL passes has the empty key or that of a project that its reader sees.
const EventLogProjectSQL = `coalesce(case
	when e.type in ('` + model.PriorityUpdatedEventType + `', '` + model.UserAgentStateUpdatedEventType + `') then null
	when e.type in ('` + model.StepRecordedEventType + `', '` + model.PlanRecordedEventType + `') then split_part(coalesce(e.issue_key, e.payload->>'issue'), '-', 1)
	else coalesce(e.project_key, split_part(e.issue_key, '-', 1)) end, '')`

// EventsPastHiddenSQL is a statement for ReadEventLog: the events after $1 through $2 that condition passes, at most $3 of them, the
// oldest or, descending, the newest. condition holds EventLogSightSQL, and prefix the query record_visibility of its reader. The
// statement reads windows of ids. Each starts at the next event that the reader may see, which the index events_log_project finds by
// one probe for each project they see, so of a run of hidden events it reads only those with the empty key of EventLogProjectSQL. A
// window grows while the reader's events lie close together, since the probes then cost more than the rows between them. While the
// index is not valid, a window starts where the last one ended. PostgreSQL plans this statement about three times as long as that of
// EventsAfterIDSQL, so it is for a page that the first ids do not fill.
func EventsPastHiddenSQL(prefix, condition string, descending bool) string {
	start, end := `$1::bigint`, `$2::bigint`
	beyond, before, from, through, step, order, nearest := `>`, `<`, `>=`, `<=`, `+`, ``, `min`
	if descending {
		start, end = `$2::bigint + 1`, `($1::bigint + 1)`
		beyond, before, from, through, step, order, nearest = `<`, `>`, `<=`, `>=`, `-`, ` desc`, `max`
	}
	const sees = `(select arg from record_visibility)->'sees'`
	next := func(project, last, condition string) string {
		return `(select e.id from events e
			where (` + EventLogProjectSQL + `, e.id) ` + beyond + ` (` + project + `, w.last)
			  and (` + EventLogProjectSQL + `, e.id) ` + through + ` (` + project + `, ` + last + `)` + condition + `
			order by ` + EventLogProjectSQL + order + `, e.id` + order + ` limit 1)`
	}
	return strings.Replace(prefix, `with `, `with recursive `, 1) + `, walked (last, width, need, ids) as (
		select ` + start + `, greatest($3::int, 64)::bigint, $3::int, '{}'::bigint[]
		union all
		select next.start ` + step + ` (w.width - 1),
			case when abs(next.start - w.last) > 16 * (1 + jsonb_array_length(` + sees + `)) then greatest(w.width / 4, 64) else least(w.width * 2, 8192) end,
			w.need - cardinality(found.ids), found.ids
		from walked w
		cross join lateral (
			select case when (select indisvalid from pg_index where indexrelid = to_regclass('public.events_log_project')) then (
				select coalesce(` + next(`''`, `coalesce(seen.id, `+end+`)`, condition) + `, seen.id)
				from (select ` + nearest + `(one.id) as id from jsonb_array_elements_text(` + sees + `) seen (project)
					cross join lateral ` + next(`seen.project`, end, ``) + ` one) seen)
			else w.last ` + step + ` 1 end as start offset 0
		) next
		cross join lateral (select array(
			select e.id from events e
			where e.id ` + from + ` next.start and e.id ` + before + ` next.start ` + step + ` w.width and e.id ` + through + ` ` + end + condition + `
			order by e.id` + order + ` limit w.need
		) as ids offset 0) found
		where w.need > 0 and w.last ` + before + ` ` + end + ` and next.start is not null
	) ` + EventLogSelect + `
		where e.id = any(array(select unnest(ids) from walked))
		order by e.id` + order + `
	`
}

func (s *Server) readEventsAfterIDOnLog(ctx context.Context, who model.Actor, after int64, afterAt time.Time, through int64, limit int) ([]model.Event, error) {
	return s.ReadEventLog(ctx, who, EventsAfterIDSQL(NoRecordVisibility, `
		  and ($1 = 0 or exists (select 1 from events c where c.id = $1 and c.created_at = $4))`),
		after, through, limit, afterAt)
}

func (s *Server) ReadEventRows(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
	return s.readEventPage(ctx, who, plainEventRows, query, arguments...)
}

// ReadEventLog is ReadEventRows for a statement that selects EventLogSelect. The access that chose
// the page's recorded plans also decides what their reader sees of them.
func (s *Server) ReadEventLog(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
	return s.readEventPage(ctx, who, eventLogRows, query, arguments...)
}

type eventRows int

const (
	plainEventRows eventRows = iota
	scopedEventRows
	eventLogRows
)

func (s *Server) readEventPage(ctx context.Context, who model.Actor, kind eventRows, query string, arguments ...any) ([]model.Event, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, query, arguments...)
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
	for rows.Next() {
		event = model.Event{}
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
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
				return nil, err
			}
			planViewer = &viewer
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
	if err := s.attachAskEventFields(ctx, who, events); err != nil {
		return nil, err
	}
	if err := s.attachPostMarks(ctx, events); err != nil {
		return nil, err
	}
	if err := s.filterEventThreadLogins(ctx, events); err != nil {
		return nil, err
	}
	if viewer, held := ViewerFrom(ctx); held {
		if planViewer == nil {
			planViewer = &viewer
		}
		if err := s.projectEventPage(ctx, events, viewer, *planViewer); err != nil {
			return nil, err
		}
	}
	if route, mounted := MountedRoute(ctx); mounted && route.Version == ApiV1 {
		if err := dropIssueEligibility(events); err != nil {
			return nil, err
		}
	}
	return events, nil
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

func (s *Server) attachPostMarks(ctx context.Context, events []model.Event) error {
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
	marks, err := refs.ReadEventPostMarks(ctx, s.Deps.Store.Pool, ids)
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

func (s *Server) attachAskEventFields(ctx context.Context, who model.Actor, events []model.Event) error {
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
	if err := s.AskReads().Describe(ctx, who, described); err != nil {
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
	if err := s.attachAskDocumentArtifacts(ctx, stored); err != nil {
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

func (s *Server) attachAskDocumentArtifacts(ctx context.Context, stored []storedAskEvent) error {
	byAsk := map[string][]storedAskEvent{}
	for _, one := range stored {
		if one.ask.Anchor != nil || one.ask.Approval != nil {
			byAsk[one.ask.ID] = append(byAsk[one.ask.ID], one)
		}
	}
	if len(byAsk) == 0 {
		return nil
	}
	named, err := asks.NamedDocumentsUnchecked(ctx, s.Deps.Store.Pool, slices.Collect(maps.Keys(byAsk)))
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

func parseEventExcludeTypes(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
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
