package going

import (
	"fmt"
	"net/http"
)

func (s *Server) sendFrame(w http.ResponseWriter, r *http.Request, format string, args ...any) bool {
	if s.CallerStillResolves(r) != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return false
	}
	return http.NewResponseController(w).Flush() == nil
}
