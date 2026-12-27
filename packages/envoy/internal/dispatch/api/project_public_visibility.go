package api

import (
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const projectPublicVisibilityPattern = "/projects/{key}/public-visibility"
const projectPublicVisibilityRoute = http.MethodGet + " /api/v2" + projectPublicVisibilityPattern

var projectPublicVisibilityRoutes = []string{projectPublicVisibilityRoute}

var projectVisibilityReaderRefusal = apicode.Refusal{Condition: apicode.CallerReadsNoProjectVisibility, Code: apicode.ProjectVisibilityReaderRequired}

type projectPublicVisibility struct {
	Project    string `json:"project" description:"The exact project key requested."`
	Visibility string `json:"visibility" enum:"public,private" description:"Public only while current project authority permits public access; private otherwise, including a missing project."`
}

func (s *server) isProjectVisibilityReader(r *http.Request) bool {
	caller, _, err := s.optionalActor(r)
	if err != nil || caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return false
	}
	issuer := caller.Credential.ServiceAccountIssuer
	if issuer == "" {
		return false
	}
	principal := *caller.Service
	if slices.Contains(s.deps.OIDCSTSIssuers, issuer) {
		principal = string(caller.Credential.STSRole)
		if principal == "" {
			return false
		}
	}
	return slices.Contains(s.deps.ProjectVisibilityReaders, ServiceSubject{Issuer: issuer, Subject: principal})
}

func (s *server) getProjectPublicVisibility(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if _, _, err := s.optionalActor(r); err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !s.isProjectVisibilityReader(r) {
		writeError(w, r, apicode.ProjectVisibilityReaderRequired, "only a listed project visibility reader may classify a project")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeError(w, r, apicode.InvalidQuery, "this route accepts no query")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	state, err := readProjectPrivacyState(r.Context(), pool, key)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := projectPublicVisibility{Project: key, Visibility: "private"}
	if err == nil && state.State == "public" {
		answer.Visibility = "public"
	}
	WriteJSON(w, http.StatusOK, answer)
}
