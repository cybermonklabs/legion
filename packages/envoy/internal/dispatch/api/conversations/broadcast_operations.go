package conversations

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/broadcasts"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// BroadcastOperations binds the operations of the broadcasts to handlers that run on the server that
// server answers.
func BroadcastOperations(server func() *core.Server) []routing.Binding {
	handle := broadcastHandlers{server}
	return []routing.Binding{
		routing.Bind(broadcasts.List, handle.list, routing.Hooks{}),
		routing.Bind(broadcasts.Read, handle.read, routing.Hooks{}),
	}
}

type broadcastHandlers struct{ server func() *core.Server }

func (h broadcastHandlers) list(ctx context.Context, in *broadcasts.ListInput) (*broadcasts.ListAnswer, error) {
	s := &Server{Server: h.server()}
	if _, err := in.Callers().Person(); err != nil {
		return nil, err
	}
	page, err := broadcasts.Paging.Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	total, err := s.countBroadcasts(ctx)
	if err != nil {
		return nil, fmt.Errorf("count the broadcasts: %w", err)
	}
	rows, err := s.broadcastSummaries(ctx, wantsTrees(ctx), page)
	if err != nil {
		return nil, err
	}
	answer := &broadcasts.ListAnswer{Body: dispatchwire.List[broadcasts.BroadcastSummary]{Total: total}}
	answer.Body.Items, answer.Body.Next = keyset.Cut(page.Page, rows, func(sent broadcasts.BroadcastSummary) keyset.Place {
		return keyset.Place{keyset.IntegerValue(sent.CreatedAt.UnixMicro()), keyset.UUIDValue(uuid.MustParse(sent.ID))}
	})
	return answer, nil
}

func (h broadcastHandlers) read(ctx context.Context, in *broadcasts.ReadInput) (*broadcasts.ReadAnswer, error) {
	s, missing := &Server{Server: h.server()}, core.Errorf(apicode.BroadcastNotFound, "broadcast not found")
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(in.ID); err != nil {
		return nil, missing
	}
	who := person.(model.Actor)
	read, err := s.readBroadcast(ctx, who, in.ID, wantsTrees(ctx), &who)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && len(read.Recipients) == 0 && core.ViewerHidesRows(ctx) {
		return nil, missing
	}
	if err != nil {
		return nil, err
	}
	return &broadcasts.ReadAnswer{Body: read}, nil
}

func wantsTrees(ctx context.Context) bool {
	request, _ := routing.RequestOf(ctx)
	return request.Headers.Get(texttrees.Header) == "1"
}
