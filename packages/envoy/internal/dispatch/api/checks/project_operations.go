package checks

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// ProjectOperations binds the operations on the sources and the architecture of a project to handlers that run on the server that
// server answers.
func ProjectOperations(server func() *core.Server) []routing.Binding {
	handle := projectHandlers{server}
	writes := routing.Hooks{Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		s := server()
		return requestkit.Of(s).ProjectOfProject(ctx, s.Database(), path)
	}}
	return []routing.Binding{
		routing.Bind(projects.ReadArchitecture, handle.readArchitecture, routing.Hooks{}),
		routing.Bind(projects.SyncArchitecture, handle.syncArchitecture, writes),
		routing.Bind(projects.SetSource, handle.setSource, writes),
		routing.Bind(projects.RemoveSource, handle.removeSource, writes),
	}
}

type projectHandlers struct{ server func() *core.Server }

func (h projectHandlers) readArchitecture(ctx context.Context, in *projects.ArchitectureInput) (*projects.ArchitectureAnswer, error) {
	s := &Server{Server: h.server()}
	if _, err := s.LoadProject(ctx, s.StoreOf(ctx).Pool, in.Key); err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	tree, err := s.architectureTree(ctx, in.Key, texttrees.WantedBy(request.Headers))
	if err != nil {
		return nil, err
	}
	return &projects.ArchitectureAnswer{Body: tree}, nil
}

func (h projectHandlers) syncArchitecture(ctx context.Context, in *projects.SyncArchitectureInput) (*projects.SyncedArchitecture, error) {
	s := &Server{Server: h.server()}
	if _, err := s.LoadProject(ctx, s.StoreOf(ctx).Pool, in.Key); err != nil {
		return nil, err
	}
	var sources []model.ArchitectureSource
	var err error
	if in.Body != nil && len(in.Body.Repos) > 0 {
		sources, err = s.syncNamedSources(ctx, in.Key, in.Body.Repos)
	} else {
		sources, err = s.syncProjectSources(ctx, in.Key)
	}
	if err != nil {
		return nil, err
	}
	return &projects.SyncedArchitecture{Body: core.PageOf(sources, core.PageQuery{})}, nil
}

func (h projectHandlers) setSource(ctx context.Context, in *projects.SetSourceInput) (*projects.SourceAnswer, error) {
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	var wanted sourceBranches
	if part := in.Body.Architecture; part != nil {
		wanted.Architecture = &part.Branch
	}
	if part := in.Body.Spec; part != nil {
		wanted.Spec = &part.Branch
	}
	source, err := (&Server{Server: h.server()}).setProjectSource(ctx, actor.(model.Actor), in.Key, in.Owner, in.Repo, wanted)
	if err != nil {
		return nil, err
	}
	return &projects.SourceAnswer{Body: sourceAnswer(source)}, nil
}

func (h projectHandlers) removeSource(ctx context.Context, in *projects.RemoveSourceInput) (*struct{}, error) {
	actor, err := sourceRemover(in)
	if err != nil {
		return nil, err
	}
	return nil, (&Server{Server: h.server()}).removeProjectSource(ctx, actor, in.Key, in.Owner, in.Repo)
}

func sourceRemover(in *projects.RemoveSourceInput) (model.Actor, error) {
	callers := in.Callers()
	var named *model.Actor
	if in.Body != nil {
		named = in.Body.Actor
	}
	if !core.ActorNamesWriter(named) {
		caller, _, err := callers.Admitted()
		if err != nil {
			return model.Actor{}, err
		}
		if core.RouteScopeRefusal(caller.(model.Actor).Credential, core.V2PersonScope) == nil {
			person, err := callers.Person()
			if err != nil {
				return model.Actor{}, err
			}
			return person.(model.Actor), nil
		}
		if session := strings.TrimSpace(in.Address().Query().Get("session")); session != "" {
			named = &model.Actor{Kind: "session", ID: session}
		}
	}
	actor, err := callers.From(named)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

func sourceAnswer(source heldSource) projects.Source {
	answer := projects.Source{Repo: source.Repo}
	if held := source.Architecture; held != nil {
		answer.Architecture = &projects.SourceArchitecture{
			Branch: held.Branch, Enabled: held.Enabled, CreatedBy: held.CreatedBy, CreatedAt: held.CreatedAt,
			LastSyncAt: held.LastSyncAt, LastCommit: held.LastCommit, LastError: held.LastError, Components: held.Components,
		}
	}
	if held := source.Spec; held != nil {
		answer.Spec = &projects.SourceSpec{
			Branch: held.Branch, Enabled: held.Enabled, CreatedBy: held.CreatedBy, CreatedAt: held.CreatedAt, UpdatedAt: held.UpdatedAt,
		}
	}
	return answer
}
