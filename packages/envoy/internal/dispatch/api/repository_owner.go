package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type repositoryOwnerInput struct {
	Project json.RawMessage `json:"project" required:"true" description:"The owning project key, or null to clear a public project's ownership."`
}

type repositoryOwnerResponse struct {
	Repository string  `json:"repository"`
	Project    *string `json:"project"`
}

func (s *server) putRepositoryOwner(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	owner, name, err := parseSourceRepo(r.PathValue("owner") + "/" + r.PathValue("name"))
	if err != nil {
		writeError(w, r, apicode.InvalidRepository, "the path must name a repository owner/name")
		return
	}
	input := v2Body[repositoryOwnerInput](r)
	if len(input.Project) == 0 {
		writeError(w, r, apicode.InvalidProject, "project is required: a project key or null to clear the owner")
		return
	}
	var project *string
	if !bytes.Equal(bytes.TrimSpace(input.Project), []byte("null")) {
		var key string
		if err := json.Unmarshal(input.Project, &key); err != nil || !projectKeyPattern.MatchString(key) {
			writeError(w, r, apicode.InvalidProject, "project must be a project key or null to clear the owner")
			return
		}
		project = &key
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, err := json.Marshal(model.BrowserActor(viewer.Person))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if s.deps.System == nil {
		s.writeHandlerError(w, r, errors.New("repository ownership requires the system store"))
		return
	}
	key := ""
	if project != nil {
		key = *project
	}
	err = s.deps.System.SetRepositoryOwner(r.Context(), owner+"/"+name, key, actor)
	switch {
	case errors.Is(err, store.ErrRepositoryOwnerPrivate):
		writeError(w, r, apicode.RepositoryOwnerPrivate, err.Error())
	case errors.Is(err, store.ErrRepositoryProjectNotFound):
		writeError(w, r, apicode.ProjectNotFound, "project not found")
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		WriteJSON(w, http.StatusOK, repositoryOwnerResponse{Repository: owner + "/" + name, Project: project})
	}
}
