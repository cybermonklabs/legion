package delivery

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/deploys"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DeployOperations binds the operations of the deploys to handlers that run on the server that server
// answers.
func DeployOperations(server func() *core.Server) []routing.Binding {
	handle := deployHandlers{server}
	return []routing.Binding{
		routing.Bind(deploys.List, handle.list, routing.Hooks{}),
		routing.Bind(deploys.Create, handle.create, routing.Hooks{}),
	}
}

type deployHandlers struct{ server func() *core.Server }

func (h deployHandlers) list(ctx context.Context, in *deploys.ListInput) (*deploys.ListAnswer, error) {
	s := &Server{Server: h.server()}
	_, listed, err := s.deploysIn(ctx, in.Repo, deployKeyQuery{
		Program: in.Program, OriginRepositoryID: in.OriginRepositoryID,
		RunID: in.RunID, RunAttempt: in.RunAttempt, RecordKey: in.RecordKey,
	})
	if err != nil {
		return nil, err
	}
	return &deploys.ListAnswer{Body: routing.PageOf(listed, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})}, nil
}

func (h deployHandlers) create(ctx context.Context, in *deploys.CreateInput) (*deploys.Answer, error) {
	s := &Server{Server: h.server()}
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	deploy, created, err := s.recordDeploy(ctx, caller.(model.Actor), in.Body)
	if err != nil {
		return nil, err
	}
	answer := &deploys.Answer{Status: http.StatusOK, Body: deploy}
	if created {
		answer.Status = http.StatusCreated
	}
	return answer, nil
}
