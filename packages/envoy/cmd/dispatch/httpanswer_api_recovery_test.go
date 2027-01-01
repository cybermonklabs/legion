package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type panickingAnswerIdentity struct{}

func (panickingAnswerIdentity) Login(*http.Request) (string, error) {
	panic("private identity panic")
}

func TestHTTPServerRecoversRegisteredAPIRoutes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	built, err := appContextFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
		for _, encoding := range []string{"", "gzip"} {
			t.Run(path+"/"+encoding, func(t *testing.T) {
				logged := &logtest.Buffer{}
				logger := slog.New(slog.NewTextHandler(logged, nil))
				registry := metrics.New()
				deps := built.APIDeps()
				deps.Identity = panickingAnswerIdentity{}
				deps.Logger = logger
				deps.Metrics = registry
				mux := http.NewServeMux()
				background := api.Register(mux, t.Context(), deps)
				mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
				server := httptest.NewUnstartedServer(nil)
				server.Config = newHTTPServer(mux, nil, httpanswer.Options{Metrics: registry, Logger: logger})
				server.Start()
				defer server.Close()
				t.Cleanup(background.Wait)
				requireRecoveredPanic(t, server, path, encoding, logged, registry)
			})
		}
	}
}
