package main

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	ossignal "os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute/ghroutetest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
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
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := filepath.Join(t.TempDir(), "roots.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return server, roots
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
