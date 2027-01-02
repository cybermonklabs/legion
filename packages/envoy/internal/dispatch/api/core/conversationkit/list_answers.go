package conversationkit

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// AnswerCommentListV2 answers a list of comments that etag names: with 304 to a request that holds it,
// else with the answer kept for it, else with the list that read gives, which is kept where basis
// allows it. route and owner are the kept answer's. read gives a value to encode, or a
// core.CommentListPage, whose rows are written as they were encoded for the whole list. It reads for
// the request's own viewer, whose sight etag names: a list for a later one would be kept under a sight
// that is not its own. An answer that would be compressed is written plain and not kept where read
// keeps a reader from whom rows are hidden (access.KeepReader), since the route's layers take the
// origins of hidden agents out of a plain answer only.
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
	if page, cut := list.(core.CommentListPage); cut {
		body, gzipped := page.Encode(kept.Gzip)
		s.WriteKeptListAnswer(w, kept, body, gzipped, mayKeep)
		return
	}
	s.WriteListAnswer(w, r, kept, list, mayKeep)
}
