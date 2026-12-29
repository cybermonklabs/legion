package api

import (
	"context"
	"net/http"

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
		"Time each request, and each socket upgrade, spent resolving its credential and in the limited-token and scope gates, summed over every place it did so and never counting its handler's work between them, by the credential it presented: cookie, iap, header, personal_token, broker_token, shared_token, service_token or none.",
		authSecondsBuckets)
}

func (s *server) timeAuth(next http.HandlerFunc) http.HandlerFunc {
	if s.AuthSeconds == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		timed := &core.AuthTime{Seconds: s.AuthSeconds}
		defer timed.Observe()
		next(w, r.WithContext(context.WithValue(r.Context(), core.AuthTimeKey{}, timed)))
	}
}

func TimeSignIn(signIn identity.Identity, r *http.Request) (string, error) {
	timed := core.AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	timed.Name(core.CredentialSignIn, signIn, r)
	return signIn.Login(r)
}
