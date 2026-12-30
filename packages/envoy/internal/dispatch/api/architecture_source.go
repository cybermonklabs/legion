package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) listArchitectureSources(w http.ResponseWriter, r *http.Request) {
	sources, err := querySources(r.Context(), s.Deps.Store.Pool, `order by project_key, id`)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, source := range sources {
		core.SuccessorValue(r, "key", source.Project)
	}
	core.WriteJSON(w, http.StatusOK, sources)
}

func (s *server) listProjectArchitectureSources(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	sources, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 order by id`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(sources) == 0 {
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	core.WriteJSON(w, http.StatusOK, sources)
}

func (s *server) getArchitectureSource(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	s.Log().Warn("dispatch: GET /api/v1/projects/{key}/architecture-source called by a dispatch client older than this release; upgrade it, the route will be removed", "project", key)
	sources, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 order by id limit 1`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(sources) == 0 {
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, nil)
		return
	}
	core.WriteJSON(w, http.StatusOK, sources[0])
}

func querySources(ctx context.Context, q core.Queryer, tail string, args ...any) ([]model.ArchitectureSource, error) {
	rows, err := q.Query(ctx, `select `+architecture.SourceColumns+` from architecture_sources `+tail, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.ArchitectureSource, error) { return architecture.ScanSource(row) })
}

type putArchitectureSourceInput struct {
	Branch string       `json:"branch" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *server) putArchitectureSource(w http.ResponseWriter, r *http.Request) {
	var input putArchitectureSourceInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.putArchitectureSourceFrom(w, r, input, nil)
}

func (s *server) putArchitectureSourceFrom(w http.ResponseWriter, r *http.Request, input putArchitectureSourceInput, unchanged func(stored model.ArchitectureSource, input putArchitectureSourceInput) bool) {
	key := r.PathValue("key")
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.Branch = strings.TrimSpace(input.Branch)
	if input.Branch == "" {
		core.WriteError(w, r, apicode.SourceInput, "branch is required")
		return
	}
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if unchanged != nil {
		stored, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 and repo = $2`, key, owner+"/"+name)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if len(stored) == 1 && unchanged(stored[0], input) {
			core.WriteJSON(w, http.StatusOK, stored[0])
			return
		}
	}

	installationID, err := s.checkSourceAccess(r.Context(), owner, name, input.Branch)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	actorJSON, err := core.EncodeJSON(actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	source, err := architecture.ScanSource(tx.QueryRow(r.Context(), `
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		values ($1, $2, $3, true, $4, $5)
		on conflict (project_key, repo) do update set
			branch = excluded.branch,
			enabled = true,
			installation_id = excluded.installation_id,
			created_by = excluded.created_by,
			last_sync_at = null,
			last_commit = null,
			last_tree_sha = null,
			last_error = null
		returning `+architecture.SourceColumns,
		key, owner+"/"+name, input.Branch, installationID, actorJSON))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, core.ProjectOwner(key).Event(
		"settings.architecture_source.updated", actor, map[string]any{"source": source, "deleted": false},
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	core.WriteJSON(w, http.StatusOK, source)
}

func (s *server) checkSourceAccess(ctx context.Context, owner, name, branch string) (int64, error) {
	check, err := s.Deps.GitHub.CheckSource(ctx, owner, name)
	if err != nil {
		return 0, sourceAccessError(err)
	}
	token, err := s.Deps.GitHub.Token(ctx, check.InstallationID)
	if err != nil {
		return 0, sourceAccessError(err)
	}
	if _, err := s.Deps.GitHub.Branch(ctx, token, owner, name, branch); err != nil {
		return 0, sourceAccessError(err)
	}
	return check.InstallationID, nil
}

func sourceAccessError(err error) error {
	if errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrNoContentsRead) || errors.Is(err, githubapp.ErrNoBranch) {
		return core.Errorf(apicode.SourceAccess, "%s", err.Error())
	}
	return err
}

func (s *server) deleteArchitectureSource(w http.ResponseWriter, r *http.Request) {
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deleteArchitectureSourceAs(w, r, actor)
}

func (s *server) deleteArchitectureSourceAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	key := r.PathValue("key")
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	source, err := architecture.ScanSource(tx.QueryRow(r.Context(), `
		delete from architecture_sources where project_key = $1 and repo = $2
		returning `+architecture.SourceColumns,
		key, repo))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, sourceNotFoundError(key, repo))
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := architecture.DeleteOrphanComponentFacts(r.Context(), tx, source.Project); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, core.ProjectOwner(key).Event(
		"settings.architecture_source.updated", actor, map[string]any{"source": source, "deleted": true},
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) syncArchitectureSource(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	source, err := s.syncVisibleArchitectureSource(r.Context(), key, repo)
	switch {
	case err == nil:
		core.WriteJSON(w, http.StatusOK, source)
	case errors.Is(err, architecture.ErrNoSource):
		s.WriteHandlerError(w, r, sourceNotFoundError(key, repo))
	case source.Project == "":
		s.WriteHandlerError(w, r, err)
	case architecture.IsAccessFailure(err):
		core.WriteError(w, r, apicode.SourceAccess, err.Error())
	default:
		core.WriteJSON(w, http.StatusOK, source)
	}
}

func (s *server) syncArchitectureSources(w http.ResponseWriter, r *http.Request) {
	sources, ok := s.syncProjectSources(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, sources)
}

func (s *server) syncSingularArchitectureSource(w http.ResponseWriter, r *http.Request) {
	s.Log().Warn("dispatch: POST /api/v1/projects/{key}/architecture-source/sync called by a dispatch client older than this release; upgrade it, the route will be removed", "project", r.PathValue("key"))
	sources, ok := s.syncProjectSources(w, r)
	if !ok {
		return
	}
	answer := sources[0]
	for _, source := range sources {
		if source.LastError != nil {
			answer = source
			break
		}
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) syncProjectSources(w http.ResponseWriter, r *http.Request) ([]model.ArchitectureSource, bool) {
	key := r.PathValue("key")
	held, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 order by id`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	sources := make([]model.ArchitectureSource, 0, len(held))
	var failed error
	for _, source := range held {
		synced, err := s.syncVisibleArchitectureSource(r.Context(), key, source.Repo)
		if errors.Is(err, architecture.ErrNoSource) {
			continue
		}
		if err != nil && synced.Project == "" {
			if failed == nil {
				failed = err
			}
			continue
		}
		sources = append(sources, synced)
	}
	if failed != nil {
		s.WriteHandlerError(w, r, failed)
		return nil, false
	}
	if len(sources) == 0 {
		s.WriteHandlerError(w, r, projectSourceMissingError(key))
		return nil, false
	}
	return sources, true
}

func projectSourceMissingError(key string) *apicode.Refused {
	return core.Errorf(apicode.SourceNotFound, "no architecture source configured for %s", key)
}

func sourceNotFoundError(key, repo string) *apicode.Refused {
	return core.Errorf(apicode.SourceNotFound, "no architecture source from %s configured for %s", repo, key)
}

func sourcePathRepo(r *http.Request) (owner, name string, err error) {
	return core.ParseSourceRepo(r.PathValue("owner") + "/" + r.PathValue("repo"))
}

// syncVisibleArchitectureSource syncs one source and answers it as the caller reads it afterwards. A source that the caller
// may not see is none, and is not synced.
func (s *server) syncVisibleArchitectureSource(ctx context.Context, project, repo string) (model.ArchitectureSource, error) {
	read := func() (model.ArchitectureSource, error) {
		sources, err := querySources(ctx, s.Deps.Store.Pool, `where project_key = $1 and repo = $2`, project, repo)
		if err != nil {
			return model.ArchitectureSource{}, err
		}
		if len(sources) == 0 {
			return model.ArchitectureSource{}, architecture.ErrNoSource
		}
		return sources[0], nil
	}
	if _, err := read(); err != nil {
		return model.ArchitectureSource{}, err
	}
	synced, syncErr := s.Deps.Architecture.Sync(ctx, project, repo)
	source, err := read()
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if syncErr != nil && synced.Project == "" {
		return model.ArchitectureSource{}, syncErr
	}
	return source, syncErr
}
