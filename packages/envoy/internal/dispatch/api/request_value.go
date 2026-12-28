package api

import (
	"mime"
	"net/http"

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
		Callers: s.requestCallers(r), ErrorWriter: s.writeHandlerError,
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

// requestCallers resolves r's caller for a handler outside this package. Each refusal comes back as
// the error whose answer the function of this package that writes it gives.
func (s *server) requestCallers(r *http.Request) routing.Callers {
	return routing.NewCallers(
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
}
