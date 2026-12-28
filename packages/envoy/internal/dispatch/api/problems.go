package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// problemFacts are the facts of one server that mapping an error to its refusal reads, so the
// mapping itself holds no server and one mapping serves the four error-only writers and a typed
// handler's error alike.
type problemFacts struct {
	log              *slog.Logger
	largeFileStorage string
	visibleLostEdit  func(context.Context, *docs.ErrEditLost) *docs.ErrEditLost
}

func (s *server) problemFacts() problemFacts {
	return problemFacts{log: s.log(), largeFileStorage: s.deps.LargeFileStorage, visibleLostEdit: s.visibleLostEdit}
}

// requestContext is r's context, and for the writers' callers that hold no request (a fan-out's
// member, a rewrite's answer) the background, which answers as /api/v1 with no route, as
// requestAPIVersion answers a nil request.
func requestContext(r *http.Request) context.Context {
	if r == nil {
		return context.Background()
	}
	return r.Context()
}

// writeProblem writes problem as the refusal writer writes it: its headers, then its body as
// WriteJSON writes it, so a keyed write and the write-recipients layer see the bytes they see today.
func writeProblem(w http.ResponseWriter, problem *routing.Problem) {
	for name, values := range problem.GetHeaders() {
		for index, value := range values {
			if index == 0 {
				w.Header().Set(name, value)
				continue
			}
			w.Header().Add(name, value)
		}
	}
	WriteJSON(w, problem.GetStatus(), problem.Body())
}

// codeProblem is the plain refusal writeError and writeErrorAt write for code: its name and status
// as ctx's version answers it (renderCode), with the code-and-error body. status is the call's
// status for a code that takes one, and 0 for every other.
func codeProblem(ctx context.Context, code apicode.Code, status int, message string, header http.Header) *routing.Problem {
	return versionedProblem(contextAPIVersion(ctx), code, status, message, header)
}

// versionedProblem is codeProblem at a version given rather than read from a context. It holds
// the one errorBody literal of the writers, so every refusal's body is built by its version.
func versionedProblem(version apiVersion, code apicode.Code, status int, message string, header http.Header) *routing.Problem {
	name, answered := renderCode(version, code, status)
	return routing.NewProblem(answered, name, message, errorBody{Code: name, Error: message}, header)
}

// contextRefusalPair is refusalPair for the version ctx's mount names.
func contextRefusalPair(ctx context.Context, code apicode.Code) (string, int) {
	return renderCode(contextAPIVersion(ctx), code, 0)
}

// authenticationProblem is writeAuthenticationError's own part of the mapping: 401 NO_IDENTITY
// and 503 SIGNIN_UNAVAILABLE as identity.Refusal names them.
func authenticationProblem(ctx context.Context, err error) (*routing.Problem, bool) {
	if !errors.Is(err, identity.ErrNoIdentity) && !errors.Is(err, identity.ErrSignInUnavailable) {
		return nil, false
	}
	code, message := identity.Refusal(err)
	return codeProblem(ctx, code, 0, message, nil), true
}

// envoyProblem is writeEnvoyError's own part of the mapping: 503 ENVOY_REFILLING with the
// listener's Retry-After, and 503 ENVOY_UNAVAILABLE.
func envoyProblem(ctx context.Context, err error) (*routing.Problem, bool) {
	var refilling *envoy.RefillingError
	if errors.As(err, &refilling) {
		return codeProblem(ctx, apicode.EnvoyRefilling, 0, "The agent list is refilling. Try again in a moment.",
			http.Header{"Retry-After": {cmp.Or(refilling.RetryAfter, envoyRefillingRetryAfter)}}), true
	}
	if errors.Is(err, envoy.ErrUnavailable) {
		return codeProblem(ctx, apicode.EnvoyUnavailable, 0, err.Error(), nil), true
	}
	return nil, false
}

// brokerLookupProblem is writeBrokerLookupError's own part of the mapping: the secrets broker's
// refusal of a machine-login lookup, relayed as relayBrokerRefusalV2 relays it.
func brokerLookupProblem(ctx context.Context, err error) (*routing.Problem, bool) {
	var call *brokerLookupError
	if !errors.As(err, &call) {
		return nil, false
	}
	return brokerRefusalProblem(ctx, call.err, brokerLookupCall), true
}

// ProblemFor is the refusal that answers err where a typed handler returned it, with the status,
// headers and body its writer answers it with. Huma asks for it (app's error constructor) once the
// handler has returned: operation, the operation's ID, stands in for the handler as the error line's
// site, and ctx carries the server whose request it is, in its request value. An error on a context
// that carries none answers 500 INTERNAL, whatever it is.
func ProblemFor(ctx context.Context, operation string, err error) *routing.Problem {
	if request, ok := routing.RequestOf(ctx); ok && request.Problem != nil {
		return request.Problem(ctx, operation, err)
	}
	logProblem(ctx, problemFacts{log: slog.Default()}, operation, slog.LevelError, "dispatch: an operation's error reached no error mapping of its server", err)
	return codeProblem(ctx, apicode.InternalError, 0, "internal server error", nil)
}

// problemFor maps err through each error-only writer's own part of the mapping, writeHandlerError's
// last, since a typed handler's error does not say which writer today's handler gives it to.
func (s *server) problemFor(ctx context.Context, operation string, err error) *routing.Problem {
	if problem, mapped := authenticationProblem(ctx, err); mapped {
		return problem
	}
	if problem, mapped := envoyProblem(ctx, err); mapped {
		return problem
	}
	if problem, mapped := brokerLookupProblem(ctx, err); mapped {
		return problem
	}
	return handlerProblem(ctx, s.problemFacts(), operation, accesslog.ClosedByClientIn(ctx, err), err)
}

// logProblem writes the error line of a refusal: its message and level, the error, the site
// (operation where a typed handler's error is mapped after its handler returned, and otherwise
// the handler that called the writer, handlerSite) and the request's route.
func logProblem(ctx context.Context, facts problemFacts, operation string, level slog.Level, message string, err error, args ...any) {
	args = append(args, "error", docs.LoggedFault(err))
	site := operation
	if site == "" {
		site = handlerSite()
	}
	if site != "" {
		args = append(args, "site", site)
	}
	if route := accesslog.RouteOf(ctx); route != "" {
		args = append(args, "route", route)
	}
	facts.log.Log(context.Background(), level, message, args...)
}
