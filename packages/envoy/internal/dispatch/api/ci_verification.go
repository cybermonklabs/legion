package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type ciVerificationQuery struct {
	Issue  string `query:"issue" required:"true"`
	Owner  string `query:"owner" required:"true"`
	Repo   string `query:"repo" required:"true"`
	Number int64  `query:"number" required:"true" min:"1"`
	SHA    string `query:"sha" required:"true"`
}

type ciVerificationResponse struct {
	VerifiedRev    string `json:"verified_rev"`
	VerifiedStream string `json:"verified_stream"`
}

var ciVerificationIssueVisible = `select ` + access.IssueProjectClause("$1::text", "$2")

func (s *server) getCIVerification(w http.ResponseWriter, r *http.Request) {
	query := v2Query[ciVerificationQuery](r)
	owner, repo, err := refs.SplitGitHubRepo(query.Owner + "/" + query.Repo)
	if err != nil || !issueKeyPattern.MatchString(query.Issue) || query.Number < 1 || !resultCommitSHA.MatchString(query.SHA) {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery,
			"issue, owner, repo, number and sha must name an issue, a GitHub repository, a positive pull-request number and a 40-character lowercase hex head commit"))
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	var visible bool
	if err := pool.QueryRow(r.Context(), ciVerificationIssueVisible, query.Issue, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the visibility of a CI verification issue: %w", err))
		return
	}
	if !visible {
		s.writeHandlerError(w, r, pgx.ErrNoRows)
		return
	}
	repository, answered := s.checkIssueRepository(r.Context(), pool, query.Issue)
	if !answered {
		s.writeHandlerError(w, r, errors.New("the repository of the CI verification issue could not be read"))
		return
	}
	if repository == nil || !strings.EqualFold(*repository, owner+"/"+repo) {
		s.writeHandlerError(w, r, pgx.ErrNoRows)
		return
	}
	if s.deps.CIRecords == nil {
		s.writeHandlerError(w, r, errors.New("the CI record reader is unavailable"))
		return
	}
	state, found, err := s.deps.CIRecords.Head(r.Context(), owner, repo, strconv.FormatInt(query.Number, 10), query.SHA)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read CI verification: %w", err))
		return
	}
	if !found {
		s.writeHandlerError(w, r, pgx.ErrNoRows)
		return
	}
	WriteJSON(w, http.StatusOK, ciVerificationResponse{
		VerifiedRev:    strconv.FormatUint(state.VerifiedRev, 10),
		VerifiedStream: strconv.FormatInt(state.VerifiedStream, 10),
	})
}
