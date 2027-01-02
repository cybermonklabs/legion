package searchorigin

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
)

const AnswererSource = "answerer"

type Route struct{ path string }

var (
	V1Search        = Route{"/api/v1/search"}
	V1SearchResults = Route{"/api/v1/search/results"}
	V2SearchResults = Route{"/api/v2/search-results"}
	V2Search        = Route{"/api/v2/search"}
)

func (r Route) String() string { return r.path }

type Origin struct {
	source        string
	callerKind    string
	callerID      string
	actingSession string
	client        string
}

type answererKey struct{}

func FromRoute(r *http.Request, route Route) Origin {
	if carried, ok := answererOn(r.Context()); ok {
		return carried
	}
	return of(r, route.path)
}

func ForAnswerRun(asking *http.Request) Origin {
	return of(asking, AnswererSource)
}

func ForStoredRun(callerKind, callerID, client string) Origin {
	return Origin{source: AnswererSource, callerKind: callerKind, callerID: callerID, client: client}
}

func of(r *http.Request, source string) Origin {
	kind, id := Caller(r.Context())
	return Origin{source: source, callerKind: kind, callerID: id,
		actingSession: keepID(makerSession(r.Context())), client: accesslog.ClipShown(text.StorableReplacement(r.UserAgent()))}
}

func makerSession(ctx context.Context) string {
	if proved := accesslog.ProvedSession(ctx); proved != "" {
		return proved
	}
	return accesslog.ChargedSession(ctx)
}

func Caller(ctx context.Context) (kind, id string) {
	kind, id = accesslog.Caller(ctx)
	return kind, keepID(id)
}

func keepID(id string) string {
	return accesslog.ClipID(text.StorableReplacement(id))
}

func WithAnswerer(ctx context.Context, origin Origin) context.Context {
	return context.WithValue(ctx, answererKey{}, origin)
}

func answererOn(ctx context.Context) (Origin, bool) {
	origin, ok := ctx.Value(answererKey{}).(Origin)
	return origin, ok
}

func (o Origin) Source() string { return o.source }

func (o Origin) CallerKind() string { return o.callerKind }

func (o Origin) CallerID() string { return o.callerID }

func (o Origin) ActingSession() string { return o.actingSession }

func (o Origin) Client() string { return o.client }

func (o Origin) Valid() bool { return o.source != "" }
