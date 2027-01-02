package checks

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/dispatchops/supersessions"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SupersessionOperations binds the write of a result's supersession to a handler that runs on the server
// that server answers.
func SupersessionOperations(server func() *core.Server) []routing.Binding {
	handle := supersessionHandlers{server}
	return []routing.Binding{
		routing.Bind(supersessions.Record, handle.record, routing.Hooks{
			Project: handle.project, AuthorizeStoredSuccess: handle.authorizeStored,
		}),
	}
}

type supersessionHandlers struct{ server func() *core.Server }

func (h supersessionHandlers) project(ctx context.Context, path routing.PathValues) (string, bool, error) {
	s := h.server()
	return requestkit.Of(s).ProjectOfCheckResult(ctx, s.Deps.Store.Pool, path)
}

// record begins where the gate of routing.CallerResultSupersession ends: the result exists, its caller
// reads it and can explain it, and only a person attests to a missing branch.
func (h supersessionHandlers) record(ctx context.Context, in *supersessions.RecordInput) (*supersessions.RecordAnswer, error) {
	s := &Server{Server: h.server()}
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	annotation, err := supersessionOf(in.Body, actor.(model.Actor))
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	callerProject, err := s.CallerProjectIn(ctx, request.Headers)
	if err != nil {
		return nil, err
	}
	annotation, err = s.recordResultSupersession(ctx, in.ID, annotation, callerProject)
	if err != nil {
		return nil, err
	}
	return &supersessions.RecordAnswer{Body: annotation}, nil
}

func (h supersessionHandlers) authorizeStored(ctx context.Context, _ *routing.Request, stored []byte) ([]byte, error) {
	var kept displaymodel.CheckResultSupersession
	if err := json.Unmarshal(stored, &kept); err != nil {
		return nil, err
	}
	seen, err := core.SeesResult(ctx, h.server().Deps.Store.Pool, kept.Supersedes)
	if err == nil && !seen {
		err = invalidSupersessionPair()
	}
	return stored, err
}
