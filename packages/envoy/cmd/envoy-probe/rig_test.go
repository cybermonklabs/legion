package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testnats.Main(m) }))
}

// newProbeHTTPClient owns its connection pool, so another test's server close cannot reach it.
func newProbeHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

// observationTag is the build tag of the probe's observation build (clock_observation.go).
const observationTag = "envoy_observation_test"

// listenerReady is the listener's line that says it is connected and serves /v1.
const listenerReady = `"msg":"envoy-listener ready (NATS connected)"`

// probeBinary is the probe built from this directory (cmdtest.BuildCommand), the observation build
// when observed, with the linker's -X assignments x, each name=value.
func probeBinary(t *testing.T, observed bool, x ...string) string {
	t.Helper()
	var flags []string
	if observed {
		flags = append(flags, "-tags", observationTag)
	}
	if len(x) > 0 {
		assignments := make([]string, 0, 2*len(x))
		for _, assignment := range x {
			assignments = append(assignments, "-X", assignment)
		}
		flags = append(flags, "-ldflags", strings.Join(assignments, " "))
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-probe", Flags: flags})
}

// stack is one hub with a listener on it, under a shared bearer the test made: a target the
// probe's settings can name.
type stack struct {
	server   *testnats.Server
	natsURL  string
	listener *listenertest.Listener
	token    string
	client   *http.Client
}

// startStack starts a hub of its own and a listener with machine id machine on it, and waits for
// the listener to serve.
func startStack(t *testing.T, machine string) *stack {
	t.Helper()
	server, url := testnats.Start(t)
	token := id.New()
	listener := listenertest.Start(t, listenertest.Options{NATSURL: url, MachineID: machine, Token: token})
	listener.WaitForOutput(t, listenerReady)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener %s's log:\n%s", machine, listener.Output.String())
		}
	})
	return &stack{server: server, natsURL: url, listener: listener, token: token, client: newProbeHTTPClient(t)}
}

// tokenFile writes the stack's bearer to a file of the test's, for ENVOY_PROBE_TOKEN_FILE.
func (s *stack) tokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "listener-token")
	if err := os.WriteFile(path, []byte(s.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// call sends method to path on the stack's listener under its bearer, with body as JSON where it
// is not nil, and decodes a 2xx answer into answer where that is not nil. It answers the status.
func (s *stack) call(t *testing.T, method, path string, body, answer any) int {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, s.listener.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+s.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", method, path, err)
	}
	if answer != nil && response.StatusCode/100 == 2 {
		if err := json.Unmarshal(raw, answer); err != nil {
			t.Fatalf("decode the answer of %s %s %q: %v", method, path, raw, err)
		}
	}
	return response.StatusCode
}

// probeOptions is how startProbe starts a probe.
type probeOptions struct {
	binary      string
	listenerURL string
	natsURL     string
	session     string
	sender      string
	role        string
	// tokenFile is ENVOY_PROBE_TOKEN_FILE, empty for a broker session credential.
	tokenFile string
	// observed serves the observation build's control on a loopback address of the probe's
	// choosing; the binary must be the observation build.
	observed bool
	// env is added to the probe's environment after the settings above.
	env []string
}

// probeOn is the options of a probe that targets s with its bearer.
func (s *stack) probeOn(t *testing.T, binary, session string, observed bool) probeOptions {
	t.Helper()
	return probeOptions{
		binary: binary, listenerURL: s.listener.URL, natsURL: s.natsURL, session: session, sender: session + "_sender",
		role: strings.ReplaceAll(strings.TrimPrefix(session, "ses_"), "_", "-"), tokenFile: s.tokenFile(t), observed: observed,
	}
}

// probeProcess is a probe a test started, with the addresses its lines named.
type probeProcess struct {
	*cmdtest.Process
	options probeOptions
	// metrics and control are the base URLs of its servers, control empty for the normal build.
	metrics string
	control string
	client  *http.Client
}

// probeEnvironment is the probe's whole environment for options: nothing of the test's own.
func probeEnvironment(options probeOptions) []string {
	env := []string{
		probe.ListenerURLSetting + "=" + options.listenerURL,
		probe.NATSURLsSetting + "=" + options.natsURL,
		probe.SessionSetting + "=" + options.session,
		probe.SenderSetting + "=" + options.sender,
		probe.RoleSetting + "=" + options.role,
		probe.MetricsAddrSetting + "=" + testport.LoopbackIP().String() + ":0",
	}
	if options.tokenFile != "" {
		env = append(env, probe.TokenFileSetting+"="+options.tokenFile)
	}
	if options.observed {
		env = append(env, probe.ControlAddrSetting+"="+testport.LoopbackIP().String()+":0")
	}
	return append(env, options.env...)
}

// startProbe starts a probe as options say and waits for the lines that name its servers.
func startProbe(t *testing.T, options probeOptions) *probeProcess {
	t.Helper()
	cmd := exec.Command(options.binary)
	cmd.Env = probeEnvironment(options)
	p := &probeProcess{Process: cmdtest.Start(t, "the probe "+options.session, cmd), options: options, client: newProbeHTTPClient(t)}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the probe %s's output:\n%s", options.session, p.Output.String())
		}
	})
	p.metrics = "http://" + p.await(t, "the line naming its metrics server", func(l probeLine) bool { return l.Event == "listening" && l.Server == "metrics" }).Addr
	if options.observed {
		p.control = "http://" + p.await(t, "the line naming its control server", func(l probeLine) bool { return l.Event == "listening" && l.Server == "control" }).Addr
	}
	return p
}

// probeLine is one line of the probe's standard output (package probe's line).
type probeLine struct {
	Event         string     `json:"event"`
	Server        string     `json:"server"`
	Addr          string     `json:"addr"`
	Session       string     `json:"session"`
	Sender        string     `json:"sender"`
	Role          string     `json:"role"`
	Path          string     `json:"path"`
	ID            string     `json:"id"`
	Result        string     `json:"result"`
	Status        int        `json:"status"`
	Detail        string     `json:"detail"`
	SentAt        *time.Time `json:"sent_at"`
	At            *time.Time `json:"at"`
	Seconds       *float64   `json:"seconds"`
	Overdue       bool       `json:"overdue"`
	Copies        int        `json:"copies"`
	SourceSession string     `json:"source_session"`
	Topic         string     `json:"topic"`
}

// lines is every line the probe has written to standard output so far.
func (p *probeProcess) lines() []probeLine {
	var lines []probeLine
	for text := range strings.Lines(p.Output.String()) {
		if !strings.HasPrefix(text, `{"event":`) {
			continue
		}
		var l probeLine
		if json.Unmarshal([]byte(text), &l) == nil {
			lines = append(lines, l)
		}
	}
	return lines
}

// matching is every line so far that match takes.
func (p *probeProcess) matching(match func(probeLine) bool) []probeLine {
	return slices.DeleteFunc(p.lines(), func(l probeLine) bool { return !match(l) })
}

// await waits for a line match takes and answers the first, failing the test at once when the
// probe exits first.
func (p *probeProcess) await(t *testing.T, what string, match func(probeLine) bool) probeLine {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the probe %s to write %s", p.options.session, what), func() (probeLine, bool) {
		if found := p.matching(match); len(found) > 0 {
			return found[0], true
		}
		p.requireRunning(t)
		return probeLine{}, false
	})
}

// requireRunning fails the test when the probe has exited.
func (p *probeProcess) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case <-p.Exited:
		t.Fatalf("the probe %s exited:\n%s", p.options.session, p.Output.String())
	default:
	}
}

// sent and received match the line of the n-th send of path, accepted, and of its receipt.
func sent(path string, n int) func(probeLine) bool {
	return func(l probeLine) bool {
		return l.Event == "send" && l.Path == path && strings.HasSuffix(l.ID, "-"+path+"-"+strconv.Itoa(n))
	}
}

func received(path string, n int) func(probeLine) bool {
	return func(l probeLine) bool {
		return l.Event == "receipt" && l.Path == path && strings.HasSuffix(l.ID, "-"+path+"-"+strconv.Itoa(n))
	}
}

func held(path string, n int) func(probeLine) bool {
	return func(l probeLine) bool {
		return l.Event == "held" && l.Path == path && strings.HasSuffix(l.ID, "-"+path+"-"+strconv.Itoa(n))
	}
}

// controlClock is what GET /test/clock answers.
type controlClock struct {
	Now   time.Time   `json:"now"`
	Armed []time.Time `json:"armed"`
}

// controlCall sends method to route on the probe's control server with body as JSON, and answers
// the status and the body.
func (p *probeProcess) controlCall(t *testing.T, method, route string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.control+route, reader)
	if err != nil {
		t.Fatal(err)
	}
	response, err := p.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s on the probe's control: %v", method, route, err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, raw
}

// control sends a control request that must be answered 204.
func (p *probeProcess) controlDo(t *testing.T, route string, body any) {
	t.Helper()
	if status, raw := p.controlCall(t, http.MethodPost, route, body); status != http.StatusNoContent {
		t.Fatalf("POST %s %v on the probe's control answered %d: %s", route, body, status, raw)
	}
}

// clock is the probe's clock as its control reads it.
func (p *probeProcess) clock(t *testing.T) controlClock {
	t.Helper()
	status, raw := p.controlCall(t, http.MethodGet, "/test/clock", nil)
	var c controlClock
	if status != http.StatusOK || json.Unmarshal(raw, &c) != nil {
		t.Fatalf("GET /test/clock answered %d: %s", status, raw)
	}
	return c
}

// step moves the probe's clock to at once a timer due at at is armed, and returns once what each
// timer the move fired did has been done.
func (p *probeProcess) step(t *testing.T, at time.Time) {
	t.Helper()
	testwait.Until(t, "the probe's clock to hold a timer armed for "+at.Format(time.RFC3339), func() (string, bool) {
		p.requireRunning(t)
		c := p.clock(t)
		return fmt.Sprintf("now %s, armed %v", c.Now.Format(time.RFC3339), c.Armed), slices.ContainsFunc(c.Armed, at.Equal)
	})
	if status, raw := p.controlCall(t, http.MethodPost, "/test/clock", map[string]time.Time{"set": at}); status != http.StatusOK {
		t.Fatalf("set the probe's clock to %s: %d %s", at, status, raw)
	}
}

// scrape is the probe's /metrics.
func (p *probeProcess) scrape(t *testing.T) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.metrics+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := p.client.Do(request)
	if err != nil {
		t.Fatalf("scrape the probe: %v", err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", response.StatusCode, raw)
	}
	return string(raw)
}

// series is name for path.
func series(name, path string) string { return name + `{path="` + path + `"}` }

// sample is series as body renders it; a series body does not hold fails the test.
func sample(t *testing.T, body, series string) float64 {
	t.Helper()
	for line := range strings.Lines(body) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || key != series {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("%s reads %q: %v", series, value, err)
		}
		return parsed
	}
	t.Fatalf("the probe serves no %s:\n%s", series, body)
	return 0
}

// require fails the test at once unless series reads want in body.
func require(t *testing.T, body, series string, want float64) {
	t.Helper()
	if got := sample(t, body, series); got != want {
		t.Fatalf("%s = %v, want %v", series, got, want)
	}
}

// unix is at as the probe's gauges hold it.
func unix(at time.Time) float64 {
	return float64(at.Unix()) + float64(at.Nanosecond())/float64(time.Second)
}
