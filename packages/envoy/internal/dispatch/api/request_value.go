package api

import (
	"context"
	"mime"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// withRequestValue puts r's request value on the context of a handler outside this package, which
// reaches the server through it alone.
func (s *server) withRequestValue(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(routing.WithRequest(r.Context(), s.requestValue(r))))
	}
}

// requestValue is what a handler outside this package reads of r. It holds the decoder's read only
// on a route the decoder reads, and a body's media type only where the decoder read a body.
func (s *server) requestValue(r *http.Request) *routing.Request {
	value := &routing.Request{
		PathValue: r.PathValue, Headers: r.Header, Version: int(requestAPIVersion(r)),
		Callers: s.requestCallers(r), ErrorWriter: s.writeHandlerError, Problem: s.problemFor,
		LeaveOut: func(members ...string) { leaveOut(r.Context(), members...) },
	}
	decoded, ok := decodedV2(r)
	if !ok {
		return value
	}
	value.Query, value.Values = decoded.query, decoded.values
	if decoded.bodyRead {
		value.Body, value.Members, value.Raw = decoded.body, decoded.members, decoded.raw
		value.MediaType, _, _ = mime.ParseMediaType(r.Header.Get("Content-Type"))
	}
	if decoded.file != nil {
		value.File = &routing.File{Name: decoded.file.Name, ContentType: decoded.file.ContentType, Content: decoded.file.Content}
	}
	return value
}

// requestCallers resolves r's caller for a handler outside this package. A refusal that this
// package's own form of the resolver writes comes back as an error, which the server's error writer
// answers alike.
func (s *server) requestCallers(r *http.Request) routing.Callers {
	callers := routing.NewCallers(
		func() (any, bool, error) { return s.optionalActor(r) },
		func(supplied any) (any, error) {
			caller, human, ok := admittedCallerOf(r)
			if !ok {
				return nil, errNoAdmittedCaller
			}
			var named *model.Actor
			if supplied != nil {
				named = supplied.(*model.Actor)
			}
			return recordedActor(r, caller, human, named)
		},
		func() (any, error) {
			person, err := admittedPerson(r)
			person.Credential = nil
			return person, err
		},
	)
	callers.Admitted = func() (any, bool, error) {
		caller, human, ok := admittedCallerOf(r)
		if !ok {
			return nil, false, errNoAdmittedCaller
		}
		return caller, human, nil
	}
	callers.Principal = func(person string) (any, bool, bool, error) { return s.browserPrincipal(r, person) }
	callers.Viewer = func(ctx context.Context) (any, error) {
		caller, _, ok := admittedCallerOf(r)
		if !ok {
			return nil, errNoAdmittedCaller
		}
		return s.viewerAt(ctx, caller)
	}
	return callers
}

func (s *server) browserPrincipal(r *http.Request, person string) (principal auth.Principal, verified, served bool, err error) {
	principals, served := s.deps.Identity.(identity.PrincipalIdentity)
	if !served {
		return auth.Principal{}, false, false, nil
	}
	principal, verified, err = principals.Principal(r, person)
	return principal, verified, true, err
}
