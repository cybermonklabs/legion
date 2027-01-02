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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

var (
	unsubscribeRequestProjectsStatement = `
	select request.id, coalesce(` + access.KeyProjectSQL("request.issue_key") + `, null::text) from events request
	left join artifacts document on document.id = request.artifact_id
	where request.id = any($1::bigint[])`
	hiddenRequestProjectsStatement = `
	select coalesce(array_agg(project), '{}') from unnest($1::text[]) project
	where ` + access.HiddenProjectClause("project", "$2")
)

func (s *Server) unsubscribeRequestsSession(w http.ResponseWriter, r *http.Request, named *model.Actor) (session model.Actor, viewer model.Viewer, hidden, ok bool) {
	viewer = *model.ServerViewer
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, viewer, false, false
	}
	var err error
	if named != nil && named.Kind == "session" && named.ID == r.PathValue("session_id") {
		viewer, hidden, err = s.NamedSessionViewer(r.Context(), caller, named.ID)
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

func seenUnsubscribeRequests(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, viewer model.Viewer, recorded []int64) ([]int64, error) {
	if len(recorded) == 0 || access.SeesEveryRow(viewer) {
		return recorded, nil
	}
	defer access.Span(ctx)()
	type requestProject struct {
		ID      int64
		Project *string
	}
	rows, err := q.Query(ctx, unsubscribeRequestProjectsStatement, recorded)
	if err != nil {
		return nil, fmt.Errorf("read the projects of unsubscribe requests: %w", err)
	}
	requests, err := pgx.CollectRows(rows, pgx.RowToStructByPos[requestProject])
	if err != nil {
		return nil, fmt.Errorf("read the projects of unsubscribe requests: %w", err)
	}
	projects := make([]*string, len(requests))
	for index, request := range requests {
		projects[index] = request.Project
	}
	var hidden []string
	if err := q.QueryRow(ctx, hiddenRequestProjectsStatement, projects, access.VisibilityArgument(viewer)).Scan(&hidden); err != nil {
		return nil, fmt.Errorf("read which projects of unsubscribe requests the caller may not see: %w", err)
	}
	var seen []int64
	for _, request := range requests {
		if request.Project == nil || !slices.Contains(hidden, *request.Project) {
			seen = append(seen, request.ID)
		}
	}
	return seen, nil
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
	seen, err := seenUnsubscribeRequests(r.Context(), pool, viewer, recorded)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	open := make([]unsubscribeRequest, 0, len(requests))
	for _, request := range requests {
		if request.Open && slices.Contains(seen, request.ID) {
			open = append(open, unsubscribeRequest{
				EventID: events.EnvelopeEventID(request.ID), Topics: request.Topics, RequestedAt: request.RequestedAt,
			})
		}
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(open, core.V2Query[unsubscribeRequestsV2Query](r).PageQuery))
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
	var own core.Owner
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		own = core.Owner{}
		err := tx.QueryRow(ctx, `
			select issue_key, artifact_id::text from events
			where id = $1 and (issue_key is not null or artifact_id is not null)
			  and type in ('subscription.removed', 'subscription.remove_requested') and `+subscriptionSessionColumn+` = $2
			  and payload -> 'reported' is distinct from 'true'::jsonb
		`, requestID, session.ID).Scan(&own.IssueKey, &own.ArtifactID)
		if errors.Is(err, pgx.ErrNoRows) {
			return missing
		}
		if err != nil {
			return fmt.Errorf("read the owner of event %d: %w", requestID, err)
		}
		seen, err := seenUnsubscribeRequests(ctx, tx, viewer, []int64{requestID})
		if err != nil {
			return err
		}
		if len(seen) == 0 {
			return missing
		}
		return s.Deps.Events.LockOwners(ctx, tx, own.Event(session))
	})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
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
