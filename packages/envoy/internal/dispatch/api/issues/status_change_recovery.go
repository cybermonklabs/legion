package issues

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var errStatusChangeLost = errors.New("the recovery point of a finished status change holds no answer's issue")

func (s *Server) ReplayStatusChange(w http.ResponseWriter, r *http.Request, point core.StatusChangeRecovery, _ []byte) {
	if point.Issue == nil {
		s.WriteStatusChangeRefusal(w, r, errStatusChangeLost, point.Changed)
		return
	}
	s.WriteStatusChangeAnswer(w, r, core.StatusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}
