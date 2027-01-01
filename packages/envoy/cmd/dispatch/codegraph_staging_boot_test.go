package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stagingBootManagerTarget = "projects/fixture-manager-project/locations/us-central1/clusters/fixture-manager"

func stagingBootSettings() map[string]string {
	return map[string]string{
		"DATABASE_URL":                        "postgres://fixture@127.0.0.1/fixture?sslmode=disable",
		"DISPATCH_ROLES":                      "codegraph-bases",
		"DISPATCH_CODEGRAPH_DISCOVERY_ONLY":   "1",
		"DISPATCH_CODEGRAPH_MANAGER_PROJECT":  "fixture-manager-project",
		"DISPATCH_CODEGRAPH_MANAGER_LOCATION": "us-central1",
		"DISPATCH_CODEGRAPH_MANAGER_CLUSTER":  "fixture-manager",
	}
}

func resolveStagingBootSettings(values map[string]string) (bootConfig, error) {
	return resolveBootConfig(readSettings(func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}))
}

func TestCodegraphStagingBootSettings(t *testing.T) {
	if _, err := resolveStagingBootSettings(stagingBootSettings()); err != nil {
		t.Errorf("manager discovery with only a locator: %v", err)
	}
	for _, row := range []struct {
		setting, value, want string
	}{
		{"DISCOVERY_ONLY", "", "NAMESPACE is required"},
		{"DISCOVERY_ONLY", "true", "DISCOVERY_ONLY must be 1 or unset"},
		{"MANAGER_PROJECT", "", "MANAGER_PROJECT is required"},
		{"MANAGER_LOCATION", "", "MANAGER_LOCATION is required"},
		{"MANAGER_CLUSTER", "", "MANAGER_CLUSTER is required"},
		{"MANAGER_CONTEXT", "fixture-manager", "MANAGER_CONTEXT cannot be set"},
		{"MANAGER_KUBECONFIG_FILE", "/fixture/kubeconfig", "MANAGER_KUBECONFIG_FILE cannot be set"},
		{"NAMESPACE", "builds", "NAMESPACE cannot be set"},
		{"BUILDER_IMAGE", "example.invalid/builder:pinned", "BUILDER_IMAGE cannot be set"},
		{"BUCKETS", "us-west1=example-west,us-central1=example-central", "BUCKETS cannot be set"},
		{"TEST_BUCKETS", "us-west1=example-test-west,us-central1=example-test-central", "TEST_BUCKETS cannot be set"},
		{"DISK_PROFILES", "[]", "DISK_PROFILES cannot be set"},
		{"SOURCE_BUNDLE_BUCKET", "example-bundles", "SOURCE_BUNDLE_BUCKET cannot be set"},
		{"TEST_ONLY", "1", "TEST_ONLY cannot be set"},
	} {
		t.Run(row.setting+"="+row.value, func(t *testing.T) {
			values := stagingBootSettings()
			values["DISPATCH_CODEGRAPH_"+row.setting] = row.value
			_, err := resolveStagingBootSettings(values)
			if err == nil || !strings.Contains(err.Error(), "DISPATCH_CODEGRAPH_"+row.want) {
				t.Fatalf("boot error = %v, want DISPATCH_CODEGRAPH_%s", err, row.want)
			}
		})
	}
}

func TestCodegraphAPIBootRefusesUnsafeRegistrationSettings(t *testing.T) {
	for _, row := range []struct{ setting, value string }{
		{"TEST_BUCKETS", "us-west1=fixture-west,us-central1=fixture-test-central"},
		{"REGISTRATION_SUBJECT", "gate@example.iam.gserviceaccount.com"},
		{"AUTHORIZATION_ONLY_SOURCES", `{"github.com/example/private-repo":0}`},
		{"DISK_PROFILES", `[{ "version": 1, "mode": "list", "computeClass": "spot", "requiredBytes": 80, "requestBytes": 40, "limitBytes": 60, "availableBytes": 100 }]`},
	} {
		t.Run(row.setting, func(t *testing.T) {
			env := map[string]string{
				"DISPATCH_ROLES":                           "api",
				"DISPATCH_CODEGRAPH_OWNER_PROJECT":         "INFRA",
				"DISPATCH_CODEGRAPH_BUCKETS":               "us-west1=fixture-west,us-central1=fixture-central",
				"DISPATCH_CODEGRAPH_TEST_BUCKETS":          "us-west1=fixture-test-west,us-central1=fixture-test-central",
				"DISPATCH_CODEGRAPH_REGISTRATION_AUDIENCE": "https://dispatch.example/codegraph-registration",
				"DISPATCH_CODEGRAPH_REGISTRATION_SUBJECT":  "123456789012345678901",
				"DISPATCH_CODEGRAPH_SPOT_CLASS":            "spot",
				"DISPATCH_CODEGRAPH_ON_DEMAND_CLASS":       "on-demand",
			}
			name := codegraphSetting + row.setting
			env[name] = row.value
			refusedWith(t, env, name)
		})
	}
}

// Not parallel: the fixture temporarily routes the Google SDK's default HTTP transport to loopback.
func TestCodegraphStagingBootStaysUnreadyAndDoesNotSchedule(t *testing.T) {
	for _, row := range []struct {
		name, body, log string
		status          int
	}{
		{
			name:   "manager refused the staging credential",
			body:   `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"Required container.clusters.get permission"}}`,
			log:    "Required container.clusters.get permission",
			status: http.StatusForbidden,
		},
		{
			name:   "manager unexpectedly allowed discovery",
			body:   `{"name":"fixture-manager","controlPlaneEndpointsConfig":{"dnsEndpointConfig":{"endpoint":"fixture-manager.gke.goog"}}}`,
			log:    "build manager discovery succeeded in discovery-only mode",
			status: http.StatusOK,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			values := stagingBootSettings()
			if _, err := resolveStagingBootSettings(values); err != nil {
				t.Fatalf("staging runtime settings: %v", err)
			}
			ctx := testwait.Context(t)
			fixture := storetest.Open(t)
			var discoveryRequests atomic.Int32
			stagingBootCloud(t, row.status, row.body, func(r *http.Request) {
				discoveryRequests.Add(1)
				held, err := duty.LeaseHeld(r.Context(), fixture.Pool, "codegraph-bases")
				if err != nil || !held {
					t.Errorf("manager request reached the fixture with scheduler lease held=%v, error=%v", held, err)
				}
			})
			values["DATABASE_URL"] = databaseURLOf(t, fixture)
			boot, err := resolveStagingBootSettings(values)
			if err != nil {
				t.Fatal(err)
			}
			_, callers, leases, _ := reserveLeases(boot)
			database, err := openServerStore(ctx, boot, callers, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Pool.Close()

			if _, err := fixture.Pool.Exec(ctx, `insert into codegraph_engines
				(test, hash, release, archive_sha256, engine_json, settings, state, retire_at)
				select test, repeat('a', 64), 'v1.0.0-fork.1', repeat('b', 64), '{}', '{}', 'active', now() - interval '1 day'
				from codegraph_lists`); err != nil {
				t.Fatal(err)
			}

			var logs logtest.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(previous)
			server := metrics.New()
			stats := newCodegraphMetrics(server)
			handler := codegraphHTTP(database.Pool, server, stats)
			pass, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				runCodegraphScheduler(pass, database.Pool, leases.jobs[jobCodegraphBases], boot.Codegraph, nil, "", stats, nil)
			}()
			defer func() {
				cancel()
				<-done
			}()
			logtest.AwaitLogged(t, &logs, "the staging scheduler's completed manager discovery pass",
				`msg="dispatch duty: leased pass ran" lease=codegraph-bases`, "target="+stagingBootManagerTarget, row.log)
			if row.status == http.StatusForbidden {
				logtest.AwaitLogged(t, &logs, "the real discovery error reaching the logs", "discover build manager", "Error 403")
			}
			if discoveryRequests.Load() == 0 {
				t.Error("staging never made the manager request")
			}

			for path, want := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusServiceUnavailable} {
				reply := httptest.NewRecorder()
				handler.ServeHTTP(reply, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
				if reply.Code != want {
					t.Errorf("%s returned %d (%s), want %d", path, reply.Code, reply.Body, want)
				}
			}
			var engines, runs, attempts int
			if err := fixture.Pool.QueryRow(ctx, `select
				(select count(*) from codegraph_engines where state = 'active'),
				(select count(*) from codegraph_runs), (select count(*) from codegraph_attempts)`).Scan(&engines, &runs, &attempts); err != nil {
				t.Fatal(err)
			}
			if engines != 2 || runs != 0 || attempts != 0 {
				t.Errorf("staging changed scheduler data: %d active engines, %d runs, %d attempts", engines, runs, attempts)
			}
		})
	}
}

func stagingBootCloud(t *testing.T, status int, body string, checkLease func(*http.Request)) {
	t.Helper()
	fake := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Host == "oauth2.googleapis.com" && r.Method == http.MethodPost && r.URL.Path == "/token":
			_, _ = io.WriteString(w, `{"access_token":"fixture-token","token_type":"Bearer","expires_in":3600}`)
		case r.Host == "container.googleapis.com" && r.Method == http.MethodGet && r.URL.Path == "/v1/"+stagingBootManagerTarget:
			if got := r.Header.Get("Authorization"); got != "Bearer fixture-token" {
				t.Error("manager discovery used the wrong fixture credential")
			}
			checkLease(r)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		default:
			t.Errorf("staging contacted an unexpected endpoint: %s %s%s", r.Method, r.Host, r.URL.Path)
			http.Error(w, "unexpected staging request", http.StatusBadRequest)
		}
	}))
	t.Cleanup(fake.Close)
	credentials := filepath.Join(t.TempDir(), "application_default_credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"type":"authorized_user","client_id":"fixture-client","client_secret":"fixture-secret","refresh_token":"fixture-refresh"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentials)
	t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "googleapis.com")
	t.Setenv("GOOGLE_API_USE_MTLS_ENDPOINT", "never")
	previous := http.DefaultTransport
	transport := fake.Client().Transport.(*http.Transport).Clone()
	dialer := tls.Dialer{Config: transport.TLSClientConfig}
	transport.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp", fake.Listener.Addr().String())
	}
	transport.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		t.Errorf("staging attempted a non-TLS connection to %s", addr)
		return nil, fmt.Errorf("fixture refused non-TLS connection to %s", addr)
	}
	transport.Proxy = nil
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = previous
		transport.CloseIdleConnections()
	})
}
