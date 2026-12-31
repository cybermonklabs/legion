package access

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

var (
	unsubscribeRequestMissingRefusal = apicode.Refusal{
		Condition: apicode.UnsubscribeRequestMissing, Code: apicode.UnsubscribeRequestNotFound,
	}
	unsubscribeRequestNotTheSessionRefusal = apicode.Refusal{
		Condition: apicode.UnsubscribeRequestNotTheSession, Code: apicode.SessionScope,
	}
)

type unsubscribeRequest struct {
	EventID     string    `json:"event_id"`
	Topics      []string  `json:"topics" nullable:"false"`
	RequestedAt time.Time `json:"requested_at"`
}

type unsubscribeRequestsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

const subscriptionSessionColumn = "payload ->> 'session_id'"

func (s *Server) unsubscribeRequestsSession(w http.ResponseWriter, r *http.Request, named *model.Actor) (session model.Actor, hidden, ok bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false, false
	}
	var err error
	if named != nil && named.Kind == "session" && named.ID == r.PathValue("session_id") {
		hidden, err = s.hidesUnsubscribeRequests(r.Context(), caller, named.ID)
	}
	if err == nil && hidden {
		return *named, true, true
	}
	if err == nil {
		session, err = s.BearerSessionActor(r, caller, named)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false, false
	}
	return session, false, true
}

func (s *Server) hidesUnsubscribeRequests(ctx context.Context, caller model.Actor, session string) (bool, error) {
	if core.CredentialProvesSession(caller) {
		return false, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return false, err
	}
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil || access.SeesEveryRow(viewer) {
		return false, err
	}
	if caller.Owner != nil {
		own, err := access.SessionOfPerson(ctx, pool, session, model.CanonicalLogin(*caller.Owner))
		if err != nil || own {
			return false, err
		}
	}
	return sessionanswers.OutOfSight(ctx, pool, viewer, session)
}

func (s *Server) listUnsubscribeRequestsV2(w http.ResponseWriter, r *http.Request) {
	session, hidden, ok := s.unsubscribeRequestsSession(w, r, &model.Actor{
		Kind: "session", ID: cmp.Or(core.RequestSession(r), r.PathValue("session_id")),
	})
	if !ok {
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var requests []core.RecordedUnsubscribeRequest
	if !hidden {
		requests, err = core.UnsubscribeRequests(r.Context(), pool, subscriptionSessionColumn, session.ID)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	open := make([]unsubscribeRequest, 0, len(requests))
	for _, request := range requests {
		if request.Open {
			open = append(open, unsubscribeRequest{
				EventID: events.EnvelopeEventID(request.ID), Topics: request.Topics, RequestedAt: request.RequestedAt,
			})
		}
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(open, core.V2Query[unsubscribeRequestsV2Query](r).PageQuery))
}

func (s *Server) putUnsubscribeRequestReportV2(w http.ResponseWriter, r *http.Request) {
	session, hidden, ok := s.unsubscribeRequestsSession(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	report, err := s.reportUnsubscribeRequest(r.Context(), session, hidden, r.PathValue("event_id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if report != nil {
		s.Publish(r.Context(), *report)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) reportUnsubscribeRequest(ctx context.Context, session model.Actor, hidden bool, eventID string) (*model.Event, error) {
	missing := core.Errorf(apicode.UnsubscribeRequestNotFound, "session %s has no unsubscribe request %s", session.ID, eventID)
	requestID, wellFormed := events.ParseEnvelopeEventID(eventID)
	if hidden || !wellFormed {
		return nil, missing
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var own core.Owner
	err = tx.QueryRow(ctx, `
		select issue_key, artifact_id::text from events
		where id = $1 and (issue_key is not null or artifact_id is not null)
		  and type in ('subscription.removed', 'subscription.remove_requested') and `+subscriptionSessionColumn+` = $2
		  and payload -> 'reported' is distinct from 'true'::jsonb
	`, requestID, session.ID).Scan(&own.IssueKey, &own.ArtifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missing
	}
	if err != nil {
		return nil, fmt.Errorf("read the owner of event %d: %w", requestID, err)
	}
	if err := s.Deps.Events.LockOwners(ctx, tx, own.Event("", session, nil)); err != nil {
		return nil, err
	}
	column, value, err := core.SubscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	requests, err := core.UnsubscribeRequests(ctx, tx, column, value)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(requests, func(request core.RecordedUnsubscribeRequest) bool {
		return request.ID == requestID && request.SessionID == session.ID
	})
	if at < 0 {
		return nil, missing
	}
	if !requests[at].Open {
		return nil, nil
	}
	report, err := s.AppendEvent(ctx, tx, model.SubscriptionRemoved.New(own.Event("", session, nil), session, model.SubscriptionRemovedEventPayload{
		SessionID: session.ID, By: session, Topics: requests[at].Topics, RequestEventID: requestID, Reported: true,
	}))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &report, nil
}
