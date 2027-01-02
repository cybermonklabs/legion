package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type putSpecSourceInput struct {
	Branch string       `json:"branch" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

const specSourceColumns = `project_key, repo, branch, enabled, created_by, created_at, updated_at`

func scanSpecSource(row pgx.Row) (model.SpecSource, error) {
	var source model.SpecSource
	var createdBy []byte
	if err := row.Scan(&source.Project, &source.Repo, &source.Branch, &source.Enabled, &createdBy, &source.CreatedAt, &source.UpdatedAt); err != nil {
		return model.SpecSource{}, err
	}
	if err := json.Unmarshal(createdBy, &source.CreatedBy); err != nil {
		return model.SpecSource{}, fmt.Errorf("decode the writer of a spec source: %w", err)
	}
	return source, nil
}

func (s *Server) putSpecSource(w http.ResponseWriter, r *http.Request) {
	var input putSpecSourceInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.putSpecSourceFrom(w, r, input, nil)
}

func (s *Server) putSpecSourceFrom(w http.ResponseWriter, r *http.Request, input putSpecSourceInput, unchanged func(stored model.SpecSource, input putSpecSourceInput) bool) {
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
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := access.RequireProject(r.Context(), pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	if unchanged != nil {
		stored, err := querySpecSources(r.Context(), pool, `where project_key = $1 and repo = $2`, key, repo)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if len(stored) == 1 && unchanged(stored[0], input) {
			routing.WriteJSON(w, http.StatusOK, stored[0])
			return
		}
	}
	if _, _, err := s.CheckSourceAccess(r.Context(), core.RequestAPIVersion(r), owner, name, input.Branch); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := s.BeginProjectWrite(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	source, event, err := s.saveSpecSource(r.Context(), tx, actor, key, repo, input.Branch)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	source.CreatedBy = core.VisibleActor(r.Context(), source.Project, source.CreatedBy)
	routing.WriteJSON(w, http.StatusOK, source)
}

func (s *Server) saveSpecSource(ctx context.Context, tx pgx.Tx, actor model.Actor, key, repo, branch string) (model.SpecSource, model.Event, error) {
	actorJSON, err := core.EncodeJSON(actor)
	if err != nil {
		return model.SpecSource{}, model.Event{}, err
	}
	source, err := scanSpecSource(tx.QueryRow(ctx, `
		insert into spec_sources (project_key, repo, branch, enabled, created_by)
		values ($1, $2, $3, true, $4)
		on conflict (project_key, repo) do update set branch = excluded.branch, enabled = true, updated_at = now()
		returning `+specSourceColumns, key, repo, branch, actorJSON))
	if err != nil {
		return model.SpecSource{}, model.Event{}, err
	}
	event, err := s.AppendEvent(ctx, tx, model.SpecSourceUpdated.New(
		model.Event{ProjectKey: &key}, actor, model.SpecSourceEventPayload{Source: source},
	))
	return source, event, err
}

// removeSpecSource answers pgx.ErrNoRows where the project has no such source.
func (s *Server) removeSpecSource(ctx context.Context, tx pgx.Tx, actor model.Actor, key, repo string) (model.Event, error) {
	source, err := scanSpecSource(tx.QueryRow(ctx, `
		delete from spec_sources where project_key = $1 and repo = $2
		returning `+specSourceColumns, key, repo))
	if err != nil {
		return model.Event{}, err
	}
	return s.AppendEvent(ctx, tx, model.SpecSourceUpdated.New(
		model.Event{ProjectKey: &key}, actor, model.SpecSourceEventPayload{Source: source, Deleted: true},
	))
}

func querySpecSources(ctx context.Context, q core.Queryer, clause string, args ...any) ([]model.SpecSource, error) {
	rows, err := q.Query(ctx, `select `+specSourceColumns+` from spec_sources `+clause, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SpecSource, error) {
		source, err := scanSpecSource(row)
		source.CreatedBy = core.VisibleActor(ctx, source.Project, source.CreatedBy)
		return source, err
	})
}

func (s *Server) listProjectSpecSources(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sources, err := querySpecSources(r.Context(), pool, `where project_key = $1 order by repo`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(sources) == 0 {
		if err := access.RequireProject(r.Context(), pool, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	routing.WriteJSON(w, http.StatusOK, sources)
}

func (s *Server) deleteSpecSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.SettingsWriter(w, r, nil)
	if !ok {
		return
	}
	key := r.PathValue("key")
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	tx, err := s.BeginProjectWrite(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.removeSpecSource(r.Context(), tx, actor, key, repo)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.SourceNotFound, "no spec source from "+repo+" configured for "+key)
		return
	}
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
