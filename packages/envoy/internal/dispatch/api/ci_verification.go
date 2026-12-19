package api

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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// CIStamp is the verification stamp of one pull-request head's record in the listener's CI
// record bucket: the newest revision of the head's verify request that Dispatch's CI reconcile
// answered, and the identity of the bucket's stream that revision is of. Both are zero on a record
// no answer stamped.
type CIStamp struct {
	VerifiedRev    uint64
	VerifiedStream int64
}

// CIStamps is the read of the listener's CI record bucket that the CI verification read asks
// (Deps.CIStamps): one head's stamp, whether the bucket holds a record of the head, and an error
// for a read that failed. cmd/dispatch builds it on the process's NATS client.
type CIStamps interface {
	Stamp(ctx context.Context, owner, repo, number, sha string) (CIStamp, bool, error)
}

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
	// No wrapper authenticates an authAny row (routes_table.go), so the caller is authenticated
	// here, before the query's own checks could answer an anonymous caller 400.
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	query := v2Query[ciVerificationQuery](r)
	owner, repo, err := refs.SplitGitHubRepo(query.Owner + "/" + query.Repo)
	// The decoder holds a given number to min but leaves an absent one 0: `required` only documents
	// the key (decode_v2.go, queryField.required).
	if err != nil || !text.IsIssueKey(query.Issue) || query.Number < 1 || !commitid.Valid(query.SHA) {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery,
			"issue, owner, repo, number and sha must name an issue, a GitHub repository, a positive pull-request number and the full lowercase hex commit id of a head"))
		return
	}
	// One answer for a hidden issue, an issue of another repository and a head with no record, so
	// the answer says nothing of which issues or records exist.
	notFound := func() { s.writeHandlerError(w, r, errorf(apicode.NotFound, "not found")) }
	var visible bool
	if err := pool.QueryRow(r.Context(), ciVerificationIssueVisible, query.Issue, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the visibility of a CI verification issue: %w", err))
		return
	}
	if !visible {
		notFound()
		return
	}
	repository, err := refs.IssueRepository(r.Context(), pool, query.Issue)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the repository of a CI verification issue: %w", err))
		return
	}
	if repository == nil || !strings.EqualFold(*repository, owner+"/"+repo) {
		notFound()
		return
	}
	if s.deps.CIStamps == nil {
		s.writeHandlerError(w, r, errors.New("the CI record reader is unavailable"))
		return
	}
	stamp, found, err := s.deps.CIStamps.Stamp(r.Context(), owner, repo, strconv.FormatInt(query.Number, 10), query.SHA)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read CI verification: %w", err))
		return
	}
	if !found {
		notFound()
		return
	}
	WriteJSON(w, http.StatusOK, ciVerificationResponse{
		VerifiedRev:    strconv.FormatUint(stamp.VerifiedRev, 10),
		VerifiedStream: strconv.FormatInt(stamp.VerifiedStream, 10),
	})
}
