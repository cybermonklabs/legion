package daemon

//ci:reads packages/contracts/fixtures/dispatch-privacy/*.json privacyFixture serves answers captured from Dispatch's real router

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

type privacyCapturedAnswer struct {
	Status int             `json:"status"`
	Code   string          `json:"code"`
	Body   json.RawMessage `json:"body"`
}

func privacyFixture(t *testing.T, name string) privacyCapturedAnswer {
	t.Helper()
	bytes, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-privacy", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var captured privacyCapturedAnswer
	if err := json.Unmarshal(bytes, &captured); err != nil {
		t.Fatal(err)
	}
	if captured.Status == 0 || len(captured.Body) == 0 {
		t.Fatal("privacy capture has no HTTP status or body")
	}
	return captured
}
func (a privacyCapturedAnswer) serve(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}
func (a privacyCapturedAnswer) project(t *testing.T) string {
	t.Helper()
	var value struct {
		Project string `json:"project"`
	}
	if err := json.Unmarshal(a.Body, &value); err != nil || value.Project == "" {
		t.Fatalf("successful privacy capture names no project: %v", err)
	}
	return value.Project
}

func TestTheDaemonReadsItsStateWithItsOwnCredential(t *testing.T) {
	t.Parallel()
	public := privacyFixture(t, "public")
	project := public.project(t)
	for _, broker := range []bool{false, true} {
		name := "fileToken"
		if broker {
			name = "brokerToken"
		}
		t.Run(name, func(t *testing.T) {
			own := "Bearer file-daemon-token"
			if broker {
				own = "DPoP " + daemonBrokerToken
			}
			var reads atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != own {
					t.Errorf("Dispatch credential = %q, want the daemon's own %q", got, own)
				}
				if r.URL.Path == "/api/v1/whoami" {
					_ = json.NewEncoder(w).Encode(daemonWhoami(project))
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/"+project+"/privacy" {
					t.Errorf("unexpected Dispatch read %s %s", r.Method, r.URL)
				}
				reads.Add(1)
				public.serve(w)
			}))
			defer server.Close()
			cfg := config.Config{Project: project, DispatchURL: server.URL, DispatchTokenBroker: broker}
			env := map[string]string{}
			if broker {
				b := newCredentialBroker(t, mintsTheDaemonsToken)
				env = podIdentity(t, b.url)
			}
			transport, err := privacyCredential(cfg, "file-daemon-token", getenvOf(env))
			if err != nil {
				t.Fatal(err)
			}
			gate := privacy.New(project, daemonDispatchClient(cfg, transport, "", quietLogger()), privacy.Options{})
			if read := gate.Fresh(t.Context()); read.Err != nil || read.Privacy.State != dispatch.PrivacyPublic {
				t.Fatalf("privacy read = %+v", read)
			}
			if reads.Load() != 1 {
				t.Fatalf("privacy reads = %d", reads.Load())
			}
		})
	}
	t.Run("routeNotServed", func(t *testing.T) {
		captured := privacyFixture(t, "no-route")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { captured.serve(w) }))
		defer server.Close()
		var output testlog.Buffer
		gate := privacy.New(project, dispatch.New(server.URL, server.Client().Transport), privacy.Options{Log: slog.New(slog.NewJSONHandler(&output, nil))})
		for range 2 {
			if read := gate.Refresh(t.Context()); read.Err != nil || !read.Privacy.RouteNotServed || gate.LaunchHold(t.Context()) != "" {
				t.Fatalf("no-route read = %+v", read)
			}
		}
		// The old-server diagnostic is the one record whose code is NO_ROUTE, whatever its message.
		noRoute := slices.DeleteFunc(loggedLines(t, output.String(), "NO_ROUTE"), func(record map[string]any) bool { return record["code"] != "NO_ROUTE" })
		if len(noRoute) != 1 {
			t.Fatalf("old-server diagnostic records = %d, want 1; output %s", len(noRoute), output.String())
		}
	})
	t.Run("otherNotFound", func(t *testing.T) {
		for _, answer := range []privacyCapturedAnswer{privacyFixture(t, "hidden"), {Status: 500, Body: json.RawMessage(`{"code":"INTERNAL_ERROR","error":"an injected failure"}`)}} {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer.serve(w) }))
			gate := privacy.New(project, dispatch.New(server.URL, server.Client().Transport), privacy.Options{})
			read := gate.Fresh(t.Context())
			held := gate.LaunchHold(t.Context())
			server.Close()
			if read.Err == nil || held != privacy.StateUnread {
				t.Fatalf("refusal read = %+v, hold %q", read, held)
			}
		}
	})
}

func TestTheBootProbeOfAPublicProjectRefusesTheBoot(t *testing.T) {
	t.Parallel()
	captured := privacyFixture(t, "public")
	var answer dispatch.Privacy
	if err := json.Unmarshal(captured.Body, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.PublicSince != nil {
		t.Fatal("public fixture unexpectedly describes a pending return")
	}
	var otherRequests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/privacy") {
			captured.serve(w)
			return
		}
		otherRequests.Add(1)
		t.Errorf("workflow attached before its image passed: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	cfg := kubernetesConfig(t, "https://"+testport.Refused(t))
	cfg.Project = answer.Project
	cfg.DispatchURL = server.URL
	cfg.DispatchTokenFile = writeSecret(t, "dispatch-token", workflowDispatchToken)
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	refused := errors.New("worker image refused: the plugin declares contract 3")
	var probes atomic.Int64
	o.earlyProbe = func(context.Context) (bootprobe.ImageReport, error) {
		probes.Add(1)
		return bootprobe.ImageReport{}, refused
	}
	o.probe = func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
		t.Error("the image was probed twice")
		return bootprobe.ImageReport{}, refused
	}
	err := run(t.Context(), cfg, quietLogger(), o)
	if !errors.Is(err, refused) {
		t.Fatalf("boot = %v, want the image probe's refusal", err)
	}
	if probes.Load() != 1 || otherRequests.Load() != 0 {
		t.Fatalf("probes %d, premature workflow requests %d", probes.Load(), otherRequests.Load())
	}
	if count, _ := boots(t, cfg); count != 0 {
		t.Fatalf("refused public boot recorded %d boot rows", count)
	}
}

func TestTheDaemonReadsEveryPrivacyFixture(t *testing.T) {
	t.Parallel()
	expected := map[string]struct {
		login privacy.Login
		hold  privacy.Reason
	}{
		"public":      {login: privacy.LoginPublic},
		"no-route":    {login: privacy.LoginPublic},
		"private":     {login: privacy.LoginPrivate},
		"returned":    {login: privacy.LoginPublic},
		"closing":     {hold: privacy.StoreFencePending},
		"hidden":      {hold: privacy.StateUnread},
		"missing":     {hold: privacy.StateUnread},
		"unavailable": {hold: privacy.StateUnread},
	}
	project := privacyFixture(t, "public").project(t)
	dir := filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-privacy")
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		name := strings.TrimSuffix(file.Name(), ".json")
		want, found := expected[name]
		if !found {
			t.Errorf("privacy fixture %s has no consumer row", file.Name())
			continue
		}
		delete(expected, name)
		t.Run(name, func(t *testing.T) {
			answer := privacyFixture(t, name)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/"+project+"/privacy" || r.Header.Get("Authorization") != "Bearer own-daemon" {
					t.Errorf("unexpected state request %s %s", r.Method, r.URL)
				}
				answer.serve(w)
			}))
			defer server.Close()
			gate := privacy.New(project, dispatch.New(server.URL, dispatch.BearerTransport("own-daemon", server.Client().Transport)), privacy.Options{PrivateLoginConfigured: true})
			read := gate.Refresh(t.Context())
			if got := gate.Login(read); got.Login != want.login || got.Reason != want.hold {
				t.Fatalf("captured %s decision = %+v, want login %q, hold %q", name, got, want.login, want.hold)
			}
			if hold := gate.LaunchHold(t.Context()); hold != want.hold {
				t.Fatalf("captured %s launch hold = %q, want %q", name, hold, want.hold)
			}
		})
	}
	for name := range expected {
		t.Errorf("privacy fixture %s is missing", name)
	}
}
