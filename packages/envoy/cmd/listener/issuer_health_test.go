package main

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheHealthzIssuerFieldsNeverDecideTheAnswer(t *testing.T) {
	t.Parallel()
	auth := callers.Auth{Verifier: oidc.NewLazyVerifier("http://127.0.0.1:1", callerstest.Audience)}
	issuers := func(health *listenerwire.Health) { callers.IssuerHealth(auth, health) }
	gone := &missingBuckets{}
	gone.observe(bucketReads{missing: []string{bus.CIStateBucket}})
	var starting, running atomic.Pointer[listenerDeps]
	running.Store(&listenerDeps{client: parttest.Client(t)})
	quoted := func(text string) string {
		t.Helper()
		encoded, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	missing := (&bucketsMissingError{buckets: []string{bus.CIStateBucket}}).Error()
	names := `["` + bus.CIStateBucket + `"]`
	healthz := func(deps *atomic.Pointer[listenerDeps], missing *missingBuckets) http.HandlerFunc {
		return healthzHandler(deps, missing, issuers)
	}
	for _, row := range []struct {
		name   string
		answer http.HandlerFunc
		status int
		fields map[string]string
	}{
		{"the starting answer", healthz(&starting, nil), http.StatusServiceUnavailable, map[string]string{"status": `"starting"`}},
		{"the waiting answer", healthz(&starting, gone), http.StatusServiceUnavailable, map[string]string{"status": `"waiting"`,
			"error": quoted(missing + "; the listener's start waits for it and serves no route until it exists"), "missing_buckets": names}},
		{"the degraded answer for a missing bucket", healthz(&running, gone), http.StatusOK, map[string]string{"status": `"degraded"`,
			"error": quoted(missing), "missing_buckets": names}},
		{"an unhealthy dependency", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			writeHealth(w, dependencyHealth("CI KV", errors.New("probe failed"), true), issuers)
		}, http.StatusServiceUnavailable, map[string]string{"status": `"unhealthy"`, "error": `"CI KV unavailable: probe failed"`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			row.answer(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if recorder.Code != row.status || recorder.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("/healthz with the issuer fields = %d (%q), want %d and the JSON type", recorder.Code, recorder.Header().Get("Content-Type"), row.status)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("/healthz answered %q: %v", recorder.Body, err)
			}
			want := map[string]string{"oidc": `false`, "google": `null`}
			maps.Copy(want, row.fields)
			if len(body) != len(want) {
				t.Errorf("/healthz answered %d fields, want %d: %s", len(body), len(want), recorder.Body)
			}
			for field, value := range want {
				if got := string(body[field]); got != value {
					t.Errorf("/healthz %q = %s, want %s (answer %s)", field, got, value, recorder.Body)
				}
			}
		})
	}
}
