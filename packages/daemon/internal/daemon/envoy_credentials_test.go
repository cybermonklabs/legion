package daemon

//ci:reads packages/contracts/fixtures/daemon-envoy-requests/*.json TestTheDaemonsEnvoyCredentialFollowsTheStateItReadLast holds actual listener requests
//ci:reads packages/daemon/internal/notify/*.go daemonEnvoyRouteInventory inventories listener client routes
//ci:reads packages/daemon/internal/controller/*.go daemonEnvoyRouteInventory inventories liveness routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// Only the credential class is persisted. Body and path are the producer's bytes, including the
// registration selector and both delete conditions. The listener tests replay these captures.
type daemonEnvoyRequest struct {
	Method     string `json:"method"`
	Path       string `json:"path"`
	Credential string `json:"credential_class"`
	Body       string `json:"body"`
}

const envoyCaptureSession = "ses_daemon_capture"
const envoyCaptureRole = "legion-priv-controller"
const envoyCaptureStopMillis int64 = 2000000000000

func TestTheDaemonsEnvoyCredentialFollowsTheStateItReadLast(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"lastReadPublic", "lastReadClosingOrPrivate", "noReadSinceStart", "privatePod", "noDispatch", "noPlatformTokenBeforeAnyRead", "noPlatformTokenAfterAClosingRead"} {
		t.Run(scenario, func(t *testing.T) {
			for _, mode := range []string{"shared", "broker"} {
				t.Run(mode, func(t *testing.T) {
					testDaemonEnvoyCredentials(t, scenario, mode)
				})
			}
		})
	}
	t.Run("guard", daemonEnvoyRouteInventory)
}

func testDaemonEnvoyCredentials(t *testing.T, scenario, mode string) {
	t.Helper()
	var mu sync.Mutex
	var heard []daemonEnvoyRequest
	platform := "platform-one"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		class := "unknown"
		switch r.Header.Get("Authorization") {
		case "Bearer shared":
			if scenario == "privatePod" || mode == "broker" {
				t.Error("a caller without a shared credential presented one")
			}
			class = "shared"
		case "DPoP " + daemonBrokerToken:
			if mode != "broker" || r.Header.Get("DPoP") == "" {
				t.Error("a broker call lacked its configured transport or proof")
			}
			class = "broker"
		case "Bearer " + platform:
			class = "platform"
		case "":
			class = "none"
		}
		if class == "unknown" {
			t.Error("listener received an unexpected credential class")
		}
		if class != "broker" && r.Header.Get("DPoP") != "" {
			t.Error("a non-broker call carried a broker proof")
		}
		heard = append(heard, daemonEnvoyRequest{r.Method, r.URL.RequestURI(), class, string(body)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/messages/publish":
			io.WriteString(w, `{"holder":"ses_daemon_capture"}`)
		case "/v1/roles/" + envoyCaptureRole:
			io.WriteString(w, `{"holder":"ses_daemon_capture","last_seen":1}`)
		case "/v1/registry/" + envoyCaptureSession:
			io.WriteString(w, `{"client_instance_id":"epoch-1","last_seen":1}`)
		case "/v1/sessions/" + envoyCaptureSession:
			io.WriteString(w, `{"deleted":true}`)
		default:
			t.Errorf("unlisted listener request %s %s", r.Method, r.URL)
		}
	}))
	defer server.Close()
	take := func() []daemonEnvoyRequest {
		mu.Lock()
		defer mu.Unlock()
		got := heard
		heard = nil
		return got
	}
	file := filepath.Join(t.TempDir(), "platform-token")
	writeToken := func(value string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeToken(platform)
	state := dispatch.PrivacyPublic
	var readErr error
	g := privacy.New("PRIV", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
		return dispatch.Privacy{Project: "PRIV", State: state}, readErr
	}), privacy.Options{})
	var output testlog.Buffer
	log := slog.New(slog.NewJSONHandler(&output, nil))
	cfg := config.Config{Project: "PRIV", EnvoyURL: server.URL, EnvoyDaemonTokenFile: file, DispatchURL: "https://dispatch.invalid"}
	p := plan{project: "priv", privacy: g, secrets: map[string]string{"ENVOY_TOKEN": "shared"}}
	baseClass, capture := "shared", scenario
	if mode == "broker" {
		cfg.Runtime = listenerBrokerConfig(server.URL).Runtime
		broker := newCredentialBroker(t, mintsTheDaemonsToken)
		client, _, err := tradeBrokerCredential(t.Context(), cfg, getenvOf(podIdentity(t, broker.url)), log)
		if err != nil {
			t.Fatal(err)
		}
		p.listener.transport = cipherclient.NewTokenTransport(client, http.DefaultTransport)
		p.secrets = nil
		baseClass, capture = "broker", "broker-"+scenario
	}
	if scenario == "privatePod" {
		p.secrets = nil
		if mode == "shared" {
			baseClass = "none"
		}
	}
	if scenario == "noDispatch" {
		cfg.DispatchURL = ""
	}
	if scenario == "noPlatformTokenBeforeAnyRead" || scenario == "noPlatformTokenAfterAClosingRead" {
		cfg.EnvoyDaemonTokenFile = ""
	}
	var publisher *notify.HTTPPublisher
	var lookup func(context.Context, string) (string, string, error)
	var prober *controller.Prober
	runner := &outbox{log: log}
	rebuild := func() {
		publisher = p.envoyPublisher(cfg, log)
		runner.notices = publisher
		lookup = roleHolderLookup(cfg.EnvoyURL, p.envoyListenerCredential(cfg, log))
		prober = controllerProber(cfg, p, log)
	}
	rebuild()
	publish := func() error {
		return runner.publish(t.Context(), "notifications.legion.priv.state", "a daemon notice", map[string]string{"project": "PRIV"}, "daemon-capture")
	}
	check := func(requests []daemonEnvoyRequest, class string, count int) {
		t.Helper()
		if len(requests) != count {
			t.Fatalf("listener heard %d requests, want %d", len(requests), count)
		}
		for _, request := range requests {
			want := class
			if request.Method == http.MethodDelete && cfg.EnvoyDaemonTokenFile != "" {
				want = "platform"
			}
			if request.Credential != want {
				t.Errorf("%s %s credential = %s, want %s", request.Method, request.Path, request.Credential, want)
			}
		}
	}
	cleanStop := func() {
		var inFlight sessionStopsInFlight
		cleanSessionStop(&inFlight, cfg.EnvoyURL, p.envoyListenerCredential(cfg, log), cfg.EnvoyDaemonTokenFile, log)(envoyCaptureSession)
		inFlight.wait()
	}
	checkCleanStop := func(class string) {
		t.Helper()
		requests := take()
		check(requests, class, 2)
		if requests[0].Method != http.MethodGet || !strings.HasPrefix(requests[0].Path, "/v1/registry/") || requests[1].Method != http.MethodDelete || !strings.HasPrefix(requests[1].Path, "/v1/sessions/") {
			t.Fatal("the asynchronous clean stop lost its registration-read/delete sequence")
		}
	}
	calls := func(class, name string) {
		t.Helper()
		if err := publish(); err != nil {
			t.Fatal(err)
		}
		if _, err := runner.publishKept(t.Context(), "notifications.legion.priv.state", "a daemon notice", map[string]string{"project": "PRIV"}, "daemon-capture-kept"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := lookup(t.Context(), envoyCaptureRole); err != nil {
			t.Fatal(err)
		}
		if _, _, err := publisher.RoleHolder(t.Context(), envoyCaptureRole); err != nil {
			t.Fatal(err)
		}
		if got := prober.Probe(t.Context(), envoyCaptureSession); got != controller.Live {
			t.Fatalf("liveness = %s", got)
		}
		(sessionStop{sessions: publisher, log: log}).send(envoyCaptureSession, time.UnixMilli(envoyCaptureStopMillis))
		requests := take()
		check(requests, class, 7)
		if name != "" {
			holdDaemonEnvoyCapture(t, name, requests)
		}
		cleanStop()
		checkCleanStop(class)
	}
	held := func() {
		t.Helper()
		// A marshaler that fails proves the hold runs before payload serialization.
		err := runner.publish(t.Context(), "notifications.legion.priv.state", "held", json.RawMessage("invalid-json"), "held")
		if !errors.Is(err, notify.ErrPublishHeld) || !errors.Is(err, wait.ErrWaiting) || errors.Is(err, notify.ErrNoHolder) || permanentRefusal(record.OutboxRow{}, err) {
			t.Fatalf("publish hold = %v", err)
		}
		if _, err := runner.publishKept(t.Context(), "notifications.legion.priv.state", "held", nil, "held-kept"); !errors.Is(err, notify.ErrPublishHeld) {
			t.Fatalf("kept publish hold = %v", err)
		}
		if got := take(); len(got) != 0 {
			t.Fatalf("held publish sent %d requests", len(got))
		}
	}
	unavailable := func() {
		t.Helper()
		held()
		held()
		if _, _, err := lookup(t.Context(), envoyCaptureRole); err == nil {
			t.Fatal("unavailable platform credential allowed a supervisor role read")
		}
		if _, _, err := publisher.RoleHolder(t.Context(), envoyCaptureRole); err == nil {
			t.Fatal("unavailable platform credential allowed a role read")
		}
		if _, err := publisher.ReadSessionRegistration(t.Context(), envoyCaptureSession); err == nil {
			t.Fatal("unavailable platform credential allowed a registration read")
		}
		if prober.Probe(t.Context(), envoyCaptureSession) != controller.Unknown {
			t.Fatal("unavailable platform credential allowed a liveness read")
		}
		if _, err := publisher.DeleteSession(t.Context(), envoyCaptureSession, notify.DeleteConditions{NotRegisteredAfter: time.UnixMilli(envoyCaptureStopMillis)}); err == nil {
			t.Fatal("unavailable platform credential allowed a direct delete")
		}
		cleanStop()
		if got := take(); len(got) != 0 {
			t.Fatalf("unavailable platform credential sent %d requests", len(got))
		}
	}
	switch scenario {
	case "noReadSinceStart", "noPlatformTokenBeforeAnyRead":
		held()
		readErr = errors.New("state unavailable")
		g.Refresh(t.Context())
		held()
		if cfg.EnvoyDaemonTokenFile != "" {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			unavailable()
			writeToken(platform)
		}
		if _, _, err := lookup(t.Context(), envoyCaptureRole); err != nil {
			t.Fatal(err)
		}
		if prober.Probe(t.Context(), envoyCaptureSession) != controller.Live {
			t.Fatal("unread liveness held")
		}
		(sessionStop{sessions: publisher, log: log}).send(envoyCaptureSession, time.UnixMilli(envoyCaptureStopMillis))
		class := baseClass
		if cfg.EnvoyDaemonTokenFile != "" {
			class = "platform"
		}
		unread := take()
		check(unread, class, 4)
		holdDaemonEnvoyCapture(t, capture+"-reads", unread)
		cleanStop()
		checkCleanStop(class)
		readErr = nil
		g.Refresh(t.Context())
		calls(baseClass, capture)
	case "lastReadPublic":
		g.Refresh(t.Context())
		calls(baseClass, capture)
		readErr = errors.New("state unavailable")
		g.Refresh(t.Context())
		calls(baseClass, "")
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := publish(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := lookup(t.Context(), envoyCaptureRole); err != nil {
			t.Fatal(err)
		}
		if prober.Probe(t.Context(), envoyCaptureSession) != controller.Live {
			t.Fatal("public liveness required the missing platform token")
		}
		if _, err := publisher.ReadSessionRegistration(t.Context(), envoyCaptureSession); err != nil {
			t.Fatal(err)
		}
		if _, err := publisher.DeleteSession(t.Context(), envoyCaptureSession, notify.DeleteConditions{}); err == nil {
			t.Fatal("public delete fell back from a configured missing platform file")
		}
		cleanStop()
		check(take(), baseClass, 5)
		writeToken(platform)
		calls(baseClass, "")
	case "lastReadClosingOrPrivate", "privatePod":
		for _, known := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
			state, readErr = known, nil
			g.Refresh(t.Context())
			calls("platform", capture+"-"+string(known))
			readErr = errors.New("state unavailable")
			g.Refresh(t.Context())
			calls("platform", "")
			mu.Lock()
			platform += "-rotated"
			mu.Unlock()
			writeToken(platform)
			calls("platform", "")
		}
		for _, bad := range []string{"blank", "missing", "unreadable", "unconfigured"} {
			t.Run(bad, func(t *testing.T) {
				switch bad {
				case "blank":
					writeToken(" \n")
				case "missing":
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
				case "unreadable":
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(file, 0700); err != nil {
						t.Fatal(err)
					}
				case "unconfigured":
					cfg.EnvoyDaemonTokenFile = ""
					rebuild()
				}
				unavailable()
				if bad == "unreadable" {
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
				}
				if bad != "unconfigured" {
					writeToken(platform)
					calls("platform", "")
				}
			})
		}
		if got := strings.Count(output.String(), "listener publication held"); got != 2 {
			t.Fatalf("hold diagnostics = %d, want once per credential selector: %s", got, output.String())
		}
		state, readErr = dispatch.PrivacyPublic, nil
		g.Refresh(t.Context())
		calls(baseClass, "")
	case "noPlatformTokenAfterAClosingRead":
		if _, err := publisher.ReadSessionRegistration(t.Context(), envoyCaptureSession); err != nil {
			t.Fatal(err)
		}
		check(take(), baseClass, 1)
		state = dispatch.PrivacyClosing
		g.Refresh(t.Context())
		unavailable()
		readErr = errors.New("state unavailable")
		g.Refresh(t.Context())
		unavailable()
		state, readErr = dispatch.PrivacyPublic, nil
		g.Refresh(t.Context())
		calls(baseClass, "")
	case "noDispatch":
		calls(baseClass, capture)
	}
}

func holdDaemonEnvoyCapture(t *testing.T, name string, requests []daemonEnvoyRequest) {
	t.Helper()
	path := filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-envoy-requests", name+".json")
	data, err := json.MarshalIndent(requests, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if *updateStateFixtures {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, data) {
		t.Fatalf("actual daemon requests differ from %s; regenerate with -update", path)
	}
}

// Like the other daemon inventories, inspect Go syntax, not source substrings. Every /v1 path
// literal in either client package must have a table row; a newly constructed route fails closed.
func daemonEnvoyRouteInventory(t *testing.T) {
	t.Helper()
	want := []string{"/v1/messages/publish", "/v1/registry/%s?include=unresponsive&view=registration", "/v1/roles/%s", "/v1/roles/", "/v1/sessions/%s?if_not_registered_after=%d"}
	var found []string
	sites := map[string]string{"notify.publish": "MethodPost", "notify.ReadSessionRegistration": "MethodGet", "notify.RoleHolder": "MethodGet", "notify.DeleteSession": "MethodDelete", "controller.Probe": "MethodGet"}
	seen := map[string]int{}
	for _, dir := range []string{"notify", "controller"} {
		files, err := filepath.Glob(filepath.Join("..", dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					target, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkg, ok := target.X.(*ast.Ident)
					if !ok || pkg.Name != "http" || (target.Sel.Name != "NewRequestWithContext" && target.Sel.Name != "NewRequest") {
						return true
					}
					key := dir + "." + fn.Name.Name
					index := 0
					if target.Sel.Name == "NewRequestWithContext" {
						index = 1
					}
					method, ok := call.Args[index].(*ast.SelectorExpr)
					if !ok || sites[key] == "" || method.Sel.Name != sites[key] {
						t.Errorf("unlisted listener request construction %s in %s", key, path)
					}
					seen[key]++
					return true
				})
			}
			ast.Inspect(file, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				value, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				if at := strings.Index(value, "/v1/"); at >= 0 {
					route := value[at:]
					if !slices.Contains(want, route) {
						t.Errorf("unlisted listener route in %s: %s", path, route)
					}
					if !slices.Contains(found, route) {
						found = append(found, route)
					}
				}
				return true
			})
		}
	}
	slices.Sort(want)
	slices.Sort(found)
	if !slices.Equal(want, found) {
		t.Fatalf("listener route inventory = %v, want %v", found, want)
	}
	for site := range sites {
		if seen[site] != 1 {
			t.Errorf("listener request construction %s count = %d, want 1", site, seen[site])
		}
	}
}
