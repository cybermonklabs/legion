package checks

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/speccheckresults"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// SpecCheckResultOperations binds the operations of the spec files' check results to handlers that run
// on the server that server answers.
func SpecCheckResultOperations(server func() *core.Server) []routing.Binding {
	handle := specCheckResultHandlers{server}
	return []routing.Binding{
		routing.Bind(speccheckresults.List, handle.list, routing.Hooks{}),
		routing.Bind(speccheckresults.Record, handle.record, routing.Hooks{Project: handle.project}),
	}
}

type specCheckResultHandlers struct{ server func() *core.Server }

func (h specCheckResultHandlers) project(ctx context.Context, path routing.PathValues) (string, bool, error) {
	s := h.server()
	return requestkit.Of(s).ProjectOfProject(ctx, s.Deps.Store.Pool, path)
}

func (h specCheckResultHandlers) list(ctx context.Context, in *speccheckresults.ListInput) (*speccheckresults.ListAnswer, error) {
	s := &Server{Server: h.server()}
	if _, err := s.LoadProject(ctx, s.Deps.Store.Pool, in.Key); err != nil {
		return nil, err
	}
	if err := specCommitRefusal(in.Commit, "results"); err != nil {
		return nil, err
	}
	results, err := specresults.Results(ctx, s.Deps.Store.Pool, in.Key, in.Commit, in.Check)
	if err != nil {
		return nil, err
	}
	return &speccheckresults.ListAnswer{Body: routing.PageOf(results, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})}, nil
}

func (h specCheckResultHandlers) record(ctx context.Context, in *speccheckresults.RecordInput) (*speccheckresults.RecordAnswer, error) {
	s := &Server{Server: h.server()}
	caller, err := admittedResultsToken(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.ResultRoleRefusal(ctx, in.Raw(), caller, "project", in.Key); err != nil {
		return nil, err
	}
	result, err := s.recordedSpecCheckResult(ctx, in.Key, caller.Credential, in.Body)
	if err != nil {
		return nil, err
	}
	return &speccheckresults.RecordAnswer{Body: result}, nil
}
