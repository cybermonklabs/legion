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

var unseenUnsubscribeRequestsStatement = `
	select coalesce(array_agg(request.id), '{}') from events request
	left join artifacts document on document.id = request.artifact_id
	where request.id = any($1::bigint[])
	  and ` + access.HiddenPrivateProjectClause("coalesce("+access.KeyProjectSQL("request.issue_key")+", document.project_key)", "$2")

func (s *Server) unsubscribeRequestsSession(w http.ResponseWriter, r *http.Request, named *model.Actor) (session model.Actor, viewer model.Viewer, hidden, ok bool) {
	viewer = *model.ServerViewer
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, viewer, false, false
	}
	var err error
	if named != nil && named.Kind == "session" && named.ID == r.PathValue("session_id") {
		viewer, hidden, err = s.unsubscribeRequestsViewer(r.Context(), caller, named.ID)
	}
	if err == nil && hidden {
		return *named, viewer, true, true
	}
	if err == nil {
		session, err = s.BearerSessionActor(r, caller, named)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, viewer, false, false
	}
	return session, viewer, false, true
}

func (s *Server) unsubscribeRequestsViewer(ctx context.Context, caller model.Actor, session string) (viewer model.Viewer, hidden bool, err error) {
	if core.CredentialProvesSession(caller) {
		return *model.ServerViewer, false, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return model.Viewer{}, false, err
	}
	if core.NamesDaemonSession(session) {
		if err := s.RefuseNamedConversationSession(ctx, pool, caller, session); err != nil {
			return model.Viewer{}, false, err
		}
	}
	viewer, err = s.ViewerAt(ctx, caller)
	if err != nil || access.SeesEveryRow(viewer) {
		return viewer, false, err
	}
	if caller.Owner != nil {
		own, err := access.SessionOfPerson(ctx, pool, session, model.CanonicalLogin(*caller.Owner))
		if err != nil || own {
			return *model.ServerViewer, false, err
		}
	}
	hidden, err = sessionanswers.OutOfSight(ctx, pool, viewer, session)
	return viewer, hidden, err
}

func unseenUnsubscribeRequests(ctx context.Context, q core.Queryer, viewer model.Viewer, recorded []int64) ([]int64, error) {
	if len(recorded) == 0 || access.SeesEveryRow(viewer) {
		return nil, nil
	}
	defer access.Span(ctx)()
	var unseen []int64
	if err := q.QueryRow(ctx, unseenUnsubscribeRequestsStatement, recorded, access.VisibilityArgument(viewer)).Scan(&unseen); err != nil {
		return nil, fmt.Errorf("read which unsubscribe requests the caller may not see: %w", err)
	}
	return unseen, nil
}

func (s *Server) listUnsubscribeRequestsV2(w http.ResponseWriter, r *http.Request) {
	session, viewer, hidden, ok := s.unsubscribeRequestsSession(w, r, &model.Actor{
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
	recorded := make([]int64, len(requests))
	for index, request := range requests {
		recorded[index] = request.ID
	}
	unseen, err := unseenUnsubscribeRequests(r.Context(), pool, viewer, recorded)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	open := make([]unsubscribeRequest, 0, len(requests))
	for _, request := range requests {
		if request.Open && !slices.Contains(unseen, request.ID) {
			open = append(open, unsubscribeRequest{
				EventID: events.EnvelopeEventID(request.ID), Topics: request.Topics, RequestedAt: request.RequestedAt,
			})
		}
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(open, core.V2Query[unsubscribeRequestsV2Query](r).PageQuery))
}

func (s *Server) putUnsubscribeRequestReportV2(w http.ResponseWriter, r *http.Request) {
	session, viewer, hidden, ok := s.unsubscribeRequestsSession(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	report, err := s.reportUnsubscribeRequest(r.Context(), session, viewer, hidden, r.PathValue("event_id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if report != nil {
		s.Publish(r.Context(), *report)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) reportUnsubscribeRequest(ctx context.Context, session model.Actor, viewer model.Viewer, hidden bool, eventID string) (*model.Event, error) {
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
	unseen, err := unseenUnsubscribeRequests(ctx, tx, viewer, []int64{requestID})
	if err != nil {
		return nil, err
	}
	if len(unseen) != 0 {
		return nil, missing
	}
	if err := s.Deps.Events.LockOwners(ctx, tx, own.Event(session)); err != nil {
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
	report, err := s.AppendEvent(ctx, tx, model.SubscriptionRemoved.New(own.Event(session), session, model.SubscriptionRemovedEventPayload{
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
