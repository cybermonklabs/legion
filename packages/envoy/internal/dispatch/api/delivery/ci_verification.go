package delivery

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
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

func (s *Server) getCIVerification(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	_, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	query := core.V2Query[ciVerificationQuery](r)
	owner, repo, err := refs.SplitGitHubRepo(query.Owner + "/" + query.Repo)
	if err != nil || !text.IsIssueKey(query.Issue) || query.Number < 1 || !commitid.Valid(query.SHA) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery,
			"issue, owner, repo, number and sha must name an issue, a GitHub repository, a positive pull-request number and a head commit of "+commitid.Words))
		return
	}
	notFound := func() { s.WriteHandlerError(w, r, core.Errorf(apicode.NotFound, "not found")) }
	var visible bool
	stop := core.AuthTimeOf(r.Context()).Span()
	err = pool.QueryRow(r.Context(), ciVerificationIssueVisible, query.Issue, access.VisibilityArgument(viewer)).Scan(&visible)
	stop()
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the visibility of a CI verification issue: %w", err))
		return
	}
	if !visible {
		notFound()
		return
	}
	repository, err := refs.IssueRepository(r.Context(), pool, query.Issue)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the repository of a CI verification issue: %w", err))
		return
	}
	if repository == nil || !strings.EqualFold(*repository, owner+"/"+repo) {
		notFound()
		return
	}
	if s.Deps.CIStamps == nil {
		s.WriteHandlerError(w, r, errors.New("the CI record reader is unavailable"))
		return
	}
	stamp, found, err := s.Deps.CIStamps.Stamp(r.Context(), owner, repo, strconv.FormatInt(query.Number, 10), query.SHA)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read CI verification: %w", err))
		return
	}
	if !found {
		notFound()
		return
	}
	core.WriteJSON(w, http.StatusOK, ciVerificationResponse{
		VerifiedRev:    strconv.FormatUint(stamp.VerifiedRev, 10),
		VerifiedStream: strconv.FormatInt(stamp.VerifiedStream, 10),
	})
}
