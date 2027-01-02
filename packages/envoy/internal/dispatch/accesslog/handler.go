package accesslog

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
)

// HandlerOn serves one route and logs the request when it ends. route is the route's own pattern
// (`/api/v1/issues/{key}`), mounted once, so the line groups a route's requests together whatever
// ids their paths carry. A handler that panics (an artifact download whose store fails mid-stream
// aborts with http.ErrAbortHandler) still writes its line, marked aborted=true, as the panic
// passes on to net/http, unless the request was marked closed by its client (MarkClosedByClient):
// that line reads 499 and carries no aborted, whether the handler ended its body by panicking or
// not. Under the answer boundary (httpanswer), the line reads the answer's one outcome
// (AnswerObservation.Outcome): a write-deadline cut and an unexpected panic that the boundary
// recovered outrank that mark, and the line keeps the status sent and reads aborted=true. The
// line's address is the caller's as Dispatch keys it (auth.ForwardedAddress). Each request's
// database time is charged to its caller on shares (Shares), nil charging nothing.
//
// Each request is timed on clk, nil being clock.Real(). Its line goes to logger, nil being the
// line's output as it is when the line is written (SetOutput, else stderr), and the one debug line
// of a request its client closed (ClosedByClient) goes to logger too, nil being the default logger.
// A server that writes its own lines to a logger of its own (api's Deps.Logger) writes its requests'
// lines there too.
func HandlerOn(route string, next http.Handler, clk clock.Clock, logger *slog.Logger, shares *Shares) http.Handler {
	clk = cmp.Or[clock.Clock](clk, clock.Real())
	shown := func(path string) string { return logform.Path(route, path) }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveLogged(w, r, route, shown, auth.ForwardedAddress, next, clk, logger, shares)
	})
}

// HandlerFunc is HandlerFuncOn with a nil clock and a nil logger.
func HandlerFunc(route string, next http.HandlerFunc, shares *Shares) http.HandlerFunc {
	return HandlerFuncOn(route, next, nil, nil, shares)
}

// HandlerFuncOn is HandlerOn for a handler function.
func HandlerFuncOn(route string, next http.HandlerFunc, clk clock.Clock, logger *slog.Logger, shares *Shares) http.HandlerFunc {
	handler := HandlerOn(route, next, clk, logger, shares)
	return handler.ServeHTTP
}

// Unserved is HandlerFunc for an address that no route serves. Its line's path keeps the words of
// known, and hides every other part.
func Unserved(route string, known *logform.Words, next http.HandlerFunc, shares *Shares) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveLogged(w, r, route, known.Path, auth.ForwardedAddress, next, clock.Real(), nil, shares)
	}
}

// Refused answers r with refuse, written before any route of the server read r, and logs the
// request as HandlerOn logs a route's, so the line holds the same fields and each request's database
// time is charged on shares as a route's is: the middleware around the router refuses there a
// request from a trusted proxy whose X-Forwarded-For that proxy could not have written, and no
// route's handler ever sees it. Its route is RefusedRoute, and its address is the connection's
// own: the header that would name another is the one refused. Its path keeps the words of known, as
// Unserved's does.
func Refused(w http.ResponseWriter, r *http.Request, known *logform.Words, refuse http.HandlerFunc, shares *Shares) {
	serveLogged(w, r, RefusedRoute, known.Path, auth.PeerAddress, refuse, clock.Real(), nil, shares)
}

// BufferBeforeChunkingSize is how many body bytes net/http buffers before it chunks an answer: an
// answer that ends within them goes out whole, with a Content-Length.
const BufferBeforeChunkingSize = 2048

type commitKey struct{}

// WithCommit sets the serving build on the server's base context, so carrying it costs no
// per-request allocation. Unstamped builds use an empty commit.
func WithCommit(ctx context.Context, commit string) context.Context {
	return context.WithValue(ctx, commitKey{}, commit)
}

func commitOf(ctx context.Context) string {
	commit, _ := ctx.Value(commitKey{}).(string)
	return commit
}

func serveLogged(w http.ResponseWriter, r *http.Request, route string, shown func(path string) string, address func(*http.Request) string, next http.Handler, clk clock.Clock, logger *slog.Logger, shares *Shares) {
	defer probeEnter()()
	start := clk.Now()
	caller, resolved := r.Context().Value(startCallerKey{}).(callerFacts)
	if !resolved {
		caller = callerFacts{kind: KindAnonymous}
	}
	bounded := boundaryOf(w)
	var answer *AnswerObservation
	if bounded != nil {
		answer = bounded.AnswerObservation()
	}
	if answer != nil && answer.Route == "" {
		answer.Route = route
	}
	rec := &recorder{
		ResponseWriter: w,
		route:          route,
		shown:          shown,
		caller:         caller,
		request:        r.Context(),
		head:           r.Method == http.MethodHead,
		browserTiming:  wantsBrowserTiming(r, route),
		clock:          clk,
		start:          start,
		logger:         logger,
		answer:         answer,
		commit:         commitOf(r.Context()),
	}
	if observer := observerOf(r.Context()); observer != nil {
		rec.observer, rec.method = observer, r.Method
	}
	rec.timing.outer = TimingOf(r.Context())
	if r.Context().Value(backgroundKey{}) != nil {
		rec.timing.Unbound()
	}
	completed := false
	defer func() {
		returned := clk.Now()
		aborted := !completed
		peer := address(r)
		if answer != nil && answer.complete == nil {
			rec.answerLine = answerLine{recorder: rec, request: r, address: peer, elapsed: returned.Sub(start), returned: returned, aborted: aborted, shares: shares}
			answer.complete = &rec.answerLine
			return
		}
		rec.write(r, peer, returned.Sub(start), returned, aborted, shares)
	}()
	next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), callerKey{}, rec)))
	if rec.browserTiming && rec.status == 0 {
		rec.startResponse(http.StatusOK)
	}
	if rec.hijacked || (!rec.flushed && rec.written <= BufferBeforeChunkingSize) {
		completed = true
		return
	}
	if bounded != nil {
		bounded.BeginLastFlush()
	}
	err := rec.FlushError()
	if err == nil || errors.Is(err, http.ErrNotSupported) || rec.closedByClient.Load() || MarkClosedByClient(rec) {
		completed = true
		return
	}
	if rec.stream.streamed {
		rec.stream.end = StreamEndWrite
	}
	panic(http.ErrAbortHandler)
}

// Arrived answers when the request of ctx reached its route, before anything read its caller or its
// body, on the clock the route is logged on. It is false for a request no route logs.
func Arrived(ctx context.Context) (time.Time, bool) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return time.Time{}, false
	}
	return rec.start, true
}

// RouteOf returns the request's registered route pattern, never its path or path values.
// A context with no recorder, or one Detached masks, returns an empty string.
func RouteOf(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	return rec.route
}

// LogID names the request on internal diagnostic lines. It is assigned only when the
// request needs it, and is shared by its concurrent reads.
func LogID(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.logID == "" {
		rec.logID = uuid.NewString()
	}
	return rec.logID
}

func wantsBrowserTiming(r *http.Request, route string) bool {
	values := r.Header.Values(contracts.DispatchTimingHeader)
	if len(values) != 1 || values[0] != "1" {
		return false
	}
	return contracts.AllowsDispatchTiming(r.Method, route)
}
