package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type RepositoryVisibilityRequest struct {
	BootToken  string `json:"bootToken"`
	Generation uint64 `json:"generation"`
	Repository string `json:"repository"`
}

type RepositoryVisibilityResponse struct {
	Visibility string `json:"visibility"`
	ReadAt     string `json:"readAt"`
}

type RepositoryVisibilityReader func(context.Context, ghrepo.Repository) (string, time.Time, error)

func (s *server) repositoryVisibility(w http.ResponseWriter, r *http.Request) {
	var req RepositoryVisibilityRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if s.bootTokens == nil || s.supervisor == nil || req.BootToken == "" {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		return
	}
	if _, _, ok := s.claimByBootToken(w, r, claim.BootCaller{BootToken: req.BootToken}, req.Generation, "repository visibility"); !ok {
		return
	}
	repo, err := ghrepo.Parse("repository", req.Repository)
	if err != nil {
		s.refuse(w, r, http.StatusBadRequest, "invalid repository")
		return
	}
	// The daemon's App can see repositories a caller's App cannot.
	if !s.served(repo) {
		s.refuse(w, r, http.StatusServiceUnavailable, "repository visibility is unavailable")
		return
	}
	if s.repositoryVisibilityRead == nil {
		s.refuse(w, r, http.StatusServiceUnavailable, "repository visibility is unavailable")
		return
	}
	visibility, readAt, err := s.repositoryVisibilityRead(r.Context(), repo)
	if err != nil {
		s.log.Warn("api: repository visibility read failed", "repository", repo.String(), "error", err)
		s.refuse(w, r, http.StatusServiceUnavailable, "repository visibility could not be read")
		return
	}
	s.writeAnswer(w, r, AnswerRepositoryVisibility, http.StatusOK, RepositoryVisibilityResponse{Visibility: visibility, ReadAt: readAt.UTC().Format(time.RFC3339Nano)})
}
