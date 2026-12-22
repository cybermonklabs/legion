//go:build multiprocess

// The authentication-time series on real envoy-dispatch processes built from this tree. One process
// signs people in with the dev sign-in and checks broker tokens at a real broker, the broker's own
// handlers on
// Postgres (ciphertest.NewRig), which skips without BROKER_TEST_DATABASE_URL; the other names its
// people by header identity. Each row reads the process's GET /metrics before and after what it
// sends, so the requests a row's setup sends are counted apart from the one it times.

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// authSeriesMetric is the series read from /metrics, by the name /metrics serves it under.
const authSeriesMetric = "envoy_dispatch_auth_duration_seconds"

// authSeriesBounds are the bucket bounds the histogram must carry, as /metrics writes them.
var authSeriesBounds = []string{"0.0025", "0.005", "0.01", "0.025"}

// authSeriesRead is one read of a process's GET /metrics: the series' count under each credential
// label, and the series' lines as the process wrote them, for the test's log.
type authSeriesRead struct {
	counts map[string]int64
	lines  []string
}

// readAuthSeries reads process's GET /metrics, under the Host the dev sign-in server answers
// (revokeSend), which a header server answers too.
func readAuthSeries(t *testing.T, process *dispatchProcess) authSeriesRead {
	t.Helper()
	answer, err := revokeSend(process, http.MethodGet, "/metrics", "", nil)
	if err != nil || answer.status != http.StatusOK {
		t.Fatalf("GET /metrics: %v %s, want 200", err, answer)
	}
	read := authSeriesRead{counts: map[string]int64{}}
	prefix := authSeriesMetric + `_count{credential="`
	for line := range strings.Lines(string(answer.body)) {
		if !strings.HasPrefix(line, authSeriesMetric) {
			continue
		}
		read.lines = append(read.lines, strings.TrimSpace(line))
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		label, count, ok := strings.Cut(strings.TrimSpace(rest), `"} `)
		value, err := strconv.ParseInt(count, 10, 64)
		if !ok || err != nil {
			t.Fatalf("read the series' count line %q: %v", line, err)
		}
		read.counts[label] = value
	}
	return read
}

// requireAuthSeriesMoved runs act and fails unless the series on process moved by want under
// each credential label, and by nothing under any other: what names the act.
func requireAuthSeriesMoved(t *testing.T, process *dispatchProcess, what string, want map[string]int64, act func()) {
	t.Helper()
	before := readAuthSeries(t, process)
	act()
	after := readAuthSeries(t, process)
	moved := map[string]int64{}
	for label, count := range after.counts {
		if by := count - before.counts[label]; by != 0 {
			moved[label] = by
		}
	}
	if !maps.Equal(moved, want) {
		t.Errorf("%s moved %s's counts by %v, want %v; the series after it:\n%s", what, authSeriesMetric, moved, want, strings.Join(after.lines, "\n"))
	}
}

// requireAuthSeriesStatus is a request on process that must be answered status, for an act.
func requireAuthSeriesStatus(t *testing.T, process *dispatchProcess, method, path string, header http.Header, status int) {
	t.Helper()
	answer, err := revokeSend(process, method, path, "", header)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if answer.status != status {
		t.Errorf("%s %s: %s, want %d", method, path, answer, status)
	}
}

// requireAuthSeriesBuckets fails unless each label the series holds on process carries a bucket of
// each bound in authSeriesBounds, and logs the series' lines it read.
func requireAuthSeriesBuckets(t *testing.T, process *dispatchProcess, name string) {
	t.Helper()
	read := readAuthSeries(t, process)
	t.Logf("%s's GET /metrics, the lines of %s:\n%s", name, authSeriesMetric, strings.Join(read.lines, "\n"))
	if len(read.counts) == 0 {
		t.Errorf("%s's GET /metrics holds no %s count", name, authSeriesMetric)
	}
	for label := range read.counts {
		for _, bound := range authSeriesBounds {
			bucket := fmt.Sprintf(`%s_bucket{credential=%q,le=%q}`, authSeriesMetric, label, bound)
			if !slices.ContainsFunc(read.lines, func(line string) bool { return strings.HasPrefix(line, bucket+" ") }) {
				t.Errorf("%s's GET /metrics holds no line %s", name, bucket)
			}
		}
	}
}

// authSeriesGitHub starts a fake GitHub API answering installation lookup, token mint and a pull
// request read, so the dev sign-in server's GitHub proxy answers 200 to a signed-in caller.
func authSeriesGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	const token = "ghs_auth_series_77"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":77,"app_slug":"multiprocess","permissions":{"pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, token, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+token {
			_, _ = io.WriteString(w, "[]")
			return
		}
		_, _ = io.WriteString(w, `{"state":"open","title":"Ship it"}`)
	})
	return githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

// Two envoy-dispatch processes, each on a database of its own. On the dev sign-in server, whose
// broker is the rig and whose GitHub proxy talks to authSeriesGitHub: a request with a sign-in
// cookie, a personal token, a broker-issued token, the shared token, and none, each GET
// /api/v1/whoami, each counts 1 under its label and nothing under any other; GET /auth/whoami and
// a GitHub proxy read with the sign-in cookie each count 1 under cookie; a live socket and a
// document socket opened with the cookie each count 1 under cookie as they upgrade; and the
// probes, the dev sign-in and GET /api/v1, which resolve no caller and run no access gate, count
// nothing. On the header server a request with header identity and one with none each count 1.
// Every label either process holds then carries the buckets 0.0025, 0.005, 0.01 and 0.025, and the
// test logs the series' lines each process served.
//
// Its negative control is DISPATCH_AUTH_SERIES_TEST_BINARY in the test's environment, naming an
// envoy-dispatch built from the base: both processes run that build, whose GET /metrics holds no
// such series, and every row that expects a count fails.
func TestEachCredentialKindIsTimedOnceInTheServersMetrics(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	rig := ciphertest.NewRig(t)
	binary := os.Getenv("DISPATCH_AUTH_SERIES_TEST_BINARY")
	if binary != "" {
		t.Logf("DISPATCH_AUTH_SERIES_TEST_BINARY=%s: both processes run that build, so every row that expects a count fails if it serves no %s", binary, authSeriesMetric)
	}
	accountToken := writeFile(t, "dispatch-account-token", rig.UIToken)
	github := authSeriesGitHub(t)
	signInEnv := githubAppEnv(t, github.URL)
	maps.Copy(signInEnv, map[string]string{
		"DISPATCH_DEV_SIGNIN":                       "1",
		"DISPATCH_DEV_SIGNIN_SHARED_KEY":            "auth-series-harness",
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":          "",
		"DISPATCH_INSECURE_COOKIE":                  "1",
		"DISPATCH_SERVER_URL":                       revokeOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                rig.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": accountToken,
	})
	signIn := startDispatchProcessWith(t, databaseURLOf(t, storetest.Open(t)), dispatchOptions{Binary: binary, Env: signInEnv})
	header := startDispatchProcessWith(t, databaseURLOf(t, storetest.Open(t)), dispatchOptions{Binary: binary})
	signIn.waitHealthy(t)
	header.waitHealthy(t)
	const whoami = "/api/v1/whoami"

	t.Run("on the dev sign-in server", func(t *testing.T) {
		var person http.Header
		requireAuthSeriesMoved(t, signIn, "the probes and the dev sign-in", map[string]int64{}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, "/healthz", nil, http.StatusOK)
			requireAuthSeriesStatus(t, signIn, http.MethodGet, "/livez", nil, http.StatusNoContent)
			person = signInOn(t, signIn, "timed@d.example")
		})
		requireAuthSeriesMoved(t, signIn, "a request with the sign-in cookie", map[string]int64{"cookie": 1}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, whoami, person, http.StatusOK)
		})
		requireAuthSeriesMoved(t, signIn, "GET /auth/whoami with the sign-in cookie", map[string]int64{"cookie": 1}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, "/auth/whoami", person, http.StatusOK)
		})
		requireAuthSeriesMoved(t, signIn, "a GitHub proxy read with the sign-in cookie", map[string]int64{"cookie": 1}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, githubapi.Prefix+"repos/acme/web/pulls/1", person, http.StatusOK)
		})
		requireAuthSeriesMoved(t, signIn, "GET /api/v1 (resolves no credential and runs no gate)", map[string]int64{}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, "/api/v1", person, http.StatusOK)
		})

		var minted expiringToken
		if err := json.Unmarshal(revokeCall(t, signIn, http.MethodPost, "/api/v1/me/agent-tokens", encodedBody(t, map[string]any{"name": "timed", "scopes": []string{model.ScopePerson}}), person, http.StatusCreated), &minted); err != nil || minted.Token == "" {
			t.Fatalf("mint a personal token: %v", err)
		}
		requireAuthSeriesMoved(t, signIn, "a request with a personal token", map[string]int64{"personal_token": 1}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, whoami, http.Header{"Authorization": {"Bearer " + minted.Token}}, http.StatusOK)
		})

		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		traded := brokerToken(t, rig, key)
		requireAuthSeriesMoved(t, signIn, "a request with a broker-issued token", map[string]int64{"broker_token": 1}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, whoami, brokerHeaders(t, key, traded, http.MethodGet, whoami), http.StatusOK)
		})
		requireAuthSeriesMoved(t, signIn, "a request with the shared token", map[string]int64{"shared_token": 1}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, whoami, http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}, http.StatusOK)
		})
		requireAuthSeriesMoved(t, signIn, "a request with no credential", map[string]int64{"none": 1}, func() {
			requireAuthSeriesStatus(t, signIn, http.MethodGet, whoami, nil, http.StatusUnauthorized)
		})

		requireAuthSeriesMoved(t, signIn, "the live socket's upgrade", map[string]int64{"cookie": 1}, func() {
			dialed := person.Clone()
			dialed.Del("Origin")
			dialed.Set("Host", revokeHost)
			conn, response, err := gws.DefaultDialer.Dial("ws://127.0.0.1:"+strconv.Itoa(signIn.port)+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", dialed)
			if err != nil {
				status := "no response"
				if response != nil {
					status = response.Status
				}
				t.Fatalf("open the live socket: %v (%s)", err, status)
			}
			t.Cleanup(func() { _ = conn.Close() })
		})

		revokeCall(t, signIn, http.MethodPost, "/api/v1/projects", `{"key":"TIMED","name":"Timed"}`, person, http.StatusCreated)
		var spec struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		if err := json.Unmarshal(revokeCall(t, signIn, http.MethodPost, "/api/v1/issues", `{"project":"TIMED","title":"A timed spec","spec":"A spec.","force":true}`, person, http.StatusCreated), &spec); err != nil || spec.PrimaryArtifactID == "" {
			t.Fatalf("create the spec: %v", err)
		}
		requireAuthSeriesMoved(t, signIn, "the document socket's upgrade", map[string]int64{"cookie": 1}, func() {
			openDocumentOn(t, signIn, spec.PrimaryArtifactID, person)
		})
		requireAuthSeriesBuckets(t, signIn, "the dev sign-in server")
	})

	t.Run("on the header server", func(t *testing.T) {
		requireAuthSeriesMoved(t, header, "the probes", map[string]int64{}, func() {
			requireAuthSeriesStatus(t, header, http.MethodGet, "/healthz", nil, http.StatusOK)
			requireAuthSeriesStatus(t, header, http.MethodGet, "/livez", nil, http.StatusNoContent)
		})
		requireAuthSeriesMoved(t, header, "a request with header identity", map[string]int64{"header": 1}, func() {
			requireAuthSeriesStatus(t, header, http.MethodGet, whoami, asUser(dispatchTestLogin), http.StatusOK)
		})
		requireAuthSeriesMoved(t, header, "a request with no credential", map[string]int64{"none": 1}, func() {
			requireAuthSeriesStatus(t, header, http.MethodGet, whoami, nil, http.StatusUnauthorized)
		})
		requireAuthSeriesBuckets(t, header, "the header server")
	})
}
