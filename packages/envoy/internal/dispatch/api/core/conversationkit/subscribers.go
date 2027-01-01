package conversationkit

import (
	"cmp"
	"context"
	"errors"

	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/listenerwire"
)

type Subscriber struct {
	SessionID            string   `json:"session_id"`
	Title                string   `json:"title"`
	Live                 bool     `json:"live"`
	State                string   `json:"state,omitempty"`
	LastSeen             int64    `json:"last_seen"`
	Topics               []string `json:"topics"`
	Removable            bool     `json:"removable"`
	Via                  string   `json:"via,omitempty"`
	UnsubscribeRequested bool     `json:"unsubscribe_requested,omitempty"`
}

// EventSubject builds the subject of an event of one issue or document from the event's type.
type EventSubject func(typ string) string

func (subject EventSubject) everyEvent() string { return subject(">") }

func (subject EventSubject) anyEvent() string { return subject("marker") }

func mergedTopics(topics, more []string) []string {
	for _, topic := range more {
		if !slices.Contains(topics, topic) {
			topics = append(topics, topic)
		}
	}
	return topics
}

func exactTopics(topics []string, subjects ...EventSubject) []string {
	var whole []string
	for _, subject := range subjects {
		every := subject.everyEvent()
		whole = append(whole, every, strings.TrimSuffix(every, ".>"))
	}
	exact := make([]string, 0, len(topics))
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return slices.Contains(whole, form) }) {
			exact = append(exact, topic)
		}
	}
	return exact
}

func topicUnder(topic string, subjects []EventSubject) bool {
	return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool {
		return slices.ContainsFunc(subjects, func(subject EventSubject) bool { return contracts.FilterCovers(subject.everyEvent(), form) })
	})
}

// OwnerSubscribersForAPI lists the subscribers of own. The context that it returns carries the caller as read again after the
// listener's answers (CallerAfterWait), for the checks that r's caller passed before them.
func (s *Server) OwnerSubscribersForAPI(w http.ResponseWriter, r *http.Request, own core.Owner, subjects ...EventSubject) (context.Context, []Subscriber, bool) {
	ctx := r.Context()
	listed, ok := s.SubscribersOf(w, r, subjects...)
	if !ok {
		return ctx, nil, false
	}
	subscribers, err := s.withUnsubscribeRequests(ctx, own, listed)
	if err == nil {
		ctx, err = s.CallerAfterWait(ctx)
	}
	if err == nil {
		ctx, subscribers, err = s.seenSubscribers(ctx, w, subscribers)
	}
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return ctx, nil, false
	}
	sortSubscribers(subscribers)
	return ctx, subscribers, true
}

func (s *Server) seenSubscribers(ctx context.Context, w http.ResponseWriter, subscribers []Subscriber) (context.Context, []Subscriber, error) {
	ids := make([]string, len(subscribers))
	for index, row := range subscribers {
		ids[index] = row.SessionID
	}
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, ids, nil)
	if err != nil {
		return ctx, nil, err
	}
	return ctx, slices.DeleteFunc(subscribers, func(row Subscriber) bool { return !visibility.Seen[row.SessionID] }), nil
}

func sortSubscribers(subscribers []Subscriber) {
	slices.SortFunc(subscribers, func(left, right Subscriber) int {
		return cmp.Or(cmp.Compare(right.LastSeen, left.LastSeen), cmp.Compare(left.SessionID, right.SessionID))
	})
}

func (row *Subscriber) describe(session envoy.Session) {
	row.Title = session.Title
	row.State = session.State
	row.Live = session.State == envoy.StateLive
	row.LastSeen = session.LastSeen
}

func (s *Server) SubscribersOf(w http.ResponseWriter, r *http.Request, subjects ...EventSubject) ([]Subscriber, bool) {
	if s.Deps.Envoy == nil {
		core.WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return nil, false
	}
	interests := make(map[string]listenerwire.InterestRow)
	for _, subject := range subjects {
		rows, err := s.Deps.Envoy.ListInterests(r.Context(), subject.anyEvent())
		if err != nil {
			s.WriteEnvoyError(w, r, err)
			return nil, false
		}
		for _, interest := range rows {
			if previous, found := interests[interest.SessionID]; found {
				previous.Topics = mergedTopics(previous.Topics, interest.Topics)
				previous.LastSeen = max(previous.LastSeen, interest.LastSeen)
				previous.UpdatedAt = max(previous.UpdatedAt, interest.UpdatedAt)
				interests[interest.SessionID] = previous
			} else {
				interests[interest.SessionID] = interest
			}
		}
	}
	ids := make([]string, 0, len(interests))
	for id, interest := range interests {
		if len(interest.Topics) > 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	sessions, err := s.Deps.Envoy.SessionsByID(r.Context(), ids)
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return nil, false
	}
	registered := make(map[string]envoy.Session, len(sessions))
	for _, session := range sessions {
		registered[session.SessionID] = session
	}

	result := make([]Subscriber, 0, len(ids))
	for _, id := range ids {
		interest := interests[id]
		entry := Subscriber{SessionID: id, Topics: interest.Topics, LastSeen: interest.UpdatedAt}
		if interest.LastSeen > 0 {
			entry.LastSeen = interest.LastSeen
		}
		entry.Removable = len(exactTopics(interest.Topics, subjects...)) > 0
		wider := slices.IndexFunc(interest.Topics, func(topic string) bool { return !topicUnder(topic, subjects) })
		switch {
		case wider >= 0:
			entry.Via = interest.Topics[wider]
		case !entry.Removable:
			entry.Via = interest.Topics[0]
		}
		if session, ok := registered[id]; ok {
			entry.describe(session)
		}
		result = append(result, entry)
	}
	return result, true
}

var UnsubscribeUnprovenRefusal = apicode.Refusal{
	Condition: apicode.UnsubscribeUnproven, Code: apicode.OAuthScopeRequired,
}

// Remover is who asks for the end of a subscription. One with ownSessionsAlone is refused a session that acts for another
// person.
type Remover struct {
	model.Actor
	ownSessionsAlone bool
}

func (s *Server) SubscriptionRemover(w http.ResponseWriter, r *http.Request, named *model.Actor) (Remover, bool) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return Remover{}, false
	}
	if human {
		person, ok := s.ActingPerson(w, r)
		return Remover{Actor: person}, ok
	}
	asTheSession, noted, sessionErr := s.ResolveBearerSession(r, caller, named)
	switch {
	case core.CredentialProvesSession(caller) && sessionErr == nil && asTheSession.ID == r.PathValue("session_id"):
		core.NoteActorSession(r, noted, named)
		return Remover{Actor: asTheSession}, true
	case caller.Credential.Holds(model.ScopePerson):
		acting, err := s.ActingPersonFrom(r, caller)
		if err == nil {
			err = s.refuseSeenSessionOfAnotherPerson(r.Context(), w, acting, r.PathValue("session_id"))
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return Remover{}, false
		}
		acting, ok = s.ActSessionFromBody(w, r, acting, named)
		return Remover{Actor: acting, ownSessionsAlone: true}, ok
	default:
		s.WriteHandlerError(w, r, errRemoverNotAdmitted)
		return Remover{}, false
	}
}

func (s *Server) refuseSeenSessionOfAnotherPerson(ctx context.Context, w http.ResponseWriter, acting model.Actor, sessionID string) error {
	if !core.NamesDaemonSession(sessionID) {
		after, seen, err := s.SeesAgent(ctx, w, sessionID)
		if err != nil || !seen {
			return err
		}
		ctx = after
	}
	return core.PathSessionPersonRefusal(ctx, s.Database(), acting, sessionID)
}

var errRemoverNotAdmitted = errors.New("api: a subscriber removal reached its handler with neither a person nor a credential that proves the path's session, which its caller rule refuses")

type UnsubscribeAnswer struct{}

func (s *Server) listedTopics(ctx context.Context, sessionID string, subjects ...EventSubject) (exact []string, err error) {
	if s.Deps.Envoy == nil {
		return nil, core.Errorf(apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
	}
	var matched []string
	for _, subject := range subjects {
		interest, err := s.Deps.Envoy.Interest(ctx, sessionID, subject.anyEvent())
		if errors.Is(err, envoy.ErrNotFound) {
			continue
		}
		if err != nil {
			return exactTopics(matched, subjects...), err
		}
		matched = mergedTopics(matched, interest.Topics)
	}
	if len(matched) == 0 {
		return nil, errNotSubscribed()
	}
	slices.Sort(matched)
	exact = exactTopics(matched, subjects...)
	if len(exact) == 0 {
		return nil, core.Errorf(apicode.NotRemovable,
			"session is subscribed only via a broader topic (%s); removing it would affect every other issue and document", matched[0])
	}
	return exact, nil
}

func errNotSubscribed() error {
	return core.Errorf(apicode.SubscriberNotFound, "session is not subscribed")
}

func namesNoTopicToRemove(err error) bool {
	refused, ok := errors.AsType[*apicode.Refused](err)
	return ok && (refused.Code == apicode.SubscriberNotFound || refused.Code == apicode.NotRemovable)
}

func (s *Server) refuseSubscriber(ctx context.Context, remover Remover, sessionID string, seen bool, refusal error) error {
	switch {
	case seen && remover.ownSessionsAlone:
		return core.PathSessionPersonRefusal(ctx, s.Database(), remover.Actor, sessionID)
	case seen:
		return nil
	case refusal == nil || namesNoTopicToRemove(refusal):
		return errNotSubscribed()
	default:
		return refusal
	}
}

func (s *Server) recordUnsubscribeRequest(
	ctx context.Context, actor model.Actor, own core.Owner, sessionID string, listed []string, refusal error,
) (model.Event, error) {
	column, value, err := core.SubscriptionOwnerColumn(own)
	if err != nil {
		return model.Event{}, err
	}
	if own.IssueKey != nil {
		if err := s.RefuseMissingIssueOnPool(ctx, *own.IssueKey); err != nil {
			if refusal != nil && errors.Is(err, pgx.ErrNoRows) {
				return model.Event{}, refusal
			}
			return model.Event{}, err
		}
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.Event{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.Deps.Events.LockOwners(ctx, tx, own.Event(actor)); err != nil {
		return model.Event{}, err
	}
	requests, err := core.UnsubscribeRequests(ctx, tx, column, value)
	if err != nil {
		return model.Event{}, err
	}
	topics := slices.Clone(listed)
	for _, request := range requests {
		if request.Open && request.SessionID == sessionID {
			topics, refusal = mergedTopics(topics, request.Topics), nil
		}
	}
	if refusal != nil {
		return model.Event{}, refusal
	}
	request, err := s.AppendEvent(ctx, tx, model.SubscriptionRemoveRequested.New(own.Event(actor), actor,
		model.SubscriptionRemovedEventPayload{SessionID: sessionID, By: actor, Topics: topics}))
	if err != nil {
		return model.Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Event{}, err
	}
	return request, nil
}

// UnsubscribeSession asks the program of the path's session to end its subscription to own. requireOwner repeats the checks
// of own after the last wait, and answers the request itself where one of them fails.
func (s *Server) UnsubscribeSession(
	w http.ResponseWriter,
	r *http.Request,
	remover Remover,
	own core.Owner,
	requireOwner func(http.ResponseWriter, *http.Request) bool,
	subjects ...EventSubject,
) {
	if webcaps.RequestPredatesUnsubscribeRequests(r) {
		core.WriteError(w, r, apicode.EarlierPageRefused,
			"This page is out of date: it would say \"unsubscribed\" for what is only a request to the agent. "+
				"Nothing was written. Reload the page, then unsubscribe the agent again.")
		return
	}
	sessionID := r.PathValue("session_id")
	listed, refusal := s.listedTopics(r.Context(), sessionID, subjects...)
	after, seen, err := s.SeesAgentsAfterWait(r.Context(), w, sessionID)
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return
	}
	r = r.WithContext(after)
	if !requireOwner(w, r) {
		return
	}
	if err := s.refuseSubscriber(r.Context(), remover, sessionID, seen[sessionID], refusal); err != nil {
		s.WriteEnvoyError(w, r, err)
		return
	}
	request, err := s.recordUnsubscribeRequest(r.Context(), remover.Actor, own, sessionID, listed, refusal)
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return
	}
	ctx := core.OutlivingTheClient(r)
	s.Publish(ctx, request)
	if refusal != nil && !namesNoTopicToRemove(refusal) {
		s.Log().WarnContext(ctx, "dispatch: the Envoy listener's record of an unsubscribed session could not be read; the request stands",
			append([]any{"operation", core.RouteName(r.Context()), "session_id", sessionID, "event_id", request.ID},
				apirefusal.LogFields(refusal)...)...)
	}
	if len(listed) > 0 {
		if err := s.unlistUnlessReported(ctx, remover.Actor, own, request.ID, sessionID, listed); err != nil {
			s.Log().WarnContext(ctx, "dispatch: the topics of an unsubscribe request stay in the Envoy listener's record; the request stands",
				append([]any{"operation", core.RouteName(r.Context()), "session_id", sessionID, "event_id", request.ID, "topics", listed},
					apirefusal.LogFields(err)...)...)
		}
	}
	routing.WriteJSON(w, http.StatusAccepted, UnsubscribeAnswer{})
}

func (s *Server) unlistUnlessReported(ctx context.Context, actor model.Actor, own core.Owner, requestID int64, sessionID string, topics []string) error {
	open, err := s.unsubscribeRequestOpen(ctx, own, requestID)
	if err != nil || !open {
		return err
	}
	var asker envoy.Asker
	if actor.Kind == "session" {
		asker.SessionID = actor.ID
	}
	_, err = s.Deps.Envoy.Unsubscribe(ctx, sessionID, topics, asker)
	return err
}

func (s *Server) unsubscribeRequestOpen(ctx context.Context, own core.Owner, requestID int64) (bool, error) {
	column, value, err := core.SubscriptionOwnerColumn(own)
	if err != nil {
		return false, err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	requests, err := core.UnsubscribeRequests(ctx, tx, column, value)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(requests, func(request core.RecordedUnsubscribeRequest) bool {
		return request.ID == requestID && request.Open
	}), nil
}
