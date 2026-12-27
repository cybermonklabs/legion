package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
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
				server.Config = newHTTPServer(mux, time.Now, nil, httpanswer.Options{Metrics: registry, Logger: logger})
				server.Start()
				defer server.Close()
				t.Cleanup(background.Wait)
				request, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Accept-Encoding", encoding)
				response, err := server.Client().Do(request)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil || response.StatusCode != 500 || string(body) != "{\"code\":\"INTERNAL\",\"error\":\"internal server error\"}\n" {
					t.Fatalf("registered route panic = %d %q %v", response.StatusCode, body, err)
				}
				if response.Header.Get("Content-Encoding") != "" || response.Header.Get("ETag") != "" {
					t.Fatalf("recovery kept stale encoding/validator: %v", response.Header)
				}
				rows := waitAnswerRows(t, logged)
				if len(rows) != 1 || !strings.Contains(rows[0], "status=500") || !strings.Contains(rows[0], "aborted=true") {
					t.Fatalf("registered route row = %s", logged.String())
				}
				if strings.Count(logged.String(), `msg="dispatch: a handler panicked"`) != 1 || !strings.Contains(logged.String(), "stack=") || !strings.Contains(string(registry.Text(httpanswer.HandlerPanicsMetric)), `answer="500"} 1`) {
					t.Fatalf("registered route panic diagnostics = %s\n%s", logged.String(), registry.Text(httpanswer.HandlerPanicsMetric))
				}
				assertHTTPAnswerHealth(t, server)
			})
		}
	}
}
