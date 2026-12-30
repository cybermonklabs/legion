package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/metrics"
)

const authSecondsMetric = "envoy_dispatch_auth_duration_seconds"

var authSecondsBuckets = []float64{0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1}

func registerAuthSeconds(registry *metrics.Registry) *metrics.Histogram {
	if registry == nil {
		return nil
	}
	return registry.NewHistogram(authSecondsMetric,
		"Time each request, and each socket upgrade, spent resolving its credential and deciding what its caller sees and what its credential covers. Work done side by side counts once, for the time it took together. Left out: the handler's other work, rules on who may make one change to a record, waits on GitHub including the database statements of both refresh and authority recheck (the snippet route's refresh and recheck waits in envoy_dispatch_github_snippet_wait_seconds), reads and writes inside an agent's run, an open socket's later checks, a stream's polls, and access conditions inside a statement that reads content, with the grants it resolves itself, as in GET /api/v1/inbox, GET /api/v1/asks/open, GET /api/v2/asks without source and POST /api/v2/me/push-subscriptions. Not always counted, once the credential is resolved: a gate's read of only whether its target exists, its decoding of the body, and its checks in memory. By the credential it presented: cookie, iap, header, personal_token, broker_token, shared_token, service_token or none.",
		authSecondsBuckets)
}

func (s *server) timeAuth(next http.HandlerFunc) http.HandlerFunc {
	if s.AuthSeconds == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, carried := r.Context().Value(core.AuthTimeKey{}).(*core.AuthTime); carried {
			next(w, r)
			return
		}
		timed := &core.AuthTime{Seconds: s.AuthSeconds}
		defer timed.Observe()
		ctx := access.WithSpan(context.WithValue(r.Context(), core.AuthTimeKey{}, timed),
			func(ctx context.Context) func() { return core.AuthTimeOf(ctx).Span() })
		ctx, end := context.WithCancel(ctx)
		defer end()
		next(w, r.WithContext(ctx))
		end()
		timed.Join()
	}
}

// NameCredential names the credential r presents to a server of deps on r's timer, with the time it
// took to read its kind, so that a refusal of its kind, before anything resolves it, is observed.
func NameCredential(deps *core.Deps, r *http.Request) {
	presented, _ := core.PresentedCredential(deps, r)
	core.AuthTimeOf(r.Context()).Name(presented, deps.Identity, r)
}

func TimeSignIn(signIn identity.Identity, r *http.Request) (string, error) {
	timed := core.AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	timed.Name(core.CredentialSignIn, signIn, r)
	return signIn.Login(r)
}
