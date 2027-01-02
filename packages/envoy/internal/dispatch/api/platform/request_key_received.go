package platform

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/requestkeys"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RequestKeyOperations binds the reads of the request keys to handlers that run on the server that
// server answers.
func RequestKeyOperations(server func() *core.Server) []routing.Binding {
	received := func(_ context.Context, in *requestkeys.ReceivedInput) (*requestkeys.ReceivedAnswer, error) {
		return readRequestKeyReceived(server(), in)
	}
	return []routing.Binding{routing.Bind(requestkeys.Received, received, routing.Hooks{})}
}

func readRequestKeyReceived(s *core.Server, in *requestkeys.ReceivedInput) (*requestkeys.ReceivedAnswer, error) {
	caller, human, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	if !core.RequestKeyPattern.MatchString(in.Key) {
		return nil, apicode.Refuse(apicode.KeyInvalid, "the key must be 1 to %d letters, digits, '.', '_', ':' or '-'",
			contracts.IdempotencyKeyMax)
	}
	var one int
	if err := s.Deps.Store.Pool.QueryRow(context.Background(), "select 1 as read_by_the_handler").Scan(&one); err != nil {
		return nil, err
	}
	read, length, ok := s.Receiving.Received(core.ReceivingKey{Login: core.RequestKeyLogin(caller.(model.Actor), human), Key: in.Key})
	if !ok {
		return nil, apicode.Refuse(apicode.KeyNotReceiving, "this Dispatch process is reading no body of yours under that key")
	}
	return &requestkeys.ReceivedAnswer{
		CacheControl: "private, no-store",
		Body:         requestkeys.RequestKeyReceived{Received: read, Length: length},
	}, nil
}
