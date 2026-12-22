package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func ghRelayRedirectUpstream(relay *ghRelay, upstream *httptest.Server) {
	relay.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
}

func ghRelayWrapHandler(relay *ghRelay, before func(*http.Request) *http.Request, after func(*http.Request)) {
	relay.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if after != nil {
			defer after(request)
		}
		if before != nil {
			request = before(request)
		}
		relay.ServeHTTP(w, request)
	})
}

type ghRelayFinalization struct {
	ctx     context.Context
	pass    func(error)
	waiting <-chan struct{}
}

func ghRelayFinalizeDeadline(t *testing.T, cache *ghRelayCache) <-chan ghRelayFinalization {
	t.Helper()
	started := make(chan ghRelayFinalization, 1)
	cache.finalizeContext = func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		if bound != ghCacheFinalizeBound {
			t.Errorf("finalization bound = %s, want %s", bound, ghCacheFinalizeBound)
		}
		if _, hasDeadline := parent.Deadline(); hasDeadline || parent.Done() != nil || parent.Err() != nil {
			t.Error("completed store inherited the HTTP request's cancellation or deadline")
		}
		deadline, pass, cancel := testwait.StandInDeadline(parent)
		t.Cleanup(cancel)
		waiting := make(chan struct{})
		started <- ghRelayFinalization{deadline, pass, waiting}
		return &ghLockWaitContext{Context: deadline, waiting: waiting}, cancel
	}
	return started
}

type ghRelayAnswer struct {
	response *http.Response
	body     []byte
	err      error
}

// Keep the connection open after reading, so only an explicit disconnect or relay close
// cancels a handler that is still finalizing. Cleanup closes any connection left open.
func ghRelayStartRequest(t *testing.T, config string, request *http.Request) (net.Conn, <-chan ghRelayAnswer) {
	t.Helper()
	conn, err := net.Dial("unix", ghRelaySocket(t, config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	request.Close = true
	if err := request.Write(conn); err != nil {
		t.Fatal(err)
	}
	received := make(chan ghRelayAnswer, 1)
	go func() {
		response, err := http.ReadResponse(bufio.NewReader(conn), request)
		if err != nil {
			received <- ghRelayAnswer{err: err}
			return
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		received <- ghRelayAnswer{response, data, err}
	}()
	return conn, received
}

const ghRelayHarnessError = "gh-relay harness:"

const ghRelayBody = `{"visibility":"private","full_name":"acme/widgets","fork":false}`
const ghRelayETag = `W/"fixture-etag"`
const ghRelayForkBody = `{"full_name":"outside-author/sample-project","fork":true,"parent":{"full_name":"acme/sample-project"},"source":{"full_name":"acme/sample-project"}}`

type ghRelayCapturedRequest struct {
	capturedRequest
	method, uri string
	headers     http.Header
	body        string
}

func (p *captureProxy) relayTake() []ghRelayCapturedRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	requests := p.relayRequests
	p.relayRequests = nil
	p.requests = nil
	p.visibility = true
	return requests
}

// ghRelayReply is an upstream response. Conditional answers 304 only for the validator of
// this response; Headers are deliberately not merged into the cached response on a 304.
// A sequence consumes every member but its last, which repeats. Close sends no HTTP answer.
// Delay holds the answer back, as a slow GitHub does. Arrived, a channel of capacity one, is
// sent to once the request reaches the fake, and After, once given, holds the answer back until
// it is closed: a handshake that orders the answer after an event of the test's own. Details
// answers as GitHub's API version 2022-11-28 answers a workflow dispatch: Status and Body where
// the request's body asks for the run (`"return_run_details": true`), and 204 with no body where
// it does not.
// With Prefix set, the reply flushes those bytes before After and writes Body after it.
type ghRelayReply struct {
	Status      int
	Headers     http.Header
	Body        string
	Prefix      string
	Conditional bool
	Close       bool
	Delay       time.Duration
	Arrived     chan<- struct{}
	After       <-chan struct{}
	Details     bool
}

func (p *captureProxy) relayReplies(host, method, uri string, replies ...ghRelayReply) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.relayAnswers == nil {
		p.relayAnswers = make(map[string][]ghRelayReply)
	}
	p.relayAnswers[host+" "+method+" "+uri] = replies
}

// answerRelay answers r, whose body is body, with the next reply relayReplies set for its host,
// method and URI. A GraphQL request takes first the replies set for its URI followed by
// `#<operation>`, the operation its query names, and a request with no reply set for its URI
// takes those set for its path with the query `?*`, which stands for any.
func (p *captureProxy) answerRelay(w http.ResponseWriter, r *http.Request, body []byte) bool {
	p.mu.Lock()
	key := r.Host + " " + r.Method + " " + r.URL.RequestURI()
	if match := capturedOperation.FindStringSubmatch(string(body)); r.URL.Path == "/graphql" && match != nil && len(p.relayAnswers[key+"#"+match[1]]) > 0 {
		key += "#" + match[1]
	}
	if len(p.relayAnswers[key]) == 0 {
		key = r.Host + " " + r.Method + " " + r.URL.Path + "?*"
	}
	replies := p.relayAnswers[key]
	if len(replies) == 0 {
		p.mu.Unlock()
		return false
	}
	reply := replies[0]
	if len(replies) > 1 {
		p.relayAnswers[key] = replies[1:]
	}
	p.mu.Unlock()
	if reply.Arrived != nil {
		select {
		case reply.Arrived <- struct{}{}:
		default:
		}
	}
	if reply.After != nil && reply.Prefix == "" {
		<-reply.After
	}
	if reply.Delay > 0 {
		time.Sleep(reply.Delay)
	}
	if reply.Close {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return true
	}
	if reply.Details {
		var asked struct {
			Details bool `json:"return_run_details"`
		}
		if json.Unmarshal(body, &asked) != nil || !asked.Details {
			w.WriteHeader(http.StatusNoContent)
			return true
		}
	}
	for name, values := range reply.Headers {
		w.Header()[name] = slices.Clone(values)
	}
	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}
	if reply.Conditional && ((reply.Headers.Get("ETag") != "" && r.Header.Get("If-None-Match") == reply.Headers.Get("ETag")) ||
		(reply.Headers.Get("ETag") == "" && reply.Headers.Get("Last-Modified") != "" && r.Header.Get("If-Modified-Since") == reply.Headers.Get("Last-Modified"))) {
		w.Header().Set("ETag", `"the-304s-different-etag"`)
		w.Header().Set("X-Fixture-Response", "not-the-stored-headers")
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	w.WriteHeader(status)
	if reply.Prefix != "" {
		_, _ = io.WriteString(w, reply.Prefix)
		w.(http.Flusher).Flush()
		select {
		case <-reply.After:
		case <-r.Context().Done():
			return true
		}
	}
	_, _ = io.WriteString(w, reply.Body)
	return true
}

func ghRelayOK() ghRelayReply {
	return ghRelayReply{Headers: http.Header{"Etag": {ghRelayETag}, "Content-Type": {"application/json"}, "X-Fixture-Response": {"stored-headers"}}, Body: ghRelayBody, Conditional: true}
}

type ghRelayRequest struct {
	Method     string      `json:"method"`
	Host       string      `json:"host"`
	URI        string      `json:"uri"`
	Headers    http.Header `json:"headers,omitempty"`
	Body       string      `json:"body,omitempty"`
	PrefixFile string      `json:"prefix_file,omitempty"`
	PrefixSize int         `json:"prefix_size,omitempty"`
}

type ghRelayObservation struct {
	ConfigDir      string `json:"config_dir"`
	RoutedDir      string `json:"routed_dir"`
	Socket         string `json:"socket"`
	HostsLink      string `json:"hosts_link"`
	TokenInRegular bool   `json:"token_in_regular"`
	Config         string `json:"config"`
	Debug          string `json:"debug"`
	Session        string `json:"session"`
	Proxy          string `json:"proxy"`
	Roots          string `json:"roots"`
}

func ghRelayStandInProgram(t *testing.T) string {
	t.Helper()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "real-gh")
	if err := execfile.Write(path, []byte(ghStandInHelp(help)+"exec "+shellWord(legionCopy(t))+" --test-gh-relay-standin \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func ghRelayRig(t *testing.T) (map[string]string, *captureProxy) {
	t.Helper()
	env, proxy := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	// Counts tests add unconditional replies for their output stand-in. Inventory cases start
	// with only their own replies, so those defaults cannot answer an unplanned request.
	proxy.mu.Lock()
	clear(proxy.relayAnswers)
	proxy.mu.Unlock()
	env["LEGION_GH_PATH"] = ghRelayStandInProgram(t)
	env["HOME"] = t.TempDir()
	env["PRIVATE_NAMES_GITLEAKS_CONFIG"] = writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "private-names.toml"), ghPrivateNamesTestRules)
	env["XDG_CACHE_HOME"] = t.TempDir()
	env["XDG_DATA_HOME"] = t.TempDir()
	env["TMPDIR"] = os.Getenv("TMPDIR")
	env["GH_STANDIN_RELAY_SEEN"] = filepath.Join(t.TempDir(), "seen.jsonl")
	request, err := filepath.Abs("testdata/gh-relay/gh-2.98.0-request.txt")
	if err != nil {
		t.Fatal(err)
	}
	env["GH_STANDIN_RELAY_CAPTURE"] = request
	env["HTTPS_PROXY"], env["https_proxy"] = proxy.url, proxy.url
	env["NO_PROXY"], env["no_proxy"] = "", ""
	env[testGhChildEnv] = "SSL_CERT_FILE=" + proxy.caFile
	env["DISPATCH_HOST"], env["DISPATCH_SESSION_ID"] = "omp", "relay-fixture-session"
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets", ghRelayOK())
	proxy.relayReplies("api.github.com", "POST", "/graphql", ghRelayReply{Body: `{"data":{"repository":{"nameWithOwner":"acme/widgets","visibility":"PRIVATE"}}}`})
	return env, proxy
}

func ghRelaySetRequests(t *testing.T, env map[string]string, requests ...ghRelayRequest) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "requests.json")
	data, err := json.Marshal(requests)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	env["GH_STANDIN_RELAY_REQUESTS"] = path
}

func ghRelayRun(t *testing.T, env map[string]string, args ...string) ghShimRun {
	t.Helper()
	_, wait := ghShim(t, t.TempDir(), "", env, "", args...)
	run := wait()
	if strings.Contains(run.stderr, ghRelayHarnessError) {
		t.Fatalf("fixture failed, not an intended red assertion: exit %d: %s", run.code, run.stderr)
	}
	return run
}

// ghRelayRunLeftWhileTheRelayReads runs gh with args as ghRelayRun does, and ends the call's gh
// with a SIGTERM, as a tool's time limit or a stop ends gh, once the fake GitHub has the relay's
// request that sends to arrived: the reply that holds that request's answer back until held is
// closed (ghRelayReply's Arrived and After). So gh is gone while the relay waits for that answer,
// whatever the time the machine takes to get there, and held is closed once the run has ended.
func ghRelayRunLeftWhileTheRelayReads(t *testing.T, env map[string]string, arrived <-chan struct{}, held chan<- struct{}, args ...string) ghShimRun {
	t.Helper()
	defer close(held)
	pidFile := filepath.Join(t.TempDir(), "gh.pid")
	env["GH_STANDIN_RELAY_PID"] = pidFile
	defer delete(env, "GH_STANDIN_RELAY_PID")
	_, wait := ghShim(t, t.TempDir(), "", env, "", args...)
	testwait.Receive(t, "the fake GitHub to have the relay's request", arrived)
	recorded, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the call's gh recorded no pid before the relay's request reached the fake GitHub: %v", err)
	}
	pid, err := strconv.Atoi(string(recorded))
	if err != nil {
		t.Fatalf("the call's gh recorded %q as its pid: %v", recorded, err)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to the call's gh (pid %d): %v", pid, err)
	}
	run := wait()
	if strings.Contains(run.stderr, ghRelayHarnessError) {
		t.Fatalf("fixture failed, not an intended red assertion: exit %d: %s", run.code, run.stderr)
	}
	return run
}

func ghRelaySeen(t *testing.T, env map[string]string) []ghRelayObservation {
	t.Helper()
	var seen []ghRelayObservation
	for line := range strings.Lines(readRecord(t, env["GH_STANDIN_RELAY_SEEN"])) {
		var observation ghRelayObservation
		if err := json.Unmarshal([]byte(line), &observation); err != nil {
			t.Fatalf("%s invalid observation: %v", ghRelayHarnessError, err)
		}
		seen = append(seen, observation)
	}
	return seen
}

func ghRelayRequireSocket(t *testing.T, env map[string]string) {
	t.Helper()
	seen := ghRelaySeen(t, env)
	if len(seen) == 0 {
		t.Fatal("missing intended relay behavior: gh made no request through its config directory")
	}
	for _, observation := range seen {
		if observation.Socket == "" {
			t.Error("missing intended relay behavior: gh's config.yml has no http_unix_socket")
		}
	}
}

// The stand-in reads the captured gh request headers and the actual GH_CONFIG_DIR token. It
// speaks plain HTTP over http_unix_socket, including real Host, as the captured gh does. It
// models only output the visibility reader consumes and api's raw output, not gh's debug log.
func ghRelayStandIn(args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, ghRelayHarnessError, err)
		return 125
	}
	configDir := os.Getenv("GH_CONFIG_DIR")
	config, err := os.ReadFile(filepath.Join(configDir, "config.yml"))
	if err != nil {
		return fail(err)
	}
	var settings struct {
		Socket string `yaml:"http_unix_socket"`
	}
	if err := yaml.Unmarshal(config, &settings); err != nil {
		return fail(err)
	}
	// gh follows the relay's hosts.yml link. DirToken intentionally does not follow links.
	hosts, err := os.ReadFile(filepath.Join(configDir, "hosts.yml"))
	if err != nil {
		return fail(err)
	}
	var identities map[string]struct {
		Token string `yaml:"oauth_token"`
	}
	if err := yaml.Unmarshal(hosts, &identities); err != nil {
		return fail(err)
	}
	token := os.Getenv("GH_TOKEN")
	if token == "" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	if token == "" {
		token = identities["github.com"].Token
	}
	if token == "" {
		return fail(fmt.Errorf("fixture config holds no token"))
	}
	observation := ghRelayObservation{ConfigDir: configDir, RoutedDir: os.Getenv("LEGION_GH_ROUTED_DIR"), Socket: settings.Socket,
		Config: string(config), Debug: os.Getenv("GH_DEBUG"), Session: os.Getenv("DISPATCH_SESSION_ID"), Proxy: os.Getenv("HTTPS_PROXY"), Roots: os.Getenv("SSL_CERT_FILE")}
	observation.HostsLink, _ = os.Readlink(filepath.Join(configDir, "hosts.yml"))
	files, err := os.ReadDir(configDir)
	if err != nil {
		return fail(err)
	}
	for _, file := range files {
		if file.Type().IsRegular() {
			data, err := os.ReadFile(filepath.Join(configDir, file.Name()))
			if err != nil {
				return fail(err)
			}
			observation.TokenInRegular = observation.TokenInRegular || bytes.Contains(data, []byte(token))
		}
	}
	seen, err := os.OpenFile(os.Getenv("GH_STANDIN_RELAY_SEEN"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fail(err)
	}
	err = json.NewEncoder(seen).Encode(observation)
	_ = seen.Close()
	if err != nil {
		return fail(err)
	}
	capture, err := os.ReadFile(os.Getenv("GH_STANDIN_RELAY_CAPTURE"))
	if err != nil {
		return fail(err)
	}
	base, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(capture)))
	if err != nil {
		return fail(err)
	}
	_ = base.Body.Close()
	var requests []ghRelayRequest
	guardREST := len(args) >= 2 && slices.Contains(args, ".visibility") && slices.Contains(args, "--hostname")
	guardGraphQL := len(args) >= 2 && slices.Contains(args, "graphql") && slices.Contains(args, "--hostname")
	// GH_STANDIN_RELAY_PID, where set, is the file the call's own gh, and not a guard's read,
	// records its pid in, so a test can end it with a SIGTERM (ghRelayRunLeftWhileTheRelayReads).
	if pidFile := os.Getenv("GH_STANDIN_RELAY_PID"); pidFile != "" && !guardREST && !guardGraphQL {
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			return fail(err)
		}
	}
	if guardREST && os.Getenv("GH_STANDIN_RELAY_EOF_GUARD") != "" {
		captured, err := os.ReadFile(filepath.Join(filepath.Dir(os.Getenv("GH_STANDIN_RELAY_CAPTURE")), "gh-2.98.0-eof.txt"))
		if err != nil {
			return fail(err)
		}
		fmt.Fprint(os.Stderr, strings.ReplaceAll(string(captured), "cybermonklabs/legion", "acme/widgets"))
		return 1
	}
	switch {
	case guardREST:
		for _, arg := range args {
			if strings.HasPrefix(arg, "repos/") {
				requests = []ghRelayRequest{{Method: "GET", Host: "api.github.com", URI: "/" + arg}}
				break
			}
		}
	case guardGraphQL:
		requests = []ghRelayRequest{{Method: "POST", Host: "api.github.com", URI: "/graphql", Body: `{"query":"query RepositoryVisibility { repository { visibility } }"}`}}
	case len(args) == 2 && args[0] == "api" && args[1] == "rate_limit":
		requests = []ghRelayRequest{{Method: "GET", Host: "api.github.com", URI: "/rate_limit"}}
	default:
		if path := os.Getenv("GH_STANDIN_RELAY_REQUESTS"); path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				return fail(err)
			}
			if err := json.Unmarshal(data, &requests); err != nil {
				return fail(err)
			}
		} else {
			requests = []ghRelayRequest{{Method: "GET", Host: "api.github.com", URI: "/repos/acme/widgets/commits/main"}}
		}
	}
	transport, err := ghRelayFixtureTransport(settings.Socket, os.Getenv("HTTPS_PROXY"), os.Getenv("SSL_CERT_FILE"))
	if err != nil {
		return fail(err)
	}
	defer transport.CloseIdleConnections()
	ctx, cancel, err := standInContext()
	if err != nil {
		return fail(err)
	}
	defer cancel()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, spec := range requests {
		if spec.Method == "" {
			spec.Method = "GET"
		}
		if spec.Host == "" {
			spec.Host = "api.github.com"
		}
		request, err := http.NewRequestWithContext(ctx, spec.Method, "https://"+spec.Host+spec.URI, strings.NewReader(spec.Body))
		if err != nil {
			return fail(err)
		}
		request.Header = base.Header.Clone()
		request.Header.Set("Authorization", "token "+token)
		for name, values := range spec.Headers {
			request.Header[name] = values
		}
		if settings.Socket != "" {
			request.URL.Scheme = "http"
		}
		response, err := client.Do(request)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %q: %v\n", request.Method, "https://"+spec.Host+spec.URI, err)
			return 1
		}
		var stream io.Reader = response.Body
		if spec.PrefixSize > 0 {
			prefix := make([]byte, spec.PrefixSize)
			if _, err := io.ReadFull(response.Body, prefix); err != nil {
				_ = response.Body.Close()
				return fail(err)
			}
			if err := os.WriteFile(spec.PrefixFile, prefix, 0o600); err != nil {
				_ = response.Body.Close()
				return fail(err)
			}
			stream = io.MultiReader(bytes.NewReader(prefix), response.Body)
		}
		body, err := io.ReadAll(stream)
		_ = response.Body.Close()
		if err != nil {
			return fail(err)
		}
		if slices.Contains(args, "--include") {
			fmt.Fprintf(os.Stdout, "HTTP/1.1 %d %s\r\n", response.StatusCode, http.StatusText(response.StatusCode))
			_ = response.Header.Write(os.Stdout)
			fmt.Fprint(os.Stdout, "\r\n")
		}
		if guardREST && response.StatusCode == http.StatusOK {
			var answer struct {
				Visibility string `json:"visibility"`
			}
			if err := json.Unmarshal(body, &answer); err != nil {
				return fail(err)
			}
			fmt.Fprintln(os.Stdout, answer.Visibility)
		} else {
			_, _ = os.Stdout.Write(body)
		}
		if response.StatusCode >= 400 {
			var answer struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(body, &answer)
			fmt.Fprintf(os.Stderr, "gh: %s (HTTP %d)\n", answer.Message, response.StatusCode)
			return 1
		}
	}
	// GH_STANDIN_RELAY_DONE, where set, is a file written once gh has every answer and has closed
	// its connections to the relay, so a test can order its own steps after gh has gone away.
	if done := os.Getenv("GH_STANDIN_RELAY_DONE"); done != "" {
		transport.CloseIdleConnections()
		if err := os.WriteFile(done, nil, 0o600); err != nil {
			return fail(err)
		}
	}
	return 0
}

// No fallback in this transport can dial a real host: TCP is restricted to the fixture proxy,
// and a configured Unix socket is never retried through TCP, even if it does not exist.
func ghRelayFixtureTransport(socket, proxyAddress, roots string) (*http.Transport, error) {
	transport := &http.Transport{DisableCompression: true, DisableKeepAlives: true}
	if socket != "" {
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}
		return transport, nil
	}
	proxy, err := url.Parse(proxyAddress)
	if err != nil || proxy.Host == "" || !net.ParseIP(proxy.Hostname()).IsLoopback() {
		return nil, fmt.Errorf("no loopback capture proxy supplied")
	}
	pem, err := os.ReadFile(roots)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("fixture roots hold no certificate")
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: pool}
	transport.Proxy = http.ProxyURL(proxy)
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != proxy.Host {
			return nil, fmt.Errorf("fixture refused non-proxy dial %q", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	return transport, nil
}

// The curl stand-in still makes real HTTP to the capture proxy. It reads the actual Bearer
// header on stdin, as CurlGet supplies it. The script fixes proxy and roots independently of
// the environment CurlGet filters; no shell token or network curl is involved. It names what a
// copy takes from this binary (legionCopyEnviron) itself, copyGORACE and the deadline the
// stand-in's request ends by (standInContext), since that filtered environment holds none of it.
func ghRelayCurlProgram(t *testing.T, proxy *captureProxy) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "curl")
	script := "#!/bin/sh\n"
	for _, pair := range legionCopyEnviron() {
		name, value, _ := strings.Cut(pair, "=")
		script += name + "=" + shellWord(value) + " "
	}
	script += "exec " + shellWord(legionCopy(t)) + " --test-gh-relay-curl " + shellWord(proxy.url) + " " + shellWord(proxy.caFile) + " \"$@\"\n"
	if err := execfile.Write(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func ghRelayCurlStandIn(args []string) int {
	fail := func(err error) int { fmt.Fprintln(os.Stderr, ghRelayHarnessError, err); return 125 }
	if len(args) < 3 {
		return fail(fmt.Errorf("curl fixture needs proxy, roots and URL"))
	}
	transport, err := ghRelayFixtureTransport("", args[0], args[1])
	if err != nil {
		return fail(err)
	}
	defer transport.CloseIdleConnections()
	var address string
	for _, arg := range args[2:] {
		if strings.HasPrefix(arg, "https://") {
			address = arg
		}
	}
	if address == "" {
		return fail(fmt.Errorf("curl arguments hold no HTTPS URL"))
	}
	ctx, cancel, err := standInContext()
	if err != nil {
		return fail(err)
	}
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return fail(err)
	}
	headers, err := io.ReadAll(os.Stdin)
	if err != nil {
		return fail(err)
	}
	for line := range strings.Lines(string(headers)) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			request.Header.Set(name, strings.TrimSpace(value))
		}
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return fail(err)
	}
	defer response.Body.Close()
	fmt.Fprintf(os.Stdout, "HTTP/1.1 %d %s\r\n", response.StatusCode, http.StatusText(response.StatusCode))
	_ = response.Header.Write(os.Stdout)
	fmt.Fprint(os.Stdout, "\r\n")
	_, err = io.Copy(os.Stdout, response.Body)
	if err != nil {
		return fail(err)
	}
	return 0
}

func ghRelayRewriteToken(t *testing.T, dir, token string) {
	t.Helper()
	if _, err := ghconfig.Write(dir, ghconfig.Render(token, "implement", time.Now().Add(time.Hour)), paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
}
