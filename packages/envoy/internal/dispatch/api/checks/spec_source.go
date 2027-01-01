package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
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
	if _, err := s.CheckSourceAccess(r.Context(), owner, name, input.Branch); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actorJSON, err := core.EncodeJSON(actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := s.BeginProjectWrite(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	source, err := scanSpecSource(tx.QueryRow(r.Context(), `
		insert into spec_sources (project_key, repo, branch, enabled, created_by)
		values ($1, $2, $3, true, $4)
		on conflict (project_key, repo) do update set branch = excluded.branch, enabled = true, updated_at = now()
		returning `+specSourceColumns, key, repo, input.Branch, actorJSON))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, model.SpecSourceUpdated.New(
		model.Event{ProjectKey: &key}, actor, model.SpecSourceEventPayload{Source: source},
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
	source.CreatedBy = core.VisibleActor(r.Context(), source.Project, source.CreatedBy)
	routing.WriteJSON(w, http.StatusOK, source)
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
	source, err := scanSpecSource(tx.QueryRow(r.Context(), `
		delete from spec_sources where project_key = $1 and repo = $2
		returning `+specSourceColumns, key, repo))
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.SourceNotFound, "no spec source from "+repo+" configured for "+key)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, model.SpecSourceUpdated.New(
		model.Event{ProjectKey: &key}, actor, model.SpecSourceEventPayload{Source: source, Deleted: true},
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
