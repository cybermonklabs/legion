package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
)

const accessLossesPath = "/v1/access-losses"

// accessLossesBody is POST /v1/access-losses's body: wire.AccessLosses itself, named here because the
// broker's generated HTTP reference documents a route's body from a type this package declares.
type accessLossesBody = wire.AccessLosses

// tellLosses says yes to every loss or to none, and refuses none for what it names: Dispatch keeps
// all of a request until the yes, so one refused loss would hold up the others.
func (s *server) tellLosses(w http.ResponseWriter, r *http.Request, _ string) {
	var body accessLossesBody
	if !readJSON(w, r, &body, "INVALID_LOSSES") {
		return
	}
	if len(body.Losses) == 0 || len(body.Losses) > wire.MaxAccessLosses {
		writeError(w, http.StatusBadRequest, "INVALID_LOSSES", fmt.Sprintf("losses holds %d losses, and a request tells 1 to %d", len(body.Losses), wire.MaxAccessLosses))
		return
	}
	err := s.deps.OAuth.EndLost(r.Context(), body.Losses)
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
