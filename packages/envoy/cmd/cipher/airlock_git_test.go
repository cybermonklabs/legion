package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	otherGitHubToken      = "ghs_FAKE-other"
	parametersGitHubToken = "ghs_FAKE-parameters"
)

const githubCredentialRequest = "protocol=https\nhost=github.com\n\n"

type gitPair struct{ key, value string }

const gitHelper = `!f() { test "$1" = get && printf 'username=x-access-token\npassword=%s\n' "$CIPHER_GIT_PLACEHOLDER"; }; f`

func requireGitPlaceholder(t *testing.T, child []string, want string) {
	t.Helper()
	requireChildValue(t, child, "CIPHER_GIT_PLACEHOLDER", want)
}

func proxyPairs(host, proxy string) []gitPair {
	return []gitPair{{"http.https://" + host + "/.proxy", proxy}, {"http.https://" + host + "/.proxyAuthMethod", "basic"}}
}

func helperPairs(host string) []gitPair {
	key := "credential.https://" + host + ".helper"
	return []gitPair{{key, ""}, {key, gitHelper}}
}

func githubSelfMaps() []gitPair {
	starts := "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	pairs := make([]gitPair, 0, len(starts))
	for _, start := range starts {
		prefix := "https://github.com/" + string(start)
		pairs = append(pairs, gitPair{"url." + prefix + ".insteadOf", prefix})
	}
	return pairs
}

func inheritedPairs(n int) []gitPair {
	pairs := make([]gitPair, n)
	for i := range pairs {
		pairs[i] = gitPair{"inherited.pair" + strconv.Itoa(i), "inherited value " + strconv.Itoa(i)}
	}
	return pairs
}

func pairEntries(count string, pairs []gitPair) []string {
	entries := []string{"GIT_CONFIG_COUNT=" + count}
	for i, pair := range pairs {
		index := strconv.Itoa(i)
		entries = append(entries, "GIT_CONFIG_KEY_"+index+"="+pair.key, "GIT_CONFIG_VALUE_"+index+"="+pair.value)
	}
	return entries
}

func isGitPairEntry(entry string) bool {
	key, _, _ := strings.Cut(entry, "=")
	return key == "GIT_CONFIG_COUNT" || strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_")
}

func gitPairEntries(environ []string) []string {
	return slices.Sorted(slices.Values(slices.DeleteFunc(slices.Clone(environ), func(entry string) bool { return !isGitPairEntry(entry) })))
}

func withGitPairs(environ []string, pairs ...gitPair) []string {
	return append(slices.DeleteFunc(slices.Clone(environ), isGitPairEntry), pairEntries(strconv.Itoa(len(pairs)), pairs)...)
}

func requireGitPairs(t *testing.T, child []string, want ...gitPair) {
	t.Helper()
	requireChildValue(t, child, "GIT_CONFIG_COUNT", strconv.Itoa(len(want)))
	for i, pair := range want {
		index := strconv.Itoa(i)
		requireChildValue(t, child, "GIT_CONFIG_KEY_"+index, pair.key)
		key := "GIT_CONFIG_VALUE_" + index
		if got := childValues(child, key); len(got) != 1 || got[0] != pair.value {
			t.Errorf("the command's %s: %s; want it once, holding %s", key, shownValues(got), shownChildValue(pair.value))
		}
	}
	for _, entry := range child {
		key, _, _ := strings.Cut(entry, "=")
		for _, prefix := range []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"} {
			if index, ok := strings.CutPrefix(key, prefix); ok {
				if i, err := strconv.Atoi(index); err != nil || i < 0 || i >= len(want) || index != strconv.Itoa(i) {
					t.Errorf("the command holds %s, not a canonical index in its %d pairs", key, len(want))
				}
			}
		}
	}
}

func proxyOf(t *testing.T, child []string) string {
	t.Helper()
	values := childValues(child, "HTTPS_PROXY")
	if len(values) != 1 || values[0] == "" {
		t.Fatalf("the command's HTTPS_PROXY: %s; want one proxy", shownValues(values))
	}
	return values[0]
}

func gitProxyOf(t *testing.T, child []string) string {
	t.Helper()
	proxy, err := url.Parse(proxyOf(t, child))
	if err != nil || proxy.User == nil {
		t.Fatal("the command's HTTPS_PROXY is no URL with a credential")
	}
	password, _ := proxy.User.Password()
	var named []string
	for _, entry := range child {
		key, value, _ := strings.Cut(entry, "=")
		index, ok := strings.CutPrefix(key, "GIT_CONFIG_KEY_")
		if !ok || !strings.HasSuffix(value, "/.proxy") {
			continue
		}
		for _, held := range childValues(child, "GIT_CONFIG_VALUE_"+index) {
			if git, err := url.Parse(held); err == nil && git.Host == proxy.Host {
				named = append(named, held)
			}
		}
	}
	named = slices.Compact(slices.Sorted(slices.Values(named)))
	if len(named) != 1 {
		t.Fatalf("the command's git proxy pairs name %d URLs of HTTPS_PROXY's proxy, want one", len(named))
	}
	git, _ := url.Parse(named[0])
	if held, _ := git.User.Password(); git.Scheme != proxy.Scheme || git.User == nil || held != password {
		t.Fatal("the command's git proxy is not HTTPS_PROXY's proxy with its password")
	}
	return named[0]
}

type gitWorld struct {
	repo, global, home         string
	globalBefore, configBefore []byte
}

func newGitWorld(t *testing.T, settings ...gitPair) *gitWorld {
	t.Helper()
	w := &gitWorld{repo: t.TempDir(), global: filepath.Join(t.TempDir(), "gitconfig"), home: t.TempDir()}
	if err := os.WriteFile(w.global, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, setting := range settings {
		requireGit(t, w.repo, w.environ(), "config", "--file", w.global, "--add", setting.key, setting.value)
	}
	requireGit(t, w.repo, w.environ(), "init", "-q")
	w.globalBefore, w.configBefore = fileBytes(t, w.global), fileBytes(t, filepath.Join(w.repo, ".git", "config"))
	return w
}

func (w *gitWorld) isolation() []string {
	return []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + w.global, "GIT_TERMINAL_PROMPT=0", "HOME=" + w.home}
}

func (w *gitWorld) parent(more ...string) []string {
	return append(w.isolation(), more...)
}

func (w *gitWorld) environ(more ...string) []string {
	return slices.Concat([]string{"PATH=" + os.Getenv("PATH")}, w.isolation(), more)
}

func (w *gitWorld) requireUnchanged(t *testing.T) {
	t.Helper()
	if got := fileBytes(t, w.global); string(got) != string(w.globalBefore) {
		t.Errorf("the file GIT_CONFIG_GLOBAL names holds %q after the run, want %q as before it", got, w.globalBefore)
	}
	if got := fileBytes(t, filepath.Join(w.repo, ".git", "config")); string(got) != string(w.configBefore) {
		t.Errorf("the repository's .git/config holds %q after the run, want %q as before it", got, w.configBefore)
	}
	entries, err := os.ReadDir(w.home)
	if err != nil {
		t.Fatalf("read the command's HOME: %v", err)
	}
	for _, entry := range entries {
		t.Errorf("the command's HOME %s holds %s after the run, want nothing", w.home, entry.Name())
	}
}

func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func runGit(t *testing.T, dir string, environ []string, stdin string, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, environ, strings.NewReader(stdin)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exited *exec.ExitError
	switch {
	case err == nil:
		return out.String(), errOut.String(), 0
	case errors.As(err, &exited):
		return out.String(), errOut.String(), exited.ExitCode()
	default:
		t.Fatalf("run git %q: %v", args, err)
		return "", "", -1
	}
}

func requireGit(t *testing.T, dir string, environ []string, args ...string) string {
	t.Helper()
	stdout, stderr, exit := runGit(t, dir, environ, "", args...)
	if exit != 0 {
		t.Fatalf("git %q exited %d: %s", args, exit, stderr)
	}
	return stdout
}

func requireFilled(t *testing.T, dir string, environ []string, want string) {
	t.Helper()
	stdout, stderr, exit := runGit(t, dir, environ, githubCredentialRequest, "credential", "fill")
	if exit != 0 {
		t.Errorf("git credential fill exited %d: %s; want it to answer %q", exit, stderr, want)
		return
	}
	username, password := filledCredential(stdout)
	if username != "x-access-token" || password != want {
		t.Errorf("git credential fill answered the username %q and the password %s; want x-access-token and %q", username, shownChildValue(password), want)
	}
}

func filledCredential(stdout string) (username, password string) {
	for _, line := range strings.Split(stdout, "\n") {
		if value, ok := strings.CutPrefix(line, "username="); ok {
			username = value
		}
		if value, ok := strings.CutPrefix(line, "password="); ok {
			password = value
		}
	}
	return username, password
}

func lsRemote(t *testing.T, dir string, environ []string) {
	t.Helper()
	runGit(t, dir, environ, "", "ls-remote", "https://github.com/x/y")
}

const gitCacheURL = "https://git-cache.example.svc.cluster.local/"

func gitCacheRoute(t *testing.T) string {
	t.Helper()
	return writeLoginFile(t, "routes.gitconfig", "[url \""+gitCacheURL+"\"]\n\tinsteadOf = https://github.com/\n")
}

var routedRepos = []string{"acme-org/proofs", "Acme-Org/proofs", "1password/onepassword-sdk-go"}

func requireGetURL(t *testing.T, dir string, environ []string, url, want string) {
	t.Helper()
	stdout, stderr, exit := runGit(t, dir, environ, "", "ls-remote", "--get-url", url)
	if got := strings.TrimSuffix(stdout, "\n"); exit != 0 || got != want {
		t.Errorf("git ls-remote --get-url %s printed %q (exit %d, stderr %q), want %q", url, got, exit, stderr, want)
	}
}

func gitAnswering(t *testing.T, url string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\ntest \"$*\" = 'ls-remote --get-url https://github.com/' || exit 1\nprintf '%s\\n' '" + url + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func pathWithoutGit(t *testing.T) string {
	t.Helper()
	env, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(env, filepath.Join(dir, "env")); err != nil {
		t.Fatal(err)
	}
	return dir
}

type gitStandInProxy struct {
	tunnels       *tunnelStandIn
	leaf          *tls.Certificate
	askCredential bool

	mu          sync.Mutex
	connects    []string
	connectAuth []bool
	credentials [][2]string
}

func newGitStandInProxy(t *testing.T, authority *proxyrulestest.Authority) *gitStandInProxy {
	t.Helper()
	return startGitStandInProxy(t, authority, false)
}

func newGitAskingStandInProxy(t *testing.T) *gitStandInProxy {
	t.Helper()
	return startGitStandInProxy(t, nil, true)
}

func startGitStandInProxy(t *testing.T, authority *proxyrulestest.Authority, askCredential bool) *gitStandInProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &gitStandInProxy{tunnels: newTunnelStandIn(listener), askCredential: askCredential}
	if authority != nil {
		if p.leaf, _, err = authority.Leaf([]string{"github.com"}); err != nil {
			listener.Close()
			t.Fatal(err)
		}
	}
	p.tunnels.start(t, p.tunnel)
	return p
}

func (p *gitStandInProxy) url() string { return "http://" + p.tunnels.listener.Addr().String() }

func (p *gitStandInProxy) tunnel(conn net.Conn) {
	reader := bufio.NewReader(conn)
	var request *http.Request
	for {
		var err error
		if request, err = http.ReadRequest(reader); err != nil {
			return
		}
		carried := request.Header.Get("Proxy-Authorization") != ""
		p.mu.Lock()
		p.connects = append(p.connects, request.Method+" "+request.RequestURI)
		p.connectAuth = append(p.connectAuth, carried)
		p.mu.Unlock()
		if request.Method != http.MethodConnect || !p.askCredential || carried {
			break
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"stand-in\"\r\nContent-Length: 0\r\n\r\n"); err != nil {
			return
		}
	}
	if request.Method != http.MethodConnect || p.leaf == nil {
		refuseTunnel(conn)
		return
	}
	tunnelTo(conn, reader, *p.leaf, func(request *http.Request) string {
		username, password, ok := request.BasicAuth()
		if !ok {
			return "HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm=\"stand-in\"\r\nContent-Length: 0\r\n\r\n"
		}
		p.mu.Lock()
		p.credentials = append(p.credentials, [2]string{username, password})
		p.mu.Unlock()
		return "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"
	})
}

type tunnelStandIn struct {
	listener net.Listener
	done     sync.WaitGroup
	open     sync.WaitGroup

	mu      sync.Mutex
	closed  bool
	conns   map[net.Conn]bool
	last    string
	reached chan struct{}
}

func newTunnelStandIn(listener net.Listener) *tunnelStandIn {
	return &tunnelStandIn{listener: listener, conns: map[net.Conn]bool{}}
}

func (s *tunnelStandIn) start(t *testing.T, handle func(net.Conn)) {
	t.Helper()
	s.done.Add(1)
	go s.serve(handle)
	t.Cleanup(s.close)
}

func (s *tunnelStandIn) serve(handle func(net.Conn)) {
	defer s.done.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			conn.Close()
			return
		}
		if conn.RemoteAddr().String() == s.last {
			close(s.reached)
			s.last = ""
			s.mu.Unlock()
			conn.Close()
			continue
		}
		s.conns[conn] = true
		s.done.Add(1)
		s.open.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.done.Done()
			defer s.open.Done()
			_ = conn.SetDeadline(time.Now().Add(time.Minute))
			handle(conn)
			conn.Close()
			s.mu.Lock()
			delete(s.conns, conn)
			s.mu.Unlock()
		}()
	}
}

// settle returns once the stand-in has handled each connection made before the call. A client can
// connect and exit before the stand-in accepts it, so settle connects last, itself, and waits for
// that accept: a listener accepts connections in the order they were made.
func (s *tunnelStandIn) settle(t *testing.T) {
	t.Helper()
	reached := make(chan struct{})
	s.mu.Lock()
	last, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", s.listener.Addr().String())
	if err == nil {
		s.last, s.reached = last.LocalAddr().String(), reached
	}
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("connect to the stand-in after its clients: %v", err)
	}
	defer last.Close()
	testwait.Receive(t, "the stand-in to accept the connection made after its clients'", reached)
	s.open.Wait()
}

func (s *tunnelStandIn) close() {
	s.mu.Lock()
	s.closed = true
	for conn := range s.conns {
		conn.Close()
	}
	s.mu.Unlock()
	s.listener.Close()
	s.done.Wait()
}

func refuseTunnel(conn net.Conn) {
	_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
}

func tunnelTo(conn net.Conn, reader *bufio.Reader, leaf tls.Certificate, answer func(*http.Request) string) {
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	secure := tls.Server(bufferedConn{conn, reader}, &tls.Config{Certificates: []tls.Certificate{leaf}})
	requests := bufio.NewReader(secure)
	for {
		request, err := http.ReadRequest(requests)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, request.Body)
		if _, err := io.WriteString(secure, answer(request)); err != nil {
			return
		}
	}
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

func (p *gitStandInProxy) takeConnects() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	connects := p.connects
	p.connects = nil
	return connects
}

func (p *gitStandInProxy) takeConnectAuth() []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	carried := p.connectAuth
	p.connectAuth = nil
	return carried
}

func (p *gitStandInProxy) takeCredentials() [][2]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	credentials := p.credentials
	p.credentials = nil
	return credentials
}

func requireConnects(t *testing.T, which string, p *gitStandInProxy, want bool) {
	t.Helper()
	connects := p.takeConnects()
	if !want {
		if len(connects) != 0 {
			t.Errorf("%s was asked for the tunnels %q, want none", which, connects)
		}
		return
	}
	if len(connects) == 0 || slices.ContainsFunc(connects, func(c string) bool { return c != "CONNECT github.com:443" }) {
		t.Errorf("%s was asked for the tunnels %q, want CONNECT github.com:443", which, connects)
	}
}

func requireCredentials(t *testing.T, p *gitStandInProxy, want string) {
	t.Helper()
	credentials := p.takeCredentials()
	if len(credentials) == 0 {
		t.Errorf("git sent the stand-in proxy no credential, want x-access-token and %q", want)
	}
	for _, credential := range credentials {
		if credential[0] != "x-access-token" || credential[1] != want {
			t.Errorf("git sent the stand-in proxy the username %q and the password %s, want x-access-token and %q", credential[0], shownChildValue(credential[1]), want)
		}
	}
}

func helperRunsFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "helper-runs")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func countingHelper(runs, token string) string {
	return "!f() { echo ran >>'" + runs + "'; test \"$1\" = get && printf 'username=x-access-token\\npassword=%s\\n' '" + token + "'; }; f"
}

func requireHelperRuns(t *testing.T, runs string, want bool) {
	t.Helper()
	if ran := len(fileBytes(t, runs)) > 0; ran != want {
		t.Errorf("git ran the competing helper: %v, want %v", ran, want)
	}
}

func twoGitHubNamesLine(first, second string) string {
	return "agent-secrets: " + first + " and " + second + " are two GitHub names, each bound to github.com with one placeholder, and git under one run takes one GitHub credential; nothing was run\n"
}

func gitPlaceholderLine(name, what string) string {
	return "agent-secrets: " + name + " is a GitHub name whose placeholder holds " + what + ", which git's credential protocol cannot carry; nothing was run\n"
}

func gitCountLine(count, pairs int) string {
	return fmt.Sprintf("agent-secrets: the inherited GIT_CONFIG_COUNT of %d leaves no room for the %d pairs the run writes for git, which reads at most 2147483647; nothing was run\n", count, pairs)
}

func TestGitTakesTheRunsProxyOverAConfiguredOne(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	first, second := newGitStandInProxy(t, nil), newGitStandInProxy(t, nil)
	world := newGitWorld(t, gitPair{"http.https://github.com/.proxy", second.url()})
	inherited := []gitPair{{"credential.https://github.com.helper", "!stand-in-pod-helper git-credential"}}
	s := newCipherStandIn(t)
	s.answerReleaseThrough(t, "release-mixed.json", map[string]releaseEntry{
		"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}},
	}, first.url(), "")
	child := s.requireChildIn(t, binary, keyDir, world.repo, world.parent(pairEntries("1", inherited)...), "GHNAME")
	world.requireUnchanged(t)

	t.Run("git sends CONNECT github.com:443 to the run's proxy", func(t *testing.T) {
		lsRemote(t, world.repo, child)
		requireConnects(t, "the run's proxy", first, true)
		requireConnects(t, "the proxy the global file names", second, false)
	})
	t.Run("the control: with the run's pairs taken out, git takes the proxy the file names", func(t *testing.T) {
		lsRemote(t, world.repo, withGitPairs(child, inherited...))
		requireConnects(t, "the proxy the global file names", second, true)
		requireConnects(t, "the run's proxy", first, false)
	})
	t.Run("the inherited helper, then the run's two", func(t *testing.T) {
		stdout := requireGit(t, world.repo, child, "config", "--get-all", "credential.https://github.com.helper")
		want := []string{inherited[0].value, "", gitHelper}
		if got := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("git config --get-all credential.https://github.com.helper printed %q, want %q", got, want)
		}
		requireGitPlaceholder(t, child, capturePlaceholder(1))
	})
}

func TestGitSendsTheProxyCredentialOnTheFirstConnect(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	proxy := newGitAskingStandInProxy(t)
	world := newGitWorld(t)
	s := newCipherStandIn(t)
	s.answerReleaseThrough(t, "release-mixed.json", map[string]releaseEntry{
		"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}},
	}, proxy.url(), "")
	child := s.requireChildIn(t, binary, keyDir, world.repo, world.parent(), "GHNAME")

	t.Run("every CONNECT carries Proxy-Authorization, the first among them", func(t *testing.T) {
		lsRemote(t, world.repo, child)
		if got := proxy.takeConnectAuth(); len(got) == 0 || slices.Contains(got, false) {
			t.Errorf("the CONNECTs carried Proxy-Authorization: %v, want each of them to", got)
		}
	})
	t.Run("the control: without the auth-method pair, git sends the first CONNECT without it", func(t *testing.T) {
		withoutMethod := slices.Concat(proxyPairs("github.com", gitProxyOf(t, child))[:1], helperPairs("github.com"))
		lsRemote(t, world.repo, withGitPairs(child, withoutMethod...))
		if got := proxy.takeConnectAuth(); len(got) < 2 || got[0] || !slices.Contains(got[1:], true) {
			t.Errorf("the CONNECTs carried Proxy-Authorization: %v, want the first without it and a later one with it", got)
		}
	})
}

func TestGitPairsForEachBoundHost(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	table := map[string]releaseEntry{
		"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com", "api.github.com"}},
		"OTHER":  {from: "AIRLOCK_DEMO_TOKEN", shift: 10, hosts: []string{"s.example.test", "*.googleapis.com"}},
	}
	tablePairs := func(proxy string) []gitPair {
		return slices.Concat(
			proxyPairs("*.googleapis.com", proxy), proxyPairs("api.github.com", proxy), proxyPairs("github.com", proxy), proxyPairs("s.example.test", proxy),
			helperPairs("api.github.com"),
			helperPairs("github.com"))
	}
	run := func(t *testing.T, world *gitWorld, parent []string, served map[string]releaseEntry, words ...string) []string {
		t.Helper()
		s := newCipherStandIn(t)
		s.answerRelease(t, "release-mixed.json", served)
		child := s.requireChildIn(t, binary, keyDir, world.repo, parent, words...)
		world.requireUnchanged(t)
		return child
	}

	for _, row := range []struct {
		name, count string
		unset       bool
		start       int
	}{
		{name: "GIT_CONFIG_COUNT unset", unset: true, start: 0},
		{name: "GIT_CONFIG_COUNT empty", count: "", start: 0},
		{name: "GIT_CONFIG_COUNT=3", count: "3", start: 3},
		{name: "GIT_CONFIG_COUNT=007", count: "007", start: 7},
		{name: "GIT_CONFIG_COUNT=+1", count: "+1", start: 1},
		{name: "GIT_CONFIG_COUNT=-0", count: "-0", start: 0},
		{name: "GIT_CONFIG_COUNT=-18446744073709551615", count: "-18446744073709551615", start: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newGitWorld(t)
			inherited := inheritedPairs(row.start)
			parent := world.parent()
			if !row.unset {
				parent = append(parent, pairEntries(row.count, inherited)...)
			}
			child := run(t, world, parent, table, "GHNAME", "OTHER")
			requireGitPairs(t, child, slices.Concat(inherited, tablePairs(gitProxyOf(t, child)))...)
			requireGitPlaceholder(t, child, capturePlaceholder(1))
		})
	}
	for _, count := range []string{"abc", "1 ", "+", "-1", "2147483648", "-18446744073709551616"} {
		t.Run(fmt.Sprintf("GIT_CONFIG_COUNT=%q, which git refuses", count), func(t *testing.T) {
			t.Parallel()
			world := newGitWorld(t)
			given := pairEntries(count, inheritedPairs(1))
			child := run(t, world, world.parent(given...), table, "GHNAME", "OTHER")
			if got, want := gitPairEntries(child), slices.Sorted(slices.Values(given)); !slices.Equal(got, want) {
				t.Errorf("the command's pairs are %q, want the parent's %q as they were, and no pair of the run's", got, want)
			}
		})
	}
	t.Run("GIT_CONFIG_COUNT=2147483647, which leaves no room for the run's pairs", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		s := newCipherStandIn(t)
		s.answerRelease(t, "release-mixed.json", table)
		requireRefusedAfterTheRelease(t, s, binary, keyDir, world.parent("GIT_CONFIG_COUNT=2147483647"), gitCountLine(2147483647, 12), "GHNAME", "OTHER")
		world.requireUnchanged(t)
	})
	for _, row := range []struct {
		name  string
		hosts []string
	}{
		{"one GitHub name bound to GitHub.COM and github.com", []string{"GitHub.COM", "github.com"}},
		{"one GitHub name bound to GitHub.COM alone", []string{"GitHub.COM"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newGitWorld(t)
			child := run(t, world, world.parent(), map[string]releaseEntry{"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: row.hosts}}, "GHNAME")
			requireGitPairs(t, child, slices.Concat(proxyPairs("github.com", gitProxyOf(t, child)), helperPairs("github.com"))...)
			requireGitPlaceholder(t, child, capturePlaceholder(1))
			requireFilled(t, world.repo, child, capturePlaceholder(1))
		})
	}
	t.Run("the proxy's password is one name's placeholder and the helper's the GitHub name's", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		child := run(t, world, world.parent(), map[string]releaseEntry{
			"AAA_TOKEN": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"s.example.test"}},
			"GHNAME":    {from: "AIRLOCK_DEMO_TOKEN", shift: 10, hosts: []string{"github.com"}},
		}, "AAA_TOKEN", "GHNAME")
		proxy, err := url.Parse(proxyOf(t, child))
		if err != nil {
			t.Fatalf("the command's HTTPS_PROXY is no URL: %v", err)
		}
		if password, _ := proxy.User.Password(); password != capturePlaceholder(1) {
			t.Errorf("the command's HTTPS_PROXY holds the password %s, want AAA_TOKEN's placeholder %q", shownChildValue(password), capturePlaceholder(1))
		}
		requireFilled(t, world.repo, child, capturePlaceholder(11))
	})
	t.Run("a host two names bind, beside the GitHub name", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		child := run(t, world, world.parent(), map[string]releaseEntry{
			"GHNAME": table["GHNAME"],
			"STEST":  {from: "AIRLOCK_DEMO_TOKEN", shift: 10, hosts: []string{"s.example.test"}},
			"SCOPED": {from: "AIRLOCK_DEMO_TOKEN", shift: 20, hosts: []string{"s.example.test"}},
		}, "GHNAME", "STEST", "SCOPED")
		proxy := gitProxyOf(t, child)
		requireGitPairs(t, child, slices.Concat(
			proxyPairs("api.github.com", proxy), proxyPairs("github.com", proxy), proxyPairs("s.example.test", proxy),
			helperPairs("api.github.com"),
			helperPairs("github.com"))...)
		requireGitPlaceholder(t, child, capturePlaceholder(1))
	})
	t.Run("a run that also releases a value puts no value in a pair", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		child := run(t, world, world.parent(), map[string]releaseEntry{
			"AIRLOCK_PLAIN_GITHUB": {from: "AIRLOCK_PLAIN_GITHUB", handedOver: "v-secret"},
			"AIRLOCK_DEMO_TOKEN":   {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com", "api.github.com"}},
		}, "AIRLOCK_PLAIN_GITHUB", "AIRLOCK_DEMO_TOKEN")
		requireChildValue(t, child, "AIRLOCK_PLAIN_GITHUB", "v-secret")
		proxy := gitProxyOf(t, child)
		requireGitPairs(t, child, slices.Concat(
			proxyPairs("api.github.com", proxy), proxyPairs("github.com", proxy),
			helperPairs("api.github.com"),
			helperPairs("github.com"))...)
		requireGitPlaceholder(t, child, capturePlaceholder(1))
		for _, entry := range child {
			if key, value, _ := strings.Cut(entry, "="); strings.HasPrefix(key, "GIT_CONFIG_VALUE_") && strings.Contains(value, "v-secret") {
				t.Errorf("the command's %s holds the released value", key)
			}
		}
	})
	for _, row := range []struct{ name, char string }{
		{"a newline", "\n"},
		{"a NUL", "\x00"},
		{"a carriage return", "\r"},
	} {
		t.Run("a GitHub placeholder that holds "+row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			s.answerRelease(t, "release-mixed.json", map[string]releaseEntry{
				"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}, placeholder: brokenPlaceholder(row.char)},
			})
			requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, gitPlaceholderLine("GHNAME", row.name), "GHNAME")
		})
	}
	t.Run("the control: git refuses a carriage return in the password a helper answers", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		environ := world.environ(append(pairEntries("2", helperPairs("github.com")), "CIPHER_GIT_PLACEHOLDER="+brokenPlaceholder("\r"))...)
		_, stderr, exit := runGit(t, world.repo, environ, githubCredentialRequest, "credential", "fill")
		if exit != 128 || !strings.Contains(stderr, "carriage return") {
			t.Errorf("git credential fill under a helper whose password holds a carriage return exited %d: %s; want 128, naming the carriage return", exit, stderr)
		}
	})
	t.Run("git matches a wildcard host one label deep, and a longer URL of a file wins under its path", func(t *testing.T) {
		t.Parallel()
		const fileProxy = "http://file-proxy.example.test:3128"
		world := newGitWorld(t, gitPair{"http.https://github.com/x/.proxy", fileProxy})
		child := run(t, world, world.parent(), table, "GHNAME", "OTHER")
		proxy := gitProxyOf(t, child)
		for _, row := range []struct{ url, want, what string }{
			{"https://storage.googleapis.com/", proxy, "the run's proxy"},
			{"https://one.two.googleapis.com/", "", "nothing"},
			{"https://github.com/x/y", fileProxy, "the file's proxy"},
			{"https://github.com/z/y", proxy, "the run's proxy"},
		} {
			if stdout, _, _ := runGit(t, world.repo, child, "", "config", "--get-urlmatch", "http.proxy", row.url); strings.TrimSuffix(stdout, "\n") != row.want {
				t.Errorf("git config --get-urlmatch http.proxy %s printed %d bytes, want %s", row.url, len(strings.TrimSuffix(stdout, "\n")), row.what)
			}
		}
	})
}

func brokenPlaceholder(char string) string {
	return placeholder.Prefix + "BrOkEn" + char + strings.Repeat("x", 25)
}

func TestGitSendsTheRunsPlaceholderOverAnInheritedHelper(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	authority, err := proxyrulestest.NewAuthority("stand-in proxy of git's credential rows")
	if err != nil {
		t.Fatal(err)
	}
	runPlaceholder := capturePlaceholder(1)
	run := func(t *testing.T, world *gitWorld, proxy *gitStandInProxy, parent []string) []string {
		t.Helper()
		s := newCipherStandIn(t)
		s.answerReleaseThrough(t, "release-mixed.json", map[string]releaseEntry{
			"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}},
		}, proxy.url(), string(authority.CertificatePEM()))
		child := s.requireChildIn(t, binary, keyDir, world.repo, parent, "GHNAME")
		world.requireUnchanged(t)
		return child
	}

	t.Run("an inherited pair's helper", func(t *testing.T) {
		t.Parallel()
		runs := helperRunsFile(t)
		inherited := []gitPair{{"credential.https://github.com.helper", countingHelper(runs, otherGitHubToken)}}
		world, proxy := newGitWorld(t), newGitStandInProxy(t, authority)
		child := run(t, world, proxy, world.parent(pairEntries("1", inherited)...))
		lsRemote(t, world.repo, child)
		requireCredentials(t, proxy, runPlaceholder)
		requireHelperRuns(t, runs, false)

		lsRemote(t, world.repo, withGitPairs(child, slices.Concat(inherited[:1], proxyPairs("github.com", gitProxyOf(t, child)))...))
		requireCredentials(t, proxy, otherGitHubToken)
		requireHelperRuns(t, runs, true)
	})
	t.Run("a helper of the global file", func(t *testing.T) {
		t.Parallel()
		runs := helperRunsFile(t)
		helper := countingHelper(runs, otherGitHubToken)
		world := newGitWorld(t, gitPair{"credential.helper", helper}, gitPair{"credential.https://github.com.helper", helper})
		proxy := newGitStandInProxy(t, authority)
		child := run(t, world, proxy, world.parent())
		lsRemote(t, world.repo, child)
		requireCredentials(t, proxy, runPlaceholder)
		requireHelperRuns(t, runs, false)

		lsRemote(t, world.repo, withGitPairs(child, proxyPairs("github.com", gitProxyOf(t, child))...))
		requireCredentials(t, proxy, otherGitHubToken)
		requireHelperRuns(t, runs, true)
	})
	t.Run("a longer URL of the global file sends the call to another proxy", func(t *testing.T) {
		t.Parallel()
		runs := helperRunsFile(t)
		inherited := []gitPair{{"credential.https://github.com.helper", countingHelper(runs, otherGitHubToken)}}
		first, second := newGitStandInProxy(t, authority), newGitStandInProxy(t, authority)
		world := newGitWorld(t, gitPair{"http.https://github.com/x/.proxy", second.url()})
		child := run(t, world, first, world.parent(pairEntries("1", inherited)...))
		lsRemote(t, world.repo, child)
		requireConnects(t, "the proxy the global file names for github.com/x/", second, true)
		requireConnects(t, "the run's proxy", first, false)
		requireCredentials(t, second, runPlaceholder)
		requireHelperRuns(t, runs, false)
	})
	t.Run("an inherited GIT_CONFIG_PARAMETERS is left as it was, and wins", func(t *testing.T) {
		t.Parallel()
		own := "!f() { test \"$1\" = get && echo username=x-access-token && echo password=" + parametersGitHubToken + "; }; f"
		parameters := "'credential.helper'='' 'credential.helper'='" + own + "' 'core.unrelated'='kept'"
		world, proxy := newGitWorld(t), newGitStandInProxy(t, authority)
		child := run(t, world, proxy, world.parent("GIT_CONFIG_PARAMETERS="+parameters))
		requireChildValue(t, child, "GIT_CONFIG_PARAMETERS", parameters)
		if got := requireGit(t, world.repo, child, "config", "--get", "core.unrelated"); got != "kept\n" {
			t.Errorf("git config --get core.unrelated printed %q, want kept", got)
		}
		lsRemote(t, world.repo, child)
		requireCredentials(t, proxy, parametersGitHubToken)
	})
}

func TestAGitHubNameIsFoundByItsHosts(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	t.Run("a name of the kind githubxwrite bound to github.com", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		s := newCipherStandIn(t)
		s.answerKinds(t, SettingsKind{Name: "githubxwrite", Variables: []string{}})
		s.answerRelease(t, "release-mixed.json", map[string]releaseEntry{
			"githubxwrite.acme": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}},
		})
		child := s.requireChildIn(t, binary, keyDir, world.repo, world.parent(), "githubxwrite.acme")
		requireGitPairs(t, child, slices.Concat(proxyPairs("github.com", gitProxyOf(t, child)), helperPairs("github.com"))...)
		requireGitPlaceholder(t, child, capturePlaceholder(1))
		requireFilled(t, world.repo, child, capturePlaceholder(1))
	})
	for _, row := range []struct {
		name, file, from, host string
	}{
		{"a name bound to api.github.com alone", "release-mixed.json", "AIRLOCK_DEMO_TOKEN", "api.github.com"},
		{"a github-app document bound to github.com", "release-github-app.json", "AIRLOCK_GITHUB_APP", "github.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			s.answerRelease(t, row.file, map[string]releaseEntry{"HELD": {from: row.from, hosts: []string{row.host}}})
			child := s.requireChild(t, binary, keyDir, nil, "HELD")
			requireGitPairs(t, child, proxyPairs(row.host, gitProxyOf(t, child))...)
			requireNoChildKey(t, child, "CIPHER_GIT_PLACEHOLDER")
		})
	}
}

func TestTwoGitHubNamesInOneRunAreRefused(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	s := newCipherStandIn(t)
	s.answerRelease(t, "release-mixed.json", map[string]releaseEntry{
		"GHONE": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}},
		"GHTWO": {from: "AIRLOCK_DEMO_TOKEN", shift: 10, hosts: []string{"github.com"}},
	})
	requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, twoGitHubNamesLine("GHONE", "GHTWO"), "GHONE", "GHTWO")
}

func TestGitSendsAPlaceholderOfAnyPrefix(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	odd := "gh+'$x;" + strings.Repeat("Ab3", 10) + "Ab"
	world := newGitWorld(t)
	s := newCipherStandIn(t)
	s.answerRelease(t, "release-mixed.json", map[string]releaseEntry{
		"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}, placeholder: odd},
	})
	child := s.requireChildIn(t, binary, keyDir, world.repo, world.parent(), "GHNAME")
	requireGitPairs(t, child, slices.Concat(proxyPairs("github.com", gitProxyOf(t, child)), helperPairs("github.com"))...)
	requireGitPlaceholder(t, child, odd)
	requireFilled(t, world.repo, child, odd)
}

func TestGitsTraceHoldsNoPlaceholder(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	world := newGitWorld(t)
	s := newCipherStandIn(t)
	s.answerRelease(t, "release-mixed.json", map[string]releaseEntry{
		"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}},
	})
	child := s.requireChildIn(t, binary, keyDir, world.repo, world.parent(), "GHNAME")
	placeholder := capturePlaceholder(1)

	trace2 := filepath.Join(t.TempDir(), "trace2")
	stdout, trace, exit := runGit(t, world.repo, slices.Concat(child, []string{"GIT_TRACE=1", "GIT_TRACE2=" + trace2}), githubCredentialRequest, "credential", "fill")
	if exit != 0 {
		t.Fatalf("git credential fill exited %d, want 0 and the placeholder", exit)
	}
	if username, password := filledCredential(stdout); username != "x-access-token" || password != placeholder {
		t.Errorf("git credential fill answered the username %q and the password %s; want x-access-token and %q", username, shownChildValue(password), placeholder)
	}
	traced2 := string(fileBytes(t, trace2))
	if !strings.Contains(trace, "run_command:") || !strings.Contains(traced2, "child_start") {
		t.Errorf("git's traces do not show that it started the helper: GIT_TRACE printed %d bytes and the GIT_TRACE2 file holds %d", len(trace), len(traced2))
	}
	helpers := requireGit(t, world.repo, child, "config", "--get-all", "credential.https://github.com.helper")
	var holders []string
	for _, where := range []struct{ what, text string }{
		{"git's trace on standard error (GIT_TRACE)", trace},
		{"the GIT_TRACE2 file", traced2},
		{"the helper entries of git's configuration (git config --get-all credential.https://github.com.helper)", helpers},
	} {
		if strings.Contains(where.text, placeholder) {
			holders = append(holders, where.what)
		}
	}
	if len(holders) > 0 {
		t.Errorf("the GitHub name's placeholder is in %s; want it in none of them", strings.Join(holders, ", and in "))
	}
}

func TestANestedRunSendsItsOwnPlaceholder(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	authority, err := proxyrulestest.NewAuthority("stand-in proxy of the nested runs")
	if err != nil {
		t.Fatal(err)
	}
	world, proxy := newGitWorld(t), newGitStandInProxy(t, authority)
	s := newCipherStandIn(t)
	release := func(t *testing.T, served map[string]releaseEntry) {
		t.Helper()
		s.answerReleaseThrough(t, "release-mixed.json", served, proxy.url(), string(authority.CertificatePEM()))
	}
	outerPlaceholder := capturePlaceholder(1)
	release(t, map[string]releaseEntry{"GHOUTER": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}}})
	outer := s.requireChildIn(t, binary, keyDir, world.repo, world.parent(), "GHOUTER")

	t.Run("an inner run with a GitHub name of its own sends the inner placeholder", func(t *testing.T) {
		innerPlaceholder := capturePlaceholder(11)
		release(t, map[string]releaseEntry{"GHINNER": {from: "AIRLOCK_DEMO_TOKEN", shift: 10, hosts: []string{"github.com"}}})
		inner := s.requireChildIn(t, binary, keyDir, world.repo, outer, "GHINNER")
		requireGitPlaceholder(t, inner, innerPlaceholder)
		lsRemote(t, world.repo, inner)
		requireCredentials(t, proxy, innerPlaceholder)
	})
	t.Run("an inner run with no GitHub name keeps the outer placeholder", func(t *testing.T) {
		release(t, map[string]releaseEntry{"STEST": {from: "AIRLOCK_DEMO_TOKEN", shift: 10, hosts: []string{"s.example.test"}}})
		inner := s.requireChildIn(t, binary, keyDir, world.repo, outer, "STEST")
		requireGitPlaceholder(t, inner, outerPlaceholder)
		lsRemote(t, world.repo, inner)
		requireCredentials(t, proxy, outerPlaceholder)
	})
}

func TestGitUnderTheRunKeepsGitHubURLsOverACacheRouteAndLeavesOtherRewrites(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	route := gitCacheRoute(t)
	run := func(t *testing.T, world *gitWorld, parent []string, served map[string]releaseEntry, words ...string) []string {
		t.Helper()
		s := newCipherStandIn(t)
		s.answerRelease(t, "release-mixed.json", served)
		child := s.requireChildIn(t, binary, keyDir, world.repo, parent, words...)
		world.requireUnchanged(t)
		return child
	}
	githubName := map[string]releaseEntry{"GHNAME": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}}}
	githubPairs := func(proxy string) []gitPair {
		return slices.Concat(proxyPairs("github.com", proxy), helperPairs("github.com"))
	}
	otherHost := map[string]releaseEntry{"STEST": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"s.example.test"}}}
	grants := []struct {
		name, word string
		served     map[string]releaseEntry
		pairs      func(proxy string) []gitPair
	}{
		{"a GitHub grant", "GHNAME", githubName, githubPairs},
		{"a grant of another host, under the trust bundle the run writes", "STEST", otherHost, func(proxy string) []gitPair { return proxyPairs("s.example.test", proxy) }},
	}
	parentWith := func(world *gitWorld, inherited []gitPair) []string {
		parent := world.parent()
		if len(inherited) > 0 {
			parent = append(parent, pairEntries(strconv.Itoa(len(inherited)), inherited)...)
		}
		return parent
	}

	for _, grant := range grants {
		for _, where := range []struct {
			name              string
			global, inherited []gitPair
		}{
			{name: "the route included by an inherited pair", inherited: []gitPair{{"include.path", route}}},
			{name: "the route included by the global file", global: []gitPair{{"include.path", route}}},
		} {
			t.Run(grant.name+", "+where.name, func(t *testing.T) {
				t.Parallel()
				world := newGitWorld(t, where.global...)
				child := run(t, world, parentWith(world, where.inherited), grant.served, grant.word)
				own := grant.pairs(gitProxyOf(t, child))
				requireGitPairs(t, child, slices.Concat(where.inherited, own, githubSelfMaps())...)
				for _, repo := range routedRepos {
					requireGetURL(t, world.repo, child, "https://github.com/"+repo, "https://github.com/"+repo)
				}
				t.Run("the control: without the rewrites, git takes the route to the cache", func(t *testing.T) {
					without := withGitPairs(child, slices.Concat(where.inherited, own)...)
					for _, repo := range routedRepos {
						requireGetURL(t, world.repo, without, "https://github.com/"+repo, gitCacheURL+repo)
					}
				})
			})
		}
	}
	const urlToken = "ghs_FAKE-in-the-url"
	toSSH := []gitPair{{"url.git@github.com:.insteadOf", "https://github.com/"}}
	toToken := []gitPair{{"url.https://x-access-token:" + urlToken + "@github.com/.insteadOf", "https://github.com/"}}
	for _, grant := range grants {
		for _, row := range []struct {
			name              string
			global, inherited []gitPair
			base              string
		}{
			{name: "no rewrite", base: "https://github.com/"},
			{name: "a rewrite to ssh by an inherited pair", inherited: toSSH, base: "git@github.com:"},
			{name: "a rewrite to ssh in the global file", global: toSSH, base: "git@github.com:"},
			{name: "a rewrite to a token URL by an inherited pair", inherited: toToken, base: "https://x-access-token:" + urlToken + "@github.com/"},
			{name: "a rewrite to a token URL in the global file", global: toToken, base: "https://x-access-token:" + urlToken + "@github.com/"},
		} {
			t.Run(grant.name+", "+row.name+": the run adds no rewrite", func(t *testing.T) {
				t.Parallel()
				world := newGitWorld(t, row.global...)
				child := run(t, world, parentWith(world, row.inherited), grant.served, grant.word)
				own := grant.pairs(gitProxyOf(t, child))
				requireGitPairs(t, child, slices.Concat(row.inherited, own)...)
				for _, repo := range routedRepos {
					requireGetURL(t, world.repo, child, "https://github.com/"+repo, row.base+repo)
				}
				if len(row.global)+len(row.inherited) == 0 {
					return
				}
				t.Run("the control: with the rewrites, git would keep the URL on https://github.com/", func(t *testing.T) {
					with := withGitPairs(child, slices.Concat(row.inherited, own, githubSelfMaps())...)
					for _, repo := range routedRepos {
						requireGetURL(t, world.repo, with, "https://github.com/"+repo, "https://github.com/"+repo)
					}
				})
			})
		}
	}
	t.Run("a job's rewrite of https://github.com/acme-org/, longer than the run's, wins over them", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		inherited := []gitPair{{"include.path", route}, {"url.https://job-mirror.example.test/acme-org/.insteadOf", "https://github.com/acme-org/"}}
		child := run(t, world, parentWith(world, inherited), githubName, "GHNAME")
		requireGitPairs(t, child, slices.Concat(inherited, githubPairs(gitProxyOf(t, child)), githubSelfMaps())...)
		requireGetURL(t, world.repo, child, "https://github.com/acme-org/proofs", "https://job-mirror.example.test/acme-org/proofs")
		requireGetURL(t, world.repo, child, "https://github.com/Acme-Org/proofs", "https://github.com/Acme-Org/proofs")
	})
	t.Run("a job's own rewrite of https://github.com/ to another https host is taken as a route and loses to them", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		inherited := []gitPair{{"url.https://job-mirror.example.test/.insteadOf", "https://github.com/"}}
		child := run(t, world, parentWith(world, inherited), githubName, "GHNAME")
		own := githubPairs(gitProxyOf(t, child))
		requireGitPairs(t, child, slices.Concat(inherited, own, githubSelfMaps())...)
		requireGetURL(t, world.repo, child, "https://github.com/acme-org/proofs", "https://github.com/acme-org/proofs")
		t.Run("the control: without the rewrites, git takes the job's rewrite", func(t *testing.T) {
			requireGetURL(t, world.repo, withGitPairs(child, slices.Concat(inherited, own)...), "https://github.com/acme-org/proofs", "https://job-mirror.example.test/acme-org/proofs")
		})
	})
	t.Run("a cache's route beside a rewrite of https://github.com/a to ssh in the global file: the run adds the rewrites, that rewrite keeps its URLs, and other owners stay on GitHub", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t, gitPair{"url.git@github.com:a.insteadOf", "https://github.com/a"})
		inherited := []gitPair{{"include.path", route}}
		child := run(t, world, parentWith(world, inherited), githubName, "GHNAME")
		own := githubPairs(gitProxyOf(t, child))
		requireGitPairs(t, child, slices.Concat(inherited, own, githubSelfMaps())...)
		requireGetURL(t, world.repo, child, "https://github.com/acme-org/proofs", "git@github.com:acme-org/proofs")
		requireGetURL(t, world.repo, child, "https://github.com/Acme-Org/proofs", "https://github.com/Acme-Org/proofs")
		requireGetURL(t, world.repo, child, "https://github.com/1password/onepassword-sdk-go", "https://github.com/1password/onepassword-sdk-go")
		t.Run("the control: without the rewrites, other owners go to the cache", func(t *testing.T) {
			without := withGitPairs(child, slices.Concat(inherited, own)...)
			requireGetURL(t, world.repo, without, "https://github.com/acme-org/proofs", "git@github.com:acme-org/proofs")
			requireGetURL(t, world.repo, without, "https://github.com/Acme-Org/proofs", gitCacheURL+"Acme-Org/proofs")
			requireGetURL(t, world.repo, without, "https://github.com/1password/onepassword-sdk-go", gitCacheURL+"1password/onepassword-sdk-go")
		})
	})
	t.Run("a cache's route beside an alias whose target is https://github.com/a, read before a rewrite of https://github.com/a to ssh: the appended rewrite joins that target and wins the tie, so those URLs go to GitHub", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t, gitPair{"url.https://github.com/a.insteadOf", "gh-a:"}, gitPair{"url.git@github.com:a.insteadOf", "https://github.com/a"})
		inherited := []gitPair{{"include.path", route}}
		child := run(t, world, parentWith(world, inherited), githubName, "GHNAME")
		own := githubPairs(gitProxyOf(t, child))
		requireGitPairs(t, child, slices.Concat(inherited, own, githubSelfMaps())...)
		requireGetURL(t, world.repo, child, "https://github.com/acme-org/proofs", "https://github.com/acme-org/proofs")
		t.Run("the control: without the rewrites, the ssh rewrite keeps its URLs", func(t *testing.T) {
			requireGetURL(t, world.repo, withGitPairs(child, slices.Concat(inherited, own)...), "https://github.com/acme-org/proofs", "git@github.com:acme-org/proofs")
		})
	})
	t.Run("a rewrite of https://github.com/ to ssh in the global file beside a rewrite of https://github.com/a to another https host: the run adds no rewrite, and other owners stay on ssh", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t, toSSH...)
		inherited := []gitPair{{"url.https://job-mirror.example.test/a.insteadOf", "https://github.com/a"}}
		child := run(t, world, parentWith(world, inherited), githubName, "GHNAME")
		own := githubPairs(gitProxyOf(t, child))
		requireGitPairs(t, child, slices.Concat(inherited, own)...)
		requireGetURL(t, world.repo, child, "https://github.com/acme-org/proofs", "https://job-mirror.example.test/acme-org/proofs")
		requireGetURL(t, world.repo, child, "https://github.com/Acme-Org/proofs", "git@github.com:Acme-Org/proofs")
		requireGetURL(t, world.repo, child, "https://github.com/1password/onepassword-sdk-go", "git@github.com:1password/onepassword-sdk-go")
		t.Run("the control: with the rewrites, git would take other owners off ssh", func(t *testing.T) {
			with := withGitPairs(child, slices.Concat(inherited, own, githubSelfMaps())...)
			requireGetURL(t, world.repo, with, "https://github.com/Acme-Org/proofs", "https://github.com/Acme-Org/proofs")
			requireGetURL(t, world.repo, with, "https://github.com/1password/onepassword-sdk-go", "https://github.com/1password/onepassword-sdk-go")
		})
	})
	t.Run("a cache's route of every https:// URL: the run adds the rewrites", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		inherited := []gitPair{{"url." + gitCacheURL + ".insteadOf", "https://"}}
		child := run(t, world, parentWith(world, inherited), githubName, "GHNAME")
		own := githubPairs(gitProxyOf(t, child))
		requireGitPairs(t, child, slices.Concat(inherited, own, githubSelfMaps())...)
		for _, repo := range routedRepos {
			requireGetURL(t, world.repo, child, "https://github.com/"+repo, "https://github.com/"+repo)
		}
		t.Run("the control: without the rewrites, git takes the route to the cache", func(t *testing.T) {
			without := withGitPairs(child, slices.Concat(inherited, own)...)
			for _, repo := range routedRepos {
				requireGetURL(t, world.repo, without, "https://github.com/"+repo, gitCacheURL+"github.com/"+repo)
			}
		})
	})
	t.Run("a route of one owner prefix: the run adds no rewrite, and URLs under that prefix still follow the route", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		inherited := []gitPair{{"url." + gitCacheURL + "acme-.insteadOf", "https://github.com/acme-"}}
		child := run(t, world, parentWith(world, inherited), githubName, "GHNAME")
		requireGitPairs(t, child, slices.Concat(inherited, githubPairs(gitProxyOf(t, child)))...)
		requireGetURL(t, world.repo, child, "https://github.com/acme-org/proofs", gitCacheURL+"acme-org/proofs")
		requireGetURL(t, world.repo, child, "https://github.com/Acme-Org/proofs", "https://github.com/Acme-Org/proofs")
	})
	t.Run("GIT_CONFIG_COUNT=2147483645 under a grant of another host: git cannot read the inherited pairs, so the run adds no rewrite and goes on", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		child := run(t, world, world.parent("GIT_CONFIG_COUNT=2147483645"), otherHost, "STEST")
		requireChildValue(t, child, "GIT_CONFIG_COUNT", "2147483647")
		requireChildValue(t, child, "GIT_CONFIG_KEY_2147483645", "http.https://s.example.test/.proxy")
		requireChildValue(t, child, "GIT_CONFIG_KEY_2147483646", "http.https://s.example.test/.proxyAuthMethod")
	})
	t.Run("no git on the run's PATH: the run adds no rewrite and goes on", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		inherited := []gitPair{{"include.path", route}}
		child := run(t, world, append(parentWith(world, inherited), "PATH="+pathWithoutGit(t)), githubName, "GHNAME")
		requireGitPairs(t, child, slices.Concat(inherited, githubPairs(gitProxyOf(t, child)))...)
		requireGetURL(t, world.repo, child, "https://github.com/acme-org/proofs", gitCacheURL+"acme-org/proofs")
	})
}

func TestTheRunsGitHubRewritesFollowTheRouteItsBindingAndItsBundle(t *testing.T) {
	// Not parallel: useSystemTrustFiles sets a package variable.

	root := proxyTestRoot(t, "test proxy root of the GitHub rewrites")
	rootFile := writeLoginFile(t, "root.pem", root)
	route := []gitPair{{"include.path", gitCacheRoute(t)}}
	cacheGit, githubGit := gitAnswering(t, gitCacheURL), gitAnswering(t, "https://github.com/")
	githubSlot := map[string]string{"value": testAirlockPlaceholder}
	trustWords := map[bool]string{true: "under the trust the command has", false: "under the trust bundle the run writes"}
	prepare := func(t *testing.T, inStore bool, hosts []string, slots map[string]string, parent ...string) ([]string, *AirlockRelease, string) {
		t.Helper()
		system := proxyTestRoot(t, "test system root")
		if inStore {
			system = root
		}
		useSystemTrustFiles(t, writeLoginFile(t, "ca-certificates.crt", system))
		runtime := t.TempDir()
		isolation := []string{"XDG_RUNTIME_DIR=" + runtime, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}
		release := testRelease("HELD", hosts, slots)
		release.CACertificate = root
		return slices.Concat(isolation, proxyStoreSettings(t, rootFile), parent), release, runtime
	}
	requireRefusal := func(t *testing.T, err error, want string) {
		t.Helper()
		var refused *releaseRefusal
		if !errors.As(err, &refused) || err.Error() != want {
			t.Errorf("the run answered %v, want the refusal %q", err, want)
		}
	}
	githubPairs := func(proxy string) []gitPair {
		return slices.Concat(proxyPairs("github.com", proxy), helperPairs("github.com"))
	}
	prepared := func(t *testing.T, environ []string, released releasedEnv, release *AirlockRelease, inStore bool) []string {
		t.Helper()
		files, err := prepareProxyTrustForCommand(environ, released, release, "grant-one", nil, io.Discard)
		if err != nil || (files.bundle != "") == inStore {
			t.Fatalf("prepareProxyTrustForCommand: files %+v, error %v; want no error, and a bundle only where the system store lacks the release's root", files, err)
		}
		child, err := buildChildEnv(environ, released, release, files)
		if err != nil {
			t.Fatalf("buildChildEnv: %v", err)
		}
		return child
	}

	for _, routed := range []bool{true, false} {
		var inherited []gitPair
		routeWords := "with no route"
		if routed {
			inherited, routeWords = route, "with the cache's route"
		}
		for _, row := range []struct {
			name     string
			hosts    []string
			slots    map[string]string
			inStore  bool
			own      func(proxy string) []gitPair
			rewrites bool
		}{
			{"a GitHub name", []string{"github.com"}, githubSlot, true, githubPairs, true},
			{"a GitHub name", []string{"github.com"}, githubSlot, false, githubPairs, true},
			{"a name bound to github.com that is no GitHub name", []string{"github.com"}, nil, true, func(proxy string) []gitPair { return proxyPairs("github.com", proxy) }, true},
			{"a name bound to api.github.com alone", []string{"api.github.com"}, nil, true, func(proxy string) []gitPair { return proxyPairs("api.github.com", proxy) }, false},
			{"a name of another host", []string{"s.example.test"}, nil, true, func(proxy string) []gitPair { return proxyPairs("s.example.test", proxy) }, false},
			{"a name of another host", []string{"s.example.test"}, nil, false, func(proxy string) []gitPair { return proxyPairs("s.example.test", proxy) }, true},
		} {
			t.Run(row.name+", "+trustWords[row.inStore]+", "+routeWords, func(t *testing.T) {
				var parent []string
				if routed {
					parent = pairEntries("1", inherited)
				}
				environ, release, _ := prepare(t, row.inStore, row.hosts, row.slots, parent...)
				child := prepared(t, environ, releasedOf(t, environ, nil, release), release, row.inStore)
				want, base := slices.Concat(inherited, row.own(proxyOf(t, child))), "https://github.com/"
				switch {
				case routed && row.rewrites:
					want = append(want, githubSelfMaps()...)
				case routed:
					base = gitCacheURL
				}
				requireGitPairs(t, child, want...)
				for _, repo := range routedRepos {
					requireGetURL(t, t.TempDir(), child, "https://github.com/"+repo, base+repo)
				}
			})
		}
	}
	for _, inStore := range []bool{true, false} {
		for _, count := range []int{2147483645, 2147483584, 2147483583} {
			t.Run(fmt.Sprintf("GIT_CONFIG_COUNT=%d for a name of another host, where git answers the cache's address, %s", count, trustWords[inStore]), func(t *testing.T) {
				environ, release, runtime := prepare(t, inStore, []string{"s.example.test"}, nil, "GIT_CONFIG_COUNT="+strconv.Itoa(count), "PATH="+cacheGit)
				released := releasedOf(t, environ, nil, release)
				pairs := 2
				if !inStore {
					pairs = 64
				}
				if count+pairs > math.MaxInt32 {
					_, err := prepareProxyTrustForCommand(environ, released, release, "grant-one", nil, io.Discard)
					requireRefusal(t, err, fmt.Sprintf("the inherited GIT_CONFIG_COUNT of %d leaves no room for the 64 pairs the run writes for git, which reads at most 2147483647", count))
					requireNothingInTheAirlockRoot(t, runtime)
					return
				}
				child := prepared(t, environ, released, release, inStore)
				requireChildValue(t, child, "GIT_CONFIG_COUNT", strconv.Itoa(count+pairs))
				requireChildValue(t, child, "GIT_CONFIG_KEY_"+strconv.Itoa(count), "http.https://s.example.test/.proxy")
				if !inStore {
					requireChildValue(t, child, "GIT_CONFIG_KEY_2147483646", "url.https://github.com/z.insteadOf")
				}
			})
		}
	}
	t.Run("the control: GIT_CONFIG_COUNT=2147483645 for a name of another host, where git answers GitHub's own address, under the trust bundle the run writes", func(t *testing.T) {
		environ, release, _ := prepare(t, false, []string{"s.example.test"}, nil, "GIT_CONFIG_COUNT=2147483645", "PATH="+githubGit)
		child := prepared(t, environ, releasedOf(t, environ, nil, release), release, false)
		requireChildValue(t, child, "GIT_CONFIG_COUNT", "2147483647")
		requireChildValue(t, child, "GIT_CONFIG_KEY_2147483646", "http.https://s.example.test/.proxyAuthMethod")
	})
	for _, inStore := range []bool{true, false} {
		t.Run("HELD=GIT_CONFIG_KEY_2 for a name of another host, where git answers the cache's address, "+trustWords[inStore], func(t *testing.T) {
			environ, release, runtime := prepare(t, inStore, []string{"s.example.test"}, nil, "PATH="+cacheGit)
			released, err := releasedVariables(environ, []nameArg{{Name: "HELD", Variable: "GIT_CONFIG_KEY_2", hasVariable: true}}, nil, release)
			if err != nil {
				t.Fatalf("releasedVariables: %v", err)
			}
			if !inStore {
				_, err := prepareProxyTrustForCommand(environ, released, release, "grant-one", nil, io.Discard)
				requireRefusal(t, err, "HELD would go in the variable GIT_CONFIG_KEY_2, which the run sets itself for git when it writes the trust bundle")
				requireNothingInTheAirlockRoot(t, runtime)
				return
			}
			child := prepared(t, environ, released, release, inStore)
			requireChildValue(t, child, "GIT_CONFIG_KEY_2", testAirlockPlaceholder)
			requireChildValue(t, child, "GIT_CONFIG_COUNT", "2")
		})
	}
	t.Run("the control: HELD=GIT_CONFIG_KEY_2 for a name of another host, where git answers GitHub's own address, under the trust bundle the run writes", func(t *testing.T) {
		environ, release, _ := prepare(t, false, []string{"s.example.test"}, nil, "PATH="+githubGit)
		released, err := releasedVariables(environ, []nameArg{{Name: "HELD", Variable: "GIT_CONFIG_KEY_2", hasVariable: true}}, nil, release)
		if err != nil {
			t.Fatalf("releasedVariables: %v", err)
		}
		child := prepared(t, environ, released, release, false)
		requireChildValue(t, child, "GIT_CONFIG_KEY_2", testAirlockPlaceholder)
		requireChildValue(t, child, "GIT_CONFIG_COUNT", "2")
	})
	for _, row := range []struct {
		name, git     string
		refused, free int
	}{
		{"where git answers the cache's address", cacheGit, 65, 66},
		{"the control: where git answers GitHub's own address", githubGit, 3, 4},
	} {
		t.Run(fmt.Sprintf("%s, HELD=GIT_CONFIG_KEY_%d for a GitHub name is refused before the trust is read, and HELD=GIT_CONFIG_KEY_%d is not", row.name, row.refused, row.free), func(t *testing.T) {
			environ, release, _ := prepare(t, true, []string{"github.com"}, githubSlot, "PATH="+row.git)
			held := func(index int) error {
				_, err := releasedVariables(environ, []nameArg{{Name: "HELD", Variable: "GIT_CONFIG_KEY_" + strconv.Itoa(index), hasVariable: true}}, nil, release)
				return err
			}
			requireRefusal(t, held(row.refused), fmt.Sprintf("HELD would go in the variable GIT_CONFIG_KEY_%d, which the run sets itself for git", row.refused))
			if err := held(row.free); err != nil {
				t.Errorf("releasedVariables for HELD=GIT_CONFIG_KEY_%d: %v, want no refusal, since the run's pairs end at index %d", row.free, err, row.refused)
			}
		})
	}
}
