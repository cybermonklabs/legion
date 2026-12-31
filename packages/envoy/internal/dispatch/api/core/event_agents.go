package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const subscriptionEventPrefix = "subscription."

var (
	agentEventPrefixes = []string{"comment.", "message.", subscriptionEventPrefix, "suggestion."}

	sessionIDMember = []byte(`"session_id"`)
)

// EventNamesAgents reports whether the payload of an event of kind can name an agent as the recipient
// of a post, as the agent whose subscription ends or as the holder of an issue's claim.
func EventNamesAgents(kind string) bool {
	return contracts.IsDispatchIssueEvent(kind) ||
		slices.ContainsFunc(agentEventPrefixes, func(prefix string) bool { return strings.HasPrefix(kind, prefix) })
}

type eventAgents struct {
	attempts   []attemptPlace
	subscriber string
	claims     map[string]*model.IssueClaim
}

func readEventAgents(kind string, payload json.RawMessage) (eventAgents, error) {
	var named eventAgents
	var err error
	switch {
	case !EventNamesAgents(kind), !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")):
	case contracts.IsDispatchIssueEvent(kind):
		var issue struct {
			Claim    *model.IssueClaim `json:"claim"`
			Previous *model.IssueClaim `json:"previous_claim"`
		}
		err = json.Unmarshal(payload, &issue)
		named.claims = map[string]*model.IssueClaim{"claim": issue.Claim, "previous_claim": issue.Previous}
	case strings.HasPrefix(kind, subscriptionEventPrefix):
		var ended struct {
			Session string `json:"session_id"`
		}
		err = json.Unmarshal(payload, &ended)
		named.subscriber = ended.Session
	case bytes.Contains(payload, sessionIDMember):
		named.attempts, err = eventAttempts(kind, payload)
	}
	if err != nil {
		return eventAgents{}, fmt.Errorf("read the agents that a %s event names: %w", kind, err)
	}
	return named, nil
}

func eventAttempts(kind string, payload json.RawMessage) ([]attemptPlace, error) {
	attempts, err := readAttempts(payload, true)
	if err != nil || !strings.HasPrefix(kind, "message.") {
		return attempts, err
	}
	var message struct {
		Target string `json:"target"`
	}
	if err := json.Unmarshal(payload, &message); err != nil {
		return nil, err
	}
	for index := range attempts {
		attempts[index].target = message.Target
	}
	return attempts, nil
}

// EventAgents reads the agents that the payload of an event of kind names. The sight that
// EventPayloadShown takes is asked for them.
func EventAgents(kind string, payload json.RawMessage) ([]string, error) {
	named, err := readEventAgents(kind, payload)
	agents := agentsOf(named.attempts)
	if named.subscriber != "" {
		agents = append(agents, named.subscriber)
	}
	for _, claim := range named.claims {
		agents = append(agents, claimAgents(claim)...)
	}
	return agents, err
}

// EventPayloadShown is the payload of an event of kind without what the reader of sight may not be
// told of the agents that it names, and the payload itself where that is nothing. viaService says
// that the deployment sends to a role by way of its own service, whose words a refused send has.
func EventPayloadShown(kind string, payload json.RawMessage, sight AgentSight, viaService bool) (json.RawMessage, error) {
	if sight.everyone {
		return payload, nil
	}
	named, err := readEventAgents(kind, payload)
	if err != nil {
		return nil, err
	}
	if len(named.attempts) != 0 {
		return attemptsShown(payload, named.attempts, sight, viaService), nil
	}
	shown := map[string]*model.IssueClaim{}
	for member, claim := range named.claims {
		if told := claimShownTo(claim, sight); told != claim {
			shown[member] = told
		}
	}
	withoutSubscriber := named.subscriber != "" && sight.Hides(named.subscriber)
	if len(shown) == 0 && !withoutSubscriber {
		return payload, nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(payload, &members); err != nil {
		return nil, err
	}
	if withoutSubscriber {
		delete(members, "session_id")
	}
	for member, claim := range shown {
		if members[member], err = json.Marshal(claim); err != nil {
			return nil, err
		}
	}
	return contracts.EncodeInStoredOrder(payload, members)
}

// EventAgentSight reads, with one question for all of events, what viewer may be told of the agents
// that they name.
func (s *Server) EventAgentSight(ctx context.Context, viewer model.Viewer, events iter.Seq[model.Event]) (AgentSight, error) {
	if access.SeesEveryRow(viewer) {
		return AgentSight{everyone: true}, nil
	}
	var agents []string
	for event := range events {
		payload, _ := event.Payload.(json.RawMessage)
		named, err := EventAgents(event.Type, payload)
		if err != nil {
			return AgentSight{}, fmt.Errorf("event %d: %w", event.ID, err)
		}
		agents = append(agents, named...)
	}
	slices.Sort(agents)
	return ReadAgentSight(asof.WithoutCut(ctx), s.Deps.Store.Pool, viewer, slices.Compact(agents))
}

const eventPageAgentsSelect = `select p.type, jsonb_build_object('target', p.payload->'target', 'session_id', p.payload->'session_id',
		'attempt', p.payload->'attempt', 'error', p.payload->'error', 'mentions', p.payload->'mentions', 'deliveries', p.payload->'deliveries',
		'claim', p.payload->'claim', 'previous_claim', p.payload->'previous_claim')
	from (select e.seq, e.type, e.payload from events e`

// EventPageAgents is EventAgentSight for the request's viewer and the events that page selects, the
// text that EventPage and OwnerEventsPage answer, before the events themselves are read.
func (s *Server) EventPageAgents(ctx context.Context, page string, arguments []any) (*AgentSight, error) {
	events, err := readEventPageAgents(ctx, s.Deps.Store.Pool, page, arguments)
	if err != nil {
		return nil, fmt.Errorf("read the agents of a page of events: %w", err)
	}
	viewer, _ := ViewerFrom(ctx)
	sight, err := s.EventAgentSight(ctx, viewer, slices.Values(events))
	return &sight, err
}

func readEventPageAgents(ctx context.Context, q Queryer, page string, arguments []any) ([]model.Event, error) {
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, eventPageAgentsSelect+page+`) p`, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var event model.Event
		var payload []byte
		err := row.Scan(&event.Type, &payload)
		event.Payload = json.RawMessage(payload)
		return event, err
	})
}

// OfAgents is key for a list answer that also depends on what its reader may be told of agents.
func (key ListAnswerKey) OfAgents(sight *AgentSight) ListAnswerKey {
	if sight != nil {
		key.Sight += sight.digest()
	}
	return key
}
