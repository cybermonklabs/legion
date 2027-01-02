package conversationkit

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// ShapedCommentPageV2 is a page of the comment list of owner, as of the past time that ctx carries or as it is now.
func (s *Server) ShapedCommentPageV2(ctx context.Context, who model.Actor, owner core.Owner, artifactFilter string, query core.PageQuery, trees bool) (core.Page[displaymodel.ShapedComment], error) {
	listed, err := s.CommentPageV2(ctx, core.EveryReader, who, owner, artifactFilter, query)
	if err != nil {
		return core.Page[displaymodel.ShapedComment]{}, err
	}
	if _, err := s.CommentsAtTheCut(ctx, listed.Items, asof.ElementsOf("/items"), trees); err != nil {
		return core.Page[displaymodel.ShapedComment]{}, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := texttrees.ShapedComments(listed.Items, reader)
	reader.Resolve()
	return core.NewPage(reads, listed.Total, query), nil
}

// AnswerPastCommentListV2 answers the list that read gives as of cut.
func (s *Server) AnswerPastCommentListV2(w http.ResponseWriter, r *http.Request, cut asof.Cut, trees bool, read func() (any, error)) {
	past, err := read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WritePastListAnswer(w, r, cut, past, trees)
}

// AnswerCommentListV2 answers a list of comments that etag names: with 304 to a request that holds it,
// else with the answer kept for it, else with the list that read gives, which is kept where basis
// allows it. route and owner are the kept answer's. read reads for the request's own viewer, whose
// sight etag names: a list for a later one would be kept under a sight that is not its own. An answer
// that would be compressed is written plain and not kept where read keeps a reader from whom rows are
// hidden (access.KeepReader), since the route's layers take the origins of hidden agents out of a plain
// answer only.
func (s *Server) AnswerCommentListV2(w http.ResponseWriter, r *http.Request, route, owner, etag string, basis CommentListBasis, read func() (any, error)) {
	if core.AnswerNotModified(w, r, etag) {
		return
	}
	kept := core.ListAnswerKeyFor(r, route, owner, etag, basis.Begun)
	if s.ListAnswers.Answer(w, kept) {
		return
	}
	list, err := read()
	if err != nil {
		w.Header().Del("ETag")
		s.WriteHandlerError(w, r, err)
		return
	}
	mayKeep := basis.Keeps()
	if kept.Gzip && slices.ContainsFunc(access.KeptReaders(r.Context()), func(reader model.Viewer) bool { return !access.SeesEveryRow(reader) }) {
		kept.Gzip, mayKeep = false, false
	}
	s.WriteListAnswer(w, r, kept, list, mayKeep)
}
