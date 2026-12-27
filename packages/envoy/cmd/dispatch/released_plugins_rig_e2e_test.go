//go:build e2e

package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	releasedProject  = "CORE"
	releasedIssue    = releasedProject + "-1"
	releasedTopic    = "notifications.dispatch.issue." + releasedProject + "." + releasedIssue + ".>"
	releasedAudience = "released-plugins"
	releasedDispatch = "system:serviceaccount:released:dispatch"
	releasedListener = "system:serviceaccount:released:listener"
	releasedToken    = "released-plugins-listener-token"
)

type releasedPlugin struct{ name, program, binary string }

var releasedPlugins = []releasedPlugin{
	{"pi-envoy", "omp", "LEGION_TEST_OMP"},
	{"claude-envoy", "claude", "LEGION_TEST_CLAUDE"},
	{"codex-envoy", "codex", "LEGION_TEST_CODEX"},
}

func eachReleasedPlugin(t *testing.T, row func(t *testing.T, plugin releasedPlugin)) {
	t.Helper()
	for _, plugin := range releasedPlugins {
		t.Run(plugin.name, func(t *testing.T) { row(t, plugin) })
	}
}

func releasedInput(t *testing.T, setting string) string {
	t.Helper()
	value := os.Getenv(setting)
	if value == "" {
		t.Fatalf("%s is required; a skipped run is no proof of a released plugin", setting)
	}
	return value
}

type releasedCall struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args"`
}

var followsTheIssue = releasedCall{Tool: "envoy_subscribe", Args: map[string]any{"topics": []string{releasedTopic}}}

type releasedState struct {
	ID            int      `json:"id"`
	Error         string   `json:"error"`
	Session       string   `json:"session"`
	Ready         bool     `json:"ready"`
	Exited        *int     `json:"exited"`
	Results       []string `json:"results"`
	Shown         []string `json:"shown"`
	SideQuestions []string `json:"side_questions"`
	Turns         int      `json:"turns"`
	Output        string   `json:"output"`
}

func (s releasedState) shows(words string) int {
	shown := 0
	for _, text := range s.Shown {
		shown += strings.Count(text, words)
	}
	return shown
}

type releasedHost struct {
	plugin  releasedPlugin
	stdin   io.Writer
	answers chan []byte
	asked   int
}

func startReleasedHost(t *testing.T, plugin releasedPlugin) *releasedHost {
	t.Helper()
	command := exec.Command("bun", releasedInput(t, "RELEASED_PLUGINS_HOST"), plugin.program,
		openAPILiveBinary(t, plugin.binary), filepath.Join(releasedInput(t, "RELEASED_PLUGINS_DIR"), plugin.name))
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		t.Fatalf("start the driver of %s: %v", plugin.name, err)
	}
	host := &releasedHost{plugin: plugin, stdin: stdin, answers: make(chan []byte, 1)}
	read := make(chan struct{})
	go func() {
		defer close(read)
		defer close(host.answers)
		lines := bufio.NewReader(stdout)
		for {
			line, err := lines.ReadBytes('\n')
			if err != nil {
				return
			}
			host.answers <- line
		}
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		go func() {
			for range host.answers {
			}
		}()
		testwait.ReceiveInCleanup(t, "the driver of "+plugin.name+" to end", read)
		_ = command.Process.Kill()
		if err := command.Wait(); err != nil || t.Failed() {
			t.Logf("the driver of %s ended %v:\n%s", plugin.name, err, stderr.String())
		}
	})
	host.answer(t, "to start")
	return host
}

func (h *releasedHost) answer(t *testing.T, what string) releasedState {
	t.Helper()
	line := testwait.Receive(t, "the driver of "+h.plugin.name+" "+what, h.answers)
	var state releasedState
	if err := json.Unmarshal(line, &state); err != nil || state.ID != h.asked || state.Error != "" {
		t.Fatalf("the driver of %s, asked %d %s, answered %q (%v)", h.plugin.name, h.asked, what, line, err)
	}
	return state
}

func (h *releasedHost) ask(t *testing.T, op string, fields map[string]any) releasedState {
	t.Helper()
	h.asked++
	command := map[string]any{"id": h.asked, "op": op}
	maps.Copy(command, fields)
	if _, err := io.WriteString(h.stdin, jsonBody(t, command)+"\n"); err != nil {
		t.Fatalf("ask the driver of %s to %s: %v", h.plugin.name, op, err)
	}
	return h.answer(t, "to "+op)
}

func (h *releasedHost) await(t *testing.T, what string, holds func(releasedState) bool) releasedState {
	t.Helper()
	return testwait.Until(t, h.plugin.name+" "+what, func() (releasedState, bool) {
		state := h.ask(t, "state", nil)
		if state.Exited != nil {
			t.Fatalf("%s's program exited %d before %s:\n%s", h.plugin.name, *state.Exited, what, state.Output)
		}
		return state, holds(state)
	})
}

func (h *releasedHost) start(t *testing.T, env map[string]string, calls ...releasedCall) string {
	t.Helper()
	h.ask(t, "start", map[string]any{"env": env, "calls": slices.Concat([]releasedCall{}, calls)})
	state := h.await(t, "to answer its first turn", func(state releasedState) bool {
		return state.Ready && state.Session != ""
	})
	t.Logf("%s runs session %s; its tool calls answered %q", h.plugin.name, state.Session, state.Results)
	return state.Session
}

func (h *releasedHost) awaitShown(t *testing.T, words string, times int) releasedState {
	t.Helper()
	return h.await(t, fmt.Sprintf("to show %q %d times", words, times), func(state releasedState) bool {
		return state.shows(words) >= times
	})
}

func (h *releasedHost) requireShown(t *testing.T, words string, times int) {
	t.Helper()
	state := h.ask(t, "state", nil)
	if got := state.shows(words); got != times {
		t.Errorf("%s shows %q %d times, want %d; it shows\n%s", h.plugin.name, words, got, times, strings.Join(state.Shown, "\n---\n"))
	}
}

func releasedWords(what string) string {
	return what + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

type releasedIdentity struct {
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

func newReleasedIdentity(t *testing.T) releasedIdentity {
	t.Helper()
	issuer := oidctest.New(t)
	return releasedIdentity{issuer: issuer, key: issuer.PublishKey(t, "released-plugins")}
}

func (i releasedIdentity) token(t *testing.T, subject string) string {
	t.Helper()
	return writeFile(t, "account-token", i.issuer.Mint(t, i.key, i.issuer.Claims(subject, releasedAudience)))
}

func (i releasedIdentity) listenerSettings() []string {
	return []string{
		"ENVOY_OIDC_ISSUER=" + i.issuer.URL(),
		"ENVOY_OIDC_AUDIENCE=" + releasedAudience,
		"ENVOY_DISPATCH_PRINCIPAL=" + releasedDispatch,
	}
}

func releasedBroker(t *testing.T) string {
	t.Helper()
	trades := ciphertokentest.NewTradeBroker(t, clock.Real())
	target, err := url.Parse(trades.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	traded := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ciphertoken.IntrospectPath {
			traded.ServeHTTP(w, r)
			return
		}
		answer, err := trades.Introspect(r.Context(), r.PostFormValue("token"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if answer.Active {
			answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeNamed, []string{releasedProject}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func releasedSessionKey(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(writeFile(t, "key.pem", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))))
}

func startReleasedListener(t *testing.T, natsURL, machine string, options listenertest.Options) *listenertest.Listener {
	t.Helper()
	options.Binary, options.NATSURL, options.MachineID = os.Getenv("RELEASED_PLUGINS_LISTENER"), natsURL, machine
	listener := listenertest.Start(t, options)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the listener %s:\n%s", machine, listener.Output.String())
		}
	})
	testwait.Until(t, "the listener "+machine+" to be ready", func() (string, bool) {
		if code, exited := listener.ExitCode(); exited {
			t.Fatalf("the listener %s exited %d:\n%s", machine, code, listener.Output.String())
		}
		response, err := dispatchTestClient.Get(listener.URL + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return fmt.Sprintf("%d %s", response.StatusCode, body), response.StatusCode == http.StatusOK
	})
	return listener
}

func callReleasedListener(t *testing.T, base, method, path string, body any, into any) {
	t.Helper()
	encoded := ""
	if body != nil {
		encoded = jsonBody(t, body)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, base+path, strings.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+releasedToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %d %s (%v), want 200", method, path, response.StatusCode, answer, err)
	}
	if into == nil {
		return
	}
	if err := json.Unmarshal(answer, into); err != nil {
		t.Fatalf("decode %s %s: %v: %s", method, path, err, answer)
	}
}

func awaitReleasedSession(t *testing.T, listener, session, what string, holds func(listenerwire.SessionInfo) bool) {
	t.Helper()
	testwait.Until(t, "the listener to list "+session+" "+what, func() ([]listenerwire.SessionInfo, bool) {
		var listed []listenerwire.SessionInfo
		callReleasedListener(t, listener, http.MethodGet, "/v1/sessions", nil, &listed)
		return listed, slices.ContainsFunc(listed, func(entry listenerwire.SessionInfo) bool {
			return entry.SessionID == session && holds(entry)
		})
	})
}

func followsReleasedTopic(entry listenerwire.SessionInfo) bool {
	return slices.ContainsFunc(entry.Topics, func(topic string) bool { return strings.Contains(topic, releasedIssue) })
}

func tellReleasedSession(t *testing.T, listener, session string) string {
	t.Helper()
	words := releasedWords("FROM-A-PEER")
	callReleasedListener(t, listener, http.MethodPost, "/v1/messages/send", map[string]any{
		"target_session": session, "message": words, "source": "agent", "source_session": "released-plugins-peer",
	}, nil)
	return words
}

type releasedCut struct {
	proxy *testnats.Proxy
	conn  *natsgo.Conn
}

func newReleasedCut(t *testing.T, natsURL string) *releasedCut {
	t.Helper()
	return &releasedCut{proxy: testnats.StartProxy(t, natsURL), conn: testnats.Connect(t, natsURL)}
}

func (c *releasedCut) givesBackOnce(t *testing.T, session, words string, send func()) {
	t.Helper()
	c.proxy.Cut()
	back := listenertest.StartStandIn(t, c.conn, session, listenertest.Nak)
	send()
	awaitReleasedFrame(t, back, words)
	back.Close()
}

func awaitReleasedFrame(t *testing.T, standIn *listenertest.StandIn, words string) {
	t.Helper()
	for !bytes.Contains(standIn.Next(t).Msg.Data, []byte(words)) {
	}
}

func releasedFramesOwed(t *testing.T, conn *natsgo.Conn, session string) (unanswered int, unsent uint64) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	name, ok := bus.SessionConsumerName(session)
	if !ok {
		t.Fatalf("session %s has no consumer name", session)
	}
	for info := range js.ConsumersInfo(bus.Stream) {
		if strings.HasPrefix(info.Name, name) {
			unanswered, unsent = unanswered+info.NumAckPending, unsent+info.NumPending
		}
	}
	return unanswered, unsent
}

func requireUnheard(t *testing.T, conn *natsgo.Conn, session string) {
	t.Helper()
	if unanswered, _ := releasedFramesOwed(t, conn, session); unanswered == 0 {
		t.Fatalf("no consumer of %s holds an unacknowledged frame, so the listener heard the session take it", session)
	}
}

func awaitReleasedSettled(t *testing.T, conn *natsgo.Conn, session string) {
	t.Helper()
	testwait.Until(t, "the listener to settle every frame of "+session, func() (string, bool) {
		unanswered, unsent := releasedFramesOwed(t, conn, session)
		return fmt.Sprintf("%d unanswered, %d unsent", unanswered, unsent), unanswered == 0 && unsent == 0
	})
}

type releasedGate struct {
	server *httptest.Server

	mu     sync.Mutex
	target *url.URL
	opened chan struct{}
}

func newReleasedGate(t *testing.T) *releasedGate {
	t.Helper()
	gate := &releasedGate{opened: make(chan struct{})}
	close(gate.opened)
	gate.server = httptest.NewServer(gate)
	t.Cleanup(gate.server.Close)
	return gate
}

func (g *releasedGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	target, opened := g.target, g.opened
	g.mu.Unlock()
	if r.URL.Path == "/v1/messages/send" {
		select {
		case <-opened:
		case <-r.Context().Done():
			return
		}
	}
	if target == nil {
		http.Error(w, "no listener serves yet", http.StatusServiceUnavailable)
		return
	}
	httputil.NewSingleHostReverseProxy(target).ServeHTTP(w, r)
}

func (g *releasedGate) point(t *testing.T, listener string) {
	t.Helper()
	target, err := url.Parse(listener)
	if err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.target = target
}

func (g *releasedGate) holdSends() (open func()) {
	opened := make(chan struct{})
	g.mu.Lock()
	defer g.mu.Unlock()
	g.opened = opened
	return sync.OnceFunc(func() { close(opened) })
}
