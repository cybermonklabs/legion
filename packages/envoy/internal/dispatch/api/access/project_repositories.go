package access

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"slices"
)

type projectRepositories struct {
	Project      string   `json:"project" description:"The project's key, as the path names it."`
	Repositories []string `json:"repositories" nullable:"false" description:"Each repository an issue of the project resolves to, of any status (the issue's own, else the nearest one above it in its project, else the project's default), and the repository of each pull request attributed to one of those issues or linked from one, but a pull request of a fork's parent that Dispatch read through the fork, which adds the parent by no attribution. Each owner/name is in lower case and appears once, sorted byte by byte; the list is empty where none is found."`
}

var projectRepositoryReaderRefusal = apicode.Refusal{Condition: apicode.CallerReadsNoProjectRepositories, Code: apicode.ProjectRepositoryReaderRequired}

func (s *Server) getProjectRepositories(w http.ResponseWriter, r *http.Request) {
	answer, err := s.readProjectRepositories(r.Context(), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) readProjectRepositories(ctx context.Context, key string) (projectRepositories, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return projectRepositories{}, err
	}
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return projectRepositories{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := s.LoadProject(ctx, tx, key); err != nil {
		return projectRepositories{}, err
	}
	repositories, err := refs.ProjectRepositories(ctx, tx, key)
	return projectRepositories{Project: key, Repositories: repositories}, err
}

func ListsServiceAccount(caller model.Actor, subjects []core.ServiceSubject) bool {
	subject, proved := core.ServiceSubjectOf(caller)
	return proved && slices.Contains(subjects, subject)
}
