package issues

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EventListKey is the key that the page of the events of an issue is kept under, for the events that query
// asks for, sent being the request's query. Its ETag changes with each thing that can change the page, which
// it reads from q without the events. ctx has to hold what the caller sees in the snapshot of q
// (core.SnapshotViewerOf), and begun to come from before that snapshot.
func (s *Server) EventListKey(ctx context.Context, q store.Queryer, issue string, query core.EventsQuery, sent url.Values, trees bool, begun core.ListReadBegun) (core.ListAnswerKey, error) {
	selection, arguments, err := query.OwnerSelection(ctx, core.IssueOwner(issue))
	if err != nil {
		return core.ListAnswerKey{}, err
	}
	basis, err := s.IssueEventBasis(ctx, q, selection, arguments)
	if err != nil {
		return core.ListAnswerKey{}, err
	}
	caller, _, _ := core.AdmittedCallerIn(ctx)
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "list=events\nquery=%s\ncreated=%d\nlast_seq=%d\n", sent.Encode(), basis.createdAt.UnixMicro(), basis.lastSeq)
	writeReaderScopes(hash, caller, basis.scopes)
	return core.ListAnswerKey{
		Route: http.MethodGet + " /api/v2/events", Owner: issue, Etag: s.ListETag(hash, trees), Sight: core.ListAnswerSight(ctx), Begun: begun,
	}, nil
}
