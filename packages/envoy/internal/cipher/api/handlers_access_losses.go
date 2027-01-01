package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const accessLossesPath = "/v1/access-losses"

// accessLossesBody is POST /v1/access-losses's body: wire.AccessLosses itself, named here because the
// broker's generated HTTP reference documents a route's body from a type this package declares.
type accessLossesBody = wire.AccessLosses

// tellLosses takes a whole batch. It checks the subject of every hold before handing the
// batch to the receiver. Ordinary notes keep the receiver's usual filtering.
func (s *server) tellLosses(w http.ResponseWriter, r *http.Request, _ string) {
	var body accessLossesBody
	if !readJSON(w, r, &body, "INVALID_LOSSES") {
		return
	}
	if len(body.Losses) == 0 || len(body.Losses) > wire.MaxAccessLosses {
		writeError(w, http.StatusBadRequest, "INVALID_LOSSES", fmt.Sprintf("losses holds %d losses, and a request tells 1 to %d", len(body.Losses), wire.MaxAccessLosses))
		return
	}
	if err := wire.ValidateHoldLosses(body.Losses); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_LOSSES", err.Error())
		return
	}
	err := s.deps.AccessLosses.EndLost(r.Context(), body.Losses)
	if err != nil && errors.Is(r.Context().Err(), context.Canceled) {
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the losses were taken; send it again")
		return
	}
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "end what a loss of access names", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
