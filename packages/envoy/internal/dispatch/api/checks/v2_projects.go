package checks

import (
	"context"

	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	sourceMissingRefusal = apicode.Refusal{Condition: apicode.SourceMissing, Code: apicode.SourceNotFound}

	specReadCommitInvalidRefusal = apicode.Refusal{Condition: apicode.SpecReadCommitInvalid, Code: apicode.InvalidQuery}

	sourceUnreadableRefusal = apicode.Refusal{Condition: apicode.SourceUnreadable, Code: apicode.SourceAccess}
)

const architectureSourceText = "components how many components the project holds from it"

type architectureSourcesV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listProjectArchitectureSourcesV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireProjectV2(w, r, key) {
		return
	}
	sources, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 order by id`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.V2Query[architectureSourcesV2Query](r).PageQuery))
}

func (s *Server) deleteArchitectureSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	actor, ok := s.RequireActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteArchitectureSourceAs(w, r, actor)
}

func (s *Server) putArchitectureSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.putArchitectureSourceFrom(w, r, core.V2Body[putArchitectureSourceInput](r), architectureSourceSaveChangesNothing)
}

func architectureSourceSaveChangesNothing(stored model.ArchitectureSource, input putArchitectureSourceInput) bool {
	return stored.Enabled &&
		apiform.ChangesNothing(input, putArchitectureSourceInput{Branch: stored.Branch, Actor: input.Actor}, apiform.NoSetterRecorded, "")
}

type specSourcesV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listProjectSpecSourcesV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireProjectV2(w, r, key) {
		return
	}
	sources, err := querySpecSources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 order by repo`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.V2Query[specSourcesV2Query](r).PageQuery))
}

func (s *Server) deleteSpecSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.deleteSpecSource(w, r)
}

func (s *Server) putSpecSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.putSpecSourceFrom(w, r, core.V2Body[putSpecSourceInput](r), specSourceSaveChangesNothing)
}

func specSourceSaveChangesNothing(stored model.SpecSource, input putSpecSourceInput) bool {
	return stored.Enabled &&
		apiform.ChangesNothing(input, putSpecSourceInput{Branch: stored.Branch, Actor: input.Actor}, apiform.NoSetterRecorded, "")
}

func NamedArchitectureSources(ctx context.Context, q core.Queryer, key string, repos []string) ([]model.ArchitectureSource, error) {
	named := make([]string, 0, len(repos))
	for _, raw := range repos {
		owner, name, err := checkkit.ParseSourceRepo(raw)
		if err != nil {
			return nil, err
		}
		if repo := owner + "/" + name; !slices.Contains(named, repo) {
			named = append(named, repo)
		}
	}
	held, err := querySources(ctx, q, `where project_key = $1 and repo = any($2) order by id`, key, named)
	if err != nil {
		return nil, err
	}
	for _, repo := range named {
		if !slices.ContainsFunc(held, func(source model.ArchitectureSource) bool { return source.Repo == repo }) {
			return nil, sourceNotFoundError(key, repo)
		}
	}
	return held, nil
}
