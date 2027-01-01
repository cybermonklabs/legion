package conversationkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// AnswerCommentListV2 answers a list of comments that etag names: with 304 to a request that holds it,
// else with the answer kept for it, else with the list that read gives, which is kept where basis
// allows it. route and owner are the kept answer's. read reads for the request's own viewer, whose
// sight etag names: a list for a later one would be kept under a sight that is not its own.
// generation is the one the caller took (ListAnswerGeneration) before it read basis.
func (s *Server) AnswerCommentListV2(w http.ResponseWriter, r *http.Request, generation uint64, route, owner, etag string, basis CommentListBasis, read func() (any, error)) {
	if core.AnswerNotModified(w, r, etag) {
		return
	}
	kept := s.ListAnswerKeyFor(r, generation, route, owner, etag)
	if s.ListAnswers.Answer(w, kept) {
		return
	}
	list, err := read()
	if err != nil {
		w.Header().Del("ETag")
		s.WriteHandlerError(w, r, err)
		return
	}
	encoded, err := core.EncodeListAnswer(list)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteListAnswer(w, kept, encoded, basis.Keeps())
}
