package checks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

func (s *Server) listArchitectureSources(w http.ResponseWriter, r *http.Request) {
	seen, arguments := core.ProjectRowsSeen(r.Context(), "project_key")
	sources, err := querySources(r.Context(), s.Deps.Store.Pool, `where true`+seen+` order by project_key, id`, arguments...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, source := range sources {
		core.SuccessorValue(r, "key", source.Project)
	}
	routing.WriteJSON(w, http.StatusOK, sources)
}

func (s *Server) listProjectArchitectureSources(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	sources, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 order by id`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(sources) == 0 {
		if err := access.RequireProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	routing.WriteJSON(w, http.StatusOK, sources)
}

func (s *Server) getArchitectureSource(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	s.Log().Warn("dispatch: GET /api/v1/projects/{key}/architecture-source called by a dispatch client older than this release; upgrade it, the route will be removed", "project", key)
	sources, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 order by id limit 1`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(sources) == 0 {
		if err := access.RequireProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, nil)
		return
	}
	routing.WriteJSON(w, http.StatusOK, sources[0])
}

func querySources(ctx context.Context, q core.Queryer, tail string, args ...any) ([]model.ArchitectureSource, error) {
	rows, err := q.Query(ctx, `select `+architecture.SourceColumns+` from architecture_sources `+tail, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.ArchitectureSource, error) {
		source, err := architecture.ScanSource(row)
		return shownSource(ctx, source), err
	})
}

type putArchitectureSourceInput struct {
	Branch string       `json:"branch" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *Server) putArchitectureSource(w http.ResponseWriter, r *http.Request) {
	var input putArchitectureSourceInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.putArchitectureSourceFrom(w, r, input, nil)
}

func (s *Server) putArchitectureSourceFrom(w http.ResponseWriter, r *http.Request, input putArchitectureSourceInput, unchanged func(stored model.ArchitectureSource, input putArchitectureSourceInput) bool) {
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
	repo := owner + "/" + name
	input.Branch = strings.TrimSpace(input.Branch)
	if input.Branch == "" {
		core.WriteError(w, r, apicode.SourceInput, "branch is required")
		return
	}
	if err := access.RequireProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if unchanged != nil {
		stored, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 and repo = $2`, key, repo)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if len(stored) == 1 && unchanged(stored[0], input) {
			routing.WriteJSON(w, http.StatusOK, stored[0])
			return
		}
	}

	access, branchHead, err := s.CheckSourceAccess(r.Context(), core.RequestAPIVersion(r), owner, name, input.Branch)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	tx, err := s.beginSourceWrite(r.Context(), key, owner+"/"+name)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	source, event, keepImport, err := s.saveArchitectureSource(r.Context(), tx, actor, key, repo, input.Branch, access, branchHead)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	if !keepImport {
		s.Deps.Architecture.Wake()
	}
	routing.WriteJSON(w, http.StatusOK, source)
}

func (s *Server) saveArchitectureSource(
	ctx context.Context, tx pgx.Tx, actor model.Actor, key, repo, branch string, check githubapp.Source, branchHead string,
) (source model.ArchitectureSource, event model.Event, kept bool, err error) {
	actorJSON, err := core.EncodeJSON(actor)
	if err != nil {
		return model.ArchitectureSource{}, model.Event{}, false, err
	}
	saveSource := func(allowReuse bool) (model.ArchitectureSource, error) {
		return architecture.ScanSource(tx.QueryRow(ctx, `
			insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by,
				read_owed_at, read_marks, read_retry_at)
			values ($1, $2, $3, true, $4, $5, now(), 1, now() + interval '5 minutes')
			on conflict (project_key, repo) do update set
				branch = excluded.branch,
				enabled = true,
				installation_id = excluded.installation_id,
				created_by = excluded.created_by,
				last_sync_at = null,
				last_commit = null,
				last_tree_sha = null,
				last_error = null,
				last_error_class = null
			where not (
				$7::boolean
				and architecture_sources.enabled
				and architecture_sources.branch = excluded.branch
				and architecture_sources.installation_id = excluded.installation_id
				and architecture_sources.last_commit is not distinct from $6::text
				and architecture_sources.last_error is null
				and architecture_sources.last_sync_at is not null
				and architecture_sources.succeeded_at is not distinct from architecture_sources.last_sync_at
				and architecture_sources.read_owed_at is null
				and architecture_sources.grant_owed_at is null
				and architecture_sources.read_claim is null
			)
			returning `+architecture.SourceColumns,
			key, repo, branch, check.InstallationID, actorJSON, branchHead, allowReuse))
	}
	source, err = saveSource(check.DefaultBranch == branch)
	if errors.Is(err, pgx.ErrNoRows) {
		source, err = architecture.ScanSource(tx.QueryRow(ctx, `
			update architecture_sources
			set created_by = $3, settings_saves = settings_saves + 1
			where project_key = $1 and repo = $2
			  and exists (select 1 from ci_check_map_heads
				where repo = $4 and map_id is not null and commit_sha = $5)
			  and not exists (
				select 1 from components c
				join component_depends d on d.project_key = c.project_key and d.from_id = c.id
				where c.project_key = architecture_sources.project_key and c.source_id = architecture_sources.id
				  and d.kind is null)
			returning `+architecture.SourceColumns,
			key, repo, actorJSON, refs.RepoKey(repo), branchHead))
		kept = err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			source, err = saveSource(false)
		}
	}
	if err != nil {
		return model.ArchitectureSource{}, model.Event{}, false, err
	}
	event, err = s.AppendEvent(ctx, tx, model.ArchitectureSourceUpdated.New(
		model.Event{ProjectKey: &key}, actor, model.ArchitectureSourceEventPayload{Source: source},
	))
	if err != nil {
		return model.ArchitectureSource{}, model.Event{}, false, err
	}
	return source, event, kept, nil
}

func (s *Server) removeArchitectureSource(ctx context.Context, tx pgx.Tx, actor model.Actor, key, repo string) (model.Event, error) {
	source, err := architecture.ScanSource(tx.QueryRow(ctx, `
		delete from architecture_sources where project_key = $1 and repo = $2
		returning `+architecture.SourceColumns,
		key, repo))
	if err != nil {
		return model.Event{}, err
	}
	if err := architecture.DeleteOrphanComponentFacts(ctx, tx, source.Project); err != nil {
		return model.Event{}, err
	}
	return s.AppendEvent(ctx, tx, model.ArchitectureSourceUpdated.New(
		model.Event{ProjectKey: &key}, actor, model.ArchitectureSourceEventPayload{Source: source, Deleted: true},
	))
}

func (s *Server) beginSourceWrite(ctx context.Context, project, repo string) (pgx.Tx, error) {
	return s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
			return err
		}
		_, err := store.LockRows(ctx, tx, `select 1 from architecture_sources where project_key = $1 and repo = $2 for update`, project, repo)
		return err
	})
}

func (s *Server) CheckSourceAccess(ctx context.Context, version core.ApiVersion, owner, name, branch string) (githubapp.Source, string, error) {
	check, err := s.Deps.GitHub.CheckSource(ctx, owner, name)
	if err != nil {
		return githubapp.Source{}, "", s.SourceAccessError(ctx, version, err, owner+"/"+name, branch)
	}
	token, err := s.Deps.GitHub.Token(ctx, check.InstallationID)
	if err != nil {
		return githubapp.Source{}, "", s.SourceAccessError(ctx, version, err, owner+"/"+name, branch)
	}
	head, err := s.Deps.GitHub.Branch(ctx, token, owner, name, branch)
	if err != nil {
		return githubapp.Source{}, "", s.SourceAccessError(ctx, version, err, owner+"/"+name, branch)
	}
	return check, head, nil
}

func (s *Server) SourceAccessError(ctx context.Context, version core.ApiVersion, err error, repo, branch string) error {
	if words := architecture.AccessWords(err); words != "" {
		s.LogSourceAccess(ctx, err)
		return core.Errorf(apicode.SourceAccess, "%s", sourceAccessMessage(words, repo, branch))
	}
	if version != core.ApiV2 || !sourceCheckUnanswered(ctx, err) {
		return err
	}
	s.Log().Warn("dispatch: GitHub did not answer a source's access check",
		append([]any{"code", apicode.GitHubUnreadable.Name(), "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
	refusal := core.Errorf(apicode.GitHubUnreadable, "GitHub did not answer the check that Dispatch can read branch %s of %s. Nothing was saved", branch, repo)
	if limited, ok := githubapp.AsRateLimit(err); ok && limited.Wait > 0 {
		refusal.RetryAfter = ratelimit.RetryAfterSeconds(limited.Wait)
	}
	return refusal
}

func sourceCheckUnanswered(ctx context.Context, err error) bool {
	_, broken := errors.AsType[*githubapp.ResponseReadError](err)
	return githubreads.Unanswered(err) || broken && ctx.Err() == nil
}

func (s *Server) LogSourceAccess(ctx context.Context, err error) {
	s.Log().Warn("dispatch: GitHub refused a source's access check",
		append([]any{"code", apicode.SourceAccess.Name(), "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
}

func sourceAccessMessage(words, repo, branch string) string {
	return fmt.Sprintf("Dispatch cannot read branch %s of %s: %s", branch, repo, words)
}

func (s *Server) deleteArchitectureSource(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) deleteArchitectureSourceAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	key := r.PathValue("key")
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	tx, err := s.beginSourceWrite(r.Context(), key, repo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.removeArchitectureSource(r.Context(), tx, actor, key, repo)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, sourceNotFoundError(key, repo))
			return
		}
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

func (s *Server) syncArchitectureSource(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	source, err := s.Deps.Architecture.Sync(r.Context(), key, repo)
	source = shownSource(r.Context(), source)
	switch {
	case err == nil:
		routing.WriteJSON(w, http.StatusOK, source)
	case errors.Is(err, architecture.ErrNoSource):
		s.WriteHandlerError(w, r, sourceNotFoundError(key, repo))
	case source.Project == "":
		s.WriteHandlerError(w, r, err)
	case architecture.IsAccessFailure(err):
		s.LogSourceAccess(r.Context(), err)
		core.WriteError(w, r, apicode.SourceAccess, sourceAccessMessage(architecture.AccessWords(err), repo, source.Branch))
	default:
		routing.WriteJSON(w, http.StatusOK, source)
	}
}

func (s *Server) syncArchitectureSources(w http.ResponseWriter, r *http.Request) {
	sources, err := s.syncProjectSources(r.Context(), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, sources)
}

func (s *Server) syncSingularArchitectureSource(w http.ResponseWriter, r *http.Request) {
	s.Log().Warn("dispatch: POST /api/v1/projects/{key}/architecture-source/sync called by a dispatch client older than this release; upgrade it, the route will be removed", "project", r.PathValue("key"))
	sources, err := s.syncProjectSources(r.Context(), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := sources[0]
	for _, source := range sources {
		if source.LastError != nil {
			answer = source
			break
		}
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) syncProjectSources(ctx context.Context, key string) ([]model.ArchitectureSource, error) {
	results, err := s.Deps.Architecture.SyncProject(ctx, key)
	if errors.Is(err, architecture.ErrNoSource) || (err == nil && len(results) == 0) {
		return nil, ProjectSourceMissingError(key)
	}
	if err != nil {
		return nil, err
	}
	sources := make([]model.ArchitectureSource, 0, len(results))
	for _, result := range results {
		if result.Err != nil && result.Source.Project == "" {
			return nil, result.Err
		}
		sources = append(sources, shownSource(ctx, result.Source))
	}
	return sources, nil
}

func (s *Server) syncNamedSources(ctx context.Context, key string, repos []string) ([]model.ArchitectureSource, error) {
	held, err := NamedArchitectureSources(ctx, s.StoreOf(ctx).Pool, key, repos)
	if err != nil {
		return nil, err
	}
	sources := make([]model.ArchitectureSource, 0, len(held))
	for _, source := range held {
		synced, err := s.Deps.Architecture.Sync(ctx, key, source.Repo)
		switch {
		case errors.Is(err, architecture.ErrNoSource):
			return nil, sourceNotFoundError(key, source.Repo)
		case err != nil && synced.Project == "":
			return nil, err
		}
		sources = append(sources, shownSource(ctx, synced))
	}
	return sources, nil
}

func shownSource(ctx context.Context, source model.ArchitectureSource) model.ArchitectureSource {
	source.CreatedBy = core.VisibleActor(ctx, source.Project, source.CreatedBy)
	return source
}

func ProjectSourceMissingError(key string) *apicode.Refused {
	return core.Errorf(apicode.SourceNotFound, "no architecture source configured for %s", key)
}

func sourceNotFoundError(key, repo string) *apicode.Refused {
	return core.Errorf(apicode.SourceNotFound, "no architecture source from %s configured for %s", repo, key)
}

func sourcePathRepo(r *http.Request) (owner, name string, err error) {
	return checkkit.ParseSourceRepo(r.PathValue("owner") + "/" + r.PathValue("repo"))
}
