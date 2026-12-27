package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) listArchitectureSources(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	sources, err := querySources(r.Context(), s.deps.Store.Pool, `order by project_key, id`)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for _, source := range sources {
		successorValue(r, "key", source.Project)
	}
	WriteJSON(w, http.StatusOK, sources)
}

func (s *server) listProjectArchitectureSources(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	sources, err := querySources(r.Context(), s.deps.Store.Pool, `where project_key = $1 order by id`, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(sources) == 0 {
		if err := s.deps.Store.Pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, sources)
}

func (s *server) getArchitectureSource(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	s.log().Warn("dispatch: GET /api/v1/projects/{key}/architecture-source called by a dispatch client older than this release; upgrade it, the route will be removed", "project", key)
	sources, err := querySources(r.Context(), s.deps.Store.Pool, `where project_key = $1 order by id limit 1`, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(sources) == 0 {
		if err := s.deps.Store.Pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, nil)
		return
	}
	WriteJSON(w, http.StatusOK, sources[0])
}

func querySources(ctx context.Context, q queryer, tail string, args ...any) ([]model.ArchitectureSource, error) {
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
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putArchitectureSourceFrom(w, r, input, nil)
}

func (s *server) putArchitectureSourceFrom(w http.ResponseWriter, r *http.Request, input putArchitectureSourceInput, unchanged func(stored model.ArchitectureSource, input putArchitectureSourceInput) bool) {
	key := r.PathValue("key")
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	input.Branch = strings.TrimSpace(input.Branch)
	if input.Branch == "" {
		writeError(w, r, apicode.SourceInput, "branch is required")
		return
	}
	if err := s.deps.Store.Pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if unchanged != nil {
		stored, err := querySources(r.Context(), s.deps.Store.Pool, `where project_key = $1 and repo = $2`, key, owner+"/"+name)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if len(stored) == 1 && unchanged(stored[0], input) {
			WriteJSON(w, http.StatusOK, stored[0])
			return
		}
	}

	installationID, err := s.checkSourceAccess(r.Context(), owner, name, input.Branch)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	actorJSON, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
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
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(r.Context(), tx, projectOwner(key).event(
		"settings.architecture_source.updated", actor, map[string]any{"source": source, "deleted": false},
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	WriteJSON(w, http.StatusOK, source)
}

func (s *server) checkSourceAccess(ctx context.Context, owner, name, branch string) (int64, error) {
	check, err := s.deps.GitHub.CheckSource(ctx, owner, name)
	if err != nil {
		return 0, sourceAccessError(err)
	}
	token, err := s.deps.GitHub.Token(ctx, check.InstallationID)
	if err != nil {
		return 0, sourceAccessError(err)
	}
	if _, err := s.deps.GitHub.Branch(ctx, token, owner, name, branch); err != nil {
		return 0, sourceAccessError(err)
	}
	return check.InstallationID, nil
}

func sourceAccessError(err error) error {
	if errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrNoContentsRead) || errors.Is(err, githubapp.ErrNoBranch) {
		return errorf(apicode.SourceAccess, "%s", err.Error())
	}
	return err
}

func (s *server) deleteArchitectureSource(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deleteArchitectureSourceAs(w, r, actor)
}

func (s *server) deleteArchitectureSourceAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	key := r.PathValue("key")
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	source, err := architecture.ScanSource(tx.QueryRow(r.Context(), `
		delete from architecture_sources where project_key = $1 and repo = $2
		returning `+architecture.SourceColumns,
		key, repo))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeSourceNotFound(w, r, key, repo)
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	if err := architecture.DeleteOrphanComponentFacts(r.Context(), tx, source.Project); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(r.Context(), tx, projectOwner(key).event(
		"settings.architecture_source.updated", actor, map[string]any{"source": source, "deleted": true},
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) syncArchitectureSource(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	source, err := s.deps.Architecture.Sync(r.Context(), key, repo)
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, source)
	case errors.Is(err, architecture.ErrNoSource):
		writeSourceNotFound(w, r, key, repo)
	case source.Project == "":
		s.writeHandlerError(w, r, err)
	case architecture.IsAccessFailure(err):
		writeError(w, r, apicode.SourceAccess, err.Error())
	default:
		WriteJSON(w, http.StatusOK, source)
	}
}

func (s *server) syncArchitectureSources(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	sources, ok := s.syncProjectSources(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, sources)
}

func (s *server) syncSingularArchitectureSource(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.log().Warn("dispatch: POST /api/v1/projects/{key}/architecture-source/sync called by a dispatch client older than this release; upgrade it, the route will be removed", "project", r.PathValue("key"))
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
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) syncProjectSources(w http.ResponseWriter, r *http.Request) ([]model.ArchitectureSource, bool) {
	key := r.PathValue("key")
	sources, ended := s.importProjectSources(r.Context(), key)
	if ended == importNoSource {
		writeError(w, r, apicode.SourceNotFound, "no architecture source configured for "+key)
		return nil, false
	}
	if s.writeUnrecordedImport(w, r, ended) {
		return nil, false
	}
	return sources, true
}

type architectureImport int

const (
	importRecorded architectureImport = iota
	importNoSource
	importCanceled
	importFailed
)

func (s *server) importArchitectureSource(ctx context.Context, key, repo string) (model.ArchitectureSource, architectureImport) {
	source, err := s.deps.Architecture.Sync(ctx, key, repo)
	return source, s.importEnded(ctx, key, source, err)
}

func (s *server) importProjectSources(ctx context.Context, key string) ([]model.ArchitectureSource, architectureImport) {
	results, err := s.deps.Architecture.SyncProject(ctx, key)
	switch {
	case errors.Is(err, architecture.ErrNoSource) || (err == nil && len(results) == 0):
		return nil, importNoSource
	case err != nil:
		return nil, s.unrecordedImport(ctx, key, err)
	}
	sources := make([]model.ArchitectureSource, 0, len(results))
	for _, result := range results {
		if result.Err != nil && result.Source.Project == "" {
			return nil, s.unrecordedImport(ctx, key, result.Err)
		}
		sources = append(sources, result.Source)
	}
	return sources, importRecorded
}

func (s *server) importEnded(ctx context.Context, key string, source model.ArchitectureSource, err error) architectureImport {
	switch {
	case err == nil:
		return importRecorded
	case errors.Is(err, architecture.ErrNoSource):
		return importNoSource
	case source.Project == "":
		return s.unrecordedImport(ctx, key, err)
	}
	return importRecorded
}

func (s *server) unrecordedImport(ctx context.Context, key string, err error) architectureImport {
	if errors.Is(err, context.Canceled) {
		return importCanceled
	}
	s.logUnrecordedImport(ctx, key, err)
	return importFailed
}

func (s *server) logUnrecordedImport(ctx context.Context, key string, err error) {
	args := []any{"project", key, "error", docs.LoggedFault(err)}
	if site := handlerSite("api.(*server).importArchitectureSource", "api.(*server).importProjectSources"); site != "" {
		args = append(args, "site", site)
	}
	if route := accesslog.RouteOf(ctx); route != "" {
		args = append(args, "route", route)
	}
	s.log().Error("dispatch: API handler failed", args...)
}

func (s *server) writeUnrecordedImport(w http.ResponseWriter, r *http.Request, ended architectureImport) bool {
	switch ended {
	case importCanceled:
		s.writeHandlerError(w, r, context.Canceled)
	case importFailed:
		writeError(w, r, apicode.InternalError, "internal server error")
	default:
		return false
	}
	return true
}

func writeSourceNotFound(w http.ResponseWriter, r *http.Request, key, repo string) {
	err := sourceNotFoundError(key, repo)
	writeError(w, r, err.code, err.message)
}

func sourceNotFoundError(key, repo string) *apiError {
	return errorf(apicode.SourceNotFound, "no architecture source from %s configured for %s", repo, key)
}

func sourcePathRepo(r *http.Request) (owner, name string, err error) {
	return parseSourceRepo(r.PathValue("owner") + "/" + r.PathValue("repo"))
}

func parseSourceRepo(raw string) (owner, name string, err error) {
	owner, name, err = refs.ParseGitHubRepo(strings.TrimSpace(raw))
	if err != nil {
		return "", "", errorf(apicode.SourceInput, "repository must be owner/name, got %q", raw)
	}
	return owner, name, nil
}
