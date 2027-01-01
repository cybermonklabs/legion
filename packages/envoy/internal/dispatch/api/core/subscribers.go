package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (s *Server) RequireSeenIssue(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return "", false
	}
	project, ok := s.SubscriberIssueProject(w, r, key)
	if !ok {
		return "", false
	}
	return project, s.requireSeenProject(w, r, caller, project, Errorf(apicode.IssueNotFound, "no issue %s", key))
}

type SeenIssueKey struct{}

type SeenIssueRow struct {
	Key, Project string `json:"-" dispatch:"private"`
}

func (s *Server) SubscriberIssueProject(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	project, _, err := IssueProject(r.Context(), s.Deps.Store.Pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the issue's project: %w", err))
		return "", false
	}
	return project, true
}

func (s *Server) PathDocument(w http.ResponseWriter, r *http.Request) (model.Artifact, bool) {
	artifact, err := s.LoadArtifact(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if refusal := ArtifactDeletedError(artifact); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return model.Artifact{}, false
	}
	return artifact, true
}

func (s *Server) requireSeenProject(w http.ResponseWriter, r *http.Request, caller model.Actor, project string, missing error) bool {
	if project != "" {
		viewer, err := s.ViewerAt(r.Context(), caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
		if viewer.Reads(project) {
			return true
		}
	}
	s.WriteHandlerError(w, r, missing)
	return false
}

func (s *Server) OwnerSubscribers(w http.ResponseWriter, r *http.Request, own Owner, visibleSessions func(context.Context, []string) (map[string]bool, error), subjects ...EventSubject) ([]Subscriber, bool) {
	listed, ok := s.SubscribersOf(w, r, subjects...)
	if !ok {
		return nil, false
	}
	subscribers, err := s.withUnsubscribeRequests(r.Context(), own, listed)
	if err == nil {
		subscribers, err = seenSubscribers(r.Context(), subscribers, visibleSessions)
	}
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return nil, false
	}
	sortSubscribers(subscribers)
	return subscribers, true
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

func (s *Server) SubscribersOf(w http.ResponseWriter, r *http.Request, subjects ...EventSubject) ([]Subscriber, bool) {
	if s.Deps.Envoy == nil {
		WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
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
	case CredentialProvesSession(caller) && sessionErr == nil && asTheSession.ID == r.PathValue("session_id"):
		NoteActorSession(r, noted, named)
		return asTheSession, true
	case caller.Credential.Holds(model.ScopePerson):
		acting, err := s.actingPersonFrom(r, caller)
		if err == nil {
			err = s.refuseSeenSessionOfAnotherPerson(r.Context(), acting, r.PathValue("session_id"))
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

func (s *Server) refuseSeenSessionOfAnotherPerson(ctx context.Context, acting model.Actor, sessionID string) error {
	seen, err := s.SeesAgent(ctx, sessionID)
	if err != nil || !seen {
		return err
	}
	return PathSessionPersonRefusal(ctx, s.Database(), acting, sessionID)
}

var errRemoverNotAdmitted = errors.New("api: a subscriber removal reached its handler with neither a person nor a credential that proves the path's session, which its caller rule refuses")

func (s *Server) SubscriptionRemoverV1(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	_, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	var input ActorInput
	if !human && !s.DecodeOptionalJSON(w, r, &input) {
		return model.Actor{}, false
	}
	return s.SubscriptionRemover(w, r, input.Actor)
}

type UnsubscribeAnswer struct{}

func SubscriptionOwnerColumn(own Owner) (column string, value any, err error) {
	switch {
	case own.IssueKey != nil:
		return "issue_key", *own.IssueKey, nil
	case own.ArtifactID != nil:
		return "artifact_id", *own.ArtifactID, nil
	default:
		return "", nil, errors.New("subscription removal requires an issue or artifact owner")
	}
}

func (s *Server) listedTopics(ctx context.Context, sessionID string, subjects ...EventSubject) (exact []string, err error) {
	if s.Deps.Envoy == nil {
		return nil, Errorf(apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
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
		return nil, Errorf(apicode.NotRemovable,
			"session is subscribed only via a broader topic (%s); removing it would affect every other issue and document", matched[0])
	}
	return exact, nil
}

func errNotSubscribed() error {
	return Errorf(apicode.SubscriberNotFound, "session is not subscribed")
}

func namesNoTopicToRemove(err error) bool {
	refused, ok := errors.AsType[*apicode.Refused](err)
	return ok && (refused.Code == apicode.SubscriberNotFound || refused.Code == apicode.NotRemovable)
}

func (s *Server) refuseUnseenSubscriber(ctx context.Context, sessionID string, refusal error) error {
	seen, err := s.SeesAgent(ctx, sessionID)
	switch {
	case err != nil || seen:
		return err
	case refusal == nil || namesNoTopicToRemove(refusal):
		return errNotSubscribed()
	default:
		return refusal
	}
}

func (s *Server) recordUnsubscribeRequest(
	ctx context.Context, actor model.Actor, own Owner, sessionID string, listed []string, refusal error,
) (model.Event, error) {
	column, value, err := SubscriptionOwnerColumn(own)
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
	requests, err := UnsubscribeRequests(ctx, tx, column, value)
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
	own Owner,
	subjects ...EventSubject,
) {
	if webcaps.RequestPredatesUnsubscribeRequests(r) {
		WriteError(w, r, apicode.EarlierPageRefused,
			"This page is out of date: it would say \"unsubscribed\" for what is only a request to the agent. "+
				"Nothing was written. Reload the page, then unsubscribe the agent again.")
		return
	}
	sessionID := r.PathValue("session_id")
	listed, refusal := s.listedTopics(r.Context(), sessionID, subjects...)
	if err := s.refuseUnseenSubscriber(r.Context(), sessionID, refusal); err != nil {
		s.WriteEnvoyError(w, r, err)
		return
	}
	request, err := s.recordUnsubscribeRequest(r.Context(), actor, own, sessionID, listed, refusal)
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return
	}
	ctx := OutlivingTheClient(r)
	s.Publish(ctx, request)
	if refusal != nil && !namesNoTopicToRemove(refusal) {
		s.Log().WarnContext(ctx, "dispatch: the Envoy listener's record of an unsubscribed session could not be read; the request stands",
			append([]any{"operation", RouteName(r.Context()), "session_id", sessionID, "event_id", request.ID},
				apirefusal.LogFields(refusal)...)...)
	}
	if len(listed) > 0 {
		if err := s.unlistUnlessReported(ctx, actor, own, request.ID, sessionID, listed); err != nil {
			s.Log().WarnContext(ctx, "dispatch: the topics of an unsubscribe request stay in the Envoy listener's record; the request stands",
				append([]any{"operation", RouteName(r.Context()), "session_id", sessionID, "event_id", request.ID, "topics", listed},
					apirefusal.LogFields(err)...)...)
		}
	}
	WriteJSON(w, http.StatusAccepted, UnsubscribeAnswer{})
}

func (s *Server) unlistUnlessReported(ctx context.Context, actor model.Actor, own Owner, requestID int64, sessionID string, topics []string) error {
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

func (s *Server) unsubscribeRequestOpen(ctx context.Context, own Owner, requestID int64) (bool, error) {
	column, value, err := SubscriptionOwnerColumn(own)
	if err != nil {
		return false, err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	requests, err := UnsubscribeRequests(ctx, tx, column, value)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(requests, func(request RecordedUnsubscribeRequest) bool {
		return request.ID == requestID && request.Open
	}), nil
}

const listenerUnansweredMessage = "the Envoy listener did not answer"

func (s *Server) WriteEnvoyError(w http.ResponseWriter, r *http.Request, err error) {
	var refilling *envoy.RefillingError
	if errors.As(err, &refilling) {
		WriteEnvoyRefilling(w, r, refilling.RetryAfter)
		return
	}
	if errors.Is(err, envoy.ErrUnavailable) {
		if !accesslog.ClosedByClient(w, err) {
			s.Log().Warn("dispatch: the Envoy listener did not answer",
				append([]any{"operation", RouteName(r.Context()), "code", apicode.EnvoyUnavailable.Name()}, apirefusal.LogFields(err)...)...)
		}
		WriteError(w, r, apicode.EnvoyUnavailable, listenerUnansweredMessage)
		return
	}
	s.WriteHandlerError(w, r, err)
}

const EnvoyRefillingRetryAfter = "5"

func WriteEnvoyRefilling(w http.ResponseWriter, r *http.Request, retryAfter string) {
	w.Header().Set("Retry-After", cmp.Or(retryAfter, EnvoyRefillingRetryAfter))
	WriteError(w, r, apicode.EnvoyRefilling, "The agent list is refilling. Try again in a moment.")
}

func (s *Server) OwnerSubscribersForAPI(w http.ResponseWriter, r *http.Request, own Owner, subjects ...EventSubject) ([]Subscriber, bool) {
	return s.OwnerSubscribers(w, r, own, func(ctx context.Context, ids []string) (map[string]bool, error) {
		visibility, err := s.AgentRosterVisibility(ctx, ids, false)
		return visibility.Seen, err
	}, subjects...)
}
