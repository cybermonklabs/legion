package core

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

const callerStands = 3 * time.Second

type callerPassKey struct{}

type callerPass struct {
	before  context.Context
	values  map[string]string
	again   http.HandlerFunc
	missing http.HandlerFunc
}

func (pass *callerPass) asSent(r *http.Request) {
	for name, value := range pass.values {
		r.SetPathValue(name, value)
	}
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
// HandOnCaller, and missing answers for a short id that no row has.
func (s *Server) KeepCallerPass(route ApiRoute, again, missing, next http.HandlerFunc) http.HandlerFunc {
	names := PatternWildcards(route.Pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		values := make(map[string]string, len(names))
		for _, name := range names {
			values[name] = r.PathValue(name)
		}
		pass := &callerPass{before: r.Context(), values: values, again: again, missing: missing}
		next(w, r.WithContext(context.WithValue(r.Context(), callerPassKey{}, pass)))
	}
}

// CallerAfterBody is the request to go on with once r's body has come. Where the body took callerStands or longer, it reads the
// caller again and asks each layer that judges by the viewer once more, so a caller who may no longer write is refused in that
// layer's own words. It answers false after such a refusal. Whoever reads a body before the handler calls it before answering by
// the caller or going on, and then uses neither the context nor a path value of an earlier request. callerStands is no setting,
// since a longer one would only lengthen the time in which a change of the caller's access does not reach the write.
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
	on := &handedOn{}
	asked := r.Clone(context.WithValue(access.WithHiddenOf(fresh, pass.before), handedOnKey{}, on))
	asked.Body = http.NoBody
	pass.asSent(asked)
	pass.again(w, asked)
	if on.request == nil {
		return r, false
	}
	for name := range pass.values {
		if on.request.PathValue(name) != r.PathValue(name) {
			pass.asSent(asked)
			pass.missing(w, asked)
			return r, false
		}
	}
	return r.WithContext(access.WithHiddenOf(fresh, on.request.Context())), true
}
