package main

//ci:reads packages/contracts/fixtures/daemon-envoy-requests/*.json TestTheDaemonsListenerCallsSucceedInEachState replays actual daemon request captures

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

type daemonListenerRequest struct {
	Method     string `json:"method"`
	Path       string `json:"path"`
	Credential string `json:"credential_class"`
	Body       string `json:"body"`
}

type daemonListenerCapture struct {
	name     string
	requests []daemonListenerRequest
}

// These files are written only by the daemon capture test's existing -update mode. The reader
// preserves each captured path and body; only the credential class becomes a real fixture token.
func readDaemonListenerCaptures(t *testing.T) []daemonListenerCapture {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-envoy-requests")
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"lastReadClosingOrPrivate-closing.json", "lastReadClosingOrPrivate-private.json", "lastReadPublic.json", "noDispatch.json", "noReadSinceStart-reads.json", "noReadSinceStart.json", "privatePod-closing.json", "privatePod-private.json"}
	var names []string
	var captures []daemonListenerCapture
	for _, path := range paths {
		name := filepath.Base(path)
		names = append(names, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var requests []daemonListenerRequest
		if err := json.Unmarshal(data, &requests); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if len(requests) == 0 {
			t.Fatalf("%s captures no actual requests", path)
		}
		counts := map[string]int{}
		for _, request := range requests {
			route := daemonListenerRoute(t, request)
			counts[route]++
			credential := "shared"
			if strings.HasPrefix(name, "lastReadClosingOrPrivate-") || strings.HasPrefix(name, "privatePod-") || route == "cleanStop" {
				credential = "platform"
			}
			if request.Credential != credential {
				t.Fatalf("%s %s credential class = %q, want %s", name, route, request.Credential, credential)
			}
		}
		for route, count := range map[string]int{"publish": 2, "roleRead": 3, "registrationRead": 1, "cleanStop": 1} {
			if name == "noReadSinceStart-reads.json" {
				if route == "publish" {
					count = 0
				}
				if route == "roleRead" {
					count = 2
				}
			}
			if counts[route] != count {
				t.Fatalf("%s captures %d %s requests, want %d", name, counts[route], route, count)
			}
		}
		captures = append(captures, daemonListenerCapture{name, requests})
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("daemon capture files = %v, want %v; generate them with the daemon's capture test before replay", names, want)
	}
	return captures
}

func daemonListenerRoute(t *testing.T, request daemonListenerRequest) string {
	t.Helper()
	parsed, err := url.ParseRequestURI(request.Path)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case request.Method == http.MethodPost && parsed.Path == "/v1/messages/publish":
		return "publish"
	case request.Method == http.MethodGet && parsed.Path == "/v1/roles/legion-priv-controller":
		return "roleRead"
	case request.Method == http.MethodGet && parsed.Path == "/v1/registry/ses_daemon_capture":
		if parsed.Query().Get("include") != "unresponsive" || parsed.Query().Get("view") != "registration" {
			t.Fatal("captured registration read lost its minimal selector")
		}
		return "registrationRead"
	case request.Method == http.MethodDelete && parsed.Path == "/v1/sessions/ses_daemon_capture":
		if parsed.Query().Get("client_instance_id") != "epoch-1" || parsed.Query().Get("if_not_registered_after") != "2000000000000" {
			t.Fatal("captured clean stop lost a registration-generation condition")
		}
		return "cleanStop"
	default:
		t.Fatalf("unlisted captured daemon listener route %s %s", request.Method, request.Path)
		return ""
	}
}

func TestTheDaemonsListenerCallsSucceedInEachState(t *testing.T) {
	captures := readDaemonListenerCaptures(t)
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, bearers: true})
	daemons, err := resolveListenerLegionDaemonPrincipals(func(key string) string {
		if key == "ENVOY_LEGION_DAEMON_PRINCIPALS" {
			return daemonStopPrincipal + "=PRIV"
		}
		return ""
	}, rig.cluster.issuer.URL(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.deps.legionDaemons = daemons
	platform := rig.cluster.token(t, daemonStopPrincipal)
	// Do not open or replace the listener's first-answer gate. Start and await the actual view.
	rig.startView(t)
	private := false
	register := func(t *testing.T) {
		t.Helper()
		const session = "ses_daemon_capture"
		token := rig.token(session, "capture@example.com", "PRIV")
		var body map[string]any
		if err := json.Unmarshal([]byte(consumerRegistration(session, "epoch-1")), &body); err != nil {
			t.Fatal(err)
		}
		body["client_instance_id"], body["title"], body["dir"] = "epoch-1", "daemon capture title", "/capture/private"
		requireStatus(t, rig.post(t, token, "/v1/interests/subscribe", body), http.StatusOK, "the fixture's real session registration")
		requireStatus(t, rig.post(t, token, "/v1/roles/set", map[string]any{"session_id": session, "role": "legion-priv-controller", "client_instance_id": "epoch-1"}), http.StatusOK, "the fixture's real controller role claim")
	}
	for _, route := range []string{"publish", "roleRead", "registrationRead", "cleanStop"} {
		t.Run(route, func(t *testing.T) {
			for _, state := range []string{"public", "closing", "private"} {
				t.Run(state, func(t *testing.T) {
					if state == "public" && private {
						rig.awaitApplied(t, rig.deleteKey(t, "PRIV"))
						private = false
					}
					if state != "public" {
						// The listener represents both closing and private with Dispatch's same bucket
						// key, retaining private_since when closing becomes private.
						rig.awaitApplied(t, rig.putValue(t, rig.projectValue("PRIV", nil, []string{"capture@example.com"})))
						private = true
					}
					register(t)
					for _, capture := range captures {
						t.Run(capture.name, func(t *testing.T) {
							for _, request := range capture.requests {
								if daemonListenerRoute(t, request) != route {
									continue
								}
								if route == "cleanStop" {
									register(t)
								}
								bearer := privateRigSharedToken
								if request.Credential == "platform" {
									bearer = platform
								}
								answer := rig.callBearer(t, request.Method, bearer, request.Path, request.Body)
								requireStatus(t, answer, http.StatusOK, capture.name+" "+route+" while "+state)
								switch route {
								case "publish":
									if eventOf(t, answer) == "" {
										t.Fatal("listener accepted no published event")
									}
								case "roleRead":
									var holder listenerwire.RoleHolder
									if err := json.Unmarshal(answer.Body.Bytes(), &holder); err != nil || holder.Holder != "ses_daemon_capture" {
										t.Fatalf("role answer = %s (%v)", answer.Body.String(), err)
									}
									want := "daemon capture title"
									if private && request.Credential == "shared" {
										want = ""
									}
									if holder.Title != want {
										t.Fatalf("scoped role title = %q, want %q", holder.Title, want)
									}
								case "registrationRead":
									var registration listenerwire.SessionRegistration
									if err := json.Unmarshal(answer.Body.Bytes(), &registration); err != nil || registration.ClientInstanceID != "epoch-1" {
										t.Fatalf("registration answer = %s (%v)", answer.Body.String(), err)
									}
								case "cleanStop":
									requireStopped(t, rig, answer, "ses_daemon_capture", "the captured conditional clean stop")
								}
							}
						})
					}
				})
			}
		})
	}
}
