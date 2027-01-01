package going

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
)

func (s *Server) sendFrame(w http.ResponseWriter, r *http.Request, format string, args ...any) bool {
	if s.CallerStillResolves(r) != nil {
		return false
	}
	httpanswer.BeginFrame(w)
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return false
	}
	return http.NewResponseController(w).Flush() == nil
}
