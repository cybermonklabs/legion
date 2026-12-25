package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type projectDefaultRepository struct {
	Project string  `json:"project"`
	Repo    *string `json:"repo"`
}

type projectDefaultRepositoryInput struct {
	Repo  json.RawMessage `json:"repo" required:"true"`
	Actor *model.Actor    `json:"actor"`
}

func (s *server) putProjectDefaultRepository(w http.ResponseWriter, r *http.Request) {
	var input projectDefaultRepositoryInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	repo, provided, err := parseIssueRepo(input.Repo, "repo", apicode.InvalidProject)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !provided {
		writeError(w, r, apicode.InvalidProject,
			`repo is required: the project's default repository as "owner/name", or null for none`)
		return
	}

	ids := s.readDefaultRepositoryIDs(r.Context(), repo)
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, event, err := s.writeProjectDefaultRepository(r.Context(), tx, actor, r.PathValue("key"), repo, ids)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event != nil {
		s.publish(r.Context(), *event)
	}
	WriteJSON(w, http.StatusOK, projectDefaultRepository{Project: project.Key, Repo: project.DefaultRepo})
}

func (s *server) readDefaultRepositoryIDs(ctx context.Context, repo *string) *specresults.RepositoryIDs {
	if repo == nil || s.deps.GitHub == nil {
		return nil
	}
	ids, err := specresults.FetchRepositoryIDs(ctx, s.deps.GitHub, *repo)
	if err == nil {
		return &ids
	}
	if !errors.Is(err, githubapp.ErrNoAppKey) {
		s.log().Warn("dispatch: default repository IDs could not be confirmed", "repository", *repo, "error", err)
	}
	return nil
}

func (s *server) writeProjectDefaultRepository(ctx context.Context, tx pgx.Tx, actor model.Actor, key string, repo *string, ids *specresults.RepositoryIDs) (model.Project, *model.Event, error) {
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
	project, err := s.loadProject(ctx, tx, key)
	if err != nil {
		return model.Project{}, nil, err
	}
	if ids != nil {
		if err := specresults.RecordDefaultRepositoryIDs(ctx, tx, key, *repo, *ids, written.RowsAffected() == 0); err != nil {
			return model.Project{}, nil, err
		}
	}
	if written.RowsAffected() == 0 {
		return project, nil, nil
	}
	event, err := s.appendEvent(ctx, tx, projectOwner(project.Key).event("project.updated", actor, project))
	if err != nil {
		return model.Project{}, nil, err
	}
	return project, &event, nil
}
