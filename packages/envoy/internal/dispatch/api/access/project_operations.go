package access

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ProjectOperations binds the patch of a project and the operations on its access and its people to handlers that run on the server that
// server answers.
func ProjectOperations(server func() *core.Server) []routing.Binding {
	handle := projectHandlers{server}
	writes := routing.Hooks{Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		s := server()
		return requestkit.Of(s).ProjectOfProject(ctx, s.Database(), path)
	}}
	return []routing.Binding{
		routing.Bind(projects.Patch, handle.patch, writes),
		routing.Bind(projects.ReadAccess, handle.readAccess, routing.Hooks{}),
		routing.Bind(projects.ChangeAccess, handle.changeAccess, writes),
		routing.Bind(projects.AddPerson, handle.addPerson, writes),
		routing.Bind(projects.RemovePerson, handle.removePerson, writes),
	}
}

type projectHandlers struct{ server func() *core.Server }

func (h projectHandlers) readAccess(ctx context.Context, in *projects.AccessInput) (*projects.AccessAnswer, error) {
	answer, err := (&Server{Server: h.server()}).projectAccess(ctx, in.Key)
	if err != nil {
		return nil, err
	}
	return &projects.AccessAnswer{Body: answer}, nil
}

func (h projectHandlers) changeAccess(ctx context.Context, in *projects.ChangeAccessInput) (*projects.AccessAnswer, error) {
	by, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	answer, err := (&Server{Server: h.server()}).writeProjectAccess(ctx, by.(model.Actor), in.Key, in.Body.Owner, in.Body.Visibility)
	if err != nil {
		return nil, err
	}
	return &projects.AccessAnswer{Body: answer}, nil
}

func (h projectHandlers) addPerson(ctx context.Context, in *projects.PersonInput) (*projects.AccessAnswer, error) {
	return h.changePerson(ctx, in, (&Server{Server: h.server()}).addProjectPerson)
}

func (h projectHandlers) removePerson(ctx context.Context, in *projects.PersonInput) (*projects.AccessAnswer, error) {
	return h.changePerson(ctx, in, (&Server{Server: h.server()}).removeProjectPerson)
}

func (h projectHandlers) changePerson(ctx context.Context, in *projects.PersonInput,
	change func(ctx context.Context, by model.Actor, key, email string) (model.ProjectAccess, error)) (*projects.AccessAnswer, error) {
	by, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	answer, err := change(ctx, by.(model.Actor), in.Key, in.Email)
	if errors.Is(err, access.ErrPrincipalInput) {
		return nil, core.Errorf(apicode.InvalidInput, "path.email: %s", err)
	}
	if err != nil {
		return nil, err
	}
	return &projects.AccessAnswer{Body: answer}, nil
}
