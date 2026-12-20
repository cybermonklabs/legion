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

// A project imports its component model from any number of sources, one per repository, and a
// source is addressed by its project and repository. Every route here is authAny: agents save,
// remove and refresh sources as people do, and a bearer save or removal names its session in
// actor.

// listArchitectureSources answers every source of every project, by project and then in the
// order each project's sources were added. Its /api/v2 route is one project's list, so its
// /api/v1 answer links each project it holds (dispatch://INFRA-4071/spec R3.1).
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

// listProjectArchitectureSources answers the project's sources in the order they were added. A
// project with none answers [], since whether a project has a model is a question with an
// ordinary negative answer; a project that does not exist is still a 404, so a mistyped key is
// reported rather than read as "no model".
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

// getArchitectureSource answers the singular read that dispatch clients older than this release
// make on every issue create: the project's first source in id order, or null when it has none
// (they read only whether it is null), and 404 for a project that does not exist. The CLI and the
// server ship separately, so a removed route turned every create into false "Could not check"
// advice (#1522 fixed the same skew); it stays until no such client is left.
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

// querySources reads the source rows the tail (a where and order by clause) selects.
func querySources(ctx context.Context, q queryer, tail string, args ...any) ([]model.ArchitectureSource, error) {
	rows, err := q.Query(ctx, `select `+architecture.SourceColumns+` from architecture_sources `+tail, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.ArchitectureSource, error) { return architecture.ScanSource(row) })
}

// putArchitectureSourceInput is the body of PUT
// /api/v1/projects/{key}/architecture-sources/{owner}/{repo} and of PUT
// /api/v2/projects/{key}/architecture-sources/{owner}/{repo} (putArchitectureSourceV2).
type putArchitectureSourceInput struct {
	Branch string       `json:"branch" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

// putArchitectureSource adds the repository in the path as a source of the project, or changes
// the branch of the source it already is. A re-save keeps the source's id and its components and
// resets its sync bookkeeping, so the next sync re-imports from the new branch.
func (s *server) putArchitectureSource(w http.ResponseWriter, r *http.Request) {
	var input putArchitectureSourceInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putArchitectureSourceFrom(w, r, input, nil)
}

// putArchitectureSourceFrom saves the source input names, the work both versions' PUT does once
// each has read its body. unchanged is /api/v2's no-op rule (dispatch://INFRA-4071/spec R8,
// architectureSourceSaveChangesNothing), asked of the source the project already has from the
// path's repository, read on the pool before the access check, with input as this save holds it,
// its branch trimmed: where it answers true, the source is answered as it stands and nothing is
// written - no access check, no reset of its bookkeeping, no event. /api/v1 passes nil, and
// re-saves it.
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

	// The access check, of the repository and of the branch, runs before any write: a value that
	// is not exactly the name of a branch the repository has (a commit SHA, a relative ref such as
	// main~1, HEAD, a refs/ path) is refused like a missing branch, and a failed re-PUT leaves the
	// stored source untouched.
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

// checkSourceAccess proves the GitHub App can read owner/name and that branch is the name of a
// branch it has, and answers the installation that reads it. Both kinds of source run it before
// a save writes anything: an architecture source (putArchitectureSourceFrom), whose sync refuses a
// missing branch the same way, so a save that skipped the branch would store a source no sync can
// import, and a spec source (putSpecSource), whose branch The Spec of the repository is read
// from. It reads the branch's exact ref (githubapp.Client.Branch), not the commit the sync's Ref
// resolves: GitHub's commits read takes any commit-ish, so a SHA or main~1 would pass it and be
// stored as the source's branch. A failure the caller must act on - no App key, no installation,
// no Contents: read, no such branch - is 409 SOURCE_ACCESS naming it; any other is returned as it
// is.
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

// sourceAccessError is err as checkSourceAccess answers it: 409 SOURCE_ACCESS for a failure the
// caller must act on, and any other error as it is.
func sourceAccessError(err error) error {
	if errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrNoContentsRead) || errors.Is(err, githubapp.ErrNoBranch) {
		return errorf(apicode.SourceAccess, "%s", err.Error())
	}
	return err
}

// deleteArchitectureSource removes the source and, in the same transaction, the model it
// projected: its components (by the components foreign key's cascade), their dependency
// edges (graph_edges loses their component arms with them) and the times recorded for them
// (component_facts). Every other source's components stay, and snapshots stay as history.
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

// deleteArchitectureSourceAs removes the path's source as actor, the work both versions' DELETE
// does once each has settled who sends it: 204, or 404 SOURCE_NOT_FOUND for a source the project
// does not have.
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

// syncArchitectureSource imports one source's model now, inline, and answers its updated row. A
// model or upstream failure is a 200 whose row carries last_error: the HTTP call itself succeeded
// and the source's previous projection is still up. Only a credential- or configuration-shaped
// failure — no App key, no installation, no Contents: read, no such branch — is a 409 the caller
// must act on.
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
		// Sync could not even record the failure on the row: the database, not
		// the model or GitHub, is what broke.
		s.writeHandlerError(w, r, err)
	case architecture.IsAccessFailure(err):
		writeError(w, r, apicode.SourceAccess, err.Error())
	default:
		WriteJSON(w, http.StatusOK, source)
	}
}

// syncArchitectureSources imports every source of the project now, inline, each attempted
// whatever an earlier one did, and answers every row in the order the sources were added. Each
// failure, an access failure included, is on its own row's last_error; the call answers 200
// because the import was attempted and recorded. Only a failure that could not be recorded on its
// row is a 500.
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

// syncSingularArchitectureSource answers the singular sync that `dispatch architecture-sync`
// from dispatch clients older than this release makes. It imports every source as
// syncArchitectureSources does and answers one row in the shape those clients read: the first
// row in id order whose last_error is set, or the first row when none failed, so a failure on any
// source reaches them. A project with no source is a 404 SOURCE_NOT_FOUND, and a failure that
// could not be recorded is a 500, as before. An access failure (no installation, no Contents:
// read, no such branch) was a 409 SOURCE_ACCESS; it is now recorded on its row, so it answers
// 200 with that row's last_error, which those clients print as "Sync failed for ...". It stays
// until no such client is left.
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

// syncProjectSources imports every source of the request's project and answers the rows in id
// order, at least one. When there is nothing to answer it writes the error itself and reports
// false: 404 SOURCE_NOT_FOUND for a project with no source, and an import that recorded nothing
// as writeUnrecordedImport answers it.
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

// architectureImport is how an import of an architecture source ended, as a sync answers it. It
// holds no error, so no refusal beneath the import can reach a sync's answer: a failure the
// import recorded is answered by its row, and one it could not record is judged and logged where
// the import is called (unrecordedImport).
type architectureImport int

const (
	// importRecorded is an import whose row records how it ended, imported or failed with the
	// failure on last_error, which a sync answers 200 with the row.
	importRecorded architectureImport = iota
	// importNoSource is an import that found no source to import: 404 SOURCE_NOT_FOUND.
	importNoSource
	// importCanceled is an import a cancel ended before it recorded anything.
	importCanceled
	// importFailed is an import that failed otherwise and recorded nothing.
	importFailed
)

// importArchitectureSource imports the project key's source from repo
// (architecture.Importer.Sync) and answers its row as the import left it, beside how the import
// ended (importEnded).
func (s *server) importArchitectureSource(ctx context.Context, key, repo string) (model.ArchitectureSource, architectureImport) {
	source, err := s.deps.Architecture.Sync(ctx, key, repo)
	return source, s.importEnded(ctx, key, source, err)
}

// importProjectSources imports every source of the project key
// (architecture.Importer.SyncProject) and answers, in id order, each one's row as its import left
// it, beside how the project's import ended: importNoSource where the project holds no source, or
// none is left once each is imported; where the listing of its sources or the import of one of
// them recorded nothing, how the first to record nothing ended (unrecordedImport), which is all a
// sync answers, so no later one is logged; and importRecorded otherwise.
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

// importEnded is how an import of a source of the project key that answered source and err
// ended: importNoSource where it found no source (architecture.ErrNoSource); where it answered
// no row, having failed to record its failure, how it failed (unrecordedImport); and else
// importRecorded.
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

// unrecordedImport is how an import of the project key's sources that failed with err and
// recorded nothing ended: importCanceled where err is a cancel, and importFailed otherwise, whose
// cause it logs (logUnrecordedImport). It reads err and not whether ctx has ended since: a failure
// that lands as the client leaves is still that failure (accesslog.ClosedByClient).
func (s *server) unrecordedImport(ctx context.Context, key string, err error) architectureImport {
	if errors.Is(err, context.Canceled) {
		return importCanceled
	}
	s.logUnrecordedImport(ctx, key, err)
	return importFailed
}

// logUnrecordedImport writes the ERROR line writeHandlerError writes for a server fault
// (logHandlerError), naming the project key beside err, the failure of an import of its sources
// that recorded nothing: the sync answers that failure without err (writeUnrecordedImport), so
// this line is the only one that names its cause.
func (s *server) logUnrecordedImport(ctx context.Context, key string, err error) {
	args := []any{"project", key, "error", docs.LoggedFault(err)}
	if route := accesslog.RouteOf(ctx); route != "" {
		args = append(args, "route", route)
	}
	s.log().Error("dispatch: API handler failed", args...)
}

// writeUnrecordedImport answers a sync whose import ended having recorded nothing, and reports
// whether it did. A cancel is answered as writeHandlerError answers context.Canceled: a request
// its client closed is logged as closed by its client (accesslog.ClosedByClient), and any other
// cancel is a server fault. Any other failure is 500 INTERNAL with no ERROR line of its own, since
// logUnrecordedImport wrote the one that names its cause.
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

// sourceNotFoundError is the 404 SOURCE_NOT_FOUND of a source from repo the project key does not
// hold.
func sourceNotFoundError(key, repo string) *apiError {
	return errorf(apicode.SourceNotFound, "no architecture source from %s configured for %s", repo, key)
}

// sourcePathRepo reads the {owner}/{repo} path segments as parseSourceRepo reads a repository.
func sourcePathRepo(r *http.Request) (owner, name string, err error) {
	return parseSourceRepo(r.PathValue("owner") + "/" + r.PathValue("repo"))
}

// parseSourceRepo reads raw, trimmed of the space around it, as a repository GitHub could hold, in
// the form an issue's own repository is stored, and answers that form's halves:
// refs.ParseGitHubRepo, which lower-cases it, trims one trailing `.git` and holds the result to
// GitHub's names, so a stored name puts no `..` into a GitHub path. Any other raw is 400
// SOURCE_INPUT. A source's repository, the App installation read's path (githubRepoPath) and the
// delivery settings' deploy repository are each read through it.
func parseSourceRepo(raw string) (owner, name string, err error) {
	owner, name, err = refs.ParseGitHubRepo(strings.TrimSpace(raw))
	if err != nil {
		return "", "", errorf(apicode.SourceInput, "repository must be owner/name, got %q", raw)
	}
	return owner, name, nil
}
