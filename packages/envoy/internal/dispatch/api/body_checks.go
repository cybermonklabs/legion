package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// bodyCheckInput is the body whose message/comment rules a caller checks before recording a
// delayed post. The check stores nothing and uses the same field name as the posting routes.
type bodyCheckInput struct {
	Body string `json:"body"`
}

type bodyCheckAnswer struct{}

func (s *server) postBodyCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	input := v2Body[bodyCheckInput](r)
	// The posting routes check the body with line feeds alone (pmdoc.LineFeeds), so a body whose
	// carriage returns alone put a block past its bound is one they take.
	if err := blockBoundError(itemblocks.Check("body", pmdoc.LineFeeds(input.Body))); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, bodyCheckAnswer{})
}
