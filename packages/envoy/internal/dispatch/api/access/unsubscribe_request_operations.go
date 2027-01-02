package access

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/unsubscriberequests"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// UnsubscribeRequestOperations binds the operations of the unsubscribe requests to handlers that run on the
// server that server answers.
func UnsubscribeRequestOperations(server func() *core.Server) []routing.Binding {
	handle := unsubscribeRequestHandlers{server}
	return []routing.Binding{routing.Bind(unsubscriberequests.List, handle.list, routing.Hooks{})}
}

type unsubscribeRequestHandlers struct{ server func() *core.Server }

func (h unsubscribeRequestHandlers) list(ctx context.Context, in *unsubscriberequests.ListInput) (*unsubscriberequests.ListAnswer, error) {
	s := &Server{Server: h.server()}
	page, err := unsubscriberequests.Paging.Open(in.Page())
	if err != nil {
		return nil, err
	}
	admitted, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	caller := admitted.(model.Actor)
	var open []core.RecordedUnsubscribeRequest
	var hidden bool
	if err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		open, hidden, err = s.openUnsubscribeRequests(ctx, tx, caller, in.SessionID)
		return err
	}); err != nil {
		return nil, err
	}
	if hidden || !hidden {
		if err := s.CallerActsThroughSession(ctx, caller, in.SessionID); err != nil {
			return nil, err
		}
	}
	answer := &unsubscriberequests.ListAnswer{}
	answer.Body.Total = len(open)
	rows, next := keyset.Sort(page.Page, open, func(request core.RecordedUnsubscribeRequest) keyset.Place {
		return keyset.Place{keyset.IntegerValue(request.RequestedAt.UnixMicro()), keyset.IntegerValue(request.ID)}
	})
	answer.Body.Next, answer.Body.Items = next, make([]unsubscriberequests.UnsubscribeRequest, len(rows))
	for index, request := range rows {
		answer.Body.Items[index] = unsubscriberequests.UnsubscribeRequest{
			EventID: events.EnvelopeEventID(request.ID), Topics: request.Topics, RequestedAt: request.RequestedAt,
		}
	}
	return answer, nil
}

func (s *Server) openUnsubscribeRequests(ctx context.Context, tx pgx.Tx, caller model.Actor, session string) (requests []core.RecordedUnsubscribeRequest, hidden bool, err error) {
	viewer, hidden, err := s.NamedSessionViewerIn(ctx, tx, caller, session)
	if err != nil || hidden {
		return nil, hidden, err
	}
	if err := s.RefuseNamedConversationSession(ctx, tx, caller, session); err != nil {
		return nil, false, err
	}
	if err := store.AsOwnerIn(ctx, tx, store.OwnerFindsUnsubscribeRequests, func(q store.Queryer) (err error) {
		requests, err = core.UnsubscribeRequests(ctx, q, subscriptionSessionColumn, session)
		return err
	}); err != nil {
		return nil, false, err
	}
	requests = slices.DeleteFunc(requests, func(request core.RecordedUnsubscribeRequest) bool { return !request.Open })
	recorded := make([]int64, len(requests))
	for index, request := range requests {
		recorded[index] = request.ID
	}
	seen, err := seenUnsubscribeRequests(ctx, tx, viewer, recorded)
	if err != nil {
		return nil, false, err
	}
	return slices.DeleteFunc(requests, func(request core.RecordedUnsubscribeRequest) bool {
		return !slices.Contains(seen, request.ID)
	}), false, nil
}
