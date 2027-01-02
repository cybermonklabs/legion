package conversations

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/broadcasts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	total, err := s.countBroadcasts(ctx)
	if err != nil {
		return nil, fmt.Errorf("count the broadcasts: %w", err)
	}
	summaries, err := s.broadcastSummaries(ctx, wantsTrees(ctx), in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	return &broadcasts.ListAnswer{Body: core.NewPage(summaries, total, core.PageQuery{Limit: in.Limit, Offset: in.Offset})}, nil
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
