package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	ossignal "os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheRelayTakesItsProxyAndRootsFromGhsEnvironment(t *testing.T) {
	t.Parallel()
	for _, debug := range []string{"", "x509sslcertoverrideplatform=1", "x509sslcertoverrideplatform=0,x509sslcertoverrideplatform=1", "x509sslcertoverrideplatform=0#n"} {
		t.Run("the caller's roots cannot expose the token with GODEBUG="+debug, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			delete(env, testGhChildEnv)
			env["GODEBUG"] = debug
			env["SSL_CERT_FILE"], env["SSL_CERT_DIR"] = proxy.caFile, filepath.Dir(proxy.caFile)
			run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
			if run.code == 0 {
				t.Fatal("the relay trusted the caller's CA")
			}
			if requests := proxy.relayTake(); len(requests) != 0 {
				t.Fatal("the caller's capture proxy saw the token")
			}
			if len(proxy.takeConnects()) == 0 {
				t.Fatal("the relay did not attempt the child's configured proxy")
			}
			ghRelayRequireSocket(t, env)
		})
	}
	t.Run("a directory token that is not a placeholder bypasses the airlock", func(t *testing.T) {
		t.Parallel()
		_, routed := gitCredentialBundle(t)
		proxy := startCaptureProxy(t)
		airlock, err := url.Parse(proxy.url)
		if err != nil {
			t.Fatal(err)
		}
		airlock.User = url.UserPassword(cipheraddr.AirlockProxyUser, "fixture-password")
		child := ghChildEnviron([]string{"HTTPS_PROXY=" + airlock.String(), "https_proxy=" + airlock.String(),
			"SSL_CERT_FILE=" + proxy.caFile, "SSL_CERT_DIR=" + filepath.Dir(proxy.caFile)}, map[string]string{"GH_CONFIG_DIR": routed})
		transport, err := ghRelayTransport(child)
		if err != nil {
			t.Fatal(err)
		}
		defer transport.CloseIdleConnections()
		request, err := http.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
		if err != nil {
			t.Fatal(err)
		}
		if proxy, err := transport.Proxy(request); err != nil || proxy != nil {
			t.Fatalf("a real directory token kept the airlock: proxy=%v, err=%v", proxy, err)
		}
		data, err := os.ReadFile(proxy.caFile)
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(data)
		if block == nil {
			t.Fatal("fixture CA holds no certificate")
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := certificate.Verify(x509.VerifyOptions{Roots: transport.TLSClientConfig.RootCAs}); err == nil {
			t.Fatal("a real directory token kept the airlock's CA")
		}
	})
	t.Run("a routed placeholder keeps the airlock and its bundle", func(t *testing.T) {
		t.Parallel()
		env, proxy := ghRelayRig(t)
		ghRelayRewriteToken(t, env["GH_CONFIG_DIR"], airlockPlaceholder)
		airlock, err := url.Parse(proxy.url)
		if err != nil {
			t.Fatal(err)
		}
		airlock.User = url.UserPassword(cipheraddr.AirlockProxyUser, "fixture-password")
		env["HTTPS_PROXY"], env["https_proxy"] = airlock.String(), airlock.String()
		env["SSL_CERT_FILE"] = proxy.caFile
		delete(env, testGhChildEnv)
		proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayOK())
		run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
		if run.code != 0 {
			t.Fatalf("placeholder read failed: exit %d: %s", run.code, run.stderr)
		}
		requests := proxy.relayTake()
		if len(requests) != 1 || requests[0].auth != "token "+airlockPlaceholder {
			t.Fatal("the airlock did not receive the routed placeholder")
		}
		ghRelayRequireSocket(t, env)
	})
}

// This server is an upstream transport peer, not a GitHub API fixture. Its response can wait on
// the connection's context, so a missing client cancellation cannot pass as a timeout.
func ghRelayUpstream(t *testing.T, handler http.HandlerFunc) (*httptest.Server, string) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	return server, ghRelayStartTLS(t, server)
}

// ghRelayStartTLS starts server over TLS on the per-test loopback address, and answers the path
// of a file that holds its certificate, the roots ghRelayPeer's child trusts.
func ghRelayStartTLS(t *testing.T, server *httptest.Server) string {
	t.Helper()
	_ = server.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := filepath.Join(t.TempDir(), "roots.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return roots
}

func ghRelayPeer(t *testing.T, roots string) (*ghRelays, string) {
	t.Helper()
	_, routed := gitCredentialBundle(t)
	relays := ghCallForTest(t, nil).relays
	// These are the filtered child's names; no process-environment root or proxy is read.
	environ, err := relays.child([]string{"GH_CONFIG_DIR=" + routed, "SSL_CERT_FILE=" + roots}, ghKindRun)
	if err != nil {
		t.Fatal(err)
	}
	// httptest's certificate names example.com, while this peer listens on the per-test
	// loopback address that keeps unrelated tests' clients away.
	relays.children[0].transport.TLSClientConfig.ServerName = "example.com"
	return relays, envValue(environ, "GH_CONFIG_DIR")
}

func ghRelaySocket(t *testing.T, config string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(config, ghconfig.ConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Socket string `yaml:"http_unix_socket"`
	}
	if err := yaml.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Socket == "" {
		t.Fatal("relay configuration names no socket")
	}
	return settings.Socket
}

func TestAGoneGhCancelsItsUpstreamRequest(t *testing.T) {
	t.Parallel()
	started, canceled := make(chan struct{}), make(chan struct{})
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		close(started)
		<-request.Context().Done()
		close(canceled)
	})
	_, config := ghRelayPeer(t, roots)
	conn, err := net.Dial("unix", ghRelaySocket(t, config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	request, err := http.NewRequest(http.MethodGet, upstream.URL+"/pending", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := request.Write(conn); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the upstream to receive gh's request", started)
	_ = conn.Close()
	testwait.Receive(t, "gh's closed connection to cancel the upstream", canceled)
}

func TestTheRelayClosesActiveRequestsWhenTheCallEnds(t *testing.T) {
	t.Parallel()
	started, canceled := make(chan struct{}), make(chan struct{})
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		close(started)
		<-request.Context().Done()
		close(canceled)
	})
	relays, config := ghRelayPeer(t, roots)
	conn, err := net.Dial("unix", ghRelaySocket(t, config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	request, err := http.NewRequest(http.MethodGet, upstream.URL+"/pending", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := request.Write(conn); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the upstream to receive gh's request", started)
	relays.close()
	testwait.Receive(t, "the call's end to cancel the upstream", canceled)
}

// The relay of the guard's visibility read serves from the moment runGh makes it
// (ghVisibilityReadChild), and runGh then records the read on the call (guardReads), which sets
// the call's kind, while every request a relay observes reads that kind (countRequest). The
// request here is sent from a goroutine started before guardReads runs, so nothing but the
// record's own lock orders the relay's read of the kind against guardReads' write of it: under
// -race, a write outside that lock fails this test, as it failed the built `legion gh` of the
// gh-relay tests with exit 66.
func TestARequestTheRelayObservesWhileTheReadIsRecordedIsNoDataRace(t *testing.T) {
	t.Parallel()
	_, routed := gitCredentialBundle(t)
	call := ghCallForTest(t, nil)
	// As runGh sets it for the guard's visibility read, before any relay serves.
	call.kind = ghKindGuardRead
	// The proxy refuses, so the relay observes the request's attempt and aborts it unanswered.
	environ, err := call.relays.child([]string{"GH_CONFIG_DIR=" + routed, "HTTPS_PROXY=http://" + testport.Refused(t)}, ghKindGuardRead)
	if err != nil {
		t.Fatal(err)
	}
	socket := ghRelaySocket(t, envValue(environ, "GH_CONFIG_DIR"))
	aborted := make(chan error, 1)
	go func() {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			aborted <- err
			return
		}
		defer conn.Close()
		request, err := http.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
		if err == nil {
			err = request.Write(conn)
		}
		if err == nil {
			_, err = io.ReadAll(conn)
		}
		aborted <- err
	}()
	call.guardReads(ghrepo.MustParse("acme/widgets"), environ)
	if err := testwait.Receive(t, "the relay to observe and abort the request", aborted); err != nil {
		t.Fatalf("the request through the relay: %v", err)
	}
	call.mu.Lock()
	counted := call.gh
	guardREST := call.guardREST
	call.mu.Unlock()
	// The proof that the relay observed the request at all, which the race needs: the call is the
	// read itself, so its own request is the call's, and not the guard's.
	if counted.REST != 1 || guardREST != 0 || counted.OtherHosts != 0 {
		t.Errorf("the relay counted rest=%d, guard_rest=%d, other_hosts=%d; want 1, 0 and 0", counted.REST, guardREST, counted.OtherHosts)
	}
}

func TestTheRelayUsesOnlyPrivateTmpWithASharedTmpdir(t *testing.T) {
	t.Parallel()
	for _, long := range []bool{false, true} {
		name := "short"
		if long {
			name = "long"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared := t.TempDir()
			env, proxy := ghRelayRig(t)
			env["TMPDIR"] = shared
			if long {
				env["TMPDIR"] = filepath.Join(shared, strings.Repeat("long-", 25))
				if err := os.Mkdir(env["TMPDIR"], 0o700); err != nil {
					t.Fatal(err)
				}
			}
			routed := env["GH_CONFIG_DIR"]
			proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayOK())
			run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
			if run.code != 0 {
				t.Fatalf("%s shared TMPDIR failed: exit %d: %s", name, run.code, run.stderr)
			}
			ghRelayRequireSocket(t, env)
			for _, observation := range ghRelaySeen(t, env) {
				parent := filepath.Dir(observation.ConfigDir)
				if filepath.Dir(parent) != "/tmp" || strings.HasPrefix(parent, shared+string(filepath.Separator)) {
					t.Errorf("relay directory %q is not directly under private /tmp", parent)
				}
				if observation.Socket != filepath.Join(observation.ConfigDir, "s") || len(observation.Socket) > 100 {
					t.Errorf("shared TMPDIR produced socket %q in config directory %q", observation.Socket, observation.ConfigDir)
				}
				if observation.HostsLink != filepath.Join(routed, ghconfig.HostsFile) || observation.TokenInRegular {
					t.Errorf("relay copied the token or linked the wrong hosts.yml: %+v", observation)
				}
				for _, path := range []string{parent, observation.Socket, filepath.Join(observation.ConfigDir, ghconfig.ConfigFile), filepath.Join(observation.ConfigDir, ghconfig.HostsFile)} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Errorf("relay path %q survived cleanup: %v", path, err)
					}
				}
			}
			entries, err := os.ReadDir(env["TMPDIR"])
			if err != nil || len(entries) != 0 {
				t.Errorf("relay used the shared TMPDIR: %v, %v", entries, err)
			}
			if _, err := ghconfig.DirToken(routed); err != nil {
				t.Errorf("cleanup changed the routed token: %v", err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRelayDirectoryIsRemovedWhenTheCallEnds(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		name := "success"
		if failed {
			name = "upstream failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			routed := env["GH_CONFIG_DIR"]
			reply := ghRelayOK()
			reply.Close = failed
			proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", reply)
			run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
			if (run.code != 0) != failed {
				t.Fatalf("exit %d, failed=%t: %s", run.code, failed, run.stderr)
			}
			ghRelayRequireSocket(t, env)
			for _, observation := range ghRelaySeen(t, env) {
				if _, err := os.Stat(filepath.Dir(observation.ConfigDir)); !os.IsNotExist(err) {
					t.Errorf("relay directory survived the call: %v", err)
				}
				if observation.Debug != "" {
					t.Error("gh still received GH_DEBUG")
				}
			}
			if _, err := ghconfig.DirToken(routed); err != nil {
				t.Errorf("cleanup changed the routed token: %v", err)
			}
		})
	}
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()
			if signal == syscall.SIGHUP && ossignal.Ignored(signal) {
				t.Log("signal probe: this test process inherited SIGHUP ignored")
				if os.Getenv("GITHUB_ACTIONS") != "" {
					t.Fatal("CI must start this test with SIGHUP at its default")
				}
				t.Skip("an ignored hangup is preserved; the existing nohup test covers that behavior")
			}
			env, _ := ghRelayRig(t)
			seen := filepath.Join(t.TempDir(), "relay-directory")
			pidFile := filepath.Join(t.TempDir(), "gh.pid")
			ghroutetest.KillRecordedHelper(t, pidFile, "86379")
			stub := filepath.Join(t.TempDir(), "real-gh")
			if err := execfile.Write(stub, []byte("#!/bin/sh\necho $$ > "+shellWord(pidFile)+"\nprintf '%s' \"$GH_CONFIG_DIR\" > "+shellWord(seen)+"\nexec sleep 86379\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			env["LEGION_GH_PATH"] = stub
			command := legionGhCommand(t, t.TempDir(), env, "api", "rate_limit")
			command.Stdout, command.Stderr = io.Discard, io.Discard
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- command.Wait() }()
			t.Cleanup(func() { _ = command.Process.Kill() })
			config := testwait.Until(t, "gh to receive its relay directory", func() (string, bool) {
				data, _ := os.ReadFile(seen)
				return string(data), len(data) != 0
			})
			if info, err := os.Stat(filepath.Dir(config)); err != nil || info.Mode().Perm() != 0o700 {
				t.Fatalf("live relay directory is not private: %v, %v", info, err)
			}
			if err := command.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			err := testwait.Receive(t, "legion gh to forward the signal and end", exited)
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 128+int(signal) {
				t.Errorf("signal %v: %v", signal, err)
			}
			if _, err := os.Stat(filepath.Dir(config)); !os.IsNotExist(err) {
				t.Errorf("relay directory survived signal %v: %v", signal, err)
			}
		})
	}
}

func TestTheRelayDoesNotReadTheCallersProxyWhenTheChildHasNone(t *testing.T) {
	// Not parallel: t.Setenv changes the process's proxy variables.
	t.Setenv("HTTPS_PROXY", "http://caller-proxy.invalid:3128")
	t.Setenv("https_proxy", "http://caller-proxy.invalid:3128")
	transport, err := ghRelayTransport(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.github.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if proxy, err := transport.Proxy(request); err != nil || proxy != nil {
		t.Errorf("the relay used a proxy absent from gh's environment: %v, %v", proxy, err)
	}
}

func TestTheRelayPreservesPayloadsHeadersAndRedirects(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			const host = "results-receiver.actions.githubusercontent.com"
			const uri = "/opaque%2Fpath?fixture=query"
			const body = "the upstream's opaque encoded payload"
			ghRelaySetRequests(t, env, ghRelayRequest{Host: host, URI: uri, Headers: http.Header{
				"Accept-Encoding": {"gzip"}, "X-Fixture-Kept": {"request"},
				"Connection": {"close, X-Fixture-Hop"}, "X-Fixture-Hop": {"removed"},
			}})
			proxy.relayReplies(host, "GET", uri, ghRelayReply{Status: status, Body: body, Headers: http.Header{
				"Content-Encoding": {"gzip"}, "X-Fixture-Kept": {"response"},
				"Connection": {"X-Fixture-Hop"}, "X-Fixture-Hop": {"removed"},
				"Location": {"https://example.invalid/never-followed"},
			}})
			run := ghRelayRun(t, env, "api", "--include", "repos/acme/widgets/commits/main")
			if run.code != 0 || !strings.Contains(run.stdout, body) || !strings.Contains(run.stdout, "Content-Encoding: gzip") ||
				!strings.Contains(run.stdout, "X-Fixture-Kept: response") || strings.Contains(run.stdout, "X-Fixture-Hop:") {
				t.Fatalf("the relay rewrote the response: exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
			}
			requests := proxy.relayTake()
			if len(requests) != 1 {
				t.Fatalf("the relay followed a redirect or missed its request: %d requests", len(requests))
			}
			request := requests[0]
			if request.host != host || request.uri != uri || request.headers.Get("Accept-Encoding") != "gzip" ||
				request.headers.Get("X-Fixture-Kept") != "request" || request.headers.Get("X-Fixture-Hop") != "" {
				t.Error("the relay changed the host, request URI or end-to-end headers")
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRelayKeepsSeparateTransportsForEachChildEnvironmentAndRoute(t *testing.T) {
	t.Parallel()
	_, routed := gitCredentialBundle(t)
	relays := ghCallForTest(t, nil).relays
	defer relays.close()
	first := []string{"GH_CONFIG_DIR=" + routed}
	second := []string{"GH_CONFIG_DIR=" + routed, "NO_PROXY=api.github.com"}
	for _, child := range []struct {
		environ []string
		kind    ghCallKind
	}{
		{first, ghKindRun}, {first, ghKindRun}, {first, ghKindGuardRead}, {second, ghKindRun},
	} {
		if _, err := relays.child(child.environ, child.kind); err != nil {
			t.Fatal(err)
		}
	}
	if len(relays.children) != 3 {
		t.Fatalf("got %d relays, want three distinct environment/route pairs", len(relays.children))
	}
	for i, child := range relays.children {
		for _, earlier := range relays.children[:i] {
			if child.transport == earlier.transport || child.socket == earlier.socket {
				t.Error("two different child environments or routes share a transport or socket")
			}
		}
	}
}

func TestTheRelayStreamsBeforeTheUpstreamBodyEnds(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "first\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, "last\n")
		case <-request.Context().Done():
		}
	})
	_, config := ghRelayPeer(t, roots)
	conn, err := net.Dial("unix", ghRelaySocket(t, config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if deadline, ok := testwait.Context(t).Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	request, err := http.NewRequest(http.MethodGet, upstream.URL+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := request.Write(conn); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	first := make([]byte, len("first\n"))
	if _, err := io.ReadFull(response.Body, first); err != nil || string(first) != "first\n" {
		t.Fatalf("the relay buffered the streaming response: %q, %v", first, err)
	}
	close(release)
	last, err := io.ReadAll(response.Body)
	if err != nil || string(last) != "last\n" {
		t.Errorf("the relay did not finish the stream: %q, %v", last, err)
	}
}

func TestEveryRelayEntryRejectsTheCallersTrustOverrides(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"caller", "shared visibility", "pre-push"} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			delete(env, testGhChildEnv)
			env["GODEBUG"] = "x509sslcertoverrideplatform=0,x509sslcertoverrideplatform=1"
			env["SSL_CERT_FILE"], env["SSL_CERT_DIR"] = proxy.caFile, filepath.Dir(proxy.caFile)
			// Only the relay is under test. Fallbacks cannot reach a host on the network.
			curl := filepath.Join(t.TempDir(), "curl")
			if err := execfile.Write(curl, []byte("#!/bin/sh\ncat >/dev/null\nexit 7\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			env[testCurlEnv] = curl
			env["PATH"] = gitWithNoAdvertisedTips(t) + ":" + ghWrapperDir(t) + ":" + os.Getenv("PATH")
			switch entry {
			case "caller":
				_ = ghRelayRun(t, env, "api", "rate_limit")
			case "shared visibility":
				env[leakguard.VisibilityReadVar] = "acme/widgets"
				_ = ghRelayRun(t, env, leakguard.VisibilityReadArgs("acme/widgets")...)
			case "pre-push":
				dir, _, updates := aPushFixture(t, "a fixture commit")
				env[leakguard.RulesFileVar] = leakguardtest.WriteRules(t, t.TempDir())
				_ = ghRelayPrePushRun(t, dir, env, updates)
			}
			ghRelayRequireSocket(t, env)
			if len(proxy.takeConnects()) == 0 {
				t.Fatal("the relay made no handshake through the capture proxy")
			}
			if len(proxy.relayTake()) != 0 {
				t.Fatal("a caller-selected CA exposed the token")
			}
		})
	}
}

// ghRelayH2Stream is one request stream the HTTP/2 upstream read to its end.
type ghRelayH2Stream struct {
	method, path string
	body         []byte
}

// ghRelayH2Upstream is an HTTP/2 upstream over TLS that writes its frames itself
// (golang.org/x/net/http2's Framer), so a test can request a refusal net/http's server does not
// expose: it resets each of its first refused request streams with
// RST_STREAM REFUSED_STREAM once it has read that stream's whole body, and answers every later
// stream 200 with answer. Its TLS offers h2 alone, and net/http's server hands it each connection
// (TLSNextProto). streams answers every request stream it read, in order.
func ghRelayH2Upstream(t *testing.T, refused int, answer string) (upstream *httptest.Server, roots string, streams func() []ghRelayH2Stream) {
	t.Helper()
	var mu sync.Mutex
	var read []ghRelayH2Stream
	ended := func(stream ghRelayH2Stream) (refuse bool) {
		mu.Lock()
		defer mu.Unlock()
		read = append(read, stream)
		return len(read) <= refused
	}
	upstream = httptest.NewUnstartedServer(http.NotFoundHandler())
	upstream.EnableHTTP2 = true // httptest's TLS then offers h2 alone.
	upstream.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
		http2.NextProtoTLS: func(_ *http.Server, conn *tls.Conn, _ http.Handler) { ghRelayH2Serve(conn, ended, answer) },
	}
	roots = ghRelayStartTLS(t, upstream)
	return upstream, roots, func() []ghRelayH2Stream {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(read)
	}
}

// ghRelayH2Serve speaks HTTP/2 on conn until the client closes it. ended is handed each request
// stream once its body has ended, and answers whether that stream is refused.
func ghRelayH2Serve(conn net.Conn, ended func(ghRelayH2Stream) bool, answer string) {
	preface := make([]byte, len(http2.ClientPreface))
	if _, err := io.ReadFull(conn, preface); err != nil || string(preface) != http2.ClientPreface {
		return
	}
	framer := http2.NewFramer(conn, conn)
	framer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	open := map[uint32]*ghRelayH2Stream{}
	end := func(id uint32) error {
		stream := open[id]
		delete(open, id)
		if ended(*stream) {
			return framer.WriteRSTStream(id, http2.ErrCodeRefusedStream)
		}
		block.Reset()
		for _, field := range []hpack.HeaderField{{Name: ":status", Value: "200"},
			{Name: "content-type", Value: "application/json"}, {Name: "content-length", Value: strconv.Itoa(len(answer))}} {
			if err := encoder.WriteField(field); err != nil {
				return err
			}
		}
		if err := framer.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block.Bytes(), EndHeaders: true}); err != nil {
			return err
		}
		return framer.WriteData(id, true, []byte(answer))
	}
	if framer.WriteSettings() != nil {
		return
	}
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			return
		}
		switch f := frame.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				err = framer.WriteSettingsAck()
			}
		case *http2.PingFrame:
			if !f.IsAck() {
				err = framer.WritePing(true, f.Data)
			}
		case *http2.MetaHeadersFrame:
			open[f.StreamID] = &ghRelayH2Stream{method: f.PseudoValue("method"), path: f.PseudoValue("path")}
			if f.StreamEnded() {
				err = end(f.StreamID)
			}
		case *http2.DataFrame:
			stream := open[f.StreamID]
			if stream == nil {
				return
			}
			stream.body = append(stream.body, f.Data()...)
			// The bytes go back to the connection's window, and to the stream's while it is open,
			// so a body past the first 65,535 bytes keeps coming.
			if n := uint32(len(f.Data())); n > 0 {
				err = framer.WriteWindowUpdate(0, n)
				if err == nil && !f.StreamEnded() {
					err = framer.WriteWindowUpdate(f.StreamID, n)
				}
			}
			if err == nil && f.StreamEnded() {
				err = end(f.StreamID)
			}
		}
		if err != nil {
			return
		}
	}
}

// ghRelayFailures is what the relays recorded of their failed upstream requests.
func ghRelayFailures(relays *ghRelays) []string {
	relays.mu.Lock()
	defer relays.mu.Unlock()
	return slices.Clone(relays.failures)
}

// ghRelayPatternBody is n bytes, each its offset's low bits mixed with its higher ones, so that a
// byte out of place compares unequal.
func ghRelayPatternBody(n int) []byte {
	body := make([]byte, n)
	for i := range body {
		body[i] = byte(i ^ i>>8 ^ i>>16)
	}
	return body
}

// ghRelayCheckBody fails t unless the body reader read is gh's body want, and names the first
// offset at which they differ.
func ghRelayCheckBody(t *testing.T, reader string, read, want []byte) {
	t.Helper()
	if bytes.Equal(read, want) {
		return
	}
	at := 0
	for at < min(len(read), len(want)) && read[at] == want[at] {
		at++
	}
	t.Errorf("%s read %d bytes of gh's %d, the first that differs at offset %d", reader, len(read), len(want), at)
}

// GitHub's HTTP/2 server may refuse a stream with RST_STREAM REFUSED_STREAM, which says it
// processed none of it. Go's HTTP/2 transport then sends the request again by itself, but only
// when it can replay the body: without GetBody, a POST (every GraphQL read is one) fails with
// "http2: Transport: cannot retry err [...] after Request.Body was written". The relay reads a
// body with a Content-Length into exactly that many bytes and one without it up to the bound, so
// the POST is sent both ways, a body of exactly ghRelayReplayBound bytes too.
func TestTheRelayResendsAPostWhoseStreamTheUpstreamRefused(t *testing.T) {
	t.Parallel()
	query := []byte(`{"query":"query { viewer { login } }"}`)
	atBound := ghRelayPatternBody(ghRelayReplayBound)
	for _, row := range []struct {
		name  string
		body  []byte
		known bool
	}{
		{"with its Content-Length", query, true},
		{"with its length unknown", query, false},
		{"of exactly the replay bound with its Content-Length", atBound, true},
		{"of exactly the replay bound with its length unknown", atBound, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const answer = `{"data":{"viewer":{"login":"octocat"}}}`
			upstream, roots, streams := ghRelayH2Upstream(t, 1, answer)
			relays, config := ghRelayPeer(t, roots)
			request, err := http.NewRequest(http.MethodPost, upstream.URL+"/graphql", bytes.NewReader(row.body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			if !row.known {
				request.ContentLength = -1 // request.Write sends it chunked.
			}
			_, received := ghRelayStartRequest(t, config, request)
			got := testwait.Receive(t, "the relay's answer to a POST whose first stream the upstream refused", received)
			if got.err != nil {
				t.Fatalf("gh read no answer to a POST whose first stream the upstream refused: %v; the relay recorded %q", got.err, ghRelayFailures(relays))
			}
			if got.response.StatusCode != http.StatusOK || string(got.body) != answer {
				t.Errorf("gh read %d %q, want the answer to the second stream: 200 %q", got.response.StatusCode, got.body, answer)
			}
			if failures := ghRelayFailures(relays); len(failures) != 0 {
				t.Errorf("the relay recorded %q for a POST the upstream answered, want no failure", failures)
			}
			seen := streams()
			if len(seen) != 2 {
				t.Fatalf("the upstream read %d streams of the POST, want 2: the refused one and its resend", len(seen))
			}
			for i, stream := range seen {
				if stream.method != http.MethodPost || stream.path != "/graphql" {
					t.Errorf("stream %d of the POST was %s %s, want POST /graphql", i+1, stream.method, stream.path)
				}
				ghRelayCheckBody(t, "stream "+strconv.Itoa(i+1)+" of the POST", stream.body, row.body)
			}
		})
	}
}

// A body past the relay's replay bound (ghRelayReplayBound) is not held whole. With its length
// unknown, the relay sends the bytes it read up to the bound first and then the rest of gh's body;
// with a Content-Length past the bound, it reads none of it ahead. Either way the upstream reads
// every byte in order, in one stream.
func TestTheRelayStreamsABodyPastItsReplayBoundWhole(t *testing.T) {
	t.Parallel()
	body := ghRelayPatternBody(2*ghRelayReplayBound + 7)
	for _, row := range []struct {
		name  string
		known bool
	}{{"with its length unknown", false}, {"with its Content-Length", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const answer = `{"id":1}`
			upstream, roots, streams := ghRelayH2Upstream(t, 0, answer)
			relays, config := ghRelayPeer(t, roots)
			request, err := http.NewRequest(http.MethodPost, upstream.URL+"/upload", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if !row.known {
				request.ContentLength = -1 // request.Write sends it chunked.
			}
			_, received := ghRelayStartRequest(t, config, request)
			got := testwait.Receive(t, "the relay's answer to a body past its replay bound", received)
			if got.err != nil {
				t.Fatalf("gh read no answer to a body past the replay bound: %v; the relay recorded %q", got.err, ghRelayFailures(relays))
			}
			if got.response.StatusCode != http.StatusOK || string(got.body) != answer {
				t.Errorf("gh read %d %q, want 200 %q", got.response.StatusCode, got.body, answer)
			}
			seen := streams()
			if len(seen) != 1 {
				t.Fatalf("the upstream read %d streams of the body, want 1", len(seen))
			}
			ghRelayCheckBody(t, "the upstream", seen[0].body, body)
		})
	}
}

// Past the replay bound, the transport reads the rest of gh's body itself as it sends it upstream,
// its trailer too. gh stays connected while a chunked body past the bound fails to read at a
// trailer line with no colon, which Go's reader refuses by quoting the whole line: the relay
// records one failure, errGhRelayBodyUnread, holding no part of that line (ghroutetest.Canary),
// and neither does stderr once gh has failed nor the call's log line (ghRelayCheckNoTrailerLine).
// gh's connection closes with no answer, and the upstream reads no request to its end.
func TestTheRelayRecordsNoTrailerLineOfABodyPastItsReplayBound(t *testing.T) {
	t.Parallel()
	body := ghRelayPatternBody(2*ghRelayReplayBound + 7)
	relays := ghRelaySendUnreadable(t, strconv.FormatInt(int64(len(body)), 16)+"\r\n"+string(body)+"\r\n0\r\nX-Canary "+ghroutetest.Canary+"\r\n\r\n")
	ghRelayCheckNoTrailerLine(t, relays)
}

// One byte past ghRelayReplayBound, the relay sets no GetBody even if the detection read holds the
// whole body, so Go's HTTP/2 transport cannot resend the refused stream: gh gets no
// answer, and the relay records the transport's "cannot retry" error. The upstream read the whole
// body once.
func TestTheRelayCannotResendARefusedBodyPastItsReplayBound(t *testing.T) {
	t.Parallel()
	body := ghRelayPatternBody(ghRelayReplayBound + 1)
	for _, row := range []struct {
		name  string
		known bool
	}{{"with its length unknown", false}, {"with its Content-Length", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			upstream, roots, streams := ghRelayH2Upstream(t, 1, `{"id":1}`)
			relays, config := ghRelayPeer(t, roots)
			request, err := http.NewRequest(http.MethodPost, upstream.URL+"/upload", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if !row.known {
				request.ContentLength = -1 // request.Write sends it chunked.
			}
			_, received := ghRelayStartRequest(t, config, request)
			got := testwait.Receive(t, "the relay's end of a refused body past its replay bound", received)
			if got.err == nil {
				t.Errorf("gh read %d %q, want no answer to a refused body past the replay bound", got.response.StatusCode, got.body)
			}
			// The relay records a failure before it drops gh's connection.
			if failures := ghRelayFailures(relays); len(failures) != 1 || !strings.Contains(failures[0], "cannot retry") {
				t.Errorf("the relay recorded %q, want one failure holding Go's HTTP/2 transport's \"cannot retry\"", failures)
			}
			seen := streams()
			if len(seen) != 1 {
				t.Fatalf("the upstream read %d streams of the body, want 1", len(seen))
			}
			ghRelayCheckBody(t, "the upstream", seen[0].body, body)
		})
	}
}

// ghRelaySendUnreadable writes a POST of gh's whose body is sent chunked, chunked being the body's
// bytes as they go on the wire, to a relay over a connection gh keeps open, and fails t unless the
// relay closes it with no answer and the upstream reads no request to its end. It answers the
// relays, for what they recorded and wrote.
func ghRelaySendUnreadable(t *testing.T, chunked string) *ghRelays {
	t.Helper()
	upstream, roots, streams := ghRelayH2Upstream(t, 0, `{}`)
	relays, config := ghRelayPeer(t, roots)
	conn, err := net.Dial("unix", ghRelaySocket(t, config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if deadline, ok := testwait.Context(t).Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	raw := "POST /graphql HTTP/1.1\r\nHost: " + upstream.Listener.Addr().String() +
		"\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n" + chunked
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	// The relay records the failure before it drops gh's connection.
	if answer, err := io.ReadAll(conn); err != nil || len(answer) != 0 {
		t.Errorf("gh read %q (%v), want its connection closed with no answer", answer, err)
	}
	if seen := streams(); len(seen) != 0 {
		t.Errorf("the upstream read %d streams, want none", len(seen))
	}
	return relays
}

// gh stays connected while its chunked body fails to read (a chunk length that is not hex): the
// relay records one failure, errGhRelayBodyUnread, and sends nothing upstream. It is gh staying
// connected that makes this a failure: the relay records nothing for a gh that went away.
func TestTheRelayRecordsABodyThatFailsToReadAndSendsNothingUpstream(t *testing.T) {
	t.Parallel()
	relays := ghRelaySendUnreadable(t, "5\r\nhello\r\nzz\r\n")
	if failures := ghRelayFailures(relays); len(failures) != 1 || !strings.Contains(failures[0], errGhRelayBodyUnread.Error()) {
		t.Errorf("the relay recorded %q, want one failure holding %q", failures, errGhRelayBodyUnread.Error())
	}
}

// gh stays connected while its chunked body, far under the replay bound, fails to read at its
// trailer: the last chunk is followed by a trailer line with no colon, which Go's reader refuses
// by quoting the whole line. The relay records one failure, errGhRelayBodyUnread, holding no part
// of that line (ghroutetest.Canary), and neither does what it prints on stderr once gh has failed
// (reportFailures) nor the call's log line (ghRelayCheckNoTrailerLine). gh's connection closes
// with no answer, and nothing goes upstream.
func TestTheRelayRecordsNoTrailerLineOfABodyThatFailsToRead(t *testing.T) {
	t.Parallel()
	ghRelayCheckNoTrailerLine(t, ghRelaySendUnreadable(t, "5\r\nhello\r\n0\r\nX-Canary "+ghroutetest.Canary+"\r\n\r\n"))
}

// ghRelayCheckNoTrailerLine fails t unless the relays recorded one failure, errGhRelayBodyUnread,
// holding no part of the trailer line gh sent (ghroutetest.Canary), and neither what they print on
// stderr once gh has failed (reportFailures) nor the call's log line quotes it.
func ghRelayCheckNoTrailerLine(t *testing.T, relays *ghRelays) {
	t.Helper()
	failures := ghRelayFailures(relays)
	if len(failures) != 1 || !strings.Contains(failures[0], errGhRelayBodyUnread.Error()) {
		t.Errorf("the relay recorded %q, want one failure holding %q", failures, errGhRelayBodyUnread.Error())
	}
	if slices.ContainsFunc(failures, func(failure string) bool { return strings.Contains(failure, ghroutetest.Canary) }) {
		t.Errorf("the relay recorded %q, which quotes the trailer line gh sent (%q)", failures, ghroutetest.Canary)
	}
	relays.reportFailures()
	if stderr := relays.stderr.(*testlog.Buffer).String(); strings.Contains(stderr, ghroutetest.Canary) {
		t.Errorf("the relay wrote %q on stderr, which quotes the trailer line gh sent (%q)", stderr, ghroutetest.Canary)
	}
	if line := fmt.Sprint(ghReportLine(t, relays.call, true)); strings.Contains(line, ghroutetest.Canary) {
		t.Errorf("the call's log line %s quotes the trailer line gh sent (%q)", line, ghroutetest.Canary)
	}
}
