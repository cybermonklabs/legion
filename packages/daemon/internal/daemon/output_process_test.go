package daemon

//ci:builds packages/daemon ./cmd/legion buildOutputPanicLegion builds the actual command with an absolute narrow panic-trigger overlay
//ci:reads packages/daemon/cmd/legion/main.go buildOutputPanicLegion overlays only the child-side panic trigger before the first read
//ci:reads packages/daemon/cmd/legion/output.go buildOutputPanicLegion overlays only a panic after the real child's successful read acknowledgement
//ci:reads packages/daemon/internal/privacy/output.go buildOutputPanicLegion optionally shortens only StopFlushAfter for the refused-store natural-exit regression

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const outputPanicDispatchToken = "output-panic-dispatch-token"

// No test executable, fake child, production hook or replacement gate is used here. The one
// build differs only at the two panic trigger sites below. Config loading, the HTTP privacy read,
// state/control descriptors, os.Pipe, PostgreSQL, parent draining and exit propagation are shipped
// code. This crash-report regression is not a substitute for c-daemon-output's running-issue scene.
func TestAnUnrecoveredPanicsReportPassesTheOutputGate(t *testing.T) {
	t.Parallel()
	// Provision before building, as other database-backed process tests do: a test listing does
	// not build a command, and a missing test database follows testpg's ordinary prerequisite rule.
	firstDSN := testpg.Clone(t, "legion_output_panic")
	binary := buildOutputPanicLegion(t, 0)
	for i, tc := range []struct{ name, initial, trigger, release string }{
		{"noReadSinceStart", "public", "before-read", "public"},
		{"lastReadClosing", "closing", "after-read", "public"},
		{"lastReadPrivate", "private", "after-read", "public"},
		{"privateReadWritesLengths", "private", "after-read", "private"},
		{"lastReadPublic", "public", "after-read", "public"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := firstDSN
			if i != 0 {
				dsn = testpg.Clone(t, "legion_output_panic")
			}
			initial := privacyFixture(t, tc.initial)
			var answer atomic.Pointer[privacyCapturedAnswer]
			answer.Store(&initial)
			var reads atomic.Int64
			host := nonLoopbackIPv4(t)
			peer := serverOn(t, host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+outputPanicDispatchToken {
					t.Errorf("privacy peer received the wrong credential class")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/privacy") {
					reads.Add(1)
					answer.Load().serve(w)
					return
				}
				if r.Method == http.MethodGet && r.URL.Path == "/api/v1/whoami" {
					_ = json.NewEncoder(w).Encode(daemonWhoami(initial.project(t)))
					return
				}
				t.Errorf("unexpected panic fixture request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer peer.Close()
			// Hold the *real* cluster check, which is after the first read, not the privacy
			// request or the output path. A restart can release and assert its durable rows
			// before the normal boot is refused by this deliberately absent Sandbox CRD.
			releaseCluster := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseCluster) }) }
			t.Cleanup(release)
			cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-releaseCluster:
					w.WriteHeader(http.StatusNotFound)
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(cluster.Close)
			home := t.TempDir()
			apiSocket, port := heldSocketOn(t, host)
			_, workerPort := heldSocketOn(t, host)
			config := outputPanicConfig(t, host, dsn, initial.project(t), peer.URL, cluster.URL, port, workerPort)
			sentinel := "unrecovered-child-panic-sentinel-" + tc.name
			crashed := startOutputProcess(t, binary, config, home, apiSocket, tc.trigger, sentinel)
			if err := crashed.wait(t); err == nil {
				t.Fatalf("the triggered child did not fail: %s", crashed.stderr.String())
			} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
				t.Fatalf("parent did not preserve the real Go panic's status 2: %v; stderr %s", err, crashed.stderr.String())
			}
			if crashed.stdout.Len() != 0 {
				t.Fatalf("the output parent bypassed stderr: %s", crashed.stdout.String())
			}
			if tc.trigger == "before-read" && reads.Load() != 0 {
				t.Fatalf("before-read panic made %d privacy requests", reads.Load())
			}
			if tc.trigger == "after-read" && reads.Load() == 0 {
				t.Fatal("the panic fired without an actual HTTP privacy read")
			}
			if tc.initial == "public" && tc.trigger == "after-read" {
				if !strings.Contains(crashed.stderr.String(), "panic: "+sentinel+"\n") || !strings.Contains(crashed.stderr.String(), "goroutine ") {
					t.Fatalf("a completed public read did not write the real panic report whole: %s", crashed.stderr.String())
				}
				if rows := outputRows(t, dsn); len(rows) != 0 {
					t.Fatalf("public panic left %d held rows", len(rows))
				}
				return
			}
			if strings.Contains(crashed.stderr.String(), sentinel) {
				t.Fatalf("unread/private parent disclosed the panic value: %s", crashed.stderr.String())
			}
			requireOutputOnlyIdentifiers(t, crashed.stderr.String())
			held := outputRows(t, dsn)
			report := bytes.Join(held, nil)
			if !bytes.Contains(report, []byte("panic: "+sentinel+"\n")) || !bytes.Contains(report, []byte("goroutine ")) {
				t.Fatalf("the exited parent did not retain a whole unrecovered panic report: %q", report)
			}
			// The exact committed bytes, not a reconstructed test panic, are the restart oracle.
			nextAnswer := privacyFixture(t, tc.release)
			answer.Store(&nextAnswer)
			restarted := startOutputProcess(t, binary, config, home, apiSocket, "", "")
			queue, err := store.OpenHeldOutput(dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer queue.Close()
			// outputStats's wait, which only the restarted child's replay can end.
			restarted.eventually(t, "held output contains 0 lines and 0 bytes", func() bool {
				n, b, err := queue.Stats(testwait.Context(t))
				return err == nil && n == 0 && b == 0
			})
			if tc.release == "public" {
				requireProcessRowsInOrder(t, restarted.stderr.String(), held)
				if count := strings.Count(restarted.stderr.String(), "panic: "+sentinel+"\n"); count != 1 {
					t.Fatalf("panic report was written %d times after restart", count)
				}
			} else {
				if strings.Contains(restarted.stderr.String(), sentinel) || strings.Contains(restarted.stderr.String(), "goroutine ") {
					t.Fatal("a private restart disclosed raw crash text")
				}
				fields := requireOutputOnlyIdentifiers(t, restarted.stderr.String())
				lengths := map[int]int{}
				for _, line := range held {
					var entry map[string]json.RawMessage
					if json.Unmarshal(line, &entry) != nil || entry["time"] == nil || entry["level"] == nil || entry["msg"] == nil {
						lengths[len(line)]++
					}
				}
				for _, entry := range fields {
					if raw := entry["length"]; raw != nil {
						var length int
						if err := json.Unmarshal(raw, &length); err != nil {
							t.Fatal(err)
						}
						lengths[length]--
					}
				}
				for length, missing := range lengths {
					if missing != 0 {
						t.Errorf("private panic replay's length %d differs by %d lines", length, missing)
					}
				}
			}
			release()
			if err := restarted.wait(t); err == nil {
				t.Fatal("the cluster fixture unexpectedly supplied Agent Sandbox")
			}
		})
	}
	t.Run("firstBootKeyCommandStderr", func(t *testing.T) {
		testOutputFirstBootKeyCommandStderr(t, binary)
	})
}

func buildOutputPanicLegion(t *testing.T, stopAfter time.Duration) string {
	t.Helper()
	module, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	replacements := map[string]string{}
	beforeRead := `defer closeOutput()
	if os.Getenv("LEGION_OUTPUT_PANIC_MODE") == "before-read-with-lines" {
		for sequence := range 3 {
			fmt.Fprintf(os.Stderr, "{\"time\":\"2026-12-01T00:00:00Z\",\"level\":\"INFO\",\"msg\":\"natural exit test content\",\"project\":\"OUTP\",\"sequence\":%d,\"text\":\"natural-exit-content-sentinel\"}\n", sequence)
		}
	}
	if mode := os.Getenv("LEGION_OUTPUT_PANIC_MODE"); mode == "before-read" || mode == "before-read-with-lines" {
		panic(os.Getenv("LEGION_OUTPUT_PANIC_VALUE"))
	}`
	patches := []struct{ file, anchor, replacement string }{
		{"cmd/legion/main.go", `defer closeOutput\(\)`, beforeRead},
		{"cmd/legion/output.go", `ctx = privacy\.ObserveReads\(ctx,\s*observe\)`, "ctx = privacy.ObserveReads(ctx, func(r privacy.Read) {\n\t\tobserve(r)\n\t\tif r.Err == nil && os.Getenv(\"LEGION_OUTPUT_PANIC_MODE\") == \"after-read\" { panic(os.Getenv(\"LEGION_OUTPUT_PANIC_VALUE\")) }\n\t})"},
	}
	if stopAfter > 0 {
		patches = append(patches, struct{ file, anchor, replacement string }{
			"internal/privacy/output.go", `StopFlushAfter\s*=\s*20\s*\*\s*time\.Second`,
			fmt.Sprintf("StopFlushAfter = %d * time.Nanosecond", stopAfter),
		})
	}
	for i, patch := range patches {
		source := filepath.Join(module, patch.file)
		original, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		matches := regexp.MustCompile(patch.anchor).FindAllIndex(original, -1)
		if len(matches) != 1 {
			t.Fatalf("panic overlay anchor in %s occurs %d times, want one", source, len(matches))
		}
		at := matches[0]
		body := bytes.Join([][]byte{original[:at[0]], []byte(patch.replacement), original[at[1]:]}, nil)
		replacement := filepath.Join(work, fmt.Sprintf("overlay-%d.go", i))
		if err := os.WriteFile(replacement, body, 0o600); err != nil {
			t.Fatal(err)
		}
		replacements[source] = replacement
		t.Logf("output overlay %s: original sha256=%x replacement sha256=%x", patch.file, sha256.Sum256(original), sha256.Sum256(body))
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(work, "legion")
	build := exec.CommandContext(testwait.Context(t), "go", "build", "-overlay", overlayPath, "-o", binary, "./cmd/legion")
	build.Dir = module
	build.Env = append(os.Environ(), "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build -overlay %s -o %s ./cmd/legion: %v\n%s", overlayPath, binary, err, out)
	}
	file, err := os.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	t.Logf("actual legion binary sha256=%x overlay sha256=%x; stopAfter=%s triggers=before-read,before-read-with-lines,after-read; panic value is test-owned LEGION_OUTPUT_PANIC_VALUE", hash.Sum(nil), sha256.Sum256(overlay), stopAfter)
	return binary
}

// outputPanicConfig is the fixture's legion.yaml under runtime kubernetes, whose loader refuses a
// loopback bind and a loopback daemon_url, envoy_url, dispatch_url or nats_urls entry
// (config.checkPodReachable) and requires daemon_url (config.checkKubernetesKeys). So every one
// names host, this machine's own address (nonLoopbackIPv4), where the caller holds port and
// workerPort and serves peer; envoy_url and nats_urls name ports there that nothing reaches. The
// kubeconfig's server, cluster, is not checked, so it may stay on loopback.
func outputPanicConfig(t *testing.T, host, dsn, project, peer, cluster string, port, workerPort int) string {
	t.Helper()
	dir := t.TempDir()
	kubeconfig := writeKubeconfig(t, cluster, "test")
	body := fmt.Sprintf(`project: %s
bind: %s
port: %d
worker_stream_port: %d
daemon_url: %s
postgres_dsn: %q
state_dir: %q
operator_token_file: ./operator-token
envoy_url: %s
envoy_token_file: ./envoy-token
dispatch_url: %q
dispatch_token_file: ./dispatch-token
nats_urls: [%s]
projects:
  %s: {}
github_apps:
  implement: {app_id: "1", private_key: "fixture-key-not-used-before-cluster-check"}
  review: {app_id: "2", private_key: "fixture-key-not-used-before-cluster-check"}
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
    storage_class: gp2
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    kubeconfig: %q
`, project, host, port, workerPort, "http://"+net.JoinHostPort(host, strconv.Itoa(port)), dsn, filepath.Join(dir, "state"),
		"http://"+net.JoinHostPort(host, "9020"), peer, "nats://"+net.JoinHostPort(host, "4222"), project, kubeconfig)
	for name, contents := range map[string]string{
		"legion.yaml": body, "operator-token": "output-panic-operator-token\n",
		"envoy-token": "output-panic-envoy-token\n", "dispatch-token": outputPanicDispatchToken + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "legion.yaml")
}

// nonLoopbackIPv4 is an IPv4 address of this machine that is not loopback, which the fixture's
// daemon binds and names (outputPanicConfig). A machine with no such address fails the test naming
// the problem, since a skip would leave the output gate's process path untested.
func nonLoopbackIPv4(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("list this machine's interface addresses: %v", err)
	}
	examined := 0
	for _, addr := range addrs {
		ipnet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipnet.IP.To4()
		if ip == nil {
			continue
		}
		examined++
		if !ip.IsLoopback() {
			return ip.String()
		}
	}
	t.Fatalf("none of the %d IPv4 interface addresses of this machine is off loopback, and runtime kubernetes refuses a loopback bind: %v", examined, addrs)
	return ""
}

// heldSocketOn is heldSocket on host rather than loopback: a port the kernel chooses there
// (takeSocket), its descriptor closed when t ends, if its caller has not closed it first.
func heldSocketOn(t *testing.T, host string) (*os.File, int) {
	t.Helper()
	file, port, err := takeSocket(net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("hold a port on %s: %v", host, err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file, port
}

// serverOn is httptest.NewServer listening on host rather than loopback, for a peer the fixture
// names as dispatch_url (outputPanicConfig). The caller closes it.
func serverOn(t *testing.T, host string, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("listen on %s: %v", host, err)
	}
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	return server
}

type outputProcess struct {
	cmd            *exec.Cmd
	stdout, stderr testlog.Buffer
	done           chan struct{}
	err            error
}

func startOutputProcess(t *testing.T, binary, config, home string, socket *os.File, trigger, sentinel string) *outputProcess {
	t.Helper()
	p := &outputProcess{done: make(chan struct{})}
	p.cmd = exec.Command(binary, "start", "--config", config)
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.ExtraFiles = []*os.File{socket}
	p.cmd.Env = append(fixtureenv.Isolated(home), "LEGION_LISTEN_FD=3", "GOTRACEBACK=all",
		"LEGION_OUTPUT_PANIC_MODE="+trigger, "LEGION_OUTPUT_PANIC_VALUE="+sentinel)
	p.cmd.Stdout, p.cmd.Stderr = &p.stdout, &p.stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.err = p.cmd.Wait(); close(p.done) }()
	t.Logf("actual legion start pid=%s trigger=%q value=%q", strconv.Itoa(p.cmd.Process.Pid), trigger, sentinel)
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			testwait.Receive(t, "the test-owned output process group exits", p.done)
		}
		if t.Failed() {
			t.Logf("legion start stdout:\n%s\nstderr:\n%s", p.stdout.String(), p.stderr.String())
		}
	})
	return p
}
func (p *outputProcess) wait(t *testing.T) error {
	t.Helper()
	testwait.Receive(t, "the actual output parent drains and preserves its child's exit status", p.done)
	return p.err
}

// exited reports whether the process has exited; once it has, p.err and its output are final.
func (p *outputProcess) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// eventually is testwait.Eventually for a fact only the running process brings about: once the
// process has exited without it, the wait fails at once rather than at the binary's deadline.
func (p *outputProcess) eventually(t *testing.T, what string, holds func() bool) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		// The exit is read first, so a fact the process brought about before it exited holds.
		exited := p.exited()
		if holds() {
			return true
		}
		if exited {
			p.exitedBefore(t, what)
		}
		return false
	})
}

// receive is testwait.Receive of signal, which the test closes on something only the running
// process brings about: once the process has exited without it, the wait fails at once.
func (p *outputProcess) receive(t *testing.T, what string, signal <-chan struct{}) {
	t.Helper()
	came := make(chan bool, 1)
	go func() {
		select {
		case <-signal:
			came <- true
		case <-p.done:
			// A signal closed beside the exit still came.
			select {
			case <-signal:
				came <- true
			default:
				came <- false
			}
		}
	}()
	if !testwait.Receive(t, what, came) {
		p.exitedBefore(t, what)
	}
}

// exitedBefore fails t with the process's exit and stderr: it exited before what, which only it
// could bring about, so what can no longer come.
func (p *outputProcess) exitedBefore(t *testing.T, what string) {
	t.Helper()
	t.Fatalf("the output process exited before %s: %v; stderr:\n%s", what, p.err, p.stderr.String())
}

func requireProcessRowsInOrder(t *testing.T, output string, rows [][]byte) {
	t.Helper()
	for i, line := range rows {
		index := strings.Index(output, string(line))
		if index < 0 {
			t.Fatalf("public restart did not write committed row %d whole, in order: %q", i, line)
		}
		output = output[index+len(line):]
	}
}

// The key command is real config.Load work, deliberately held until the test has observed its
// stderr and the *concurrent* privacy request. No startup hook or migrated template can make
// this first boot pass: held_output_lines remains absent until after the cluster check.
func testOutputFirstBootKeyCommandStderr(t *testing.T, binary string) {
	t.Helper()
	for _, state := range []string{"public", "private"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			dsn := testdb.Database(t, "legion_output_key_first_boot")
			answer := privacyFixture(t, state)
			requested := make(chan struct{})
			allowRead := make(chan struct{})
			var requestedOnce, allowOnce sync.Once
			host := nonLoopbackIPv4(t)
			peer := serverOn(t, host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+outputPanicDispatchToken {
					t.Error("first-boot privacy request did not use the daemon credential")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/privacy") {
					requestedOnce.Do(func() { close(requested) })
					select {
					case <-allowRead:
						answer.serve(w)
					case <-r.Context().Done():
					}
					return
				}
				t.Errorf("unexpected first-boot request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(peer.Close)
			t.Cleanup(func() { allowOnce.Do(func() { close(allowRead) }) })
			clusterReached := make(chan struct{})
			var clusterOnce sync.Once
			cluster := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				clusterOnce.Do(func() { close(clusterReached) })
				<-r.Context().Done()
			}))
			t.Cleanup(cluster.Close)
			apiSocket, port := heldSocketOn(t, host)
			_, workerPort := heldSocketOn(t, host)
			config := outputPanicConfig(t, host, dsn, answer.project(t), peer.URL, cluster.URL, port, workerPort)
			home := t.TempDir()
			ready, release := filepath.Join(home, "key-ready"), filepath.Join(home, "key-go")
			const sentinel = "key output early secret words"
			// Each word of the diagnostic is shorter than the key-command redactor's held
			// run. It is neither a key/command word nor token-shaped text, so a public read
			// must preserve it instead of passing a test because another scrub removed it.
			command := fmt.Sprintf("printf '%s\\n' >&2; printf ready > %q; while [ ! -e %q ]; do sleep 0.01; done; printf fixture", sentinel, ready, release)
			body, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			const inline = `implement: {app_id: "1", private_key: "fixture-key-not-used-before-cluster-check"}`
			if bytes.Count(body, []byte(inline)) != 1 {
				t.Fatal("first-boot fixture lost its implement App key anchor")
			}
			body = bytes.Replace(body, []byte(inline), []byte(fmt.Sprintf("implement: {app_id: \"1\", private_key_command: %q}", command)), 1)
			if err := os.WriteFile(config, body, 0o600); err != nil {
				t.Fatal(err)
			}
			process := startOutputProcess(t, binary, config, home, apiSocket, "", "")
			process.eventually(t, "the actual first-boot key command writes stderr before its key", func() bool {
				_, err := os.Stat(ready)
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return err == nil
			})
			process.eventually(t, "the output parent tries to persist the key command's line before migration", func() bool {
				return strings.Contains(process.stderr.String(), "held output store refuses writes")
			})
			process.receive(t, "the privacy read runs while config.Load's actual key command is blocked", requested)
			queue, err := store.OpenHeldOutput(dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer queue.Close()
			assertUnmigrated := func() {
				t.Helper()
				_, _, err := queue.Stats(testwait.Context(t))
				var missing *pgconn.PgError
				if !errors.As(err, &missing) || missing.Code != "42P01" {
					t.Fatalf("first-boot held table = %v; want undefined_table before the child's migration", err)
				}
			}
			assertUnmigrated()
			if strings.Contains(process.stderr.String(), sentinel) {
				t.Fatal("key command content escaped before the first read")
			}
			allowOnce.Do(func() { close(allowRead) })
			if state == "public" {
				process.eventually(t, "the first public read writes the key command's exact stderr line", func() bool {
					return strings.Contains(process.stderr.String(), sentinel+"\n")
				})
				if strings.Count(process.stderr.String(), sentinel+"\n") != 1 {
					t.Fatal("the public first read duplicated key-command stderr")
				}
			} else {
				process.eventually(t, "the first private read writes only the key command line's original byte length", func() bool {
					for line := range strings.Lines(process.stderr.String()) {
						var fields map[string]json.RawMessage
						if json.Unmarshal([]byte(line), &fields) == nil && string(fields["msg"]) == `"daemon output withheld"` && string(fields["length"]) == strconv.Itoa(len(sentinel)+1) {
							return true
						}
					}
					return false
				})
				if strings.Contains(process.stderr.String(), sentinel) {
					t.Fatal("the private first read disclosed key-command stderr")
				}
				requireOutputOnlyIdentifiers(t, process.stderr.String())
			}
			// Only now let the real loader finish. Reaching its real cluster check proves
			// neither the pending stderr insert nor outputHeld wedged the startup sequence.
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			process.receive(t, "the first boot continues beyond the actual key command", clusterReached)
			assertUnmigrated()
			if process.stdout.Len() != 0 {
				t.Fatalf("key-command output bypassed the parent's gate: %s", process.stdout.String())
			}
			if state == "private" && strings.Contains(process.stderr.String(), sentinel) {
				t.Fatal("later boot output disclosed the private key-command line")
			}
			// The process remains held at the test-owned cluster request; its registered
			// process-group cleanup ends it without giving any real cluster a boot request.
		})
	}
}

func testOutputNaturalExitDuringStoreOutage(t *testing.T) {
	t.Helper()
	dsn := testpg.Clone(t, "legion_output_natural_exit_outage")
	durable, err := store.OpenHeldOutput(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer durable.Close()
	kept := [][]byte{outputContent(10, "committed-before-natural-exit"), outputContent(11, "second-committed-line")}
	for _, line := range kept {
		if err := durable.Append(testwait.Context(t), line); err != nil {
			t.Fatal(err)
		}
	}
	through, fault := testdb.CommitFaults(t, dsn)
	fault.Refuse(true)
	binary := buildOutputPanicLegion(t, 100*time.Millisecond)
	public := privacyFixture(t, "public")
	host := nonLoopbackIPv4(t)
	peer := serverOn(t, host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("before-read panic unexpectedly contacted %s", r.URL.Path)
		public.serve(w)
	}))
	defer peer.Close()
	apiSocket, port := heldSocketOn(t, host)
	_, workerPort := heldSocketOn(t, host)
	config := outputPanicConfig(t, host, through, public.project(t), peer.URL, peer.URL, port, workerPort)
	const sentinel = "natural-exit-store-refused-panic-sentinel"
	process := startOutputProcess(t, binary, config, t.TempDir(), apiSocket, "before-read-with-lines", sentinel)
	// No SIGTERM or other signal is sent: waitid's independent child-exit observation, not
	// stderr EOF or the test, must start the parent's shortened persistence deadline.
	testwait.ReceiveWithin(t, 30*time.Second, "the actual output parent exits after a natural child panic and refused store", "a dead child must not strand the parent in an INSERT retry forever", process.done)
	if exit, ok := process.err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
		t.Fatalf("natural panic's parent status = %v, want 2; stderr %s", process.err, process.stderr.String())
	}
	if process.stdout.Len() != 0 || strings.Contains(process.stderr.String(), sentinel) || strings.Contains(process.stderr.String(), "natural-exit-content-sentinel") {
		t.Fatalf("natural exit bypassed the gate: stdout %q stderr %q", process.stdout.String(), process.stderr.String())
	}
	var withheld, errorLines, reported int
	var firstPanicLength bool
	var sequences []int
	for _, fields := range requireOutputOnlyIdentifiers(t, process.stderr.String()) {
		if value := fields["sequence"]; value != nil {
			var sequence int
			if err := json.Unmarshal(value, &sequence); err != nil {
				t.Fatal(err)
			}
			sequences = append(sequences, sequence)
		}
		if string(fields["msg"]) == `"daemon output withheld"` {
			withheld++
			if string(fields["length"]) == strconv.Itoa(len("panic: "+sentinel+"\n")) {
				firstPanicLength = true
			}
		}
		if string(fields["msg"]) == `"held lines written as identifiers at stop"` {
			errorLines++
			if string(fields["level"]) != `"ERROR"` {
				t.Fatal("natural-exit fallback is not ERROR")
			}
			if err := json.Unmarshal(fields["count"], &reported); err != nil {
				t.Fatal(err)
			}
		}
	}
	if fmt.Sprint(sequences) != "[0 1 2]" || withheld == 0 || !firstPanicLength || errorLines != 1 || reported != withheld+len(sequences) {
		t.Fatalf("natural exit lost an unpersisted line or its single ERROR/count: identifiers=%v withheld=%d firstPanicLength=%t errors=%d reported=%d; stderr %s", sequences, withheld, firstPanicLength, errorLines, reported, process.stderr.String())
	}
	// Refuse(true) prevented every insert, not merely its reply. The two committed rows are
	// still readable through the direct connection, byte-for-byte and in sequence.
	requireOutputRows(t, dsn, kept)
}
