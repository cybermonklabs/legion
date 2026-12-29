package api

import (
	"cmp"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	issueReadAtCutReadBound    = issueReadAtCutStatementTimeout + httpanswer.OwnBoundMargin
	priorityReadBound          = priorityReadStatementTimeout + httpanswer.OwnBoundMargin
	fileOpenReadBound          = files.OpenTimeout + httpanswer.OwnBoundMargin
	snippetReadBound           = store.GitHubSnippetReadTimeout + httpanswer.OwnBoundMargin
	agentPodsReadBound         = 35 * time.Second
	issueReadReadBound         = 67 * time.Second
	issueListingAtCutReadBound = 77 * time.Second
	commentsAtCutReadBound     = 118 * time.Second
	checkResultsReadBound      = 208 * time.Second
	referencesReadBound        = 45 * time.Second
	mergeBotShadowReadBound    = 101 * time.Second
)

var artifactVersionReadBounds = map[string]time.Duration{
	"/api/v1/artifacts/{id}/versions/{number}":                74 * time.Second,
	"/api/v1/issues/{key}/artifacts/{slug}/versions/{number}": 59 * time.Second,
}

type serverReadBoundsState struct {
	forwardMergeReadBound time.Duration
}

func (s *server) forwardMergeBound() time.Duration {
	return cmp.Or(s.forwardMergeReadBound, conflicts.ClientTimeout+httpanswer.OwnBoundMargin)
}

func (s *server) issueStreamReadBound() time.Duration {
	return s.issueStreamBound() + issueListRollbackBound + httpanswer.OwnBoundMargin
}

func declareReadBoundAtCut(w http.ResponseWriter, r *http.Request, bound time.Duration) bool {
	if _, atCut := asof.CutFrom(r.Context()); !atCut {
		return false
	}
	httpanswer.DeclareReadBound(w, bound)
	return true
}

func declareArtifactVersionReadBound(w http.ResponseWriter, r *http.Request) {
	route, mounted := mountedRoute(r.Context())
	if !mounted {
		return
	}
	if bound, logged := artifactVersionReadBounds[route.Pattern]; logged {
		httpanswer.DeclareReadBound(w, bound)
	}
}
