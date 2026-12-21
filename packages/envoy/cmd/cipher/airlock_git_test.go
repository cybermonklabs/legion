// packages/envoy/cmd/cipher/airlock_git_test.go
//
// git under an airlock run: after the GIT_CONFIG_COUNT pairs its command inherits, the run appends
// two pairs for each host the release binds, which send git's calls to that host through the run's
// proxy with the proxy's credential on the first CONNECT, and, for the run's one GitHub name, two
// credential pairs for each of its hosts, which empty git's list of helpers and then answer the
// name's placeholder, which the run writes in CIPHER_GIT_PLACEHOLDER for its helper to print. Each
// row runs the built agent-secrets against the stand-in Cipher of airlock_run_test.go, reads the
// command's environment from `env`, and runs real git under it, held to the row's own
// configuration (gitWorld): no system file, a global file and a HOME of the row's own, and no
// terminal prompt. No row reaches the network: each CONNECT git makes lands on a stand-in proxy of
// the row's (gitStandInProxy). Nothing here holds a credential: a placeholder stands for one, and
// the other tokens are made up.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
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
)

// The tokens the rows' competing helpers answer, each a value of the test's own in the shape of a
// GitHub installation token, so a stand-in that records one tells which helper git took.
const (
	otherGitHubToken      = "ghs_FAKE-other"
	parametersGitHubToken = "ghs_FAKE-parameters"
)

// githubCredentialRequest is what `git credential fill` reads for https://github.com.
const githubCredentialRequest = "protocol=https\nhost=github.com\n\n"

// gitPair is one GIT_CONFIG_KEY_<n> and GIT_CONFIG_VALUE_<n> of an environment.
type gitPair struct{ key, value string }

// gitHelper is the run's credential helper: a shell function that answers git's get with the
// username x-access-token and, as the password, what CIPHER_GIT_PLACEHOLDER holds, which printf
// writes as data. Its own text holds no placeholder.
const gitHelper = `!f() { test "$1" = get && printf 'username=x-access-token\npassword=%s\n' "$CIPHER_GIT_PLACEHOLDER"; }; f`

// requireGitPlaceholder fails t unless the command's CIPHER_GIT_PLACEHOLDER, which the run's
// helper prints, holds want once.
func requireGitPlaceholder(t *testing.T, child []string, want string) {
	t.Helper()
	requireChildValue(t, child, "CIPHER_GIT_PLACEHOLDER", want)
}

// proxyPairs are the two pairs that send git's https calls to host through proxy, with Basic
// credentials on the first CONNECT rather than after a 407.
func proxyPairs(host, proxy string) []gitPair {
	return []gitPair{{"http.https://" + host + "/.proxy", proxy}, {"http.https://" + host + "/.proxyAuthMethod", "basic"}}
}

// helperPairs are the two pairs that empty git's list of helpers for host and then answer, there,
// the placeholder the run wrote in CIPHER_GIT_PLACEHOLDER.
func helperPairs(host string) []gitPair {
	key := "credential.https://" + host + ".helper"
	return []gitPair{{key, ""}, {key, gitHelper}}
}

// inheritedPairs are n whole pairs of a parent's, from index 0, of a section no row reads.
func inheritedPairs(n int) []gitPair {
	pairs := make([]gitPair, n)
	for i := range pairs {
		pairs[i] = gitPair{"inherited.pair" + strconv.Itoa(i), "inherited value " + strconv.Itoa(i)}
	}
	return pairs
}

// pairEntries are a parent's entries for pairs, from index 0, after GIT_CONFIG_COUNT=count.
func pairEntries(count string, pairs []gitPair) []string {
	entries := []string{"GIT_CONFIG_COUNT=" + count}
	for i, pair := range pairs {
		index := strconv.Itoa(i)
		entries = append(entries, "GIT_CONFIG_KEY_"+index+"="+pair.key, "GIT_CONFIG_VALUE_"+index+"="+pair.value)
	}
	return entries
}

// isGitPairEntry reports whether entry is GIT_CONFIG_COUNT or one of the pairs it counts.
func isGitPairEntry(entry string) bool {
	key, _, _ := strings.Cut(entry, "=")
	return key == "GIT_CONFIG_COUNT" || strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_")
}

// gitPairEntries is each entry of environ that isGitPairEntry, sorted.
func gitPairEntries(environ []string) []string {
	return slices.Sorted(slices.Values(slices.DeleteFunc(slices.Clone(environ), func(entry string) bool { return !isGitPairEntry(entry) })))
}

// withGitPairs is environ with its pairs, GIT_CONFIG_COUNT among them, replaced by pairs: a
// command's environment with the run's pairs taken out, for a control.
func withGitPairs(environ []string, pairs ...gitPair) []string {
	return append(slices.DeleteFunc(slices.Clone(environ), isGitPairEntry), pairEntries(strconv.Itoa(len(pairs)), pairs)...)
}

// requireGitPairs fails t unless the command's GIT_CONFIG_COUNT is the number of want, each of its
// pairs below that count is the one of want at its index, held once, and it holds no pair at or past
// the count.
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

// proxyOf is the command's one HTTPS_PROXY, failing t at once where it has none.
func proxyOf(t *testing.T, child []string) string {
	t.Helper()
	values := childValues(child, "HTTPS_PROXY")
	if len(values) != 1 || values[0] == "" {
		t.Fatalf("the command's HTTPS_PROXY: %s; want one proxy", shownValues(values))
	}
	return values[0]
}

// gitWorld is where a git row runs: a temporary repository outside the row's HOME, which the run
// starts its command in, the file the row's GIT_CONFIG_GLOBAL names, and that HOME, each the row's
// own, with what the file and the repository's .git/config held before the run.
type gitWorld struct {
	repo, global, home         string
	globalBefore, configBefore []byte
}

// newGitWorld makes a gitWorld whose global file holds settings, each written by git itself
// (`git config --file --add`), so git reads back each value as given; an empty file for none.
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

// isolation is what holds git to w's configuration alone, as docs/testing/bun-tests.md ("A suite that runs
// jj or git") gives a suite: no system file, w's global file, no terminal prompt and w's HOME.
func (w *gitWorld) isolation() []string {
	return []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + w.global, "GIT_TERMINAL_PROMPT=0", "HOME=" + w.home}
}

// parent is the parent environment of a run in w (runIsolated): w's isolation, then more.
func (w *gitWorld) parent(more ...string) []string {
	return append(w.isolation(), more...)
}

// environ is the whole environment of a git the row runs outside any command of the run: the test
// process's PATH, w's isolation, then more.
func (w *gitWorld) environ(more ...string) []string {
	return slices.Concat([]string{"PATH=" + os.Getenv("PATH")}, w.isolation(), more)
}

// requireUnchanged fails t unless the run wrote no file for git: the global file and the
// repository's .git/config hold, byte for byte, what they held before it, and HOME holds nothing.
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

// fileBytes is the file at path, failing t where it cannot be read.
func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// runGit runs the real git with args in dir, under environ and nothing else, with stdin, and
// answers its stdout, its stderr and its exit status. A minute stops it: every call of a row's git
// stays on this machine.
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

// requireGit is runGit with no stdin, failing t at once unless git exits 0.
func requireGit(t *testing.T, dir string, environ []string, args ...string) string {
	t.Helper()
	stdout, stderr, exit := runGit(t, dir, environ, "", args...)
	if exit != 0 {
		t.Fatalf("git %q exited %d: %s", args, exit, stderr)
	}
	return stdout
}

// requireFilled fails t unless real git's `git credential fill` for https://github.com, run in dir
// under environ, answers the username x-access-token and the password want.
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

// filledCredential is the username and the password `git credential fill` printed on stdout.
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

// lsRemote runs `git ls-remote https://github.com/x/y` in dir under environ. It fails, since no
// stand-in proxy serves a repository: what a row reads is what the proxy recorded.
func lsRemote(t *testing.T, dir string, environ []string) {
	t.Helper()
	runGit(t, dir, environ, "", "ls-remote", "https://github.com/x/y")
}

// gitStandInProxy is a stand-in for the airlock's proxy, or for a proxy a git configuration names,
// on a loopback port of its own. It records each request it is sent to open a tunnel, as its method
// and target ("CONNECT github.com:443"), and whether it carried Proxy-Authorization. One that asks
// for the proxy's credential (newGitAskingStandInProxy) answers a CONNECT that carries none 407
// with Basic, as the airlock's proxy does, and reads the next request on the same connection. With
// no authority it refuses each tunnel, which is all a row of the proxy git takes needs; with one,
// it opens the tunnel, answers TLS with a certificate for github.com that the authority signed,
// answers each request that carries no credential 401, and records the username and password of
// each that does, which it answers 404.
type gitStandInProxy struct {
	listener      net.Listener
	leaf          *tls.Certificate
	askCredential bool
	done          sync.WaitGroup

	mu          sync.Mutex
	closed      bool
	conns       map[net.Conn]bool
	connects    []string
	connectAuth []bool
	credentials [][2]string
}

// newGitStandInProxy serves a gitStandInProxy for the rest of t, signing its github.com
// certificate with authority, nil for a proxy that refuses each tunnel.
func newGitStandInProxy(t *testing.T, authority *proxyrulestest.Authority) *gitStandInProxy {
	t.Helper()
	return startGitStandInProxy(t, authority, false)
}

// newGitAskingStandInProxy serves, for the rest of t, a gitStandInProxy that asks for the proxy's
// credential and refuses each tunnel.
func newGitAskingStandInProxy(t *testing.T) *gitStandInProxy {
	t.Helper()
	return startGitStandInProxy(t, nil, true)
}

// startGitStandInProxy serves a gitStandInProxy for the rest of t, as newGitStandInProxy says, one
// that asks for the proxy's credential where askCredential.
func startGitStandInProxy(t *testing.T, authority *proxyrulestest.Authority, askCredential bool) *gitStandInProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &gitStandInProxy{listener: listener, askCredential: askCredential, conns: map[net.Conn]bool{}}
	if authority != nil {
		if p.leaf, _, err = authority.Leaf([]string{"github.com"}); err != nil {
			listener.Close()
			t.Fatal(err)
		}
	}
	p.done.Add(1)
	go p.serve()
	t.Cleanup(p.close)
	return p
}

// url is the proxy's address as a proxy setting names it.
func (p *gitStandInProxy) url() string { return "http://" + p.listener.Addr().String() }

// serve takes each connection, until close, and answers it on a goroutine of its own (tunnel).
func (p *gitStandInProxy) serve() {
	defer p.done.Done()
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			conn.Close()
			return
		}
		p.conns[conn] = true
		p.done.Add(1)
		p.mu.Unlock()
		go func() {
			defer p.done.Done()
			p.tunnel(conn)
			p.mu.Lock()
			delete(p.conns, conn)
			p.mu.Unlock()
		}()
	}
}

// close stops the proxy: it takes no more connections, closes each it holds, and waits for every
// goroutine of its own to return.
func (p *gitStandInProxy) close() {
	p.mu.Lock()
	p.closed = true
	for conn := range p.conns {
		conn.Close()
	}
	p.mu.Unlock()
	p.listener.Close()
	p.done.Wait()
}

// tunnel answers one connection: its first request, recorded, opens a tunnel or is refused, after
// each CONNECT the proxy answered 407, and each request inside the tunnel is answered as
// gitStandInProxy says.
func (p *gitStandInProxy) tunnel(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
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
		_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	secure := tls.Server(bufferedConn{conn, reader}, &tls.Config{Certificates: []tls.Certificate{*p.leaf}})
	requests := bufio.NewReader(secure)
	for {
		request, err := http.ReadRequest(requests)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, request.Body)
		answer := "HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm=\"stand-in\"\r\nContent-Length: 0\r\n\r\n"
		if username, password, ok := request.BasicAuth(); ok {
			p.mu.Lock()
			p.credentials = append(p.credentials, [2]string{username, password})
			p.mu.Unlock()
			answer = "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"
		}
		if _, err := io.WriteString(secure, answer); err != nil {
			return
		}
	}
}

// bufferedConn is a connection read through the reader that read its first request, so a byte the
// client sent after that request is not lost to the TLS server that reads on.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

// takeConnects is every tunnel the proxy was asked for since the last take, in order.
func (p *gitStandInProxy) takeConnects() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	connects := p.connects
	p.connects = nil
	return connects
}

// takeConnectAuth is, for every tunnel the proxy was asked for since the last take, in order,
// whether its request carried Proxy-Authorization.
func (p *gitStandInProxy) takeConnectAuth() []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	carried := p.connectAuth
	p.connectAuth = nil
	return carried
}

// takeCredentials is the username and password of every request that carried them since the last
// take, in order.
func (p *gitStandInProxy) takeCredentials() [][2]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	credentials := p.credentials
	p.credentials = nil
	return credentials
}

// requireConnects fails t unless p was asked for at least one tunnel since the last take, each of
// them CONNECT github.com:443, where want, and for none where not.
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

// requireCredentials fails t unless git sent p credentials since the last take, each of them the
// username x-access-token and the password want.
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

// helperRunsFile is an empty file of t's own that a counting helper (countingHelper) appends a line
// to each time git runs it.
func helperRunsFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "helper-runs")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// countingHelper is a helper that appends a line to runs each time git runs it and answers git's
// get with x-access-token and token, as a Legion pod's own helper answers with its token
// (packages/daemon/internal/workspace/config.go, GitHubCredentialHelper).
func countingHelper(runs, token string) string {
	return "!f() { echo ran >>'" + runs + "'; test \"$1\" = get && printf 'username=x-access-token\\npassword=%s\\n' '" + token + "'; }; f"
}

// requireHelperRuns fails t unless git ran the counting helper of runs, where want, or never ran
// it, where not.
func requireHelperRuns(t *testing.T, runs string, want bool) {
	t.Helper()
	if ran := len(fileBytes(t, runs)) > 0; ran != want {
		t.Errorf("git ran the competing helper: %v, want %v", ran, want)
	}
}

// twoGitHubNamesLine is the refusal of first and second, two GitHub names of one run.
func twoGitHubNamesLine(first, second string) string {
	return "agent-secrets: " + first + " and " + second + " are two GitHub names, each bound to github.com with one placeholder, and git under one run takes one GitHub credential; nothing was run\n"
}

// gitPlaceholderLine is the refusal of name, a GitHub name whose placeholder holds what.
func gitPlaceholderLine(name, what string) string {
	return "agent-secrets: " + name + " is a GitHub name whose placeholder holds " + what + ", which git's credential protocol cannot carry; nothing was run\n"
}

// gitCountLine is the refusal of a run whose inherited GIT_CONFIG_COUNT, count, leaves no room
// below git's bound for the run's pairs.
func gitCountLine(count, pairs int) string {
	return fmt.Sprintf("agent-secrets: the inherited GIT_CONFIG_COUNT of %d leaves no room for the %d pairs the run writes for git, which reads at most 2147483647; nothing was run\n", count, pairs)
}

// TestGitTakesTheRunsProxyOverAConfiguredOne: the run's pair for github.com comes after every
// configuration file, so git sends its call to github.com through the run's proxy although the
// GIT_CONFIG_GLOBAL file names another for that URL. The first stand-in proxy is the run's; the
// file names the second. The control runs the same git with the run's pairs taken out, and its
// CONNECT reaches the second, so the row can see a git that ignores the run's proxy. The run
// appends its pairs after the inherited one, which keeps its index and its value: git reads the
// inherited helper, then the run's empty helper, then the run's own.
func TestGitTakesTheRunsProxyOverAConfiguredOne(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	first, second := newGitStandInProxy(t, nil), newGitStandInProxy(t, nil)
	world := newGitWorld(t, gitPair{"http.https://github.com/.proxy", second.url()})
	// A helper of a pod's form, never run: each call of these rows ends at its CONNECT.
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

// TestGitSendsTheProxyCredentialOnTheFirstConnect: the run's auth-method pair makes git send the
// proxy's credential, the userinfo of the command's HTTPS_PROXY, on its first CONNECT. The stand-in
// proxy answers a CONNECT that carries no Proxy-Authorization 407 with Basic, as the airlock's
// proxy does, and refuses every tunnel. The control runs the same git with the auth-method pair
// taken out: git's default, anyauth, sends the CONNECT first without the header, takes the 407,
// and sends it again with it, so each connection would cost the proxy one refused tunnel.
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
		withoutMethod := slices.Concat(proxyPairs("github.com", proxyOf(t, child))[:1], helperPairs("github.com"))
		lsRemote(t, world.repo, withGitPairs(child, withoutMethod...))
		if got := proxy.takeConnectAuth(); len(got) < 2 || got[0] || !slices.Contains(got[1:], true) {
			t.Errorf("the CONNECTs carried Proxy-Authorization: %v, want the first without it and a later one with it", got)
		}
	})
}

// TestGitPairsForEachBoundHost: the pairs themselves, read from the command's environment. The run
// writes two proxy pairs for each host the release binds, its proxy and the proxy's auth method,
// read in lower case, once, in sorted order, from the index the inherited GIT_CONFIG_COUNT gives as
// git reads it; then, for its GitHub name, an empty helper and the name's helper for each of that
// name's hosts, in sorted order; and then the count of every pair. The GitHub name's placeholder is
// in CIPHER_GIT_PLACEHOLDER, which the helper prints. The inherited pairs stay as they were, no
// file is written (the global file, the repository's .git/config and HOME are as they were), and
// under a count git refuses no pair is written at all. A count that leaves no room for the run's
// pairs, a GitHub placeholder that git's credential protocol cannot carry, and nothing else, stops
// the run before any file is written. git itself reads the pairs: it matches a wildcard host one
// label deep, a longer URL of a configuration file still wins under its path, and git credential
// fill answers the GitHub name's own placeholder, not the proxy's password, whose name is another.
func TestGitPairsForEachBoundHost(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	// The table's grant: a GitHub name, and a name of a host and a wildcard host. Each entry is
	// AIRLOCK_DEMO_TOKEN's, whose value is its one slot's placeholder, with a placeholder of its own.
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
	// run is the command's environment of a run of words in world, under parent, against a release
	// of served, after which the run has written no file for git.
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
			requireGitPairs(t, child, slices.Concat(inherited, tablePairs(proxyOf(t, child)))...)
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
			requireGitPairs(t, child, slices.Concat(proxyPairs("github.com", proxyOf(t, child)), helperPairs("github.com"))...)
			requireGitPlaceholder(t, child, capturePlaceholder(1))
			requireFilled(t, world.repo, child, capturePlaceholder(1))
		})
	}
	t.Run("the proxy's password is one name's placeholder and the helper's the GitHub name's", func(t *testing.T) {
		t.Parallel()
		world := newGitWorld(t)
		// The capture's proxy_password is its one placeholder, AAA_TOKEN's here, as the broker
		// takes the first name in sorted order.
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
		proxy := proxyOf(t, child)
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
		proxy := proxyOf(t, child)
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
		proxy := proxyOf(t, child)
		for _, row := range []struct{ url, want, what string }{
			{"https://storage.googleapis.com/", proxy, "the run's proxy"},
			{"https://one.two.googleapis.com/", "", "nothing"},
			{"https://github.com/x/y", fileProxy, "the file's proxy"},
			{"https://github.com/z/y", proxy, "the run's proxy"},
		} {
			// The run's proxy holds its placeholder as a password, so a failure prints a length.
			if stdout, _, _ := runGit(t, world.repo, child, "", "config", "--get-urlmatch", "http.proxy", row.url); strings.TrimSuffix(stdout, "\n") != row.want {
				t.Errorf("git config --get-urlmatch http.proxy %s printed %d bytes, want %s", row.url, len(strings.TrimSuffix(stdout, "\n")), row.what)
			}
		}
	})
}

// brokenPlaceholder is a placeholder of the broker's form that holds char among its 32 characters.
func brokenPlaceholder(char string) string {
	return placeholder.Prefix + "BrOkEn" + char + strings.Repeat("x", 25)
}

// TestGitSendsTheRunsPlaceholderOverAnInheritedHelper: git under the run sends the run's
// placeholder to the proxy whatever helper the command inherits, since the run's empty helper
// empties the list of helpers before it and its own helper answers. The stand-in proxy is the run's;
// it answers the tunnel with a certificate for github.com that the release's root signed, which git
// trusts through the run's bundle (GIT_SSL_CAINFO), answers git's first request 401 and records the
// credential of the next. The competing helper answers another token and counts its runs: git never
// runs it. The control runs the same git with the run's credential pairs taken out, and the
// stand-in records the other token. The competing helper is an inherited pair, then the global
// file's; a longer URL of the file sends the call to a second stand-in, which still gets the run's
// placeholder; and an inherited GIT_CONFIG_PARAMETERS, which git reads after every pair, is left
// as it was and wins.
func TestGitSendsTheRunsPlaceholderOverAnInheritedHelper(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	authority, err := proxyrulestest.NewAuthority("stand-in proxy of git's credential rows")
	if err != nil {
		t.Fatal(err)
	}
	runPlaceholder := capturePlaceholder(1)
	// run is the command's environment of a run of GHNAME, a GitHub name, in world under parent,
	// whose release names proxy as its proxy and the authority's root as its own.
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

		// The control: the inherited pair and the run's proxy pairs, without the run's helpers.
		lsRemote(t, world.repo, withGitPairs(child, slices.Concat(inherited[:1], proxyPairs("github.com", proxyOf(t, child)))...))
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

		// The control: the run's proxy pairs, without the run's helpers.
		lsRemote(t, world.repo, withGitPairs(child, proxyPairs("github.com", proxyOf(t, child))...))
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

// TestAGitHubNameIsFoundByItsHosts: the release names no kind, so a GitHub name is found by its
// hosts and its value alone: a name whose entry binds github.com and whose value is its one slot's
// placeholder gets the credential pairs and CIPHER_GIT_PLACEHOLDER whatever its kind is called
// (githubxwrite, as the broker serves a GitHub profile), and git credential fill answers its
// placeholder. A name bound to api.github.com alone, and a github-app name bound to github.com,
// whose value is an installations document and no password, get the proxy pair, no credential
// pair and no CIPHER_GIT_PLACEHOLDER.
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
		requireGitPairs(t, child, slices.Concat(proxyPairs("github.com", proxyOf(t, child)), helperPairs("github.com"))...)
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
			requireGitPairs(t, child, proxyPairs(row.host, proxyOf(t, child))...)
			requireNoChildKey(t, child, "CIPHER_GIT_PLACEHOLDER")
		})
	}
}

// TestTwoGitHubNamesInOneRunAreRefused: git under one run takes one credential for github.com, so
// two GitHub names exit 2 after the release, before any file is written, the line naming both, and
// no command starts. Each entry names no variables and holds a placeholder of its own, so no other
// rule stops them.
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

// TestGitSendsAPlaceholderOfAnyPrefix: a kind's placeholder_prefix goes in front of the drawn
// characters unchecked (placeholder.Mint), so the helper prints its placeholder as data, from
// CIPHER_GIT_PLACEHOLDER: a prefix holding a quote, a dollar and a semicolon reaches git as it is,
// and git credential fill answers that exact placeholder as the password.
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
	requireGitPairs(t, child, slices.Concat(proxyPairs("github.com", proxyOf(t, child)), helperPairs("github.com"))...)
	requireGitPlaceholder(t, child, odd)
	requireFilled(t, world.repo, child, odd)
}

// TestGitsTraceHoldsNoPlaceholder: git starts a `!` helper as a shell command line, which its
// traces print whole, and lists each helper among its configuration. So the run's helper holds no
// placeholder in its own text: it prints the GitHub name's placeholder from a variable the run
// writes. Under the command's environment, `git credential fill` for https://github.com, traced
// by GIT_TRACE on standard error and by GIT_TRACE2 to a file, answers x-access-token and the
// placeholder, and neither trace nor `git config --get-all credential.https://github.com.helper`
// holds it; each trace shows that git started the helper, so a trace that printed nothing does
// not pass. `git config --list` is not read: the run's proxy pairs hold the command's HTTPS_PROXY,
// whose password is a placeholder of the grant, as `env` prints it.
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

// TestANestedRunSendsItsOwnPlaceholder: a run's command can run agent-secrets again as the same
// session, and that inner run inherits the outer run's pairs for git and the variable the outer
// run's helper prints. An inner run with a GitHub name of its own writes its own placeholder
// there, so git under it sends the inner grant's placeholder and never the outer one. An inner run
// with no GitHub name keeps the variable as the outer run wrote it, and git under it sends the
// outer placeholder. Every run asks one stand-in Cipher, as an inner run asks its session's broker
// (sessionIdentityVars), and names one stand-in proxy, which opens each tunnel as
// TestGitSendsTheRunsPlaceholderOverAnInheritedHelper's does and records the credential git sends.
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
	// release makes the stand-in answer each release with served, through proxy.
	release := func(t *testing.T, served map[string]releaseEntry) {
		t.Helper()
		s.answerReleaseThrough(t, "release-mixed.json", served, proxy.url(), string(authority.CertificatePEM()))
	}
	outerPlaceholder := capturePlaceholder(1)
	release(t, map[string]releaseEntry{"GHOUTER": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{"github.com"}}})
	outer := s.requireChildIn(t, binary, keyDir, world.repo, world.parent(), "GHOUTER")

	// The rows share the stand-in's release and the proxy's record, so they run one after the other.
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
