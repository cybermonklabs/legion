package access

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type projectDefaultRepository struct {
	Project string  `json:"project"`
	Repo    *string `json:"repo"`
}

type ProjectDefaultRepositoryInput struct {
	Repo  json.RawMessage `json:"repo" required:"true"`
	Actor *model.Actor    `json:"actor"`
}

func (s *Server) putProjectDefaultRepository(w http.ResponseWriter, r *http.Request) {
	var input ProjectDefaultRepositoryInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	repo, provided, err := core.ParseIssueRepo(input.Repo, "repo", apicode.InvalidProject)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !provided {
		core.WriteError(w, r, apicode.InvalidProject,
			`repo is required: the project's default repository as "owner/name", or null for none`)
		return
	}

	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, event, err := s.writeProjectDefaultRepository(r.Context(), tx, actor, r.PathValue("key"), repo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	stored := projectDefaultRepository{Project: project.Key, Repo: project.DefaultRepo}
	if event == nil {
		core.WriteJSON(w, http.StatusOK, stored)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), *event)
	s.recordProjectRepository(r.Context(), project.DefaultRepo)
	core.WriteJSON(w, http.StatusOK, stored)
}

// recordProjectRepository reads a project's new default repository from GitHub, as the branch pass
// does, so the project's GitHub repository id is recorded at its setup (attributionHeld). A failed
// read is logged, and the branch pass reads the repository again.
func (s *Server) recordProjectRepository(ctx context.Context, repo *string) {
	if repo == nil || s.Deps.GitHub == nil {
		return
	}
	if err := delivery.RecordProjectRepository(ctx, s.Deps.Store.Pool, s.Deps.Events, s.Deps.GitHub, *repo); err != nil {
		slog.Warn("dispatch: read a project's default repository from GitHub", append([]any{"repo", *repo}, apirefusal.LogFields(err)...)...)
	}
}

func (s *Server) writeProjectDefaultRepository(ctx context.Context, tx pgx.Tx, actor model.Actor, key string, repo *string) (model.Project, *model.Event, error) {
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
		return model.Project{}, nil, err
	}
	written, err := tx.Exec(ctx, `
		update projects set default_repo = $2
		where key = $1 and default_repo is distinct from $2
	`, key, repo)
	if err != nil {
		return model.Project{}, nil, err
	}
	project, err := s.LoadProject(ctx, tx, key)
	if err != nil {
		return model.Project{}, nil, err
	}
	if written.RowsAffected() == 0 {
		return project, nil, nil
	}
	if err := store.RunWrite(ctx, tx, store.OweCloseInputs(ctx, store.CloseInputs{Input: model.CloseInputDefaultRepository, Projects: []string{key}})); err != nil {
		return model.Project{}, nil, err
	}
	event, err := s.AppendEvent(ctx, tx, model.ProjectUpdated.New(model.Event{ProjectKey: &project.Key}, actor, model.ProjectUpdatedEventPayload{Project: project}))
	if err != nil {
		return model.Project{}, nil, err
	}
	return project, &event, nil
}
