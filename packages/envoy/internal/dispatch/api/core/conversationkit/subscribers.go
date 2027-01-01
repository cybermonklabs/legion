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

// SubscriberPage is one page of who follows an issue or a document. Incomplete says of the whole list, and
// not of this page, that a follower may be missing.
type SubscriberPage struct {
	core.Page[Subscriber] `dispatch:"private"`
	Incomplete            bool `json:"incomplete,omitempty"`
}

// SubscriberListText tells the reader of a SubscriberPage what its items leave open.
const SubscriberListText = "last_seen is 0 where nobody knows when the session was last seen. incomplete stands " +
	"beside items, as true, while Envoy could not read what every agent follows, so that one may be missing from " +
	"the list, and is left out otherwise. "

// EventSubject builds the subject of an event of one issue or document from the event's type.
type EventSubject func(typ string) string

func (subject EventSubject) everyEvent() string { return subject(">") }

func (subject EventSubject) anyEvent() string { return subject("marker") }

func anyEvents(subjects []EventSubject) []string {
	topics := make([]string, len(subjects))
	for index, subject := range subjects {
		topics[index] = subject.anyEvent()
	}
	return topics
}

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

func (s *Server) OwnerSubscribers(w http.ResponseWriter, r *http.Request, own core.Owner, visibleSessions func(context.Context, []string) (map[string]bool, error), subjects ...EventSubject) (subscribers []Subscriber, incomplete, ok bool) {
	listed, incomplete, ok := s.SubscribersOf(w, r, subjects...)
	if !ok {
		return nil, false, false
	}
	subscribers, err := s.withUnsubscribeRequests(r.Context(), own, listed)
	if err == nil {
		subscribers, err = seenSubscribers(r.Context(), subscribers, visibleSessions)
	}
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return nil, false, false
	}
	sortSubscribers(subscribers)
	return subscribers, incomplete, true
}

func seenSubscribers(ctx context.Context, subscribers []Subscriber, visibleSessions func(context.Context, []string) (map[string]bool, error)) ([]Subscriber, error) {
	ids := make([]string, len(subscribers))
	for index, row := range subscribers {
		ids[index] = row.SessionID
	}
	visible, err := visibleSessions(ctx, ids)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(subscribers, func(row Subscriber) bool { return !visible[row.SessionID] }), nil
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

// SubscribersOf is every follower that the listener names and, where Dispatch asks it, Envoy's fan-out. At
// incomplete, fan-out could not read what one session follows, so the list may lack that one.
func (s *Server) SubscribersOf(w http.ResponseWriter, r *http.Request, subjects ...EventSubject) (list []Subscriber, incomplete, ok bool) {
	if s.Deps.Envoy == nil {
		core.WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return nil, false, false
	}
	interests := make(map[string]listenerwire.InterestRow)
	answers, err := s.BesideFanout(r.Context(), anyEvents(subjects), func() error {
		for _, subject := range subjects {
			rows, err := s.Deps.Envoy.ListInterests(r.Context(), subject.anyEvent())
			if err != nil {
				return err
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
		return nil
	})
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return nil, false, false
	}
	for _, answer := range answers {
		if answer.Silent != nil {
			s.WriteHandlerError(w, r, answer.Silent)
			return nil, false, false
		}
		incomplete = incomplete || answer.Incomplete
		for id, topics := range answer.Topics {
			interest := interests[id]
			interest.Topics = mergedTopics(interest.Topics, topics)
			interests[id] = interest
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
		return nil, false, false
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
	return result, incomplete, true
}

var UnsubscribeUnprovenRefusal = apicode.Refusal{
	Condition: apicode.UnsubscribeUnproven, Code: apicode.OAuthScopeRequired,
}

func (s *Server) SubscriptionRemover(w http.ResponseWriter, r *http.Request, named *model.Actor) (model.Actor, bool) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if human {
		return s.ActingPerson(w, r)
	}
	asTheSession, noted, sessionErr := s.ResolveBearerSession(r, caller, named)
	switch {
	case core.CredentialProvesSession(caller) && sessionErr == nil && asTheSession.ID == r.PathValue("session_id"):
		core.NoteActorSession(r, noted, named)
		return asTheSession, true
	case caller.Credential.Holds(model.ScopePerson):
		acting, err := s.ActingPersonFrom(r, caller)
		if err == nil {
			err = s.refuseSeenSessionOfAnotherPerson(r.Context(), w, acting, r.PathValue("session_id"))
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Actor{}, false
		}
		return s.ActSessionFromBody(w, r, acting, named)
	default:
		s.WriteHandlerError(w, r, errRemoverNotAdmitted)
		return model.Actor{}, false
	}
}

func (s *Server) refuseSeenSessionOfAnotherPerson(ctx context.Context, w http.ResponseWriter, acting model.Actor, sessionID string) error {
	if !core.NamesDaemonSession(sessionID) {
		if seen, err := s.SeesAgent(ctx, w, sessionID); err != nil || !seen {
			return err
		}
	}
	return core.PathSessionPersonRefusal(ctx, s.Database(), acting, sessionID)
}

var errRemoverNotAdmitted = errors.New("api: a subscriber removal reached its handler with neither a person nor a credential that proves the path's session, which its caller rule refuses")

type UnsubscribeAnswer struct{}

// sessionFollows is what Envoy says that one session follows of the subjects themselves. recorded stands in
// the listener's record, the one place that its Unsubscribe changes, and exact adds what fan-out names.
// unnamed is the refusal for a session that nobody names.
type sessionFollows struct {
	recorded, exact []string
	unnamed         error
}

func (s *Server) followsOf(ctx context.Context, sessionID string, subjects ...EventSubject) (follows sessionFollows, refusal error) {
	if s.Deps.Envoy == nil {
		refusal = core.Errorf(apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return sessionFollows{unnamed: refusal}, refusal
	}
	var recorded []string
	answers, err := s.BesideFanout(ctx, anyEvents(subjects), func() error {
		for _, subject := range subjects {
			interest, err := s.Deps.Envoy.Interest(ctx, sessionID, subject.anyEvent())
			if errors.Is(err, envoy.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			recorded = mergedTopics(recorded, interest.Topics)
		}
		return nil
	})
	if err != nil {
		exact := exactTopics(recorded, subjects...)
		return sessionFollows{recorded: exact, exact: exact, unnamed: err}, err
	}
	matched, named := slices.Clone(recorded), false
	var gap error
	for _, answer := range answers {
		topics, found := answer.Topics[sessionID]
		matched, named, gap = mergedTopics(matched, topics), named || found, cmp.Or(gap, answer.Gap())
	}
	slices.Sort(recorded)
	slices.Sort(matched)
	follows = sessionFollows{
		recorded: exactTopics(recorded, subjects...), exact: exactTopics(matched, subjects...), unnamed: cmp.Or(gap, errNotSubscribed()),
	}
	switch {
	case len(follows.exact) > 0:
		return follows, nil
	case len(matched) == 0 || gap != nil && !named:
		return follows, follows.unnamed
	default:
		return follows, core.Errorf(apicode.NotRemovable,
			"session is subscribed only via a broader topic (%s); removing it would affect every other issue and document", matched[0])
	}
}

func errNotSubscribed() error {
	return core.Errorf(apicode.SubscriberNotFound, "session is not subscribed")
}

func namesNoTopicToRemove(err error) bool {
	refused, ok := errors.AsType[*apicode.Refused](err)
	return ok && (refused.Code == apicode.SubscriberNotFound || refused.Code == apicode.NotRemovable)
}

// refuseUnseenSubscriber answers a session that the caller may not see as one that nobody names, whatever
// Envoy says of it, so that no answer tells that it follows.
func (s *Server) refuseUnseenSubscriber(ctx context.Context, w http.ResponseWriter, sessionID string, unnamed error) error {
	if seen, err := s.SeesAgent(ctx, w, sessionID); err != nil || seen {
		return err
	}
	return unnamed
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

func (s *Server) UnsubscribeSession(
	w http.ResponseWriter,
	r *http.Request,
	actor model.Actor,
	own core.Owner,
	subjects ...EventSubject,
) {
	if webcaps.RequestPredatesUnsubscribeRequests(r) {
		core.WriteError(w, r, apicode.EarlierPageRefused,
			"This page is out of date: it would say \"unsubscribed\" for what is only a request to the agent. "+
				"Nothing was written. Reload the page, then unsubscribe the agent again.")
		return
	}
	sessionID := r.PathValue("session_id")
	follows, refusal := s.followsOf(r.Context(), sessionID, subjects...)
	if err := s.refuseUnseenSubscriber(r.Context(), w, sessionID, follows.unnamed); err != nil {
		s.WriteEnvoyError(w, r, err)
		return
	}
	request, err := s.recordUnsubscribeRequest(r.Context(), actor, own, sessionID, follows.exact, refusal)
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return
	}
	ctx := core.OutlivingTheClient(r)
	s.Publish(ctx, request)
	if refusal != nil && !namesNoTopicToRemove(refusal) {
		s.Log().WarnContext(ctx, "dispatch: Envoy did not say all that an unsubscribed session follows; the request stands",
			append([]any{"operation", core.RouteName(r.Context()), "session_id", sessionID, "event_id", request.ID},
				apirefusal.LogFields(refusal)...)...)
	}
	if len(follows.recorded) > 0 {
		if err := s.unlistUnlessReported(ctx, actor, own, request.ID, sessionID, follows.recorded); err != nil {
			s.Log().WarnContext(ctx, "dispatch: the topics of an unsubscribe request stay in the Envoy listener's record; the request stands",
				append([]any{"operation", core.RouteName(r.Context()), "session_id", sessionID, "event_id", request.ID, "topics", follows.recorded},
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

func (s *Server) OwnerSubscribersForAPI(w http.ResponseWriter, r *http.Request, own core.Owner, subjects ...EventSubject) (subscribers []Subscriber, incomplete, ok bool) {
	return s.OwnerSubscribers(w, r, own, func(ctx context.Context, ids []string) (map[string]bool, error) {
		visibility, err := s.AgentRosterVisibility(ctx, w, ids, nil)
		return visibility.Seen, err
	}, subjects...)
}

// WholeSubscribersForAPI is OwnerSubscribersForAPI for an answer that cannot say that it is incomplete, and
// refuses such a list.
func (s *Server) WholeSubscribersForAPI(w http.ResponseWriter, r *http.Request, own core.Owner, subjects ...EventSubject) ([]Subscriber, bool) {
	subscribers, incomplete, ok := s.OwnerSubscribersForAPI(w, r, own, subjects...)
	if ok && incomplete {
		s.WriteHandlerError(w, r, core.ErrFollowersIncomplete())
		return nil, false
	}
	return subscribers, ok
}
