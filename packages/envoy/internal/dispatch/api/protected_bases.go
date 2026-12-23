package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type protectedBasesResponse struct {
	BaseRefs []string `json:"base_refs" nullable:"false" description:"Protected branch names, including the seeded GitHub default if one is known."`
}

func (s *server) putProtectedBases(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if _, ok := personLogin(caller); !ok || !caller.Credential.IsPerson() {
		refuseMissingScope(w, r, model.ScopePerson, "only a person can set protected bases")
		return
	}
	ctx := r.Context()
	project, _ := s.callerProject(r)
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	if _, _, err := refs.SplitGitHubRepo(repo); err != nil {
		writeError(w, r, apicode.InvalidProject, "expected a GitHub repository as owner/name")
		return
	}
	input := v2Body[engineevent.EngineProtectedBasesRequest](r)
	for _, branch := range input.BaseRefs {
		if branch == "" || branch != strings.TrimSpace(branch) {
			writeError(w, r, apicode.InvalidProject, "base_refs must contain nonempty branch names")
			return
		}
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	configured, err := delivery.ProjectConfiguresRepository(ctx, tx, project, repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !configured {
		writeError(w, r, apicode.ProjectScope, "no project within this credential's scope configures this repository")
		return
	}
	bases, appended, err := delivery.PutProtectedBases(ctx, tx, s.deps.Events, repo, input.BaseRefs)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appended...)
	WriteJSON(w, http.StatusOK, protectedBasesResponse{BaseRefs: bases})
}
