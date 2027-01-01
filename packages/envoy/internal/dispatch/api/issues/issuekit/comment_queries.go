package issuekit

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/threadpage"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func (s *Server) AnswerCommentList(w http.ResponseWriter, r *http.Request, who model.Actor, owner core.Owner, artifactFilter, name string) {
	var page *threadpage.Page
	if owner.IssueKey != nil {
		if RefuseThreadPageAtCut(w, r) {
			return
		}
		var err error
		page, err = threadpage.Parse(r.URL.Query(), "in")
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	trees := texttrees.Wanted(r)
	cut, atCut := asof.CutFrom(r.Context())
	var key core.ListAnswerKey
	var basis conversationkit.CommentListBasis
	if !atCut {
		var err error
		generation := s.ListAnswerGeneration()
		basis, err = conversationkit.Of(s.Server).ReadCommentListBasis(r.Context(), owner)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		etag := conversationkit.Of(s.Server).CommentListETag(who, owner, artifactFilter, basis, trees, page)
		if core.AnswerNotModified(w, r, etag) {
			return
		}
		key = s.ListAnswerKeyFor(r, generation, commentListRoute, name, etag)
		if s.ListAnswers.Answer(w, key) {
			return
		}
		if page == nil {
			answer, err := conversationkit.Of(s.Server).CommentListAnswer(r.Context(), who, owner, artifactFilter, name, trees, basis)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			conversationkit.Of(s.Server).WriteCommentListAnswer(w, key, answer, basis.Keeps())
			return
		}
	}
	var reads any
	var err error
	if page == nil {
		var comments []model.Comment
		comments, err = conversationkit.Of(s.Server).LoadOwnerComments(r.Context(), s.Deps.Store.Pool, core.EveryReader, who, owner, artifactFilter)
		if err == nil {
			_, err = conversationkit.Of(s.Server).CommentsAtTheCut(r.Context(), comments, asof.ElementsOf(""), trees)
		}
		if err == nil {
			reader := s.ReadDisplayTrees(r.Context(), trees)
			reads = texttrees.ShapedComments(comments, reader)
			reader.Resolve()
		}
	} else {
		reads, err = conversationkit.Of(s.Server).ReadCommentThreadPage(r.Context(), who, *owner.IssueKey, artifactFilter, *page, trees)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	encoded, err := core.EncodeListAnswer(reads)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if atCut {
		s.WritePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.WriteListAnswer(w, key, encoded, basis.Keeps())
}
