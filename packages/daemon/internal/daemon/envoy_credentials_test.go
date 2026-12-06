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
	for _, scenario := range []string{"lastReadPublic", "lastReadClosingOrPrivate", "noReadSinceStart", "privatePod", "noDispatch"} {
		t.Run(scenario, func(t *testing.T) {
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
					if scenario == "privatePod" {
						t.Error("a private-only caller used the shared credential")
					}
					class = "shared"
				case "Bearer " + platform:
					class = "platform"
				case "":
					class = "none"
				}
				if class == "unknown" {
					t.Errorf("listener received an unexpected credential class")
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
			cfg := config.Config{EnvoyURL: server.URL, EnvoyDaemonTokenFile: file, DispatchURL: "https://dispatch.invalid"}
			p := plan{project: "PRIV", privacy: g, secrets: map[string]string{"ENVOY_TOKEN": "shared"}}
			if scenario == "privatePod" {
				// A private workload has no shared bearer available. Its daemon calls must still
				// use the rotating platform token; placement's pod-environment test owns the strip.
				p.secrets = nil
			}
			if scenario == "noDispatch" {
				cfg.DispatchURL = ""
			}
			publisher := p.envoyPublisher(cfg, log)
			runner := &outbox{notices: publisher, log: log}
			lookup := roleHolderLookup(cfg.EnvoyURL, publisher)
			prober := controller.NewProber(controller.ProberOptions{EnvoyURL: cfg.EnvoyURL, EnvoyToken: "shared", Credential: p.envoyCredential(cfg, log), Project: "priv", Log: log})
			publish := func() error {
				return runner.publish(t.Context(), "notifications.legion.priv.state", "a daemon notice", map[string]string{"project": "PRIV"}, "daemon-capture")
			}
			calls := func(class string, capture string) {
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
				if len(requests) != 7 {
					t.Fatalf("listener heard %d requests, want 7", len(requests))
				}
				for _, request := range requests {
					want := class
					if request.Method == http.MethodDelete {
						want = "platform"
					}
					if request.Credential != want {
						t.Errorf("%s %s credential = %s, want %s", request.Method, request.Path, request.Credential, want)
					}
				}
				if capture != "" {
					holdDaemonEnvoyCapture(t, capture, requests)
				}
				var inFlight sessionStopsInFlight
				cleanSessionStop(&inFlight, cfg.EnvoyURL, p.envoyPublisher(cfg, log), log)(envoyCaptureSession)
				inFlight.wait()
				stopped := take()
				if len(stopped) != 2 || stopped[0].Credential != class || stopped[1].Credential != "platform" {
					t.Fatalf("the real asynchronous clean stop sent %+v", stopped)
				}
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
			switch scenario {
			case "noReadSinceStart":
				held()
				readErr = errors.New("state unavailable")
				g.Refresh(t.Context())
				held()
				if _, _, err := lookup(t.Context(), envoyCaptureRole); err != nil {
					t.Fatal(err)
				}
				if prober.Probe(t.Context(), envoyCaptureSession) != controller.Live {
					t.Fatal("unread liveness held")
				}
				(sessionStop{sessions: publisher, log: log}).send(envoyCaptureSession, time.UnixMilli(envoyCaptureStopMillis))
				unread := take()
				if len(unread) != 4 {
					t.Fatalf("unread state sent %d liveness and stop requests, want 4", len(unread))
				}
				for _, request := range unread {
					want := "shared"
					if request.Method == http.MethodDelete {
						want = "platform"
					}
					if request.Credential != want {
						t.Errorf("unread credential = %s, want %s", request.Credential, want)
					}
				}
				holdDaemonEnvoyCapture(t, "noReadSinceStart-reads", unread)
				readErr = nil
				g.Refresh(t.Context())
				calls("shared", scenario)
			case "lastReadPublic":
				g.Refresh(t.Context())
				calls("shared", scenario)
				readErr = errors.New("state unavailable")
				g.Refresh(t.Context())
				calls("shared", "")
			case "lastReadClosingOrPrivate", "privatePod":
				for _, known := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
					state, readErr = known, nil
					g.Refresh(t.Context())
					calls("platform", scenario+"-"+string(known))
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
							if err := os.Mkdir(file, 0700); err != nil {
								t.Fatal(err)
							}
						case "unconfigured":
							cfg.EnvoyDaemonTokenFile = ""
							publisher = p.envoyPublisher(cfg, log)
							runner.notices = publisher
						}
						held()
						held()
						if _, _, err := publisher.RoleHolder(t.Context(), envoyCaptureRole); err == nil {
							t.Fatal("private role read fell back to shared")
						}
						if _, err := publisher.ReadSessionRegistration(t.Context(), envoyCaptureSession); err == nil {
							t.Fatal("private registration read fell back to shared")
						}
						probe := controller.NewProber(controller.ProberOptions{EnvoyURL: cfg.EnvoyURL, EnvoyToken: "shared", Credential: p.envoyCredential(cfg, log), Project: "priv", Log: log})
						if probe.Probe(t.Context(), envoyCaptureSession) != controller.Unknown {
							t.Fatal("private liveness read fell back to shared")
						}
						if got := take(); len(got) != 0 {
							t.Fatalf("unavailable private credential sent %d reads", len(got))
						}
					})
				}
				if got := strings.Count(output.String(), "listener publication held"); got != 2 {
					t.Fatalf("hold diagnostics = %d, want once per credential selector: %s", got, output.String())
				}
				state, readErr = dispatch.PrivacyPublic, nil
				g.Refresh(t.Context())
				if err := publish(); err != nil {
					t.Fatalf("public return did not release the same publisher: %v", err)
				}
				take()
			case "noDispatch":
				calls("shared", scenario)
			}
		})
	}
	t.Run("guard", daemonEnvoyRouteInventory)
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
	daemonEnvoyConstructionInventory(t)
}

func daemonEnvoyConstructionInventory(t *testing.T) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	publishers, direct, probers := 0, 0, 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			target, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if target.Sel.Name == "envoyPublisher" {
				publishers++
			}
			pkg, ok := target.X.(*ast.Ident)
			if !ok {
				return true
			}
			if pkg.Name == "notify" && target.Sel.Name == "New" {
				direct++
				if path != "envoy_credentials.go" {
					t.Errorf("daemon builds an unguarded listener publisher in %s", path)
				}
			}
			if pkg.Name == "controller" && target.Sel.Name == "NewProber" {
				probers++
				selected := false
				ast.Inspect(call, func(node ast.Node) bool {
					field, ok := node.(*ast.KeyValueExpr)
					if !ok {
						return true
					}
					key, ok := field.Key.(*ast.Ident)
					if !ok || key.Name != "Credential" {
						return true
					}
					value, ok := field.Value.(*ast.CallExpr)
					if !ok {
						return true
					}
					selector, ok := value.Fun.(*ast.SelectorExpr)
					selected = ok && selector.Sel.Name == "envoyCredential"
					return true
				})
				if !selected {
					t.Errorf("daemon liveness construction in %s does not select credentials per call", path)
				}
			}
			return true
		})
	}
	if publishers != 3 || direct != 1 || probers != 1 {
		t.Fatalf("daemon listener constructions = %d guarded publishers, %d direct constructors, %d probers; want 3, 1, 1", publishers, direct, probers)
	}
}
