// Package humaserve serves the operations of modules (package routing) on the server of package
// core. It reads a request into the value that a module's handler gets, answers an error as the
// server's own writers do, and states an operation as the route whose layers the server builds. It
// is apart from routing, so that a program that only writes the document of the operations links no
// server.
package humaserve

import (
	"context"
	"mime"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// NewRequest is what the handler of a module reads of r, a request to server. It holds the
// decoder's read only on a route that the decoder reads, and a body's media type only where the
// decoder read a body. own answer the errors whose types core does not name, for an error that a
// typed handler returned.
func NewRequest(server *core.Server, r *http.Request, own ...OwnWriter) *routing.Request {
	writers := &errorWriters{server: server, own: own}
	value := &routing.Request{
		PathValue: r.PathValue, Headers: r.Header, Version: int(core.RequestAPIVersion(r)),
		Callers: callersOf(server, r), ErrorWriter: writers.write,
		DropAnswer: func() { core.DropKeyedAnswer(r.Context()) },
		LeaveOut:   func(members ...string) { asof.LeaveOut(r.Context(), members...) },
		OpenPage: func(own func(url.Values) bool, order keyset.Order, limit int) (*keyset.Page, error) {
			return core.OpenPage(r, own, order, limit)
		},
	}
	value.Refused = func(refusal *routing.Problem) { note(value.Writer(), r, refusal) }
	value.Problem = func(ctx context.Context, operation string, err error) *routing.Problem {
		return writers.problem(value.Writer(), r.WithContext(core.WithErrorSite(ctx, operation)), err)
	}
	if route, mounted := core.MountedRoute(r.Context()); mounted {
		value.DryRun = route.ServesDryRuns()
	}
	decoded, ok := core.DecodedV2(r)
	if !ok {
		return value
	}
	value.Query, value.Values, value.Page, value.File = decoded.Query, decoded.Values, decoded.Page, decoded.File
	if decoded.BodyRead {
		value.Body, value.Members, value.Raw = decoded.Body, decoded.Members, decoded.Raw
		value.MediaType, _, _ = mime.ParseMediaType(r.Header.Get("Content-Type"))
	}
	return value
}

func callersOf(server *core.Server, r *http.Request) routing.Callers {
	writer := func(resolve func(*http.Request, model.Actor, bool, *model.Actor) (model.Actor, error)) func(any) (any, error) {
		return func(supplied any) (any, error) {
			caller, human, ok := core.AdmittedCallerOf(r)
			if !ok {
				return nil, core.ErrNoAdmittedCaller
			}
			var named *model.Actor
			if supplied != nil {
				named = supplied.(*model.Actor)
			}
			return resolve(r, caller, human, named)
		}
	}
	callers := routing.NewCallers(
		func() (any, bool, error) { return server.OptionalActor(r) },
		writer(server.RecordedActor),
		func() (any, error) { return actingPerson(server, r) },
	)
	callers.Resolved = writer(func(r *http.Request, caller model.Actor, human bool, named *model.Actor) (model.Actor, error) {
		actor, _, err := server.ResolveRecordedActor(r, caller, human, named)
		return actor, err
	})
	callers.Admitted = func() (any, bool, error) {
		caller, human, ok := core.AdmittedCallerOf(r)
		if !ok {
			return nil, false, core.ErrNoAdmittedCaller
		}
		return caller, human, nil
	}
	callers.Principal = func(person string) (any, bool, bool, error) { return github.Of(server).BrowserPrincipal(r, person) }
	callers.Viewer = func(ctx context.Context) (any, error) {
		caller, _, ok := core.AdmittedCallerOf(r)
		if !ok {
			return nil, core.ErrNoAdmittedCaller
		}
		return server.ViewerAt(ctx, caller)
	}
	callers.StillResolves = func(ctx context.Context) error { return server.CallerResolvesAgain(r.WithContext(ctx)) }
	return callers
}

func actingPerson(server *core.Server, r *http.Request) (any, error) {
	person, err := server.PersonOf(r)
	if err != nil {
		return nil, err
	}
	person.Credential = nil
	return person, nil
}
