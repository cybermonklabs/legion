package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// publishTestEventInput is the body of POST /api/v1/events/_test/publish and of POST
// /api/v2/_test/events/publish: the event's type, the issue or the project that owns it (neither
// for an event the broker appends with no owner, publishedPayloads), its payload, and, for a bearer
// that proves no session of its own, the session that writes it (recordedActor).
type publishTestEventInput struct {
	Type    string          `json:"type" required:"true"`
	Issue   *string         `json:"issue"`
	Project *string         `json:"project"`
	Payload json.RawMessage `json:"payload" required:"true"`
	Actor   *model.Actor    `json:"actor"`
}

// publishTestEventAnswer is the hook's answer: the event it appended, by its id, its sequence on
// its owner (0 for an event with no owner) and its type.
type publishTestEventAnswer struct {
	ID   int64  `json:"id"`
	Seq  int    `json:"seq"`
	Type string `json:"type"`
}

// publishedOwners is which owners the hook takes for an event of one type: those the server's own
// writers of the type append it on.
type publishedOwners int

const (
	// unruledOwner is the zero value, so an entry that names no owners is refused rather than taken
	// as one owner kind.
	unruledOwner publishedOwners = iota
	issueOnlyOwner
	projectOnlyOwner
	issueOrProjectOwner
	// noOwner is a type the broker files under a key it reads from the payload
	// (events.EventOwnerKey).
	noOwner
	// issueOrNoOwner is a message event: its writers append it on the message's issue, or with no
	// owner for a message on no issue (messageEvent).
	issueOrNoOwner
)

// The broker requires Go payload types where it reads owner keys or ask identities itself;
// the remaining payloads stay JSON objects so their readers see the values the hook received.
type publishedPayload struct {
	owners publishedOwners
	decode func(payload json.RawMessage) (any, error)
}

// Owner kinds follow the append sites, not the project a payload's document belongs to:
// ownerForArtifact and documentAskEvent select IssueKey or ArtifactID, never ProjectKey.
var publishedPayloads = map[string]publishedPayload{
	"architecture.sync_failed":                  {owners: projectOnlyOwner},
	"architecture.synced":                       {owners: projectOnlyOwner},
	"artifact.approved":                         {owners: issueOnlyOwner},
	"artifact.changes_requested":                {owners: issueOnlyOwner},
	"artifact.created":                          {owners: issueOnlyOwner},
	"artifact.human_edited":                     {owners: issueOnlyOwner},
	"artifact.removed":                          {owners: issueOnlyOwner},
	"artifact.renamed":                          {owners: issueOnlyOwner},
	"artifact.restored":                         {owners: issueOnlyOwner},
	"artifact.version":                          {owners: issueOnlyOwner},
	"ask.anchor_refreshed":                      {owners: issueOnlyOwner},
	"ask.answered":                              {owners: issueOnlyOwner},
	"ask.asked_of":                              {owners: issueOnlyOwner},
	"ask.edited":                                {owners: issueOnlyOwner},
	"ask.follower_added":                        {owners: issueOnlyOwner},
	"ask.follower_removed":                      {owners: issueOnlyOwner},
	"ask.handed_back":                           {owners: issueOnlyOwner},
	"ask.opened":                                {owners: issueOnlyOwner, decode: decodeEventPayload[model.AskEventPayload]},
	"ask.resolved":                              {owners: issueOnlyOwner},
	"ask.rewrite_failed":                        {owners: issueOnlyOwner},
	"ask.rewriting":                             {owners: issueOnlyOwner},
	"block.invalid":                             {owners: issueOnlyOwner},
	"block.repaired":                            {owners: issueOnlyOwner},
	"child.added":                               {owners: issueOnlyOwner},
	"child.removed":                             {owners: issueOnlyOwner},
	"child.status":                              {owners: issueOnlyOwner},
	"comment.anchor_refreshed":                  {owners: issueOnlyOwner},
	"comment.answered":                          {owners: issueOnlyOwner},
	"comment.created":                           {owners: issueOnlyOwner},
	"comment.deleted":                           {owners: issueOnlyOwner},
	"comment.delivery":                          {owners: issueOnlyOwner},
	"comment.edited":                            {owners: issueOnlyOwner},
	"comment.reopened":                          {owners: issueOnlyOwner},
	"comment.resolved":                          {owners: issueOnlyOwner},
	"decision.kept":                             {owners: issueOnlyOwner},
	"deploy.recorded":                           {owners: issueOnlyOwner},
	"document.retired":                          {owners: issueOnlyOwner},
	"handoff.recorded":                          {owners: issueOnlyOwner},
	"issue.claimed":                             {owners: issueOnlyOwner},
	"issue.closed":                              {owners: issueOnlyOwner},
	"issue.created":                             {owners: issueOnlyOwner},
	"issue.deployed":                            {owners: issueOnlyOwner},
	"issue.pull_request_attribution_changed":    {owners: issueOnlyOwner},
	"issue.pull_request_closed":                 {owners: issueOnlyOwner},
	"issue.released":                            {owners: issueOnlyOwner},
	"issue.role_holders_changed":                {owners: issueOnlyOwner},
	"issue.updated":                             {owners: issueOnlyOwner},
	"message.accepted":                          {owners: issueOrNoOwner, decode: decodeEventPayload[model.MessageAcceptedEventPayload]},
	"message.answered":                          {owners: issueOrNoOwner, decode: decodeEventPayload[model.MessageEventPayload]},
	"message.created":                           {owners: issueOrNoOwner, decode: decodeEventPayload[model.MessageEventPayload]},
	"message.deleted":                           {owners: issueOrNoOwner, decode: decodeEventPayload[model.MessageEventPayload]},
	"message.delivery":                          {owners: issueOrNoOwner, decode: decodeEventPayload[model.MessageDeliveryEventPayload]},
	"message.edited":                            {owners: issueOrNoOwner, decode: decodeEventPayload[model.MessageEventPayload]},
	"message.withdrawn":                         {owners: issueOrNoOwner, decode: decodeEventPayload[model.MessageWithdrawnEventPayload]},
	"priority.updated":                          {owners: noOwner, decode: decodeEventPayload[model.PriorityEventPayload]},
	"project.access_changed":                    {owners: projectOnlyOwner},
	"project.controller_changed":                {owners: projectOnlyOwner},
	"project.created":                           {owners: projectOnlyOwner},
	"project.updated":                           {owners: projectOnlyOwner},
	"references.published":                      {owners: noOwner, decode: decodeEventPayload[model.ReferencesPublishedEventPayload]},
	"result.recorded":                           {owners: issueOnlyOwner},
	"result.retracted":                          {owners: issueOnlyOwner},
	"role.undelivered":                          {owners: issueOrProjectOwner},
	"settings.architecture_source.updated":      {owners: projectOnlyOwner},
	"settings.project_default_assignee.updated": {owners: projectOnlyOwner},
	"settings.repo_project.updated":             {owners: projectOnlyOwner},
	"settings.spec_source.updated":              {owners: projectOnlyOwner},
	"subscription.remove_requested":             {owners: issueOnlyOwner},
	"subscription.removed":                      {owners: issueOnlyOwner},
	"suggestion.accepted":                       {owners: issueOnlyOwner},
	"suggestion.rejected":                       {owners: issueOnlyOwner},
	"thread.follower_added":                     {owners: issueOnlyOwner},
	"thread.follower_removed":                   {owners: issueOnlyOwner},
	"user_agent_state.updated":                  {owners: noOwner, decode: decodeEventPayload[model.UserAgentStateEventPayload]},
	"user_state.updated":                        {owners: projectOnlyOwner},
	"user_thread_state.updated":                 {owners: projectOnlyOwner},
}

// decodeEventPayload reads payload into T, refusing a member T does not declare, so the Go type
// the broker appends carries the whole payload its contract read.
func decodeEventPayload[T any](payload json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var value T
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

// eventPayloadSchemaID is the id the hook compiles contracts.DispatchEventPayloadsSchemaJSON under.
const eventPayloadSchemaID = "urn:dispatch:event-payloads"

// eventPayloadSchemas is the payload contract of each type of contracts.DispatchEventTypes, by type:
// the $defs entry of that type in contracts.DispatchEventPayloadsSchemaJSON, which
// packages/contracts renders from EVENT_PAYLOAD_CONTRACTS (gen-go-event-payloads.ts). It is
// compiled once, by the first call of the hook, so a process with no test hooks never compiles it.
var eventPayloadSchemas = sync.OnceValues(func() (map[string]*jsonschema.Schema, error) {
	document, err := jsonschema.UnmarshalJSON(strings.NewReader(contracts.DispatchEventPayloadsSchemaJSON))
	if err != nil {
		return nil, fmt.Errorf("the event payload schema is not JSON: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(eventPayloadSchemaID, document); err != nil {
		return nil, fmt.Errorf("the event payload schema: %w", err)
	}
	schemas := make(map[string]*jsonschema.Schema, len(contracts.DispatchEventTypes))
	for _, eventType := range contracts.DispatchEventTypes {
		schema, err := compiler.Compile(eventPayloadSchemaID + "#/$defs/" + eventType)
		if err != nil {
			return nil, fmt.Errorf("the payload contract of %s does not compile: %w", eventType, err)
		}
		schemas[eventType] = schema
	}
	return schemas, nil
})

// payloadSchemaPrinter writes a refusal of the payload schema in English.
var payloadSchemaPrinter = message.NewPrinter(language.English)

// payloadRefusal is the EVENT_PAYLOAD_INPUT of a payload that eventType's contract does not read.
// It names the first place the contract refuses, as a JSON pointer into the request's body
// (/payload/...), and what the contract holds there: the refused leaves are sorted by place, since
// the validator reaches an object's members in no fixed order, and of two at one place the
// validator's first is named.
func payloadRefusal(eventType string, refused *jsonschema.ValidationError) error {
	leaves := payloadRefusalLeaves(refused)
	slices.SortStableFunc(leaves, func(a, b *jsonschema.ValidationError) int {
		return slices.Compare(a.InstanceLocation, b.InstanceLocation)
	})
	first := leaves[0]
	var at strings.Builder
	at.WriteString("/payload")
	for _, token := range first.InstanceLocation {
		at.WriteString("/" + pointerToken.Replace(token))
	}
	return errorf(apicode.EventPayloadInput, "payload is no %s payload at %s: %s",
		eventType, at.String(), first.ErrorKind.LocalizedString(payloadSchemaPrinter))
}

// payloadRefusalLeaves is each refusal of refused that has no cause of its own.
func payloadRefusalLeaves(refused *jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(refused.Causes) == 0 {
		return []*jsonschema.ValidationError{refused}
	}
	var leaves []*jsonschema.ValidationError
	for _, cause := range refused.Causes {
		leaves = append(leaves, payloadRefusalLeaves(cause)...)
	}
	return leaves
}

// lockPublishedOwner takes the owner lock of the issue or the project input names and reads its row
// under it, as every writer of an owner does before it appends (store.LockOwnerAndRead): an issue
// or a project no row holds is 404 ISSUE_NOT_FOUND or PROJECT_NOT_FOUND. An event with no owner
// takes no lock, as the broker takes none for it.
func (s *server) lockPublishedOwner(ctx context.Context, tx pgx.Tx, input publishTestEventInput) error {
	switch {
	case input.Issue != nil:
		if _, err := s.lockIssue(ctx, tx, *input.Issue); errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.IssueNotFound, "no issue %s", *input.Issue)
		} else if err != nil {
			return err
		}
	case input.Project != nil:
		err := store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(*input.Project),
			`select true from projects where key = $1`, []any{*input.Project}, new(bool))
		if errors.Is(err, pgx.ErrNoRows) {
			return errProjectNotFound()
		}
		return err
	}
	return nil
}

// publishedAskID is the ask an event of an ask-state type (askEventKinds) names by its payload's
// id, or the refusal of an id that no read of the event could show: every read of such an event
// reads the ask that id names (attachAskEventFields), through a uuid column (refs'
// askPartRowsStatement), and a read that fails stops the live feed's relay at that event. So the
// id is a uuid, in the canonical spelling the server writes one in.
func publishedAskID(eventType string, payload json.RawMessage) (string, error) {
	var named struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(payload, &named); err != nil {
		return "", errorf(apicode.EventPayloadInput, "payload is no %s payload: %v", eventType, err)
	}
	if parsed, err := uuid.Parse(named.ID); err != nil || parsed.String() != named.ID {
		return "", errorf(apicode.EventPayloadInput,
			"payload is no %s payload at /payload/id: %q is no ask id, which is a uuid in its canonical spelling", eventType, named.ID)
	}
	return named.ID, nil
}

// requireOpenedAsk refuses an ask event other than ask.opened whose ask the log holds no first
// event of: every read of an ask event names the ask's first event (attachAskEventFields,
// applyOpenedEventIDs, events.OpenedEventIDs) and fails where there is none, which stops the live
// feed's relay at that event and holds back every event after it. An ask.opened is its own ask's
// first event (events.Broker.QueueAppend), so it may name an ask no row holds, as the measure's
// Inbox line publishes one.
func requireOpenedAsk(ctx context.Context, tx pgx.Tx, eventType, askID string) error {
	opened, err := events.OpenedEventIDs(ctx, tx, []string{askID})
	if err != nil {
		return err
	}
	if _, held := opened[askID]; !held {
		return errorf(apicode.EventPayloadInput,
			"payload names ask %s, which no ask.opened event opens: publish its ask.opened before a %s of it", askID, eventType)
	}
	return nil
}

// publishTestEvent is POST /api/v1/events/_test/publish and POST /api/v2/_test/events/publish,
// {type, issue?, project?, payload, actor?}: it appends one event of type, any type of
// contracts.DispatchEventTypes, on the issue or the project the body names (neither for an event
// the broker appends with no owner), with payload, through the server's own event write
// (s.appendEvent, then s.publish once it commits), so the event log and the live feed carry it as
// they carry any event of that type, and answers {id, seq, type}. It changes no row but the event,
// its owner's bookkeeping that the broker's insert writes, and the display trees s.publish stores
// for its texts. So a browser test makes an event of a type no single write of the harness makes.
//
// It refuses a type outside the list or one with no owner rule (400 EVENT_TYPE_INPUT), two owners,
// an owner the type's writers never append it on (any owner of a type with none, a project of a
// message event), no owner on a type that always takes one, or an ownerless payload the broker's
// rule files under no key, a message not addressed to a session among them (400
// EVENT_OWNER_INPUT, with the broker's reason, events.EventOwnerKey), a payload its type's
// contract does not read (400 EVENT_PAYLOAD_INPUT, naming the first place it fails), an ask event
// whose id is no uuid, or, but for ask.opened, names an ask no event of the log opens (400
// EVENT_PAYLOAD_INPUT: publishedAskID, requireOpenedAsk), and an issue or a project no row holds
// (404 ISSUE_NOT_FOUND, PROJECT_NOT_FOUND). The event is the caller's, or the
// session the body's actor names for a bearer that proves none (recordedActor), as e2e/api.ts sends
// an agent's call. It writes once, on the process the call reached: each process's event stream
// relay reads the event out of the shared log and carries it to its own sockets. Test-only: mounted
// only under Deps.TestHooksEnabled.
func (s *server) publishTestEvent(w http.ResponseWriter, r *http.Request) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input publishTestEventInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// contracts.DispatchEventTypes is sorted, which a binary search needs.
	if _, known := slices.BinarySearch(contracts.DispatchEventTypes, input.Type); !known {
		writeError(w, r, apicode.EventTypeInput,
			fmt.Sprintf("type must be an event type Dispatch writes (DISPATCH_EVENT_TYPES): %q is not one", input.Type))
		return
	}
	rule, ruled := publishedPayloads[input.Type]
	if !ruled || rule.owners == unruledOwner {
		writeError(w, r, apicode.EventTypeInput,
			fmt.Sprintf("%s has no owner rule in the test hook (publishedPayloads)", input.Type))
		return
	}
	switch {
	case input.Issue != nil && input.Project != nil:
		writeError(w, r, apicode.EventOwnerInput, "an event has one owner: name its issue or its project, not both")
		return
	case rule.owners == noOwner && (input.Issue != nil || input.Project != nil):
		writeError(w, r, apicode.EventOwnerInput,
			fmt.Sprintf("%s is appended with no owner: name neither an issue nor a project", input.Type))
		return
	case rule.owners == issueOrNoOwner && input.Project != nil:
		writeError(w, r, apicode.EventOwnerInput,
			fmt.Sprintf("%s takes an issue or no owner: name an issue or neither, not a project", input.Type))
		return
	case rule.owners == issueOnlyOwner && input.Project != nil:
		writeError(w, r, apicode.EventOwnerInput,
			fmt.Sprintf("%s takes an issue, not a project", input.Type))
		return
	case rule.owners == projectOnlyOwner && input.Issue != nil:
		writeError(w, r, apicode.EventOwnerInput,
			fmt.Sprintf("%s takes a project, not an issue", input.Type))
		return
	case rule.owners != noOwner && rule.owners != issueOrNoOwner && input.Issue == nil && input.Project == nil:
		writeError(w, r, apicode.EventOwnerInput,
			fmt.Sprintf("%s is appended on its owner: name its issue or its project", input.Type))
		return
	}
	schemas, err := eventPayloadSchemas()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The body decoded, so the payload is one JSON value, or absent, which the contract reads as
	// null.
	var given any
	if len(input.Payload) > 0 {
		if given, err = jsonschema.UnmarshalJSON(bytes.NewReader(input.Payload)); err != nil {
			writeError(w, r, apicode.EventPayloadInput, fmt.Sprintf("payload is no JSON value: %v", err))
			return
		}
	}
	var refused *jsonschema.ValidationError
	if err := schemas[input.Type].Validate(given); errors.As(err, &refused) {
		s.writeHandlerError(w, r, payloadRefusal(input.Type, refused))
		return
	} else if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// UnmarshalJSON keeps each number as it was written (json.Number), so the object is appended
	// with the very values it was given.
	payload := given
	if rule.decode != nil {
		if payload, err = rule.decode(input.Payload); err != nil {
			writeError(w, r, apicode.EventPayloadInput,
				fmt.Sprintf("payload is no %s payload the server writes: %v", input.Type, err))
			return
		}
	}
	var askID string
	if askEventKinds[input.Type] {
		if askID, err = publishedAskID(input.Type, input.Payload); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	actor, err := recordedActor(r, caller, human, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	event := model.Event{
		IssueKey: input.Issue, ProjectKey: input.Project, Type: input.Type, Actor: actor, Payload: payload,
	}
	// The broker's own rule of what owns an event (events.EventOwnerKey), asked before any
	// transaction opens: an ownerless payload that names no session, priority or artifact to
	// file it under is an owner the event cannot take.
	if _, err := events.EventOwnerKey(event); err != nil {
		writeError(w, r, apicode.EventOwnerInput,
			fmt.Sprintf("%s names no owner the server can file it under: %v", input.Type, err))
		return
	}

	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := s.lockPublishedOwner(ctx, tx, input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if askID != "" && input.Type != "ask.opened" {
		if err := requireOpenedAsk(ctx, tx, input.Type, askID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	event, err = s.appendEvent(ctx, tx, event)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, event)
	WriteJSON(w, http.StatusOK, publishTestEventAnswer{ID: event.ID, Seq: event.Seq, Type: event.Type})
}
