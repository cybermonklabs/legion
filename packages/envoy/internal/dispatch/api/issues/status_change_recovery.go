package issues

import (
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) ReplayStatusChange(w http.ResponseWriter, r *http.Request, point core.StatusChangeRecovery, _ []byte) {
	if point.Issue == nil {
		s.WriteStatusChangeRefusal(w, r, errors.New("the recovery point of a finished status change holds no answer's issue"), point.Changed)
		return
	}
	s.WriteStatusChangeAnswer(w, r, core.StatusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}
