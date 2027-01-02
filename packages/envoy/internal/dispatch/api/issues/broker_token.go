package issues

import (
	"maps"
	"net/http"
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// HoldJudgeToQueries refuses a request of the Dispatch judge whose query is none of admission's
// Queries, or is one that decode refuses. decode is the route's own /api/v2 decoder, so the query
// is judged as the handler reads it.
func (s *Server) HoldJudgeToQueries(admission *routing.JudgeAdmission, decode func(*http.Request) (*http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !core.JudgeCalls(r.Context()) {
			next(w, r)
			return
		}
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		decoded, err := decode(r)
		admitted := err == nil && slices.ContainsFunc(admission.Queries, func(query url.Values) bool {
			return maps.EqualFunc(query, V2QueryValues(decoded), slices.Equal)
		})
		timed.Stop()
		if !admitted {
			core.NoteLimitedCaller(r)
			s.WriteHandlerError(w, r, core.JudgeRefusal())
			return
		}
		next(w, r)
	}
}
