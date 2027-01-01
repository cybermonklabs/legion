package checks

import (
	"context"

	"errors"

	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture"

	"fmt"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
)

var (
	architectureSourceMissingRefusal = apicode.Refusal{Condition: apicode.ArchitectureSourceMissing, Code: apicode.SourceNotFound}
	specSourceMissingRefusal         = apicode.Refusal{Condition: apicode.SpecSourceMissing, Code: apicode.SourceNotFound}
	projectHasNoSourceRefusal        = apicode.Refusal{Condition: apicode.ProjectHasNoSource, Code: apicode.SourceNotFound}

	specReadCommitInvalidRefusal = apicode.Refusal{Condition: apicode.SpecReadCommitInvalid, Code: apicode.InvalidQuery}

	sourceUnreadableRefusal = apicode.Refusal{Condition: apicode.SourceUnreadable, Code: apicode.SourceAccess}
)

const architectureSourceText = "components how many components the project holds from it"

func (s *Server) getArchitectureTreeV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.getArchitectureTree(w, r)
}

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
	core.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.V2Query[architectureSourcesV2Query](r).PageQuery))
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
	core.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.V2Query[specSourcesV2Query](r).PageQuery))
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

type ArchitectureSyncV2Input struct {
	Repos []string `json:"repos"`
}

func (s *Server) syncArchitectureV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireProjectV2(w, r, key) {
		return
	}
	repos := core.V2Body[ArchitectureSyncV2Input](r).Repos
	if len(repos) == 0 {
		sources, ok := s.syncProjectSources(w, r)
		if !ok {
			return
		}
		core.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.PageQuery{}))
		return
	}
	held, err := NamedArchitectureSources(r.Context(), s.Deps.Store.Pool, key, repos)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sources := make([]model.ArchitectureSource, 0, len(held))
	for _, source := range held {
		synced, err := s.Deps.Architecture.Sync(r.Context(), key, source.Repo)
		switch {
		case errors.Is(err, architecture.ErrNoSource):
			s.WriteHandlerError(w, r, sourceNotFoundError(key, source.Repo))
			return
		case err != nil && synced.Project == "":
			s.WriteHandlerError(w, r, err)
			return
		}
		sources = append(sources, shownSource(r.Context(), synced))
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.PageQuery{}))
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

func projectSourcesRefusal(ctx context.Context, q core.Queryer, key string) error {
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from architecture_sources where project_key = $1)`, key).Scan(&held); err != nil {
		return fmt.Errorf("read whether %s holds an architecture source: %w", key, err)
	}
	if !held {
		return ProjectSourceMissingError(key)
	}
	return nil
}
