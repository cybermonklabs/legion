package api

import (
	"cmp"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
)

const (
	issueReadAtCutReadBound    = issueReadAtCutStatementTimeout + httpanswer.OwnBoundMargin
	priorityReadBound          = priorityReadStatementTimeout + httpanswer.OwnBoundMargin
	podViewReadBound           = podview.SeriesTimeout + httpanswer.OwnBoundMargin
	issueReadReadBound         = 67 * time.Second
	issueListingAtCutReadBound = 77 * time.Second
	commentsAtCutReadBound     = 118 * time.Second
	checkResultsReadBound      = 208 * time.Second
	referencesReadBound        = 45 * time.Second
	mergeBotShadowReadBound    = 101 * time.Second
)

func (s *server) forwardMergeBound() time.Duration {
	return cmp.Or(s.ForwardMergeReadBound, conflicts.ClientTimeout+httpanswer.OwnBoundMargin)
}

func (s *server) issueStreamReadBound() time.Duration {
	return s.issueStreamBound() + issueListRollbackBound + httpanswer.OwnBoundMargin
}

func withReadBound(bound time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		httpanswer.DeclareReadBound(w, bound)
		next(w, r)
	}
}

func declareReadBoundAtCut(w http.ResponseWriter, r *http.Request, bound time.Duration) bool {
	if _, atCut := asof.CutFrom(r.Context()); !atCut {
		return false
	}
	httpanswer.DeclareReadBound(w, bound)
	return true
}
