package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/github"
)

type githubAgeInput struct {
	Kind         string `json:"kind" enum:"visibility,proof,denial,token,pending_link,read_claim"`
	Repository   string `json:"repository,omitempty"`
	GitHubUserID string `json:"github_user_id,omitempty"`
	Person       string `json:"person,omitempty"`
	AgeMS        *int64 `json:"age_ms,omitempty"`
	ExpiresInMS  *int64 `json:"expires_in_ms,omitempty"`
}

type githubAuthorityQuery struct {
	Kind         string `query:"kind" enum:"visibility,proof,generation"`
	Repository   string `query:"repository"`
	GitHubUserID string `query:"github_user_id"`
}

type githubAuthorityAnswer struct {
	ValidatedAtMS *int64  `json:"validated_at_ms,omitempty"`
	Generation    *string `json:"generation,omitempty"`
}

func (s *server) ageGitHubState(w http.ResponseWriter, r *http.Request) {
	var input githubAgeInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	aging := github.Aging(input)
	if !aging.Complete() {
		writeError(w, r, apicode.InvalidBody, "supply the kind and its repository, user, person and time fields")
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	aged, err := github.AgeForTest(r.Context(), tx, aging)
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !aged {
		writeError(w, r, apicode.NothingToAge, "no matching durable GitHub state exists")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) getGitHubAuthority(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := r.URL.Query()
	repository, kind := query.Get("repository"), query.Get("kind")
	if repository == "" {
		writeError(w, r, apicode.InvalidQuery, "repository is required")
		return
	}
	var userID int64
	switch kind {
	case "generation", "visibility":
	case "proof":
		userID, err = strconv.ParseInt(query.Get("github_user_id"), 10, 64)
		if err != nil || userID <= 0 {
			writeError(w, r, apicode.InvalidQuery, "github_user_id must be a positive decimal id")
			return
		}
	default:
		writeError(w, r, apicode.InvalidQuery, "kind must be visibility, proof or generation")
		return
	}
	authority, found, err := github.AuthorityForTest(r.Context(), pool, kind, repository, userID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found {
		writeError(w, r, apicode.NotFound, "no matching durable GitHub authority exists")
		return
	}
	if kind == "generation" {
		WriteJSON(w, http.StatusOK, githubAuthorityAnswer{Generation: &authority.Generation})
		return
	}
	ms := authority.ValidatedAt.UnixMilli()
	WriteJSON(w, http.StatusOK, githubAuthorityAnswer{ValidatedAtMS: &ms})
}
