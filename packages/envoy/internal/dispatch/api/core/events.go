package core

import (
	"context"

	"encoding/json"

	"fmt"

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

// WorkflowRecordVisibilitySQL begins a statement that holds each workflow record to the access of
// the credential at parameter (access.CredentialArgument), by WorkflowRecordVisibleSQL.
func WorkflowRecordVisibilitySQL(parameter string) string {
	return `with record_visibility as materialized (select ` + access.ResolveArgumentSQL(parameter) + ` as arg) `
}

const workflowRecordTypesSQL = `('` + model.StepRecordedEventType + `', '` + model.PlanRecordedEventType + `')`

// WorkflowRecordVisibleSQL passes an event e that is no workflow record, and a record whose issue is
// in a project that the access of WorkflowRecordVisibilitySQL sees.
var WorkflowRecordVisibleSQL = `(e.type not in ` + workflowRecordTypesSQL + ` or ` +
	access.IssueProjectClause(`coalesce(e.issue_key, e.payload->>'issue')`, `(select arg from record_visibility)`) + `)`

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

func (options EventListOptions) excludeTypesCondition(arguments ...any) (string, []any) {
	if len(options.ExcludeTypes) == 0 {
		return "", arguments
	}
	arguments = append(arguments, options.ExcludeTypes)
	return fmt.Sprintf(" and not (e.type = any($%d))", len(arguments)), arguments
}

var childEventIssueKeyPattern = "^(" + strings.TrimSuffix(strings.TrimPrefix(contracts.ProjectKeyPattern, "^"), "$") + ")-[0-9]+$"

func ChildEventVisibility(ctx context.Context, arguments []any) (string, []any) {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return "", arguments
	}
	arguments = append(arguments, contracts.DispatchChildEventTypes(), childEventIssueKeyPattern, access.VisibilityArgument(viewer))
	childProject := `substring(e.payload->>'` + contracts.DispatchChildKeyField + `' from $` + strconv.Itoa(len(arguments)-1) + `::text)`
	return ` and (not (e.type = any($` + strconv.Itoa(len(arguments)-2) + `::text[])) or ` +
		access.ProjectClause(childProject, "$"+strconv.Itoa(len(arguments))) + `)`, arguments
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
	conditions := func(arguments ...any) (string, []any) {
		exclude, arguments := options.excludeTypesCondition(arguments...)
		if owner.IssueKey == nil {
			return exclude, arguments
		}
		visible, arguments := ChildEventVisibility(ctx, arguments)
		return exclude + visible, arguments
	}
	if len(options.Ids) > 0 {
		exclude, arguments := conditions(ownerValue, options.Ids)
		return `
			where ` + predicate + ` and e.id = any($2)` + exclude + `
			order by e.seq asc
		`, arguments, nil
	}
	if options.Descending {
		if options.HasBefore {
			exclude, arguments := conditions(ownerValue, options.Before, options.Limit)
			return `
				where ` + predicate + ` and e.seq < $2` + exclude + `
				order by e.seq desc limit $3
			`, arguments, nil
		}
		exclude, arguments := conditions(ownerValue, options.Limit)
		return `
			where ` + predicate + exclude + `
			order by e.seq desc limit $2
		`, arguments, nil
	}
	exclude, arguments := conditions(ownerValue, options.After, options.Limit)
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
	events, planViewer, err := s.scanEventPage(ctx, kind, query, arguments...)
	if err != nil {
		return nil, err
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
	if route, mounted := mountedRoute(ctx); mounted && route.Version == ApiV1 {
		if err := dropIssueEligibility(events); err != nil {
			return nil, err
		}
	}
	return events, nil
}

func (s *Server) scanEventPage(ctx context.Context, kind eventRows, query string, arguments ...any) (events []model.Event, planViewer *model.Viewer, err error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, query, arguments...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	events = []model.Event{}
	actors := [][]byte{}
	var event model.Event
	var actor, payload []byte
	var scope, askScope *string
	var quotesAsk bool
	var planAccess []byte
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
			return nil, nil, err
		}
		event.Payload = json.RawMessage(payload)
		if _, ofPost := eventSourceKinds[event.Type]; kind == scopedEventRows && ofPost {
			event.Scope = model.ScopeNamed(scope)
		}
		if quotesAsk {
			event.QuotedAskScope = model.ScopeNamed(askScope)
		}
		if planViewer, err = access.StatementViewer(planViewer, planAccess); err != nil {
			return nil, nil, err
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

type decodedAskEventPayload struct {
	event   *model.Event
	payload map[string]any
}

func (s *Server) attachAskEventFields(ctx context.Context, who model.Actor, events []model.Event) error {
	shells := []asks.Ask{}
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
		shells = append(shells, shell)
		payloads = append(payloads, decodedAskEventPayload{event: &events[index], payload: payload})
	}
	pointers := make([]*asks.Ask, len(shells))
	for index := range shells {
		pointers[index] = &shells[index]
	}
	if err := s.AskReads().Describe(ctx, who, pointers); err != nil {
		return err
	}
	for index := range payloads {
		payloads[index].payload["opened_event_id"] = *shells[index].OpenedEventID
		if count := shells[index].ReferencedByCount; count != nil {
			payloads[index].payload[model.ReferencedByCountKey] = *count
		}
		attachAskEventPartIDs(payloads[index].payload, shells[index])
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

func askEventShell(askID string, raw json.RawMessage) (asks.Ask, error) {
	var shell struct {
		Options []model.AskOption `json:"options"`
		Answer  *model.AskAnswer  `json:"answer"`
	}
	if err := json.Unmarshal(raw, &shell); err != nil {
		return asks.Ask{}, fmt.Errorf("decode the options and answer of ask %s: %w", askID, err)
	}
	return asks.Ask{ID: askID, Options: shell.Options, Answer: shell.Answer}, nil
}

func attachAskEventPartIDs(payload map[string]any, ask asks.Ask) {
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

func (s *Server) attachAskDocumentArtifacts(ctx context.Context, eventPayloads []decodedAskEventPayload) error {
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
	named, err := asks.NamedDocumentsUnchecked(ctx, s.Deps.Store.Pool, askIDs)
	if err != nil {
		return err
	}
	for askID, asks := range payloads {
		for _, ask := range asks {
			delete(ask.payload, "anchor_artifact")
			delete(ask.payload, "approval_artifact")
			if anchor := named[askID].Anchor; anchor != nil {
				ask.payload["anchor_artifact"] = *anchor
			}
			if request := named[askID].Request; request != nil {
				ask.payload["approval_artifact"] = *request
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
		if _, known := slices.BinarySearch(contracts.DispatchEventTypes, kind); !known {
			return nil, Errorf(apicode.InvalidQuery, "exclude_types must be event types Dispatch writes: %q is not one", kind)
		}
		kinds[index] = kind
	}
	slices.Sort(kinds)
	return slices.Compact(kinds), nil
}
