package core

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

// callerStands is how long the read of a write's caller stands while the write's body arrives. It is no setting: a longer one
// would only lengthen the time in which a change of the caller's access does not reach the write.
const callerStands = 3 * time.Second

type callerPassKey struct{}

// callerPass is what a write keeps for CallerAfterBody: the request as it came to the layers that judge by its viewer, and
// those layers around a handler that only hands the request on.
type callerPass struct {
	request *http.Request
	values  map[string]string
	again   http.HandlerFunc
	missing http.HandlerFunc
}

type handedOnKey struct{}

type handedOn struct{ request *http.Request }

// HandOnCaller ends the second pass of CallerAfterBody through the layers that judge by the viewer.
func HandOnCaller(_ http.ResponseWriter, r *http.Request) {
	if on, ok := r.Context().Value(handedOnKey{}).(*handedOn); ok {
		on.request = r
	}
}

// KeepCallerPass keeps for CallerAfterBody what it runs again. again is the layers of route that judge by the viewer, around
// HandOnCaller, and missing answers as for a row that is not there.
func (s *Server) KeepCallerPass(route ApiRoute, again, missing, next http.HandlerFunc) http.HandlerFunc {
	names := PatternWildcards(route.Pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		// ResolveIDPrefixes writes the whole id over the one that the client sent.
		values := make(map[string]string, len(names))
		for _, name := range names {
			values[name] = r.PathValue(name)
		}
		pass := &callerPass{request: r, values: values, again: again, missing: missing}
		next(w, r.WithContext(context.WithValue(r.Context(), callerPassKey{}, pass)))
	}
}

// CallerAfterBody is the request to go on with once r's body has come. Where the body took long, it reads the caller again and
// asks each layer that judges by the viewer once more, so a caller who may no longer write is refused in that layer's own
// words. It answers false after such a refusal. Whoever reads a body before the handler calls it, and uses neither the
// context nor a path value of an earlier request afterwards.
func (s *Server) CallerAfterBody(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	pass, kept := r.Context().Value(callerPassKey{}).(*callerPass)
	lazy, carried := r.Context().Value(RequestViewerKey{}).(*LazyViewer)
	if !kept || !carried || lazy.Held || !lazy.Read.Load() || s.Hooks.CallerReadAge(s.Clock().Now().Sub(lazy.At)) < callerStands {
		return r, true
	}
	fresh, _, err := s.readCallerAgain(r.Context())
	if err != nil {
		s.WriteAuthenticationError(w, r, ViewerReadRefusal(err))
		return r, false
	}
	viewer := fresh.Value(RequestViewerKey{})
	on := &handedOn{}
	// The clone has path values of its own, so the names that the client sent do not reach r.
	asked := pass.request.Clone(context.WithValue(context.WithValue(pass.request.Context(), RequestViewerKey{}, viewer), handedOnKey{}, on))
	asked.Body = http.NoBody
	for name, value := range pass.values {
		asked.SetPathValue(name, value)
	}
	pass.again(w, asked)
	if on.request == nil {
		return r, false
	}
	for name := range pass.values {
		if on.request.PathValue(name) != r.PathValue(name) {
			pass.missing(w, asked)
			return r, false
		}
	}
	return r.WithContext(access.WithHiddenOf(fresh, on.request.Context())), true
}
