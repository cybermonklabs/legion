package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ListenerRecipientAuthorization answers whether actor may receive item.
type ListenerRecipientAuthorization func(context.Context, store.Queryer, model.Actor, contracts.Envelope) (bool, error)

// ListenerItemSummary answers the payload summary of item once its event reads as projected, and an
// empty one where item keeps its own.
type ListenerItemSummary func(item contracts.Envelope, event, projected model.Event) (string, error)

// ServeListenerSessionAccess answers listeners' session-use reports and recipient checks over
// service until the returned stop is called. An allowed item is projected for its receiver on
// requests, whose row policies decide what the receiver reads.
func ServeListenerSessionAccess(ctx context.Context, service *envoybus.SessionAccess, system, requests *store.Store, authorize ListenerRecipientAuthorization, summarize ListenerItemSummary, uses *SessionUseService) (func(), error) {
	if system == nil || system.Pool == nil || authorize == nil || summarize == nil {
		return nil, errors.New("listener session access requires the system store, recipient authorization and the item summary")
	}
	if requests == nil || requests.Pool == nil || !requests.Pool.IsRequest() {
		return nil, errors.New("listener session access requires the request store, which projects an item for its receiver")
	}
	s := &server{deps: Deps{Store: requests, System: system, SessionUses: uses}}
	return service.Serve(ctx, func(ctx context.Context, request envoybus.SessionAccessRequest) (envoybus.SessionAccessAnswer, error) {
		answer, err := listenerSessionAccess(ctx, system, authorize, request, uses)
		if err != nil || !answer.Allowed || request.Item == nil {
			return answer, err
		}
		if request.Credential == nil {
			required, err := access.RecipientAccessRequired(ctx, system.Pool)
			if err == nil && required {
				err = errNoRequestViewer
			}
			answer.SeesAll = err == nil && !required && !request.AtEdge
			return answer, err
		}
		viewer, err := s.viewerOf(ctx, listenerReceiver(request))
		if err != nil {
			return envoybus.SessionAccessAnswer{}, err
		}
		answer.SeesAll = access.SeesEveryRow(viewer) && !request.AtEdge
		projection, err := s.projectListenerItem(s.requestContext(withHeldViewer(ctx, viewer)), *request.Item, summarize)
		if err == nil && request.AtEdge && projection.omitInReplyTo {
			err = projection.leaveReplyParentToListener(*request.Item)
		}
		if err != nil {
			return envoybus.SessionAccessAnswer{}, err
		}
		answer.Payload, answer.PayloadSummary, answer.OmitInReplyTo = projection.payload, projection.summary, projection.omitInReplyTo
		return answer, nil
	})
}

func listenerReceiver(request envoybus.SessionAccessRequest) model.Actor {
	credential := request.Credential
	if credential == nil {
		return model.Actor{Kind: "session", ID: request.Session}
	}
	return access.RecipientActor(request.Session, credential.Person, credential.Projects, credential.Broker, credential.HeldTo)
}

type listenerItemProjection struct {
	payload, summary string
	omitInReplyTo    bool
}

// leaveReplyParentToListener takes the content out of a projection that changes item only by the reference to an earlier
// message, which the listener can take out by itself. An edge listener gets no content, so it would end the item otherwise.
func (projection *listenerItemProjection) leaveReplyParentToListener(item contracts.Envelope) error {
	if projection.payload == "" || projection.summary != "" {
		return nil
	}
	own, err := contracts.WithoutReplyParent(item.Payload)
	if err != nil {
		return fmt.Errorf("take the reply parent out of item %s: %w", item.EventID, err)
	}
	var left, projected any
	if err := errors.Join(json.Unmarshal([]byte(own), &left), json.Unmarshal([]byte(projection.payload), &projected)); err != nil {
		return fmt.Errorf("compare the projections of item %s: %w", item.EventID, err)
	}
	if reflect.DeepEqual(left, projected) {
		projection.payload = ""
	}
	return nil
}

func (s *server) projectListenerItem(ctx context.Context, item contracts.Envelope, summarize ListenerItemSummary) (listenerItemProjection, error) {
	viewer, err := s.currentViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return listenerItemProjection{}, err
	}
	var frame map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
		return listenerItemProjection{}, fmt.Errorf("decode the payload of item %s: %w", item.EventID, err)
	}
	encoded := json.RawMessage(item.Payload)
	_, targeted := frame["delivery"]
	if targeted {
		encoded = frame["event"]
	}
	var fields map[string]json.RawMessage
	var carried struct {
		model.Event
		Payload json.RawMessage `json:"payload"`
	}
	if err := errors.Join(json.Unmarshal(encoded, &fields), json.Unmarshal(encoded, &carried)); err != nil {
		return listenerItemProjection{}, fmt.Errorf("decode the event of item %s: %w", item.EventID, err)
	}
	if carried.Type == "" || carried.Payload == nil {
		return listenerItemProjection{}, fmt.Errorf("item %s carries no event to project", item.EventID)
	}
	event := carried.Event
	event.Payload = carried.Payload
	projected, err := s.eventForReceiver(ctx, viewer, event)
	if err != nil {
		return listenerItemProjection{}, err
	}
	projection := listenerItemProjection{}
	if item.InReplyTo != "" {
		names, err := eventInReplyTo(projected)
		if err != nil {
			return listenerItemProjection{}, fmt.Errorf("read what item %s replies to: %w", item.EventID, err)
		}
		// A listener that projected the item first already took the id out of its payload, so the payload that came
		// with the item cannot say what its envelope names.
		projection.omitInReplyTo = names != item.InReplyTo
	}
	changed := false
	for name, values := range map[string][2]any{
		"issue_key": {event.IssueKey, projected.IssueKey},
		"project":   {event.Project, projected.Project},
		"actor":     {event.Actor, projected.Actor},
		"payload":   {event.Payload, projected.Payload},
	} {
		compared := values
		if name == "payload" {
			before, err := listenerPayloadWithoutRoutingFacts(values[0])
			if err != nil {
				return listenerItemProjection{}, err
			}
			after, err := listenerPayloadWithoutRoutingFacts(values[1])
			if err != nil {
				return listenerItemProjection{}, err
			}
			compared = [2]any{before, after}
		}
		after, same, err := encodeUnlessSame(compared[0], compared[1])
		if err != nil {
			return listenerItemProjection{}, fmt.Errorf("encode the %s of item %s: %w", name, item.EventID, err)
		}
		if !same {
			if name == "payload" {
				if after, err = json.Marshal(values[1]); err != nil {
					return listenerItemProjection{}, fmt.Errorf("encode the %s of item %s: %w", name, item.EventID, err)
				}
			}
			fields[name], changed = after, true
		}
	}
	if !changed {
		return projection, nil
	}
	if projection.summary, err = summarize(item, event, projected); err != nil {
		return listenerItemProjection{}, fmt.Errorf("summarize item %s: %w", item.EventID, err)
	}
	if encoded, err = json.Marshal(fields); err != nil {
		return listenerItemProjection{}, err
	}
	if targeted {
		frame["event"] = encoded
		if encoded, err = json.Marshal(frame); err != nil {
			return listenerItemProjection{}, err
		}
	}
	projection.payload = string(encoded)
	return projection, nil
}

func listenerPayloadWithoutRoutingFacts(value any) (json.RawMessage, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		return body, nil
	}
	body, err = contracts.WithoutReferenceProjects(body)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return body, err
	}
	delete(fields, "result_sources")
	delete(fields, "event_projects")
	return json.Marshal(fields)
}

func eventInReplyTo(event model.Event) (string, error) {
	encoded, err := json.Marshal(event.Payload)
	if err != nil {
		return "", err
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return "", err
	}
	return contracts.DispatchInReplyTo(event.Type, fields), nil
}

func (s *server) eventForReceiver(ctx context.Context, viewer model.Viewer, event model.Event) (model.Event, error) {
	row := event
	record := slices.Contains(model.RecordEventTypes, event.Type)
	switch {
	case record:
		row.IssueKey, row.Project = nil, ""
	case event.Project == "" && event.IssueKey != nil:
		row.Project, _ = contracts.IssueProject(*event.IssueKey)
	}
	events := []model.Event{row}
	if err := s.filterEventThreadLogins(ctx, events); err != nil {
		return model.Event{}, err
	}
	if err := s.attachApprovalFollowers(ctx, events); err != nil {
		return model.Event{}, err
	}
	reader, err := s.newEventReader(ctx, viewer, len(events), func(index int) model.Event { return events[index] })
	if err != nil {
		return model.Event{}, err
	}
	if _, err := projectEventRelationships(&events[0], reader); err != nil {
		return model.Event{}, err
	}
	projected := events[0]
	if projected.Project == row.Project && (!record || reader.sees(event.Project)) {
		projected.IssueKey, projected.Project = event.IssueKey, event.Project
	}
	return projected, nil
}

func encodeUnlessSame(before, after any) (encoded json.RawMessage, same bool, err error) {
	var forms [2][]byte
	var values [2]any
	for index, value := range [...]any{before, after} {
		if forms[index], err = json.Marshal(value); err != nil {
			return nil, false, err
		}
	}
	if bytes.Equal(forms[0], forms[1]) {
		return nil, true, nil
	}
	for index, form := range forms {
		decoder := json.NewDecoder(bytes.NewReader(form))
		decoder.UseNumber()
		if err := decoder.Decode(&values[index]); err != nil {
			return nil, false, err
		}
	}
	return forms[1], reflect.DeepEqual(values[0], values[1]), nil
}

func listenerSessionAccess(ctx context.Context, system *store.Store, authorize ListenerRecipientAuthorization, request envoybus.SessionAccessRequest, uses *SessionUseService) (envoybus.SessionAccessAnswer, error) {
	ctx = store.WithSystemWork(ctx)
	credential := request.Credential
	if request.Item != nil {
		if request.Item.Source != "dispatch" {
			return envoybus.SessionAccessAnswer{}, errors.New("only a Dispatch item has recipient authorization")
		}
		allowed, err := authorize(ctx, system.Pool, listenerReceiver(request), *request.Item)
		return envoybus.SessionAccessAnswer{Allowed: allowed}, err
	}
	if credential == nil {
		return envoybus.SessionAccessAnswer{}, errors.New("a session-use report requires its authenticated credential")
	}
	if len(request.Session) > store.MaxSessionIDBytes {
		return envoybus.SessionAccessAnswer{Allowed: true, Settled: !request.AtEdge}, nil
	}
	if !request.AtEdge && credential.Broker && credential.SessionUse == nil {
		public := &server{deps: Deps{Store: system, System: system, SessionUses: uses}}
		if uses != nil {
			public.deps.PrivacyAnswer, public.deps.PrivacyHubAbsent = uses.PrivacyAnswer, uses.PrivacyHubAbsent
		}
		if !public.knownPublic(ctx, system.Pool) {
			return envoybus.SessionAccessAnswer{}, errorf(apicode.DatabaseUnavailable, "the listener credential has no exact session-use record; retry when its use can be recorded")
		}
	}
	original := ctx
	ctx, cancel := clock.Real().WithTimeout(ctx, serverTransactionBound)
	defer cancel()
	tx, err := system.Pool.Begin(ctx)
	if err != nil {
		return envoybus.SessionAccessAnswer{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var own int64
	if !request.AtEdge {
		brokerConfigured := uses != nil && uses.BrokerConfigured
		if credential.Broker {
			if credential.SessionUse != nil {
				if credential.SessionUse.Kind != oauthwire.UseRecord || credential.SessionUse.Session != request.Session {
					return envoybus.SessionAccessAnswer{}, errors.New("the listener credential has no exact original session-use evidence")
				}
				own, err = store.RecordProvenSessionUse(ctx, tx, *credential.SessionUse, brokerConfigured)
			}
		} else {
			projects := slices.Clone(credential.Projects)
			if projects == nil {
				projects = []string{}
			}
			own, err = store.RecordOwnSessionUse(ctx, tx, oauthwire.OwnSessionUse{
				Kind: oauthwire.OwnUseRecord, Session: request.Session, Person: new(model.CanonicalLogin(credential.Person)),
				Projects: &projects, TranscriptSources: json.RawMessage("null"),
			}, brokerConfigured)
		}
		if err != nil {
			return envoybus.SessionAccessAnswer{}, err
		}
	}
	settled, err := store.RecordSessionUse(ctx, tx, store.SessionUse{
		Session: request.Session, Person: model.CanonicalLogin(credential.Person),
		Project: credential.HeldTo, Projects: credential.Projects, Broker: credential.Broker, AtEdge: request.AtEdge,
	})
	if err != nil {
		return envoybus.SessionAccessAnswer{}, err
	}
	// A listener keeps a settled answer with the registration, and the listener in the cluster where the same credential
	// registers would then never send the report that proves the session.
	settled = settled && !request.AtEdge
	marked, err := sessionTuplesMarked(ctx, tx, request.Session)
	if err != nil {
		return envoybus.SessionAccessAnswer{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return envoybus.SessionAccessAnswer{}, err
	}
	cancel()
	ctx = original
	if own != 0 && uses != nil {
		if err := uses.Publish(ctx); err != nil {
			slog.Warn("dispatch: publish a committed listener session use", "session", request.Session, "error", err)
		}
	}
	if !marked {
		return envoybus.SessionAccessAnswer{Allowed: true, Settled: settled}, nil
	}
	if required, err := privacyanswer.Required(ctx, system.Pool); err == nil && !required {
		return envoybus.SessionAccessAnswer{Allowed: true}, nil
	}
	if err := settleSessionTuples(ctx, system, clock.Real(), request.Session); err != nil {
		slog.Warn("dispatch: a listener's report left its session's tuple keys unfinished, so a later report tries again",
			"session", request.Session, "error", err)
		return envoybus.SessionAccessAnswer{Allowed: true}, nil
	}
	return envoybus.SessionAccessAnswer{Allowed: true, Settled: settled}, nil
}
