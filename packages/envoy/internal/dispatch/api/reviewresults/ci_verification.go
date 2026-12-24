package reviewresults

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type CIStamp struct {
	VerifiedRev    uint64
	VerifiedStream int64
}

type CIStamps interface {
	Stamp(ctx context.Context, owner, repo, number, sha string) (CIStamp, bool, error)
}

type CIVerificationQuery struct {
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

func (s *CIVerification) Get(w http.ResponseWriter, r *http.Request) {
	pool, err := s.deps.ReadyPool()
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	_, viewer, ok := s.deps.ActingViewer(w, r)
	if !ok {
		return
	}
	query := s.deps.Query(r)
	owner, repo, err := refs.SplitGitHubRepo(query.Owner + "/" + query.Repo)
	if err != nil || !text.IsIssueKey(query.Issue) || query.Number < 1 || !commitid.Valid(query.SHA) {
		s.deps.WriteHandlerError(w, r, s.deps.Errorf(apicode.InvalidQuery,
			"issue, owner, repo, number and sha must name an issue, a GitHub repository, a positive pull-request number and a head commit of "+commitid.Words))
		return
	}
	notFound := func() { s.deps.WriteHandlerError(w, r, s.deps.Errorf(apicode.NotFound, "not found")) }
	var visible bool
	if err := pool.QueryRow(r.Context(), ciVerificationIssueVisible, query.Issue, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		s.deps.WriteHandlerError(w, r, fmt.Errorf("read the visibility of a CI verification issue: %w", err))
		return
	}
	if !visible {
		notFound()
		return
	}
	repository, err := refs.IssueRepository(r.Context(), pool, query.Issue)
	if err != nil {
		s.deps.WriteHandlerError(w, r, fmt.Errorf("read the repository of a CI verification issue: %w", err))
		return
	}
	if repository == nil || !strings.EqualFold(*repository, owner+"/"+repo) {
		notFound()
		return
	}
	if s.deps.Stamps == nil {
		s.deps.WriteHandlerError(w, r, errors.New("the CI record reader is unavailable"))
		return
	}
	stamp, found, err := s.deps.Stamps.Stamp(r.Context(), owner, repo, strconv.FormatInt(query.Number, 10), query.SHA)
	if err != nil {
		s.deps.WriteHandlerError(w, r, fmt.Errorf("read CI verification: %w", err))
		return
	}
	if !found {
		notFound()
		return
	}
	s.deps.WriteJSON(w, http.StatusOK, ciVerificationResponse{
		VerifiedRev:    strconv.FormatUint(stamp.VerifiedRev, 10),
		VerifiedStream: strconv.FormatInt(stamp.VerifiedStream, 10),
	})
}

type CIVerificationDeps struct {
	Stamps            CIStamps
	ReadyPool         func() (*store.Pool, error)
	ActingViewer      func(http.ResponseWriter, *http.Request) (model.Actor, model.Viewer, bool)
	Query             func(*http.Request) CIVerificationQuery
	WriteHandlerError apiroute.WriteHandlerError
	Errorf            apiroute.Errorf
	WriteJSON         apiroute.WriteJSON
}

type CIVerification struct {
	deps CIVerificationDeps
}

func NewCIVerification(deps CIVerificationDeps) CIVerification { return CIVerification{deps: deps} }
