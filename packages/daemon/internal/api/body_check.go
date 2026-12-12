package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// checkPost asks Dispatch to check body before an operation records it for a later post. A
// failed check writes 502 DISPATCH_FAILED and records nothing, so the caller retries once Dispatch
// answers; an older server's missing route is named in that refusal.
func (s *server) checkPost(w http.ResponseWriter, r *http.Request, body, what, operation string) (*dispatch.BodyRefusal, bool) {
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("Dispatch's check of %s is unavailable, so nothing was recorded; retry %s", what, operation))
		return nil, false
	}
	refusal, err := s.dispatch.CheckBody(r.Context(), body)
	if err != nil {
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("Dispatch's check of %s failed (%v), so nothing was recorded; retry %s", what, err, operation))
		return nil, false
	}
	return refusal, true
}
