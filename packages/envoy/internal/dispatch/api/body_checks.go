package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type bodyCheckInput struct {
	Body string `json:"body"`
}

type bodyCheckAnswer struct{}

func (s *server) postBodyCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	input := v2Body[bodyCheckInput](r)
	if err := blockBoundError(itemblocks.Check("body", pmdoc.LineFeeds(input.Body))); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, bodyCheckAnswer{})
}
