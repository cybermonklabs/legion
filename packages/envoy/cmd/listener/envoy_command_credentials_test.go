package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

type standaloneRequest struct{ method, path, authorization, proof string }

type standaloneRequests struct {
	mu   sync.Mutex
	seen []standaloneRequest
}

func (s *standaloneRequests) serve(t *testing.T, next http.Handler) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.seen = append(s.seen, standaloneRequest{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("DPoP")})
		s.mu.Unlock()
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func (s *standaloneRequests) since(n int) []standaloneRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen[n:])
}

func (s *standaloneRequests) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}

func runStandaloneEnvoy(t *testing.T, bin string, env []string, args ...string) envoyRun {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader("hello from a standalone call")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	result := envoyRun{stdout: stdout.String(), stderr: stderr.String()}
	if errors.As(err, &exit) {
		result.exit = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run envoy: %v", err)
	}
	return result
}

// c-credentials parts (7), (8), (11) and (12) of INFRA-3469, for a standalone call (no agent
// socket, a found omp session) at listeners from the head: an open loopback listener takes a send
// that carries no credential, a listener that requires one refuses it with its reason, no argument
// list of the !command's shell or its parents holds the bearer it prints, and a broker token of
// another session gets the listener's 403 for the source_session it may not act as.
func TestEnvoyCommandStandaloneCredentialsWithTheHeadsListener(t *testing.T) {
	t.Parallel()
	const (
		owner  = "5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5f"
		peer   = "7f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0"
		other  = "0e9d8c7b-6a59-4847-a635-241302f1e0d9"
		shared = "listener-shared-bearer-0011"
	)
	rig := newEdgeRigServing(t, nil)
	startSessionStandIn(t, rig.url, owner, answerDone)
	peerRelay := startSessionStandIn(t, rig.url, peer, answerDone)
	logger := rig.harness.config.logger
	var openSeen, closedSeen standaloneRequests
	open := openSeen.serve(t, apiAuth(listenerAPIAuth{logger: logger}, rig.mux))
	closed := closedSeen.serve(t, apiAuth(listenerAPIAuth{token: shared, logger: logger}, rig.mux))
	signing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if token, ok := strings.CutPrefix(req.Header.Get("Authorization"), bearerPrefix); ok {
			signed := rig.caller.Signed(t, req.Method, listenerBrokerOrigin+req.URL.EscapedPath(), token)
			req.Host = strings.TrimPrefix(listenerBrokerOrigin, "http://")
			for _, key := range []string{"Authorization", "DPoP"} {
				req.Header.Set(key, signed.Header.Get(key))
			}
		}
		rig.handler.ServeHTTP(w, req)
	}))
	t.Cleanup(signing.Close)
	for _, session := range []string{owner, peer} {
		c, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: signing.URL, Bearer: rig.personToken(session), UserAgent: "envoy/test registration"})
		if err != nil {
			t.Fatal(err)
		}
		answer, err := c.Subscribe(t.Context(), listenerwire.SubscribeRequest{SessionID: session, Capabilities: []string{"aside"}, SelfSubscribed: true, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "envoy-command-" + session}})
		if err != nil {
			t.Fatalf("registration of %s = %s, %v", session, answer.Raw, err)
		}
	}
	bin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy", Dir: "../envoy", Flags: []string{"-tags", "testhooks"}})
	standalone := func(home string, extra ...string) []string {
		return append([]string{"PATH=/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + t.TempDir(), "ENVOY_TEST_ANCESTRY=omp", "OMP_SESSION_ID=" + owner}, extra...)
	}
	send := func(env []string) envoyRun {
		return runStandaloneEnvoy(t, bin, env, "session", "send", peer, "--message-file", "-", "--json")
	}
	receipt := func(what string, run envoyRun) string {
		t.Helper()
		var answer struct {
			EventID string `json:"event_id"`
		}
		if run.exit != 0 || json.Unmarshal([]byte(run.stdout), &answer) != nil || answer.EventID == "" {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q; want exit 0 and the listener's receipt", what, run.exit, run.stdout, run.stderr)
		}
		return answer.EventID
	}
	delivered := func(what, event string) {
		t.Helper()
		if got := peerRelay.receive(t, 1)[0].item; got.EventID != event || got.SourceSession != owner {
			t.Fatalf("%s: the peer got %+v; want %s from %s", what, got, event, owner)
		}
	}

	event := receipt("part (7)", send(standalone(t.TempDir(), "ENVOY_URL="+open)))
	seen := openSeen.since(0)
	if !slices.ContainsFunc(seen, func(r standaloneRequest) bool { return r.method == http.MethodPost && r.path == "/v1/messages/send" }) ||
		slices.ContainsFunc(seen, func(r standaloneRequest) bool { return r.authorization != "" || r.proof != "" }) {
		t.Fatalf("part (7): the open listener saw %+v; want a POST /v1/messages/send and no Authorization or DPoP header", seen)
	}
	delivered("part (7)", event)

	home := t.TempDir()
	dir := filepath.Join(home, ".config", "legion")
	settings, err := json.Marshal(map[string]any{"envoy": map[string]any{"enabled": true, "url": closed, "token": "!./bearer.sh"}})
	if err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
pid=$$
depth=0
while [ "$pid" -gt 1 ] && [ "$depth" -lt 12 ]; do
	printf 'pid %s\n' "$pid" >>argv.txt
	cat "/proc/$pid/cmdline" >>argv.txt
	printf '\n' >>argv.txt
	parent=
	while read -r key value; do
		if [ "$key" = "PPid:" ]; then parent=$value; fi
	done <"/proc/$pid/status"
	pid=${parent:-0}
	depth=$((depth + 1))
done
cat bearer.txt
`
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string]struct {
		data []byte
		mode os.FileMode
	}{"envoy.json": {settings, 0o600}, "bearer.sh": {[]byte(script), 0o700}, "bearer.txt": {[]byte(shared + "\n"), 0o600}} {
		if err := os.WriteFile(filepath.Join(dir, name), file.data, file.mode); err != nil {
			t.Fatal(err)
		}
	}
	r := send(standalone(home))
	event = receipt("part (11)", r)
	delivered("part (11)", event)
	argv, err := os.ReadFile(filepath.Join(dir, "argv.txt"))
	if err != nil {
		t.Fatalf("part (11): the !command recorded no argument list: %v", err)
	}
	if !bytes.Contains(argv, []byte(bin)) || !bytes.Contains(argv, []byte("bearer.sh")) {
		t.Fatalf("part (11): the recorded argument lists %q hold neither the envoy binary %s nor the !command; the walk did not read them", argv, bin)
	}
	if bytes.Contains(argv, []byte(shared)) || strings.Contains(r.stderr, shared) {
		t.Fatalf("part (11): an argument list or stderr holds the bearer: argument lists %q, stderr %q", argv, r.stderr)
	}

	before := closedSeen.count()
	r = send(standalone(t.TempDir(), "ENVOY_URL="+closed))
	seen = closedSeen.since(before)
	if r.exit != 1 || r.stdout != "" || !strings.Contains(r.stderr, `"status":401`) || !strings.Contains(strings.ToLower(r.stderr), "unauthorized") {
		t.Fatalf("part (8): exit %d, stdout %q, stderr %q; want exit 1 with the listener's 401 unauthorized", r.exit, r.stdout, r.stderr)
	}
	if len(seen) == 0 || slices.ContainsFunc(seen, func(r standaloneRequest) bool { return r.authorization != "" || r.proof != "" }) {
		t.Fatalf("part (8): the listener saw %+v; want the send with no Authorization or DPoP header", seen)
	}

	r = send(standalone(t.TempDir(), "ENVOY_URL="+signing.URL, "ENVOY_TOKEN="+rig.personToken(other)))
	if r.exit != 1 || r.stdout != "" || !strings.Contains(r.stderr, `"status":403`) || !strings.Contains(r.stderr, "may not act as "+owner) {
		t.Fatalf("part (12): exit %d, stdout %q, stderr %q; want exit 1 with the listener's 403 from sessionNotBound", r.exit, r.stdout, r.stderr)
	}

	marker := receipt("the marker send", send(standalone(t.TempDir(), "ENVOY_URL="+open)))
	peerRelay.noneBefore(t, contracts.Envelope{EventID: marker})
}
