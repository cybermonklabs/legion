package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/testtransport"

	"github.com/sjawhar/legion/daemon/internal/api"
	configpkg "github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testMainEnv = "LEGION_CMD_TEST_MAIN"

const testCurlEnv = "LEGION_CMD_TEST_CURL"

const (
	testTLSStampsEnv = "LEGION_CMD_TEST_TLS_STAMPS"
	testTLSBoundEnv  = "LEGION_CMD_TEST_TLS_BOUND"
)

const tlsTimeoutStamps = "/nonexistent/legion-test-names-no-tls-timeout-stamps"

const noRoleState = "/nonexistent/legion-test-names-no-role-state"

const (
	noPrepushList  = "/nonexistent/legion-test-names-no-prepush-repositories.txt"
	noPrepushCheck = "/nonexistent/legion-test-names-no-prepush-check"
)

const (
	testPrepushListEnv  = "LEGION_TEST_PREPUSH_LIST"
	testPrepushCheckEnv = "LEGION_TEST_PREPUSH_CHECK"
)

var builtPrepushRepositoriesFile, builtPrepushCheckPath = prepushRepositoriesFile, prepushCheckPath

const testRoleStateEnv = "LEGION_TEST_ROLE_STATE"

const cmdTestParallelism = 8

const testJJWordBoundEnv = "LEGION_TEST_JJ_WORD_BOUND"

const testJJArgMaxEnv = "LEGION_TEST_JJ_ARG_MAX"

const testHeldLinesEnv = "LEGION_TEST_HELD_LINES"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--test-private-names-graphql-stdin" {
		if err := privateNamesGraphQLStdin(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "--test-gh-relay-standin" {
		os.Exit(ghRelayStandIn(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "--test-gh-relay-curl" {
		os.Exit(ghRelayCurlStandIn(os.Args[2:]))
	}
	for _, name := range []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_DAEMON_NKEY_SEED", "NATS_DAEMON_NKEY_SEED_FILE", "NATS_DAEMON_SERVICE_TOKEN_FILE"} {
		os.Unsetenv(name)
	}
	leakguardCurl, leakguardLsRemoteOrigin = leakguardtest.NoCurl, leakguardtest.NoGitHub
	tlsTimeoutCurl, tlsTimeoutStampDir = leakguardtest.NoCurl, tlsTimeoutStamps
	if os.Getenv(testMainEnv) == "1" {
		if proven := os.Getenv(testProvenCheckEnv); proven != "" {
			ghProvenCheckSHA256 = proven
		}
		if curl := os.Getenv(testCurlEnv); curl != "" {
			leakguardCurl, tlsTimeoutCurl = curl, curl
		}
		if stamps := os.Getenv(testTLSStampsEnv); stamps != "" {
			tlsTimeoutStampDir = stamps
		}
		if value := os.Getenv(testTLSBoundEnv); value != "" {
			bound, err := time.ParseDuration(value)
			if err != nil || bound <= 0 {
				fmt.Fprintf(os.Stderr, "TestMain: %s is %q, which is no duration\n", testTLSBoundEnv, value)
				os.Exit(2)
			}
			tlsTimeoutBound = bound
		}
		if value := os.Getenv(testTLSHandshakeEnv); value != "" {
			handshake, err := time.ParseDuration(value)
			if err != nil || handshake <= 0 {
				fmt.Fprintf(os.Stderr, "TestMain: %s is %q, which is no duration\n", testTLSHandshakeEnv, value)
				os.Exit(2)
			}
			defaultTransport.TLSHandshakeTimeout = handshake
		}
		if roleState := os.Getenv(testRoleStateEnv); roleState != "" {
			ghRoleStateBase = roleState
		} else {
			ghRoleStateBase = noRoleState
		}
		prepushRepositoriesFile, prepushCheckPath = noPrepushList, noPrepushCheck
		if list := os.Getenv(testPrepushListEnv); list != "" {
			prepushRepositoriesFile = list
		}
		if step := os.Getenv(testPrepushCheckEnv); step != "" {
			prepushCheckPath = step
		}
		for name, bound := range map[string]*int{testJJWordBoundEnv: &jjWordBound, testJJArgMaxEnv: &jjArgMax} {
			if value := os.Getenv(name); value != "" {
				n, err := strconv.Atoi(value)
				if err != nil || n <= 0 {
					fmt.Fprintf(os.Stderr, "TestMain: %s is %q, which is no number of bytes\n", name, value)
					os.Exit(2)
				}
				*bound = n
			}
		}
		if err := boundByTheEnvironment(); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			os.Exit(2)
		}
		ghChildTestEnviron = testGhChildEnviron(os.Environ())
		if every := os.Getenv(testGhCallReportEveryEnv); every != "" {
			d, err := time.ParseDuration(every)
			if err != nil || d <= 0 {
				fmt.Fprintf(os.Stderr, "TestMain: %s is %q, which is no duration\n", testGhCallReportEveryEnv, every)
				os.Exit(2)
			}
			ghCallReportEvery = d
		}
		if os.Getenv(testSteppedClockEnv) == "1" {
			stepped := &steppedClock{now: time.Now()}
			leakguardClock, ghKeyedNow, ghKeyedSleep = stepped, stepped.Now, stepped.Sleep
		}
		ghIsShim = func(env map[string]string, pid int) bool { return env[testGhShimPIDEnv] == strconv.Itoa(pid) }
		if drain, ok := os.LookupEnv(testHeldLinesEnv); ok {
			os.Exit(startWithItsLinesHeld(drain))
		}
		main()
	}
	testtransport.Install()
	if err := flag.Set("test.parallel", strconv.Itoa(cmdTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	snapshotStartupEnvironment()
	fixtureenv.MustGuard("LEGION_GH_PATH")
	if deadline, ok := testwait.BinaryDeadline(); ok {
		if err := boundByTheDeadline(deadline, testwait.DefaultSpan); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			os.Exit(1)
		}
	}
	if err := os.Setenv("GORACE", copyGORACE); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_cmd_test", func() int { return runWithoutTheOperatorsJJConfig(m) }))
}

var copyGORACE = func() string {
	options := strings.Fields(os.Getenv("GORACE"))
	if !slices.Contains(options, "atexit_sleep_ms=0") {
		options = append(options, "atexit_sleep_ms=0")
	}
	return strings.Join(options, " ")
}()

func legionCopy(t testing.TB) string {
	t.Helper()
	if err := legionCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

func legionCopyRefusal() error {
	if os.Getenv(testMainEnv) == "1" {
		return fmt.Errorf("this process has %s=1: a test started it as legion, but it runs the tests, so this build of the tests has no TestMain that runs legion and a copy started here would run the tests again; or a test set %s=1 in its own process and then started a copy, which it must start before", testMainEnv, testMainEnv)
	}
	return nil
}

func runWithoutTheOperatorsJJConfig(m *testing.M) int {
	configDir, err := os.MkdirTemp("", "legion-test-jj-config")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(configDir)
	if err := os.Setenv("JJ_CONFIG", filepath.Join(configDir, "no-user-config.toml")); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	fixtureDir, err := os.MkdirTemp("", "legion-test-fixture")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(fixtureDir)
	legionFixtureDir = fixtureDir
	roleStateDir, err := os.MkdirTemp("", "legion-test-role-state")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(roleStateDir)
	ghRoleStateBase = roleStateDir
	prepushRepositoriesFile, prepushCheckPath = noPrepushList, noPrepushCheck
	return testwait.Run(m)
}

func legionState(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", home)
	return registry.Path(nil, home)
}

func leadPathWithLauncherDir(t *testing.T, stateDir string) {
	t.Helper()
	t.Setenv("PATH", workerbin.LauncherDir(stateDir)+string(filepath.ListSeparator)+os.Getenv("PATH"))
}

func legionConfig(t *testing.T, project string, port int) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "legion.yaml")
	body := fmt.Sprintf("project: %s\nport: %d\npostgres_dsn: postgres://legion:legion@127.0.0.1:1/legion\nstate_dir: %s\n",
		project, port, filepath.Join(dir, "state"))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write the config: %v", err)
	}
	return path
}

func runningLegion(t *testing.T) int {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatalf("find sleep to copy as the probe: %v", err)
	}
	body, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatalf("read %s: %v", sleep, err)
	}
	path := filepath.Join(t.TempDir(), "legion")
	if err := execfile.Write(path, body, 0o700); err != nil {
		t.Fatalf("write the probe: %v", err)
	}

	probe := exec.Command(path, "infinity")
	if err := probe.Start(); err != nil {
		t.Fatalf("start the probe: %v", err)
	}
	t.Cleanup(func() {
		_ = probe.Process.Kill()
		_, _ = probe.Process.Wait()
	})
	if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool { return registry.Alive(probe.Process.Pid) }) {
		t.Fatalf("the probe at %s never exec'd", path)
	}
	return probe.Process.Pid
}

func claim(t *testing.T, legions string, e registry.Entry) {
	t.Helper()
	held, ok, err := registry.Claim(legions, e)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if !ok {
		t.Fatalf("Claim refused %s: pid %d holds the team", e.Team, held.PID)
	}
}

func reapedPID(t *testing.T) int {
	t.Helper()
	done := exec.Command("/bin/true")
	if err := done.Run(); err != nil {
		t.Fatalf("run /bin/true: %v", err)
	}
	return done.Process.Pid
}

func healthzOn(t *testing.T, host string) int {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skipf("this box does not serve on %s: %v", host, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: testwait.Bounded(t, 1<<60, 30*time.Second)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().(*net.TCPAddr).Port
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState); it runs `legion start` in this process, which replaces the process's default logger.
func TestStartRefusesWhileTheTeamsLegionIsRunning(t *testing.T) {
	legions := legionState(t)
	pid := runningLegion(t)
	claim(t, legions, registry.Entry{
		Team: "LEGION", ConfigPath: "/srv/legion.yaml", PID: pid, Port: 13370,
		Bind: "127.0.0.1", StartedAt: time.Now().UTC(),
	})

	var errb bytes.Buffer
	code := start(context.Background(), legionConfig(t, "LEGION", 13370), &errb)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr = %q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "already running") || !strings.Contains(errb.String(), strconv.Itoa(pid)) {
		t.Fatalf("stderr = %q, want it to name the running legion and its pid", errb.String())
	}

	entry, ok, err := registry.Find(legions, "LEGION")
	if err != nil || !ok {
		t.Fatalf("Find = %v, %v, want the running legion's entry still there", ok, err)
	}
	if entry.PID != pid {
		t.Fatalf("entry pid = %d, want the running daemon's %d", entry.PID, pid)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState); it runs `legion start` in this process, which replaces the process's default logger.
func TestStartRefusesTheStateDirectoryAnotherTeamIsRunningOn(t *testing.T) {
	legions := legionState(t)
	config := legionConfig(t, "LEGION", 13370)
	stateDir := filepath.Join(filepath.Dir(config), "state")
	claim(t, legions, registry.Entry{
		Team: "WIDGETS", ConfigPath: "/srv/widgets.yaml", PID: runningLegion(t), Port: 14370,
		Bind: "127.0.0.1", StateDir: stateDir, StartedAt: time.Now().UTC(),
	})

	var errb bytes.Buffer
	code := start(context.Background(), config, &errb)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr = %q", code, errb.String())
	}
	for _, name := range []string{"LEGION", "WIDGETS", stateDir} {
		if !strings.Contains(errb.String(), name) {
			t.Errorf("stderr = %q, want it to name %s", errb.String(), name)
		}
	}
	if _, ok, err := registry.Find(legions, "LEGION"); err != nil || ok {
		t.Fatalf("Find(LEGION) = %v, %v; want the refused start unrecorded", ok, err)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestStartRefusesAnInheritedSocketLegionYAMLDoesNotName(t *testing.T) {
	for _, probe := range []struct {
		name      string
		bind      string
		otherPort bool
		notSocket bool
		want      func(held, configured int) []string
	}{
		{
			name: "another port", otherPort: true,
			want: func(held, configured int) []string {
				return []string{fmt.Sprintf("port=%d does not match", configured), "LEGION_LISTEN_FD=3", "127.0.0.1:" + strconv.Itoa(held)}
			},
		},
		{
			name: "another bind", bind: "0.0.0.0",
			want: func(held, _ int) []string {
				return []string{"bind=0.0.0.0 does not match", "LEGION_LISTEN_FD=3", "127.0.0.1:" + strconv.Itoa(held)}
			},
		},
		{
			name: "no socket", notSocket: true,
			want: func(int, int) []string { return []string{"LEGION_LISTEN_FD=3 is not a socket"} },
		},
	} {
		t.Run(probe.name, func(t *testing.T) {
			legions := legionState(t)
			descriptor, port := heldSocket(t)
			if probe.notSocket {
				var err error
				if descriptor, err = os.CreateTemp(t.TempDir(), "not-a-socket"); err != nil {
					t.Fatal(err)
				}
			}
			configured := port
			if probe.otherPort {
				if configured++; configured > 65535 {
					configured = port - 1
				}
			}
			config := legionConfig(t, "LEGION", configured)
			if probe.bind != "" {
				appendTo(t, config, "bind: "+probe.bind+"\n")
			}

			code, stderr := startOnDescriptor(t, config, descriptor)

			if code != 1 {
				t.Fatalf("exit code = %d, want 1; stderr = %q", code, stderr)
			}
			for _, want := range probe.want(port, configured) {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want it to name %q", stderr, want)
				}
			}
			if _, ok, err := registry.Find(legions, "LEGION"); err != nil || ok {
				t.Fatalf("Find(LEGION) = %v, %v; want the refused start to have claimed nothing", ok, err)
			}
		})
	}
}

func heldSocket(t *testing.T) (*os.File, int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold a loopback port: %v", err)
	}
	file, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		t.Fatalf("take the held socket's descriptor: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file, listener.Addr().(*net.TCPAddr).Port
}

func startOnDescriptor(t *testing.T, config string, descriptor *os.File) (int, string) {
	t.Helper()
	command := exec.Command(legionCopy(t), "start", "--config", config)
	command.Env = append(os.Environ(), testMainEnv+"=1", "LEGION_LISTEN_FD=3")
	command.ExtraFiles = []*os.File{descriptor}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	err := command.Start()
	_ = descriptor.Close()
	if err != nil {
		t.Fatalf("start legion: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()
	select {
	case <-exited:
	case <-testwait.Context(t).Done():
		_ = command.Process.Kill()
		<-exited
		t.Fatalf("legion start did not exit before its testwait bound expired; stderr = %q", stderr.String())
	}
	return command.ProcessState.ExitCode(), stderr.String()
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestAStartsLogDrainEndsInsideItsStopWindowWhileItsOutputIsHeld(t *testing.T) {
	const (
		window      = standInStop + 7*time.Second
		heldStart   = 3 * time.Second
		exitAfter   = 500 * time.Millisecond
		failedWrite = 5 * time.Second
	)
	for _, row := range []struct {
		name   string
		signal syscall.Signal
		held   bool
		fails  bool
		grace  time.Duration
	}{
		{name: "a SIGTERM to a serving daemon", signal: syscall.SIGTERM, grace: window},
		{name: "a SIGINT to a serving daemon", signal: syscall.SIGINT, grace: window},
		{name: "a SIGTERM while its start reads its configuration", signal: syscall.SIGTERM, held: true, grace: window},
		{name: "a Serve failure, then a SIGTERM whose kill comes later", signal: syscall.SIGTERM, fails: true, grace: window},
		{name: "a Serve failure, then a SIGTERM whose kill comes sooner", signal: syscall.SIGTERM, fails: true, grace: 3500 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			legionState(t)
			config := legionConfig(t, "LEGION", 13370)
			body, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			if row.held {
				config = filepath.Join(filepath.Dir(config), "legion-fifo.yaml")
				if err := syscall.Mkfifo(config, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			command := exec.Command(legionCopy(t), "start", "--config", config)
			command.Env = append(os.Environ(), testMainEnv+"=1", testHeldLinesEnv+"="+row.grace.String())
			var logs testlog.Buffer
			command.Stdout, command.Stderr = &logs, &logs
			if err := command.Start(); err != nil {
				t.Fatalf("start legion: %v", err)
			}
			exited := make(chan struct{})
			go func() {
				_ = command.Wait()
				close(exited)
			}()
			t.Cleanup(func() {
				_ = command.Process.Kill()
				<-exited
			})
			running := func() bool {
				select {
				case <-exited:
					t.Fatalf("legion start exited before its signal: %s", logs.String())
				default:
				}
				return true
			}
			var writer *os.File
			if row.held {
				// A FIFO opened to write without blocking opens only once a reader has it open.
				writer = testwait.Until(t, "legion start to open its configuration's FIFO", func() (*os.File, bool) {
					file, err := os.OpenFile(config, os.O_WRONLY|syscall.O_NONBLOCK, 0)
					return file, running() && err == nil
				})
			} else {
				testwait.Eventually(t, "legion start to serve", func() bool { return running() && strings.Contains(logs.String(), standInServes) })
			}
			var failed time.Time
			if row.fails {
				failed = time.Now()
				if err := command.Process.Signal(syscall.SIGUSR2); err != nil {
					t.Fatalf("fail legion start's stand-in: %v", err)
				}
				testwait.Eventually(t, "a second of the stop the Serve failure began", func() bool { return running() && time.Since(failed) >= time.Second })
			}
			signalled := time.Now()
			if err := command.Process.Signal(row.signal); err != nil {
				t.Fatalf("signal legion start: %v", err)
			}
			if row.held {
				testwait.Eventually(t, "the start held past its signal", func() bool { return time.Since(signalled) >= heldStart })
				if _, err := writer.Write(body); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Receive(t, "legion start to exit after its signal", exited)
			at := time.Now()
			want := 0
			if row.fails {
				want = 1
			}
			if code := command.ProcessState.ExitCode(); code != want {
				t.Fatalf("legion start exited %d after its %s, want %d: %s", code, row.signal, want, logs.String())
			}
			// From the child's own lines, not from the sends above, which a signal's arrival and the
			// stand-in's stop follow by however long the machine takes to deliver them.
			began := loggedTime(t, logs.String(), standInStopBegins)
			arrived := loggedTime(t, logs.String(), signalArrived)
			end := began.Add(failedWrite)
			if row.signal == syscall.SIGTERM {
				end = arrived.Add(row.grace - exitAfter)
			}
			if row.fails && began.Add(failedWrite).Before(end) {
				end = began.Add(failedWrite)
			}
			if at.Before(end) || !at.Before(end.Add(exitAfter)) {
				t.Fatalf("legion start exited %s after its %s arrived, want from %s to %s: %s", at.Sub(arrived), row.signal, end.Sub(arrived), end.Add(exitAfter).Sub(arrived), logs.String())
			}
		})
	}
}

// loggedTime is the time, in RFC 3339, that the line of logs that begins with marker names after it.
func loggedTime(t *testing.T, logs, marker string) time.Time {
	t.Helper()
	for line := range strings.Lines(logs) {
		if stamp, ok := strings.CutPrefix(strings.TrimSpace(line), marker); ok {
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				t.Fatalf("read the time of %q: %v", line, err)
			}
			return at
		}
	}
	t.Fatalf("legion start wrote no line that begins %q: %s", marker, logs)
	return time.Time{}
}

const (
	standInServes = "legion daemon stand-in serves until its stop"
	standInStop   = 3 * time.Second
	// standInStopBegins and signalArrived begin the lines the held-lines start writes, each with a
	// time after it: when the stand-in's stop began, just before it opens the stop window, and
	// when a signal that the window took arrived.
	standInStopBegins = "legion daemon stand-in's stop begins at "
	signalArrived     = "legion start's stop window took a signal that arrived at "
)

func startWithItsLinesHeld(window string) int {
	logs := os.Stderr
	grace, err := time.ParseDuration(window)
	if err != nil || grace <= 0 {
		fmt.Fprintf(logs, "TestMain: %s is %q, which is no duration\n", testHeldLinesEnv, window)
		return 2
	}
	runDaemon = func(ctx context.Context, _ configpkg.Config, log *slog.Logger, _ net.Listener, _ string, stopBegan func()) error {
		failure := make(chan os.Signal, 1)
		signal.Notify(failure, syscall.SIGUSR2)
		log.Info(standInServes)
		var served error
		select {
		case <-ctx.Done():
		case <-failure:
			served = errors.New("serve the API on the stand-in's address: its socket failed")
		}
		fmt.Fprintf(logs, "%s%s\n", standInStopBegins, time.Now().Format(time.RFC3339Nano))
		stopBegan()
		lines := time.NewTicker(100 * time.Millisecond)
		defer lines.Stop()
		stopped := time.After(standInStop)
		for {
			select {
			case <-stopped:
				return served
			case <-lines.C:
				eventline.APIErrorCode("standInStop", "CONSUMER.INFO", 10014)
			}
		}
	}
	read, held, err := eventlinetest.FullPipe()
	if err != nil {
		fmt.Fprintln(logs, "TestMain: hold the Log's output:", err)
		return 2
	}
	os.Stderr = held
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	kill := killAfterSIGTERM(ctx, grace)
	startLines.Watch(ctx, func(arrived time.Time) time.Time {
		fmt.Fprintf(logs, "%s%s\n", signalArrived, arrived.Format(time.RFC3339Nano))
		return kill(arrived)
	})
	code := run(ctx, os.Args, os.Stdout, logs)
	stop()
	runtime.KeepAlive(read)
	return code
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		t.Fatalf("write %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestStopRemovesTheEntryOfADaemonThatIsGone(t *testing.T) {
	legions := legionState(t)
	claim(t, legions, registry.Entry{
		Team: "LEGION", ConfigPath: "/srv/legion.yaml", PID: reapedPID(t), Port: 13370,
		Bind: "127.0.0.1", StartedAt: time.Now().UTC(),
	})

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "stop", "--config", legionConfig(t, "LEGION", 13370)}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr = %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "not running") {
		t.Fatalf("stdout = %q, want it to say the legion is not running", out.String())
	}
	if _, ok, err := registry.Find(legions, "LEGION"); err != nil || ok {
		t.Fatalf("Find after the stop = %v, %v, want the stale entry gone", ok, err)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestStatusDialsTheAddressTheLegionRecorded(t *testing.T) {
	for _, probe := range []struct {
		name   string
		serve  string
		record string
	}{
		{name: "a bind that is not 127.0.0.1", serve: "127.0.0.2", record: "127.0.0.2"},
		{name: "every interface", serve: "127.0.0.1", record: "0.0.0.0"},
	} {
		t.Run(probe.name, func(t *testing.T) {
			legions := legionState(t)
			port := healthzOn(t, probe.serve)
			claim(t, legions, registry.Entry{
				Team: "LEGION", ConfigPath: "/srv/legion.yaml", PID: runningLegion(t), Port: port,
				Bind: probe.record, StartedAt: time.Now().UTC(),
			})

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "status", "LEGION"}, &out, &errb)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr = %q", code, errb.String())
			}
			if !strings.Contains(out.String(), "running") || !strings.Contains(out.String(), "healthy") {
				t.Fatalf("stdout = %q, want the legion reported running and healthy", out.String())
			}
		})
	}
}

func usageOf(help string, words ...string) bool {
	line, _, _ := strings.Cut(help, "\n")
	fields := strings.Fields(line)
	return len(fields) >= 2+len(words) && slices.Equal(fields[:2+len(words)], append([]string{"usage:", "legion"}, words...))
}

//nolint:paralleltest // it sets the package variable revision.
func TestVersionNamesTheLinkedRevision(t *testing.T) {
	linked := revision
	t.Cleanup(func() { revision = linked })
	revision = "0123456789abcdef0123456789abcdef01234567"

	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "version"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	got := out.String()
	if !strings.HasPrefix(got, "legion ") || !strings.HasSuffix(got, " commit "+revision+"\n") {
		t.Fatalf("stdout = %q, want \"legion <version> commit %s\\n\"", got, revision)
	}
}

//nolint:paralleltest // it sets the package variables piEnvoyVersion and piLegionVersion.
func TestVersionNamesTheLinkedPluginsOnlyWhenBothAreLinked(t *testing.T) {
	linkedLegion, linkedEnvoy := piLegionVersion, piEnvoyVersion
	t.Cleanup(func() { piLegionVersion, piEnvoyVersion = linkedLegion, linkedEnvoy })

	for _, tc := range []struct {
		name            string
		legion, envoy   string
		wantPluginsLine bool
	}{
		{"neither linked", "", "", false},
		{"pi-legion alone", "9.7.0", "", false},
		{"pi-envoy alone", "", "9.6.1", false},
		{"both linked", "9.7.0", "9.6.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			piLegionVersion, piEnvoyVersion = tc.legion, tc.envoy
			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "version"}, &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s", code, errb.String())
			}
			lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
			hasPlugins := len(lines) == 2 && lines[1] == "plugins @sjawhar/pi-legion "+tc.legion+" @sjawhar/pi-envoy "+tc.envoy
			if hasPlugins != tc.wantPluginsLine || (!tc.wantPluginsLine && len(lines) != 1) {
				t.Fatalf("stdout = %q, want a plugins line: %t", out.String(), tc.wantPluginsLine)
			}
		})
	}
}

func TestStateAddressDialsLoopbackForAWildcardBind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "legion.yaml")
	body := "project: DEMO\nbind: 0.0.0.0\nport: 13370\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\nstate_dir: " + dir + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write the config: %v", err)
	}

	address, _, err := stateAddress(path, 0)
	if err != nil {
		t.Fatalf("stateAddress: %v", err)
	}
	if address != "127.0.0.1:13370" {
		t.Fatalf("address = %q, want 127.0.0.1:13370", address)
	}
}

func workflowConfig(t *testing.T, port int, extra string) (path, marker string) {
	t.Helper()
	omp, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_OMP_PATH", omp)
	t.Setenv("LEGION_GH_PATH", omp)
	dir := t.TempDir()
	leadPathWithLauncherDir(t, filepath.Join(dir, "state"))
	marker = filepath.Join(dir, "private-key-command-ran")
	command := "touch " + shellprefix.Literal(marker) + "; exit 1"
	body := fmt.Sprintf(`project: DEMO
port: %d
postgres_dsn: postgres://legion:legion@127.0.0.1:1/legion
state_dir: %s
operator_token_file: ./operator-token
dispatch_url: https://dispatch.test
dispatch_token_file: ./dispatch-token
dispatch_token_broker: true
nats_urls: [nats://127.0.0.1:4222]
projects:
  DEMO: {}
github_apps:
  implement: { app_id: "1", private_key_command: %q }
  review: { app_id: "2", private_key_command: %q }
%s`, port, filepath.Join(dir, "state"), command, command, extra)
	path = filepath.Join(dir, "legion.yaml")
	for name, contents := range map[string]string{path: body, filepath.Join(dir, "operator-token"): "operator-token\n", filepath.Join(dir, "dispatch-token"): "dispatch-token\n"} {
		if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return path, marker
}

const tmuxCapabilityGaps = "capability secrets is open: the tmux runtime enrolls no process with the secrets broker; to record a decision, add to legion.yaml: capabilities.decided.secrets: \"<reason>\"\n" +
	"capability resource-limits is open: the tmux runtime sets no requests or limits on a pane; to record a decision, add to legion.yaml: capabilities.decided.resource-limits: \"<reason>\"\n"

const tmuxPauseUnavailable = "pause unavailable: runtime: tmux\n"

func productionCheckTesterLine(key string) string {
	return "projects." + key + ".production_check: tester — a merge that closes one of its issues opens a production check the tester works\n"
}

func defaultStepsTodayLine(key string) string {
	return "projects." + key + ".default_steps: [planner, implementer, tester, reviewer, acceptance:owner] — a task whose plan block names neither steps nor a sub-owner, and the one task of an issue whose owner gives no plan or whose experiment's group takes none, runs these steps, then Legion's merge, with its retro beside it\n"
}

func projectLines(key string) string {
	return productionCheckTesterLine(key) + defaultStepsTodayLine(key)
}

func deploysIgnoredLine(key string) string {
	return "projects." + key + ".deploys is set and ignored: the daemon no longer wakes a production check from a deploy run, so the workflows this key names configure nothing; remove it from the deployment's legion.yaml\n"
}

var demoProjectLines = projectLines("DEMO")

const modelsNoneLine = "models: none\n"

var demoCheckConfigOK = "Config OK: project=DEMO design-gate-steps=spec\n" + demoProjectLines + modelsNoneLine

const tmuxCheckKeys = `project: DEMO
port: 13370
postgres_dsn: postgres://legion:legion@127.0.0.1:1/legion
operator_token_file: ./operator-token
github_apps:
  implement: { app_id: "1", private_key: implement-test-key }
  review: { app_id: "2", private_key: review-test-key }
`

const kubernetesCheckKeys = `project: DEMO
postgres_dsn: postgres://legion:legion@127.0.0.1:1/legion
bind: 10.0.0.5
daemon_url: http://10.0.0.5:13370
envoy_url: http://envoy-listener.internal.example:9020
envoy_token_file: ./envoy-token
operator_token_file: ./operator-token
dispatch_url: https://dispatch.internal.example
dispatch_token_broker: true
nats_urls: [nats://nats.internal.example:4222]
github_apps:
  implement: { app_id: "1", private_key_command: "exit 1" }
  review: { app_id: "2", private_key_command: "exit 1" }
`

const kubernetesCheckRuntime = `runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
    storage_class: gp2
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    kubeconfig: ./kubeconfig
    context: legion-daemon
    agent_secrets: {url: https://secrets.internal.example, token_file: /var/run/legion/agent-secrets-token/token, exchange_audience: legion-broker-exchange}
`

const checkConfigKubeconfig = `apiVersion: v1
kind: Config
clusters: [{name: example, cluster: {server: "https://192.0.2.20:6443"}}]
users: [{name: legion-daemon, user: {token: placeholder}}]
contexts: [{name: legion-daemon, context: {cluster: example, user: legion-daemon, namespace: legion}}]
current-context: legion-daemon
`

func projectsConfig(t *testing.T, projects string) string {
	t.Helper()
	omp, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_OMP_PATH", omp)
	t.Setenv("LEGION_GH_PATH", omp)
	dir := t.TempDir()
	path := filepath.Join(dir, "legion.yaml")
	leadPathWithLauncherDir(t, filepath.Join(dir, "state"))
	body := fmt.Sprintf("state_dir: %s\n%s%s", filepath.Join(dir, "state"), tmuxCheckKeys, projects)
	for name, contents := range map[string]string{path: body, filepath.Join(dir, "operator-token"): "operator-token\n"} {
		if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return path
}

const twoProjectsWithDeploys = "projects:\n" +
	"  DEMO:\n    deploys:\n      - {repo: acme/infra, workflow: .github/workflows/envoy.yaml, step: Apply}\n" +
	"  OTHER:\n    deploys: []\n"

//nolint:paralleltest // it sets environment variables of the whole process (legionState); it runs `legion start` in this process, which replaces the process's default logger.
func TestStartLogsEachConfigurationWarningOnceAsItBoots(t *testing.T) {
	legions := legionState(t)
	claim(t, legions, registry.Entry{
		Team: "DEMO", ConfigPath: "/srv/legion.yaml", PID: runningLegion(t), Port: 13370,
		Bind: "127.0.0.1", StartedAt: time.Now().UTC(),
	})

	for _, retired := range []string{"", "role_prompt_files: {planner: ./planner.md}\n"} {
		var errb bytes.Buffer
		if code := start(context.Background(), projectsConfig(t, twoProjectsWithDeploys+retired), &errb); code != 1 {
			t.Fatalf("exit code = %d, want 1 (the team is held); stderr %q", code, errb.String())
		}
		for _, key := range []string{"DEMO", "OTHER"} {
			line := strings.TrimSuffix(deploysIgnoredLine(key), "\n")
			if count := strings.Count(errb.String(), line); count != 1 {
				t.Errorf("the boot log carries %s's warning %d times, want once: %s", key, count, errb.String())
			}
		}
		var notices []string
		for line := range strings.Lines(errb.String()) {
			var record struct{ Level, Msg string }
			if json.Unmarshal([]byte(line), &record) == nil && record.Level == "WARN" && strings.Contains(record.Msg, "role_prompt_files") {
				notices = append(notices, record.Msg)
			}
		}
		if retired == "" {
			if len(notices) != 0 {
				t.Errorf("the boot of a file without role_prompt_files warned %q, want no warning naming it", notices)
			}
			continue
		}
		if len(notices) != 1 {
			t.Fatalf("the boot log carries %d warnings naming role_prompt_files, want one: %s", len(notices), errb.String())
		}
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckPrintsEachProjectsProductionCheck(t *testing.T) {
	legionState(t)
	config := projectsConfig(t, "projects:\n  DEMO: {}\n  OTHER:\n    production_check: off\n")

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	want := "Config OK: project=DEMO design-gate-steps=spec\n" + demoProjectLines +
		"projects.OTHER.production_check: off — a merge that closes one of its issues opens no production check\n" + defaultStepsTodayLine("OTHER") +
		modelsNoneLine + tmuxCapabilityGaps + tmuxPauseUnavailable
	if code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckPrintsEachProjectsDefaultSteps(t *testing.T) {
	legionState(t)
	config := projectsConfig(t, "projects:\n  DEMO: {}\n  OTHER:\n    default_steps: [implementer, reviewer, tester]\n")

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	const runs = " — a task whose plan block names neither steps nor a sub-owner, and the one task of an issue whose owner gives no plan or whose experiment's group takes none, runs these steps, then Legion's merge, with its retro beside it\n"
	want := "Config OK: project=DEMO design-gate-steps=spec\n" +
		productionCheckTesterLine("DEMO") + "projects.DEMO.default_steps: [planner, implementer, tester, reviewer, acceptance:owner]" + runs +
		productionCheckTesterLine("OTHER") + "projects.OTHER.default_steps: [implementer, reviewer, tester]" + runs +
		modelsNoneLine + tmuxCapabilityGaps + tmuxPauseUnavailable
	if code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}

	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		config := projectsConfig(t, "projects:\n  DEMO: {}\n  OTHER:\n    default_steps: [implementer, \""+joined+"\"]\n")
		out.Reset()
		errb.Reset()
		code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
		want := "legion config check: projects.OTHER.default_steps: task default runs the steps " + joined +
			" together, at steps 2 to 3. This release of Legion does not carry it out yet.\n"
		if code != 1 || out.Len() != 0 || errb.String() != want {
			t.Fatalf("joined default_steps %s: exit code = %d, stdout %q, stderr %q; want 1, no stdout and %q",
				joined, code, out.String(), errb.String(), want)
		}
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckPrintsEachProjectsWatchedWorkflows(t *testing.T) {
	legionState(t)
	config := projectsConfig(t, "projects:\n  DEMO:\n    watched_workflows:\n"+
		"      - acme/widgets/x.yaml@schedule,push\n      - acme/widgets/y.yml\n  OTHER: {}\n")

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	head := "Config OK: project=DEMO design-gate-steps=spec\n" + demoProjectLines
	entries := `projects.DEMO.watched_workflows: ["acme/widgets/x.yaml@schedule,push", "acme/widgets/y.yml@schedule"] — `
	tail := projectLines("OTHER") + modelsNoneLine + tmuxCapabilityGaps + tmuxPauseUnavailable
	got := out.String()
	line, rest, cut := strings.Cut(strings.TrimPrefix(got, head), "\n")
	if code != 0 || errb.Len() != 0 || !strings.HasPrefix(got, head) || !cut || !strings.HasPrefix(line, entries) || rest != tail {
		t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q, then a line starting %q, then %q", code, got, errb.String(), head, entries, tail)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckPrintsThePlanGuidance(t *testing.T) {
	t.Run("a guidance file beside the configuration", func(t *testing.T) {
		legionState(t)
		config := projectsConfig(t, "projects:\n  DEMO: {}\nplan_guidance: guidance.md\n")
		guidance := filepath.Join(filepath.Dir(config), "guidance.md")
		if err := os.WriteFile(guidance, []byte("Review on another model family.\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

		want := demoCheckConfigOK +
			"plan_guidance: " + guidance + " — each owner's system prompt carries this guidance after its addressing; Legion requires none of it\n" +
			tmuxCapabilityGaps + tmuxPauseUnavailable
		if code != 0 || out.String() != want || errb.Len() != 0 {
			t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
		}
	})

	t.Run("a guidance file that does not exist", func(t *testing.T) {
		legionState(t)
		config := projectsConfig(t, "projects:\n  DEMO: {}\nplan_guidance: guidance.md\n")
		guidance := filepath.Join(filepath.Dir(config), "guidance.md")

		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

		want := "legion config check: plan guidance file " + guidance + " could not be read"
		if code != 1 || !strings.HasPrefix(errb.String(), want) {
			t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1 and stderr starting %q", code, out.String(), errb.String(), want)
		}
	})

	t.Run("a guidance file over the bound", func(t *testing.T) {
		legionState(t)
		config := projectsConfig(t, "projects:\n  DEMO: {}\nplan_guidance: guidance.md\n")
		guidance := filepath.Join(filepath.Dir(config), "guidance.md")
		if err := os.WriteFile(guidance, []byte(strings.Repeat("g", configpkg.PlanGuidanceMaxBytes+1)), 0o600); err != nil {
			t.Fatal(err)
		}

		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

		want := "legion config check: plan_guidance names " + guidance + ", which holds more than"
		if code != 1 || !strings.HasPrefix(errb.String(), want) {
			t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1 and stderr starting %q", code, out.String(), errb.String(), want)
		}
	})
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckValidatesAndStartsNothing(t *testing.T) {
	legions := legionState(t)
	config, marker := workflowConfig(t, 13370, "")

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	if code != 0 {
		t.Fatalf("legion config check = %d, stderr %q", code, errb.String())
	}
	if want := demoCheckConfigOK + tmuxCapabilityGaps + tmuxPauseUnavailable; out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the private_key_command ran (marker stat: %v)", err)
	}
	if _, found, err := registry.Find(legions, "DEMO"); err != nil || found {
		t.Fatalf("registry.Find = %v, %v, want no entry: a check takes no team", found, err)
	}
}

func TestStartRefusesAConfigurationGivenAsAnArgument(t *testing.T) {
	for _, command := range []string{"config check", "start", "stop", "state", "probe-boot"} {
		t.Run(command, func(t *testing.T) {
			legionState(t)
			config, _ := workflowConfig(t, 13370, "")
			dir := filepath.Dir(config)
			if err := os.Rename(config, filepath.Join(dir, "legion.yaml")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("worker_cap: [\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(dir)

			var out, errb bytes.Buffer
			argv := append(append([]string{"legion"}, strings.Fields(command)...), "broken.yaml")
			code := run(context.Background(), argv, &out, &errb)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2; stdout %q stderr %q", code, out.String(), errb.String())
			}
			if out.Len() != 0 {
				t.Fatalf("stdout = %q, want nothing: ./legion.yaml was not the file named", out.String())
			}
			want := "legion " + command + `: unexpected argument "broken.yaml"; name the configuration with --config <file>` + "\n" +
				"Run 'legion " + command + " --help' for usage.\n"
			if errb.String() != want {
				t.Fatalf("stderr = %q, want %q", errb.String(), want)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckWarnsOnAnAcceptedKeyAndExitsZero(t *testing.T) {
	legionState(t)
	for _, key := range []struct{ name, line string }{
		{"max_fix_attempts", "max_fix_attempts: 3\n"},
		{"controller_only_exchange", "controller_only_exchange: true\n"},
		{"role_prompt_files", "role_prompt_files: {planner: ./planner.md}\n"},
	} {
		config, marker := workflowConfig(t, 13370, key.line)

		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

		head, tail := "Config OK: project=DEMO design-gate-steps=spec\n", demoProjectLines+modelsNoneLine+tmuxCapabilityGaps+tmuxPauseUnavailable
		warning, opens := strings.CutPrefix(out.String(), head)
		warning, closes := strings.CutSuffix(warning, tail)
		if code != 0 || !opens || !closes || strings.Count(warning, "\n") != 1 || !strings.HasSuffix(warning, "\n") ||
			!strings.Contains(warning, key.name) || errb.Len() != 0 {
			t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q, one warning line naming %s, then %q", code, out.String(), errb.String(), head, key.name, tail)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("the private_key_command ran (marker stat: %v)", err)
		}
	}
}

//nolint:paralleltest // it sets environment variables of the whole process.
func TestConfigCheckRefusesWhatBootRefuses(t *testing.T) {
	legionState(t)
	for _, tc := range []struct {
		name   string
		extra  string
		change func(t *testing.T, dir string)
		says   func(dir string) string
	}{
		{"a missing operator token file", "", func(t *testing.T, dir string) { remove(t, filepath.Join(dir, "operator-token")) },
			func(dir string) string {
				return "legion config check: operator_token_file names a file that could not be read: it does not exist\n"
			}},
		{"no operator token file", "", func(t *testing.T, dir string) {
			rewrite(t, filepath.Join(dir, "legion.yaml"), "operator_token_file: ./operator-token\n", "")
		},
			func(string) string {
				return "legion config check: operator_token_file is required: the operator routes that spawn and drive claims authenticate against the bearer it names\n"
			}},
		{"a missing Dispatch token file", "", func(t *testing.T, dir string) { remove(t, filepath.Join(dir, "dispatch-token")) },
			func(dir string) string {
				return "legion config check: dispatch_token_file names a file that could not be read: it does not exist\n"
			}},
		{"a missing instructions file", "instructions: ./instructions.md\n", func(*testing.T, string) {},
			func(dir string) string {
				return "legion config check: instructions file " + filepath.Join(dir, "instructions.md") + " could not be read: "
			}},
		{"no OMP invocation", "", func(t *testing.T, _ string) { t.Setenv("LEGION_OMP_PATH", "") },
			func(string) string {
				return "legion config check: omp_invocation is not set: set it to 'mise x <tool> -- omp', or set LEGION_OMP_PATH to an absolute executable path\n"
			}},
		{"a script as the first gh on PATH", "", func(t *testing.T, dir string) {
			shims := filepath.Join(dir, "shims")
			if err := os.MkdirAll(shims, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := execfile.Write(filepath.Join(shims, "gh"), []byte("#!/bin/bash\nexec knives gh -- \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			fixtureenv.Unset(t, "LEGION_GH_PATH")
			t.Setenv("PATH", shims+string(os.PathListSeparator)+os.Getenv("PATH"))
			leadPathWithLauncherDir(t, filepath.Join(dir, "state"))
		},
			func(dir string) string {
				return "legion config check: the first gh on PATH, " + filepath.Join(dir, "shims", "gh") + ", is a script, not the real gh"
			}},
		{"a postgres_dsn pgx cannot parse", "", func(t *testing.T, dir string) {
			replaceLine(t, filepath.Join(dir, "legion.yaml"), "postgres_dsn: ",
				"postgres_dsn: postgres://legion-reader@127.0.0.1:1/legion?token=planted-query-token-4193&pool_max_conns=not-a-number")
		},
			func(string) string {
				return "legion config check: connect to Postgres: postgres_dsn (or LEGION_POSTGRES_DSN) cannot be parsed as a Postgres DSN; the driver's error is not printed, since it quotes the DSN\n"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, marker := workflowConfig(t, 13370, tc.extra)
			dir := filepath.Dir(config)
			tc.change(t, dir)

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			for _, never := range []string{"legion-reader", "planted-query-token-4193"} {
				if strings.Contains(errb.String(), never) {
					t.Fatalf("stderr %q holds %q, which the URL rule removes", errb.String(), never)
				}
			}
			if want := tc.says(dir); code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), want) {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1 and stderr starting %q", code, out.String(), errb.String(), want)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the private_key_command ran (marker stat: %v)", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "state")); !os.IsNotExist(err) {
				t.Fatalf("the check created the state directory (stat: %v)", err)
			}
		})
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func rewrite(t *testing.T, path, old, replacement string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(body), old) {
		t.Fatalf("%s does not hold %q (%v)", path, old, err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(body), old, replacement, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func replaceLine(t *testing.T, path, prefix, line string) {
	t.Helper()
	body, err := os.ReadFile(path)
	start := strings.Index(string(body), "\n"+prefix)
	if err != nil || start < 0 {
		t.Fatalf("%s holds no line starting %q (%v)", path, prefix, err)
	}
	end := strings.IndexByte(string(body[start+1:]), '\n')
	if end < 0 {
		end = len(body) - start - 1
	}
	replaced := string(body[:start+1]) + line + string(body[start+1+end:])
	if err := os.WriteFile(path, []byte(replaced), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestConfigCheckReadsTheDaemonNATSSeedAsBootDoes(t *testing.T) {
	legionState(t)
	paneSeed, paneUser := testnkeys.User(t)
	daemonSeed, daemonUser := testnkeys.User(t)
	for _, tc := range []struct {
		name     string
		contents string
		mode     os.FileMode
		refusal  func(path string) string
	}{
		{"a missing file", "", 0, func(string) string {
			return "nats_daemon_nkey_seed_file names a file that could not be read: it does not exist\n"
		}},
		{"a file others can read", daemonSeed + "\n", 0o644, func(path string) string {
			return "nats_daemon_nkey_seed_file " + path + " is readable by its group or others (mode 0644); chmod 0600 it\n"
		}},
		{"a file holding no seed", "SUNOTASEED\n", 0o600, func(path string) string {
			return "nats_daemon_nkey_seed_file (" + path + ") does not hold a valid nkey seed"
		}},
		{"a user seed only its owner can read", daemonSeed + "\n", 0o600, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, marker := workflowConfig(t, 13370, "nats_daemon_nkey_seed_file: ./nats-daemon-seed\n")
			path := filepath.Join(filepath.Dir(config), "nats-daemon-seed")
			if tc.mode != 0 {
				if err := execfile.Write(path, []byte(tc.contents), tc.mode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("NATS_NKEY_SEED", paneSeed)
			t.Setenv("NATS_DAEMON_NKEY_SEED", "hunter2")

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			if printed := out.String() + errb.String(); strings.Contains(printed, daemonSeed) || strings.Contains(printed, paneSeed) {
				t.Fatalf("the check printed a seed: stdout %q stderr %q", out.String(), errb.String())
			}
			if tc.refusal == nil {
				if want := "Config OK: project=DEMO design-gate-steps=spec nats-nkey-user=" + paneUser + " nats-daemon-nkey-user=" + daemonUser + "\n" + demoProjectLines + modelsNoneLine + tmuxCapabilityGaps + tmuxPauseUnavailable; code != 0 || out.String() != want || errb.Len() != 0 {
					t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
				}
			} else if want := "legion config check: " + tc.refusal(path); code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), want) {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1 and stderr starting %q", code, out.String(), errb.String(), want)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the private_key_command ran (marker stat: %v)", err)
			}
		})
	}
}

func TestConfigCheckNamesTheAccountOfTheDaemonsServiceToken(t *testing.T) {
	legionState(t)
	paneSeed, paneUser := testnkeys.User(t)
	daemonSeed := testnkeys.UserSeed(t)
	const account = "system:serviceaccount:legion-example:legion-daemon"
	token := testnkeys.ServiceToken(account, time.Now().Add(time.Hour))
	for _, tc := range []struct {
		name     string
		extra    string
		variable bool
		refusal  string
	}{
		{name: "the key", extra: "nats_daemon_service_token_file: ./nats-token\n"},
		{name: "the variable", variable: true},
		{name: "the key beside nats_daemon_nkey_seed_file",
			extra:   "nats_daemon_service_token_file: ./nats-token\nnats_daemon_nkey_seed_file: ./nats-daemon-seed\n",
			refusal: "nats_daemon_service_token_file and nats_daemon_nkey_seed_file are both set; the daemon's own NATS connection presents one credential, so set one\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, marker := workflowConfig(t, 13370, tc.extra)
			dir := filepath.Dir(config)
			tokenPath := filepath.Join(dir, "nats-token")
			if err := os.WriteFile(tokenPath+".next", []byte(token+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tokenPath+".next", tokenPath); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "nats-daemon-seed"), []byte(daemonSeed+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("NATS_NKEY_SEED", paneSeed)
			if tc.variable {
				t.Setenv("NATS_DAEMON_SERVICE_TOKEN_FILE", tokenPath)
			}

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			printed := out.String() + errb.String()
			for name, credential := range map[string]string{"the service token": token, "the pane seed": paneSeed, "the daemon seed": daemonSeed} {
				if strings.Contains(printed, credential) {
					t.Fatalf("the check printed %s: stdout %q stderr %q", name, out.String(), errb.String())
				}
			}
			if tc.refusal == "" {
				if want := "Config OK: project=DEMO design-gate-steps=spec nats-nkey-user=" + paneUser + " nats-daemon-service-account=" + account + "\n" + demoProjectLines + modelsNoneLine + tmuxCapabilityGaps + tmuxPauseUnavailable; code != 0 || out.String() != want || errb.Len() != 0 {
					t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
				}
			} else if want := "legion config check: " + tc.refusal; code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), want) {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1 and stderr starting %q", code, out.String(), errb.String(), want)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the private_key_command ran (marker stat: %v)", err)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckRefusesWhatTheSandboxRuntimeRefuses(t *testing.T) {
	legionState(t)
	for _, tc := range []struct {
		name, runtime string
		says          func(dir string) string
	}{
		{"an operator pod colliding with Legion's", `    pod:
      volumes: [{name: creds, secret: {name: legion-creds}}]
      volume_mounts: [{volume: creds, mount_path: /var/run/legion/launcher}]
`, func(string) string {
			return "legion config check: runtime.kubernetes.pod.volume_mounts[0].mount_path /var/run/legion/launcher overlaps /var/run/legion/launcher, which Legion mounts in every pod: a mount may be neither at, under, nor above one of Legion's\n"
		}},
		{"an operator mount reaching Legion's roles directory through the image's /var/run link", `    pod:
      volumes: [{name: creds, secret: {name: legion-creds}}]
      volume_mounts: [{volume: creds, mount_path: /run/legion/roles/implementer/private}]
`, func(string) string {
			return "legion config check: runtime.kubernetes.pod.volume_mounts[0].mount_path /run/legion/roles/implementer/private overlaps /var/run/legion/roles (spelled /run/legion/roles/implementer/private against /run/legion/roles, through the worker image's directory links), which Legion mounts in every pod: a mount may be neither at, under, nor above one of Legion's\n"
		}},
		{"a kubeconfig that cannot be read", "    kubeconfig: ./kubeconfig\n", func(dir string) string {
			return "legion config check: read runtime.kubernetes.kubeconfig " + filepath.Join(dir, "kubeconfig") + ": "
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "private-key-command-ran")
			command := "touch " + shellprefix.Literal(marker) + "; exit 1"
			body := fmt.Sprintf(`project: DEMO
postgres_dsn: postgres://legion:legion@127.0.0.1:1/legion
state_dir: %s
bind: 10.0.0.5
daemon_url: http://10.0.0.5:13370
envoy_url: http://envoy-listener.internal.example:9020
envoy_token_file: ./envoy-token
operator_token_file: ./operator-token
dispatch_url: https://dispatch.internal.example
dispatch_token_broker: true
nats_urls: [nats://nats.internal.example:4222]
projects:
  DEMO: {}
github_apps:
  implement: { app_id: "1", private_key_command: %q }
  review: { app_id: "2", private_key_command: %q }
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
    storage_class: gp2
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    agent_secrets: {url: https://secrets.internal.example, token_file: /var/run/legion/agent-secrets-token/token, exchange_audience: legion-broker-exchange}
%s`, filepath.Join(dir, "state"), command, command, tc.runtime)
			config := filepath.Join(dir, "legion.yaml")
			for name, contents := range map[string]string{config: body, "envoy-token": "envoy\n", "operator-token": "operator\n", "dispatch-token": "dispatch\n"} {
				if !filepath.IsAbs(name) {
					name = filepath.Join(dir, name)
				}
				if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			if want := tc.says(dir); code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), want) {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1 and stderr starting %q", code, out.String(), errb.String(), want)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the private_key_command ran (marker stat: %v)", err)
			}
		})
	}
}

func kubernetesCheckConfig(t *testing.T, extra string) string {
	t.Helper()
	dir := t.TempDir()
	body := fmt.Sprintf("state_dir: %s\n%sprojects:\n  DEMO: {}\n%s%s",
		filepath.Join(dir, "state"), kubernetesCheckKeys, kubernetesCheckRuntime, extra)
	config := filepath.Join(dir, "legion.yaml")
	for name, contents := range map[string]string{
		config: body, "envoy-token": "envoy\n", "operator-token": "operator\n", "dispatch-token": "dispatch\n",
		"kubeconfig": checkConfigKubeconfig,
	} {
		if !filepath.IsAbs(name) {
			name = filepath.Join(dir, name)
		}
		if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return config
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckReportsTheConfigurationsCapabilityGaps(t *testing.T) {
	legionState(t)
	const issueSet = "    resources:\n      issue: {cpu: \"4\", memory: 24Gi}\n"
	const pluginsGap = "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"
	for _, tc := range []struct{ name, extra, want string }{
		{"no resources block: both pods at the defaults", "", ""},
		{"the issue pod with one field set, the other the default", "    resources: {issue: {memory: 12Gi}}\n", ""},
		{"the issue pod's disk bound set, its request the default", "    resources: {issue: {ephemeral_storage: 40Gi}}\n", ""},
		{"the issue pod set", issueSet, ""},
		{"the controller at its default under controller: daemon", issueSet + "controller: daemon\n", ""},
		{"secrets decided", "capabilities:\n  decided:\n    secrets: \"dispatch://LEGION-205 enrolls pods later\"\n", ""},
		{"the issue pod requesting less memory than its limit", "    resources: {issue: {memory: 32Gi, memory_request: 8Gi}}\n",
			"resources: Burstable (a request below the limit): the issue pod; every other pod is Guaranteed." +
				" A Burstable issue pod also asks GKE Autopilot for no extended run time: it carries no cluster-autoscaler.kubernetes.io/safe-to-evict annotation," +
				" so it shares a node instead of holding one of its own\n"},
		{"the controller requesting less cpu than its limit", "    resources: {controller: {cpu: 2, cpu_request: 500m}}\ncontroller: daemon\n",
			"resources: Burstable (a request below the limit): the controller's pod; every other pod is Guaranteed\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := kubernetesCheckConfig(t, tc.extra)

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			if want := demoCheckConfigOK + tc.want + defaultCacheLine + pluginsGap; code != 0 || out.String() != want || errb.Len() != 0 {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckNamesTheControllersOwnServiceAccount(t *testing.T) {
	legionState(t)
	const secretsGap = ""
	const pluginsGap = "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"
	for _, tc := range []struct{ name, extra, want string }{
		{"beside the pods' own account", "    pod: {service_account: legion-worker, controller_service_account: legion-controller}\ncontroller: daemon\n",
			"controller service account: the controller's pod runs as legion-controller (runtime.kubernetes.pod.controller_service_account); every other pod runs as legion-worker (runtime.kubernetes.pod.service_account)\n"},
		{"beside no pods' account", "    pod: {controller_service_account: legion-controller}\ncontroller: daemon\n",
			"controller service account: the controller's pod runs as legion-controller (runtime.kubernetes.pod.controller_service_account); every other pod runs as the namespace's default (runtime.kubernetes.pod.service_account is unset)\n"},
		{"beside the pods' own account and the cache's", "    pod: {service_account: legion-worker, controller_service_account: legion-controller}\n    repository_cache: {bucket: example-legion-packs, service_account: legion-cache}\ncontroller: daemon\n",
			"controller service account: the controller's pod runs as legion-controller (runtime.kubernetes.pod.controller_service_account); every other pod but a repository cache's runs as legion-worker (runtime.kubernetes.pod.service_account); a repository cache's pod runs as legion-cache (runtime.kubernetes.repository_cache.service_account)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := kubernetesCheckConfig(t, tc.extra)

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			if want := demoCheckConfigOK + secretsGap + tc.want + defaultCacheLine + pluginsGap; code != 0 || out.String() != want || errb.Len() != 0 {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState, fixtureenv.Unset).
func TestStartCheckConfigTakesTheBrokerSettingWithNoIdentity(t *testing.T) {
	legionState(t)
	fixtureenv.Unset(t, "AGENT_SECRETS_URL", "AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_TOKEN_FILE")
	const pluginsGap = "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"
	const broker = "dispatch_token_broker: true\n"
	const transition = broker + "dispatch_token_transition_file: ./transition-token\n"
	passes := func(string) (int, string, string) { return 0, demoCheckConfigOK + defaultCacheLine + pluginsGap, "" }
	for _, tc := range []struct {
		name, credential string
		token            bool
		want             func(dir string) (code int, stdout, stderr string)
	}{
		{"the setting alone", broker, false, passes},
		{"the setting with a transition file the check reads", transition, true, passes},
		{"the setting with a transition file the check cannot read", transition, false, func(string) (int, string, string) {
			return 1, "", "legion config check: dispatch_token_transition_file names a file that could not be read: it does not exist\n"
		}},
		{"the setting beside dispatch_token_file", "dispatch_token_file: ./dispatch-token\n" + broker, false, func(string) (int, string, string) {
			return 1, "", "legion config check: dispatch_token_file and dispatch_token_broker are both set: under runtime kubernetes the daemon's Dispatch credential is its own pod identity traded at the secrets broker, and each role trades its pod's identity for its own, so nothing reads the file; remove dispatch_token_file\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := kubernetesCheckConfig(t, "")
			dir := filepath.Dir(config)
			rewrite(t, config, "dispatch_token_broker: true\n", tc.credential)
			if tc.token {
				if err := os.WriteFile(filepath.Join(dir, "transition-token"), []byte("dispatch-shared\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			wantCode, wantOut, wantErr := tc.want(dir)
			if code != wantCode || out.String() != wantOut || !strings.HasPrefix(errb.String(), wantErr) || (wantErr == "") != (errb.Len() == 0) {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want %d, stdout %q and stderr starting %q", code, out.String(), errb.String(), wantCode, wantOut, wantErr)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState); it sets the package variables piEnvoyVersion and piLegionVersion.
func TestConfigCheckNamesTheResolvedPluginPair(t *testing.T) {
	legionState(t)
	const claudeSentence = ". Claude Code runs implementer, tester, whose plugin is the worker image's: " +
		"a plugin-contract change for such a role is answered by a new image, not by an install."
	const claudeRoles = "worker_backends: {implementer: claude, tester: claude}\n"
	const pluginCredential = "madeUpPluginUser0123:madeUpPluginPassword0123"
	const pluginSignature = "madeUpSignature0123"
	const privateURL = "https://" + pluginCredential + "@cache.example/pi-legion.tgz?X-Amz-Signature=" + pluginSignature
	for _, tc := range []struct{ name, extra, legion, envoy, want string }{
		{"the file's own pair", "    plugins: {pi_legion: 9.7.0, pi_envoy: 9.6.1}\n", "", "",
			"plugins: @sjawhar/pi-legion 9.7.0 @sjawhar/pi-envoy 9.6.1 (from legion.yaml)\n"},
		{"a private tarball URL, printed without its credential", "    plugins: {pi_legion: \"" + privateURL + "\", pi_envoy: 9.6.1}\n", "", "",
			"plugins: @sjawhar/pi-legion " + api.PluginSourceOf(privateURL) + " @sjawhar/pi-envoy 9.6.1 (from legion.yaml)\n"},
		{"the binary's linked pair, the file setting none", "", "9.7.0", "9.6.1",
			"plugins: @sjawhar/pi-legion 9.7.0 @sjawhar/pi-envoy 9.6.1 (from the binary)\n"},
		{"the file's pair wins over the binary's", "    plugins: {pi_legion: 9.7.1, pi_envoy: 9.6.2}\n", "9.7.0", "9.6.1",
			"plugins: @sjawhar/pi-legion 9.7.1 @sjawhar/pi-envoy 9.6.2 (from legion.yaml)\n"},
		{"the Claude Code roles' plugin is the image's", "    plugins: {pi_legion: 9.7.0, pi_envoy: 9.6.1}\n" + claudeRoles, "", "",
			"plugins: @sjawhar/pi-legion 9.7.0 @sjawhar/pi-envoy 9.6.1 (from legion.yaml)" + claudeSentence + "\n"},
		{"the Claude Code roles are named beside the gap too", claudeRoles, "", "",
			"plugins: none — set runtime.kubernetes.plugins or run a release build; " +
				"a daemon that knows none relaunches no process on another plugin contract" + claudeSentence + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			linkedLegion, linkedEnvoy := piLegionVersion, piEnvoyVersion
			t.Cleanup(func() { piLegionVersion, piEnvoyVersion = linkedLegion, linkedEnvoy })
			piLegionVersion, piEnvoyVersion = tc.legion, tc.envoy

			config := kubernetesCheckConfig(t, tc.extra)
			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			want := demoCheckConfigOK + defaultCacheLine + tc.want
			if code != 0 || out.String() != want || errb.Len() != 0 {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
			}
			pluginUser, pluginPassword, _ := strings.Cut(pluginCredential, ":")
			for _, credential := range []string{pluginUser, pluginPassword, pluginSignature} {
				if strings.Contains(out.String(), credential) {
					t.Errorf("legion config check printed %q, which holds %q", out.String(), credential)
				}
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckNamesTheDerivedProbeBudget(t *testing.T) {
	legionState(t)
	secretsGap := ""
	pluginsGap := "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"
	budgetLine := "image probe: each attempt waits 660s: worker_boot_timeout_seconds (600) + 60s is above slow_command_timeout_seconds (300)\n"

	t.Run("worker_boot_timeout_seconds derives a bound above slow_command_timeout_seconds", func(t *testing.T) {
		config := kubernetesCheckConfig(t, "")
		body, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config, append(body, []byte("worker_boot_timeout_seconds: 600\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
		if want := demoCheckConfigOK + secretsGap + budgetLine + defaultCacheLine + pluginsGap; code != 0 || out.String() != want || errb.Len() != 0 {
			t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
		}
	})

	t.Run("the defaults derive nothing", func(t *testing.T) {
		config := kubernetesCheckConfig(t, "")
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
		if want := demoCheckConfigOK + secretsGap + defaultCacheLine + pluginsGap; code != 0 || out.String() != want || errb.Len() != 0 {
			t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
		}
	})

	t.Run("tmux runs no probe, and prints nothing", func(t *testing.T) {
		config, _ := workflowConfig(t, 13370, "")
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
		if want := demoCheckConfigOK + tmuxCapabilityGaps + tmuxPauseUnavailable; code != 0 || out.String() != want || errb.Len() != 0 {
			t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
		}
	})
}

const defaultCacheLine = "repository cache: a 20Gi volume for each repository a live record names, fetched from GitHub every 10 minutes, kept 168 hours after no live record names it; its container reserves cpu 1, memory 4Gi, ephemeral storage 1Gi under 2Gi\n"

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckNamesTheRepositoryCache(t *testing.T) {
	legionState(t)
	secretsGap := ""
	pluginsGap := "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"
	config := kubernetesCheckConfig(t, "    repository_cache: {volume: 50Gi, refresh_minutes: 5, retain_hours: 24, resources: {cpu: \"2\", memory: 8Gi, memory_request: 4Gi}}\n")
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	cache := "repository cache: a 50Gi volume for each repository a live record names, fetched from GitHub every 5 minutes, kept 24 hours after no live record names it; its container reserves cpu 2, memory 4Gi under 8Gi, ephemeral storage 1Gi under 2Gi\n"
	if want := demoCheckConfigOK + secretsGap + cache + pluginsGap; code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckWarnsOfAnOperatorVolumeOfASlotsForm(t *testing.T) {
	legionState(t)
	secretsGap := ""
	pluginsGap := "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"
	pod := func(name string) string {
		return "    pod:\n      volumes:\n        - {name: " + name + ", config_map: {name: legion-operator-cache}}\n"
	}
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "config", "check", "--config", kubernetesCheckConfig(t, pod("state-implementer-2"))}, &out, &errb)
	warning := "runtime.kubernetes.pod.volumes[0].name state-implementer-2 has the form state-<slot> of a volume Legion gives each slot of a pod, and collides with the state volume of the slot of an agent named implementer-2 wherever an issue's plan names one, and Kubernetes refuses a pod with two volumes of one name: rename the volume\n"
	if want := "Config OK: project=DEMO design-gate-steps=spec\n" + warning + demoProjectLines + modelsNoneLine + secretsGap + defaultCacheLine + pluginsGap; code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("a volume of an agent's slot: exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{"legion", "config", "check", "--config", kubernetesCheckConfig(t, pod("gh-cache"))}, &out, &errb)
	if want := demoCheckConfigOK + secretsGap + defaultCacheLine + pluginsGap; code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("a volume no agent can collide with: exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{"legion", "config", "check", "--config", kubernetesCheckConfig(t, pod("gh-implementer"))}, &out, &errb)
	if want := "legion config check: runtime.kubernetes.pod.volumes[0].name gh-implementer is a volume Legion puts in every pod\n"; code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("a volume of a role's slot: exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (workflowConfig).
func TestStateConfigRunsNoPrivateKeyCommand(t *testing.T) {
	served := `{"daemon":{"project":"DEMO","schemaVersion":7,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"admission":{"cap":2,"active":[],"waiting":[]},"issues":{},"pendingStatusWrites":[]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	}))
	defer server.Close()
	port, err := strconv.Atoi(server.URL[strings.LastIndex(server.URL, ":")+1:])
	if err != nil {
		t.Fatalf("read the test server's port: %v", err)
	}
	config, marker := workflowConfig(t, port, "")

	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "state", "--config", config, "--json"}, &out, &errb); code != 0 {
		t.Fatalf("legion state --config = %d, stderr %q", code, errb.String())
	}
	if out.String() != served {
		t.Fatalf("stdout = %q, want the state served", out.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the private_key_command ran (marker stat: %v)", err)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestStopRunsNoPrivateKeyCommand(t *testing.T) {
	legionState(t)
	config, marker := workflowConfig(t, 13370, "")

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "stop", "--config", config}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "no legion is registered for DEMO") {
		t.Fatalf("legion stop = %d, stderr %q, want 1 naming the unregistered team", code, errb.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the private_key_command ran (marker stat: %v)", err)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestStopPrintsTheLoadersRefusalWithoutURLUserinfo(t *testing.T) {
	for name, credential := range map[string]string{
		"a password and a user name":        "madeUpStopUser0123:madeUpStopPassword0123",
		"a password holding a single quote": "madeUpStopUser0123:madeUpStop'Password0123",
	} {
		t.Run(name, func(t *testing.T) {
			legionState(t)
			config, _ := workflowConfig(t, 13370, "\"https://"+credential+"@cache.example\": 1\n")

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "stop", "--config", config}, &out, &errb)
			if want := "legion stop: unknown key at line "; code != 1 || !strings.HasPrefix(errb.String(), want) ||
				!strings.HasSuffix(errb.String(), ", whose name has no key's shape (lower-case letters, digits and _, from a letter, 40 at most, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits)\n") {
				t.Fatalf("legion stop = %d, stderr %q, want 1 and the unknown key named by its line", code, errb.String())
			}
			for i := 0; i+10 <= len(credential); i++ {
				if strings.Contains(errb.String(), credential[i:i+10]) {
					t.Fatalf("stderr %q holds %q of the URL's userinfo", errb.String(), credential[i:i+10])
				}
			}
		})
	}
}

func TestPlainStateSummarizesThePendingStatusWrites(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"issues":{"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"testing","status":"testing"},` +
		`"LEGION-209":{"key":"LEGION-209","generation":1,"phase":"retro","status":"retro"}}`
	for _, tc := range []struct {
		name, pending, want string
	}{
		{
			name: "two waiting",
			pending: `[{"issue":"LEGION-208","payload":{"status":"testing"},"attempts":3,"nextAt":"2026-09-23T00:01:04Z","lastError":"Dispatch unavailable"},` +
				`{"issue":"LEGION-209","payload":{"status":"retro"},"attempts":0,"nextAt":"2026-09-23T00:00:30Z"}]`,
			want: "pending Dispatch status writes: 2; the oldest, for LEGION-208, has failed 3 attempts, next at 2026-09-23T00:01:04Z: Dispatch unavailable\n",
		},
		{
			name:    "oldest not yet attempted",
			pending: `[{"issue":"LEGION-209","payload":{"status":"retro"},"attempts":0,"nextAt":"2026-09-23T00:00:30Z"}]`,
			want:    "pending Dispatch status writes: 1; the oldest, for LEGION-209, has not run yet, next at 2026-09-23T00:00:30Z\n",
		},
		{name: "none", pending: `[]`, want: "pending Dispatch status writes: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"pendingStatusWrites":` + tc.pending + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

func TestPlainStateSummarizesTheHeldLifecycleRows(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"issues":{"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"implementing","status":"in_progress"},` +
		`"LEGION-209":{"key":"LEGION-209","generation":1,"phase":"done","status":"done"}},"pendingStatusWrites":[]`
	for _, tc := range []struct {
		name, held, want string
	}{
		{
			name: "one",
			held: `[{"id":802,"kind":"supervise","issue":"LEGION-208","waitedSeconds":150,"waitsOn":801}]`,
			want: "held lifecycle rows: 1; the longest waiting, supervise row 802 of LEGION-208, has waited 2m30s behind row 801\n",
		},
		{
			name: "several, the longest waiting first",
			held: `[{"id":811,"kind":"supervise","issue":"LEGION-209","waitedSeconds":3725,"waitsOn":810},` +
				`{"id":812,"kind":"workspace_remove","issue":"LEGION-209","waitedSeconds":3725,"waitsOn":810},` +
				`{"id":802,"kind":"supervise","issue":"LEGION-208","waitedSeconds":150,"waitsOn":801}]`,
			want: "held lifecycle rows: 3; the longest waiting, supervise row 811 of LEGION-209, has waited 1h2m5s behind row 810\n",
		},
		{name: "none", held: `[]`, want: "held lifecycle rows: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"heldOutboxRows":` + tc.held + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

func TestPlainStateSummarizesTheAgentsInAToolCall(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	open := `"step":{"at":"2026-09-23T01:14:00Z","turnStartedAt":"2026-09-23T01:10:00Z","tool":"bash",` +
		`"callId":"toolu_impl_3","argsBytes":128,"argsHash":"9b2e45c0d1f8a673","startedAt":"2026-09-23T01:14:00Z"}`
	ended := `"step":{"at":"2026-09-23T01:12:00Z","turnStartedAt":"2026-09-23T01:10:00Z","tool":"read",` +
		`"callId":"toolu_arch_2","argsBytes":74,"argsHash":"3f7c1a9d62b40e58","startedAt":"2026-09-23T01:11:00Z","endedAt":"2026-09-23T01:12:00Z"}`
	claim := func(session, state, step string) string {
		return `{"session":"` + session + `","state":"` + state + `","pluginContract":0,` + step + `}`
	}
	issue := func(architect, implementer string) string {
		workers := `{}`
		if implementer != "" {
			workers = `{"implementer":{"claim":` + implementer + `,"rounds":1}}`
		}
		return `{"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"implementing","status":"in_progress",` +
			`"architect":` + architect + `,"workers":` + workers + `}}`
	}
	stepping := issue(claim("ses_a", "working", ended), claim("ses_i", "working", open))
	idle := issue(claim("ses_a", "working", ended), "")
	openArchitect := `"step":{"at":"2026-09-22T18:40:00Z","turnStartedAt":"2026-09-22T18:30:00Z","tool":"edit",` +
		`"callId":"toolu_arch_7","argsBytes":96,"argsHash":"5d0e8a1c7b3f2946","startedAt":"2026-09-22T18:40:00Z"}`
	retiredBeside := issue(claim("ses_a", "retired", openArchitect), claim("ses_i", "working", open))
	noneWorking := issue(claim("ses_a", "retired", openArchitect), claim("ses_i", "suspended", open))
	for _, tc := range []struct {
		name, issues, want string
	}{
		{
			name:   "one agent in a call, one whose call ended",
			issues: stepping,
			want:   "agents in a tool call: 1 — LEGION-208 implementer \"bash toolu_impl_3 since 2026-09-23T01:14:00Z\"\n",
		},
		{
			name:   "a working claim in a call beside a retired claim whose record keeps one",
			issues: retiredBeside,
			want:   "agents in a tool call: 1 — LEGION-208 implementer \"bash toolu_impl_3 since 2026-09-23T01:14:00Z\"\n",
		},
		{
			name:   "open calls only on retired and suspended claims",
			issues: noneWorking,
			want:   "agents in a tool call: none\n",
		},
		{name: "every call ended", issues: idle, want: "agents in a tool call: none\n"},
		{name: "no issues", issues: `{}`, want: "agents in a tool call: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + tc.issues + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

func TestPlainStateSummarizesTheOpenProductionChecks(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"admission":{"cap":2,"active":[],"waiting":[]},"pendingStatusWrites":[]`
	closed := `"LEGION-207":{"key":"LEGION-207","generation":1,"phase":"done","status":"done"}`
	oldest := `"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"done","status":"done","check":{"repo":"sjawhar/legion","pullRequest":1301,` +
		`"mergeCommit":"a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0","openedAt":"2026-10-19T09:00:00Z","role":"implementer","looks":2,"lookOpen":false,` +
		`"lastWake":{"kind":"issue.deployed","detail":"run 77 completed 2026-10-19T10:00:00Z","at":"2026-10-19T10:00:05Z"},"nextWakeAt":"2026-11-02T09:00:00Z","last":false}}`
	newer := `"LEGION-209":{"key":"LEGION-209","generation":1,"phase":"done","status":"done","check":{"repo":"sjawhar/legion","pullRequest":1302,` +
		`"mergeCommit":"b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1","openedAt":"2026-10-19T11:00:00Z","role":"tester","looks":1,"lookOpen":false,` +
		`"lastWake":{"kind":"merge","detail":"b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1","at":"2026-10-19T11:00:00Z"},"nextWakeAt":"2026-10-20T11:00:00Z","last":false}}`
	for _, tc := range []struct {
		name, issues, want string
	}{
		{
			name:   "two open, the oldest not the first listed",
			issues: `{` + newer + `,` + closed + `,` + oldest + `}`,
			want:   "open production checks: 2; the oldest, LEGION-208 #1301 at a1b2c3d, worked by the implementer, look 2 woken by issue.deployed at 2026-10-19T10:00:05Z, next look 2026-11-02T09:00:00Z\n",
		},
		{
			name:   "one open",
			issues: `{` + closed + `,` + newer + `}`,
			want:   "open production checks: 1; the oldest, LEGION-209 #1302 at b2c3d4e, worked by the tester, look 1 woken by merge at 2026-10-19T11:00:00Z, next look 2026-10-20T11:00:00Z\n",
		},
		{name: "none open", issues: `{` + closed + `}`, want: "open production checks: none\n"},
		{name: "no issues", issues: `{}`, want: "open production checks: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + tc.issues + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

func TestTheStateLineCountsEachOpenCheckOfAnIssue(t *testing.T) {
	legionState(t)
	first := `{"pullRequest":1301,"mergeCommit":"a1b2c3d4","openedAt":"2026-10-19T09:00:00Z","role":"tester","looks":1}`
	second := `{"pullRequest":1302,"mergeCommit":"b2c3d4e5","openedAt":"2026-10-19T12:00:00Z","role":"tester","looks":1}`
	for _, tc := range []struct{ name, list, want string }{
		{"current daemon", `,"productionChecks":[` + first + `,` + second + `]`, "open production checks: 2; the oldest, LEGION-208 #1301 at a1b2c3d"},
		{"legacy daemon", "", "open production checks: 1; the oldest, LEGION-208 #1302 at b2c3d4e"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"daemon":{"project":"LEGION"},"issues":{"LEGION-208":{"key":"LEGION-208","phase":"verifying","status":"testing","check":`+second+tc.list+`}}}`)
			}))
			defer server.Close()
			t.Setenv("LEGION_DAEMON_URL", server.URL)
			t.Setenv("LEGION_ISSUE", "")
			var out, errb bytes.Buffer
			if code := run(t.Context(), []string{"legion", "state"}, &out, &errb); code != 0 || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state = %d, %q, %q; want line starting with %q", code, out.String(), errb.String(), tc.want)
			}
		})
	}
}

func TestPlainStateSummarizesTheMergeWaits(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	oldest := `"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"reviewing","status":"needs_review",` +
		`"pullRequest":{"repo":"acme/widgets","number":1301,"head":"a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0","state":"open","mergeState":"behind","reviewDecision":"approved"},` +
		`"mergeWait":{"waitsOn":"a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0","mergeState":"behind","stateReadAt":"2026-10-19T09:00:00Z",` +
		`"headUpdatedAt":"2026-10-18T14:00:00Z","checkRuns":2,"toldHead":"a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0","toldState":"behind"}}`
	newer := `"LEGION-209":{"key":"LEGION-209","generation":1,"phase":"reviewing","status":"needs_review",` +
		`"pullRequest":{"repo":"acme/widgets","number":1302,"head":"b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1","state":"open","mergeState":"behind","reviewDecision":"approved"},` +
		`"mergeWait":{"waitsOn":"b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1","mergeState":"behind","stateReadAt":"2026-10-19T09:59:00Z",` +
		`"headUpdatedAt":"2026-10-19T08:00:00Z","checkRuns":4}}`
	noStateNoStamp := `"LEGION-210":{"key":"LEGION-210","generation":1,"phase":"reviewing","status":"needs_review",` +
		`"pullRequest":{"repo":"zeta/tools","number":642,"head":"c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2","state":"open","reviewDecision":"approved"},` +
		`"mergeWait":{"waitsOn":"c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2","checkRuns":0}}`
	alsoNoStateNoStamp := `"LEGION-211":{"key":"LEGION-211","generation":1,"phase":"reviewing","status":"needs_review",` +
		`"pullRequest":{"repo":"zeta/tools","number":643,"head":"d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3","state":"open","reviewDecision":"approved"},` +
		`"mergeWait":{"waitsOn":"d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3","checkRuns":0}}`
	stateNoStamp := `"LEGION-212":{"key":"LEGION-212","generation":1,"phase":"reviewing","status":"needs_review",` +
		`"pullRequest":{"repo":"zeta/tools","number":644,"head":"e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3d4","state":"open","mergeState":"draft","reviewDecision":"approved"},` +
		`"mergeWait":{"waitsOn":"e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3d4","mergeState":"draft",` +
		`"headUpdatedAt":"2026-10-17T10:00:00Z","checkRuns":1}}`
	stampNoState := `"LEGION-214":{"key":"LEGION-214","generation":1,"phase":"reviewing","status":"needs_review",` +
		`"pullRequest":{"repo":"zeta/tools","number":646,"head":"a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6","state":"open","reviewDecision":"approved"},` +
		`"mergeWait":{"waitsOn":"a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6","stateReadAt":"2026-10-19T09:30:00Z",` +
		`"headUpdatedAt":"2026-10-18T12:00:00Z","checkRuns":1}}`
	working := `"LEGION-207":{"key":"LEGION-207","generation":1,"phase":"implementing","status":"in_progress"}`
	ownHead, linkedHead := strings.Repeat("a", 40), strings.Repeat("b", 40)
	linkedSet := `"LEGION-215":{"key":"LEGION-215","generation":1,"phase":"reviewing","status":"needs_review",` +
		`"pullRequest":{"repo":"acme/widgets","number":1310,"head":"` + ownHead + `","state":"open","mergeState":"behind","reviewDecision":"approved"},` +
		`"pullRequests":[{"repo":"acme/deploy","number":77,"head":"` + linkedHead + `","state":"open","mergeState":"behind","reviewDecision":"approved","linked":true},` +
		`{"repo":"acme/widgets","number":1310,"head":"` + ownHead + `","state":"open","mergeState":"behind","reviewDecision":"approved","task":"a","linked":false}],`
	waitsOnLinked := linkedSet + `"mergeWait":{"waitsOn":"` + linkedHead + `","mergeState":"behind","stateReadAt":"2026-10-19T09:15:00Z",` +
		`"headUpdatedAt":"2026-10-18T16:00:00Z","checkRuns":1}}`
	waitsOnOwn := linkedSet + `"mergeWait":{"waitsOn":"` + ownHead + `","mergeState":"behind","stateReadAt":"2026-10-19T09:15:00Z",` +
		`"headUpdatedAt":"2026-10-18T16:00:00Z","checkRuns":1}}`
	sameHeadWait := `{"waitsOn":"` + ownHead + `","mergeState":"behind","stateReadAt":"2026-10-19T09:15:00Z",` +
		`"headUpdatedAt":"2026-10-18T16:00:00Z","checkRuns":1}`
	waitsOnMergingTask := `"LEGION-216":{"key":"LEGION-216","generation":1,"phase":"reviewing","status":"needs_review",` +
		`"pullRequest":{"repo":"acme/widgets","number":1311,"head":"` + ownHead + `","state":"open","mergeState":"behind","reviewDecision":"approved"},` +
		`"pullRequests":[{"repo":"acme/widgets","number":1311,"head":"` + ownHead + `","state":"open","mergeState":"behind","reviewDecision":"approved","task":"a","linked":false},` +
		`{"repo":"acme/widgets","number":1312,"head":"` + ownHead + `","state":"open","mergeState":"behind","reviewDecision":"approved","task":"a","linked":false}],` +
		`"tasks":[{"id":"a","state":"running","needs":[],"kind":"step","position":2,"phase":"reviewing","role":"reviewer","counts":{"pass":1,"rounds":0},` +
		`"pullRequest":{"repo":"acme/widgets","number":1312,"head":"` + ownHead + `","state":"open","mergeState":"behind","reviewDecision":"approved"},` +
		`"mergeWait":` + sameHeadWait + `}],"mergeWait":` + sameHeadWait + `}`
	for _, tc := range []struct {
		name, issues, want string
	}{
		{
			name:   "two waiting, the oldest head not the first listed",
			issues: `{` + newer + `,` + working + `,` + oldest + `}`,
			want:   "merge waits: 2; the oldest head, LEGION-208 #1301, head a1b2c3d, GitHub said behind, read 2026-10-19T09:00:00Z\n",
		},
		{
			name:   "one waiting with a merge state and a read time names the state and the read",
			issues: `{` + working + `,` + newer + `}`,
			want:   "merge waits: 1; the oldest head, LEGION-209 #1302, head b2c3d4e, GitHub said behind, read 2026-10-19T09:59:00Z\n",
		},
		{
			name:   "a wait with no head time sorts behind one that has one",
			issues: `{` + noStateNoStamp + `,` + oldest + `}`,
			want:   "merge waits: 2; the oldest head, LEGION-208 #1301, head a1b2c3d, GitHub said behind, read 2026-10-19T09:00:00Z\n",
		},
		{
			name:   "one waiting with no merge state and no read time says no read is recorded for its head",
			issues: `{` + noStateNoStamp + `}`,
			want:   "merge waits: 1; the oldest head, LEGION-210 #642, head c3d4e5f, no read recorded for this head\n",
		},
		{
			name:   "no wait holds a head time, so the issue key decides",
			issues: `{` + alsoNoStateNoStamp + `,` + noStateNoStamp + `}`,
			want:   "merge waits: 2; the oldest head, LEGION-210 #642, head c3d4e5f, no read recorded for this head\n",
		},
		{
			name:   "a merge state with no read time says the read time is not recorded",
			issues: `{` + oldest + `,` + stateNoStamp + `,` + noStateNoStamp + `}`,
			want:   "merge waits: 3; the oldest head, LEGION-212 #644, head e5f6a7b, GitHub said draft, read time not recorded\n",
		},
		{
			name:   "a read time with no merge state names the read and says it carried no merge state",
			issues: `{` + oldest + `,` + stampNoState + `}`,
			want:   "merge waits: 2; the oldest head, LEGION-214 #646, head a7b8c9d, read 2026-10-19T09:30:00Z with no merge state\n",
		},
		{
			name:   "a wait on a linked pull request of another repository names that pull request with its repository",
			issues: `{` + waitsOnLinked + `}`,
			want:   "merge waits: 1; the oldest head, LEGION-215 acme/deploy#77, head bbbbbbb, GitHub said behind, read 2026-10-19T09:15:00Z\n",
		},
		{
			name:   "a wait on the issue's own pull request names its number alone",
			issues: `{` + waitsOnOwn + `}`,
			want:   "merge waits: 1; the oldest head, LEGION-215 #1310, head aaaaaaa, GitHub said behind, read 2026-10-19T09:15:00Z\n",
		},
		{
			name:   "the merging task names its own pull request when two share a head",
			issues: `{` + waitsOnMergingTask + `}`,
			want:   "merge waits: 1; the oldest head, LEGION-216 #1312, head aaaaaaa, GitHub said behind, read 2026-10-19T09:15:00Z\n",
		},
		{name: "none waiting", issues: `{` + working + `}`, want: "merge waits: none\n"},
		{name: "no issues", issues: `{}`, want: "merge waits: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + tc.issues + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

func TestPlainStateNamesTheRootsWaitingOnAPerson(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	gate := `"LEGION-210":{"key":"LEGION-210","generation":1,"phase":"awaiting_person","status":"in_progress",` +
		`"waitingOn":{"kind":"gate","gateVersion":3,"artifactId":"spec-210","since":"2026-10-25T10:00:00Z"}}`
	asked := `"LEGION-211":{"key":"LEGION-211","generation":1,"phase":"awaiting_person","status":"in_progress",` +
		`"waitingLine":{"place":1,"length":1},` +
		`"waitingOn":{"kind":"ask","ask":"ask-7","since":"2026-10-25T11:00:00Z","answeredAt":"2026-10-25T12:00:00Z","answeredBy":"reply"}}`
	for _, tc := range []struct {
		name, issues, want string
	}{
		{
			name:   "two waiting, one answered",
			issues: `{` + asked + `,` + gate + `}`,
			want: "roots waiting on a person: 2, 1 answered and standing in the admission line — LEGION-210 waits on spec version 3 of spec-210, unanswered; " +
				"LEGION-211 waits on ask ask-7, answered at 2026-10-25T12:00:00Z (reply)\n",
		},
		{
			name:   "one unanswered",
			issues: `{` + gate + `}`,
			want:   "roots waiting on a person: 1, 0 answered and standing in the admission line — LEGION-210 waits on spec version 3 of spec-210, unanswered\n",
		},
		{name: "none", issues: `{}`, want: "roots waiting on a person: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + tc.issues + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheShippedWordsNameTheWaitingLineCount(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	const (
		gateWait   = "LEGION-210 waits on spec version 3 of spec-210, unanswered"
		askWait    = "LEGION-211 waits on ask ask-7, answered at 2026-10-25T12:00:00Z (reply)"
		unanswered = "roots waiting on a person: 2, 0 answered and standing in the admission line — "
	)
	waiting := api.Issue{WaitingOn: &api.WaitingOnView{Kind: "gate", GateVersion: 3, ArtifactID: "spec-210"}}
	resumed := api.Issue{WaitingOn: &api.WaitingOnView{Kind: "ask", Ask: "ask-7", AnsweredAt: &answered, AnsweredBy: "reply"}}
	standing := resumed
	standing.WaitingLine = &api.WaitingLineView{Place: 2, Length: 3}
	for _, tc := range []struct {
		name   string
		issues map[string]api.Issue
		want   string
	}{
		{
			name:   "an answered root standing in the line",
			issues: map[string]api.Issue{"LEGION-210": waiting, "LEGION-211": standing},
			want:   "roots waiting on a person: 2, 1 answered and standing in the admission line — " + gateWait + "; " + askWait,
		},
		{
			name:   "an answered root the line does not name",
			issues: map[string]api.Issue{"LEGION-210": waiting, "LEGION-211": resumed},
			want:   unanswered + gateWait + "; " + askWait,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := awaitingSummary(tc.issues); got != tc.want {
				t.Fatalf("awaitingSummary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPlainStateCountsTheIssuesInEachDeclaredExperimentsArms(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	settings := func(declared string) string {
		return `,"settings":{"projects":{"LEGION":{"experiments":[` + declared + `]}}}`
	}
	const planLength = `{"name":"plan-length","mode":"random","unit":"issue","variants":[{"name":"short","weight":1,"config_files":[]},{"name":"long","weight":1,"config_files":[]}]}`
	const memory = `{"name":"memory","mode":"random","unit":"tree","variants":[{"name":"memory","weight":1,"config_files":[]},{"name":"none","weight":1,"config_files":[]}]}`
	issue := func(key, phase string, assignments ...string) string {
		status := "in_progress"
		if phase == "done" {
			status = "done"
		}
		return `"` + key + `":{"key":"` + key + `","generation":1,"phase":"` + phase + `","status":"` + status + `"` +
			`,"assignments":[` + strings.Join(assignments, ",") + `]}`
	}
	drawn := func(experiment, variant string) string {
		return `{"experiment":"` + experiment + `","variant":"` + variant + `","mode":"random","drawnAt":"2026-10-25T10:00:00Z"}`
	}
	root := issue("LEGION-208", "implementing", drawn("memory", "memory"), drawn("plan-length", "short"))
	child := issue("LEGION-209", "admitted", drawn("memory", "memory"), drawn("plan-length", "long"))
	handedOver := issue("LEGION-210", "planning", drawn("memory", "memory"),
		`{"experiment":"plan-length","variant":"","mode":""}`)
	second := issue("LEGION-300", "done", drawn("memory", "none"))
	undrawn := `"LEGION-500":{"key":"LEGION-500","generation":1,"phase":"implementing","status":"in_progress"}`
	for _, tc := range []struct {
		name, declared, issues, want string
	}{
		{
			name:     "two experiments, each drawn for, in the settings' order",
			declared: planLength + "," + memory,
			issues:   `{` + root + `,` + child + `,` + handedOver + `,` + second + `,` + undrawn + `}`,
			want: "plan-length: 2 issues — 1 long (random), 1 short (random)\n" +
				"memory: 4 issues — 3 memory (random), 1 none (random)\n",
		},
		{
			name:     "an issue that selected an owner plan is not counted under its default-plan draw",
			declared: planLength + "," + memory,
			issues: `{` + issue("LEGION-208", "implementing", drawn("memory", "memory"),
				`{"experiment":"plan-length","variant":"short","mode":"random","drawnAt":"2026-10-25T10:00:00Z","plan":"default","ownerPlanSelected":true}`) +
				`,` + child + `}`,
			want: "plan-length: 1 issue — 1 long (random)\n" +
				"memory: 2 issues — 2 memory (random)\n",
		},
		{
			name:     "an experiment no issue holds",
			declared: planLength + "," + memory,
			issues:   `{` + issue("LEGION-208", "implementing", drawn("memory", "memory")) + `}`,
			want:     "plan-length: none\nmemory: 1 issue — 1 memory (random)\n",
		},
		{
			name:     "one experiment, a root and a child of its tree",
			declared: memory,
			issues:   `{` + root + `,` + child + `}`,
			want:     "memory: 2 issues — 2 memory (random)\n",
		},
		{name: "nothing drawn", declared: memory, issues: `{` + undrawn + `}`, want: "memory: none\n"},
		{name: "no issues", declared: memory, issues: `{}`, want: "memory: none\n"},
		{name: "no experiment declared", declared: "", issues: `{` + undrawn + `}`, want: "memory: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + tc.issues + settings(tc.declared) + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the lines %q", out.String(), tc.want)
			}
		})
	}
}

func TestPlainStateCountsTheMemoryBlocksArmsWithNoExperimentsKey(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	drawn := func(variant, mode string) string {
		return `{"experiment":"memory","variant":"` + variant + `","mode":"` + mode + `","drawnAt":"2026-10-25T10:00:00Z"}`
	}
	issue := func(key, variant, mode string) string {
		return `"` + key + `":{"key":"` + key + `","generation":1,"phase":"implementing","status":"in_progress"` +
			`,"assignments":[` + drawn(variant, mode) + `]}`
	}
	issues := `{` + issue("LEGION-208", "memory", "random") + `,` + issue("LEGION-209", "memory", "random") + `,` +
		issue("LEGION-210", "memory", "random") + `,` + issue("LEGION-300", "none", "random") + `,` +
		issue("LEGION-400", "", "off") + `}`
	settings := `,"settings":{"projects":{"LEGION":{"memory":{"mode":"random",` +
		`"config_files":["/etc/legion-operator/memory.yml"]},"experiments":[]}}}`
	served := "{" + daemon + `,"issues":` + issues + settings + "}"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	}))
	defer server.Close()
	t.Chdir(t.TempDir())
	t.Setenv("LEGION_DAEMON_URL", server.URL)

	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
		t.Fatalf("legion state = %d, stderr %q", code, errb.String())
	}
	const want = "memory: 5 issues — 3 memory (random), 1 none (off), 1 none (random)\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("legion state printed %q, want the line %q", out.String(), want)
	}
	if strings.Contains(out.String(), "experiments: none") {
		t.Fatalf("legion state printed %q, want no `experiments: none`: the block declares an experiment", out.String())
	}
}

func TestStateNamesTheDaemonWithoutLEGIONDAEMONURLsUserinfo(t *testing.T) {
	const credential = "madeUpStateUser0123:madeUpState'Password0123"
	served := `{"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"admission":{"cap":2,"active":[],"waiting":[]},"issues":{}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	}))
	defer server.Close()
	holdsNone := func(t *testing.T, text string) {
		t.Helper()
		for i := 0; i+10 <= len(credential); i++ {
			if strings.Contains(text, credential[i:i+10]) {
				t.Fatalf("legion state printed %q, which holds %q of LEGION_DAEMON_URL's userinfo", text, credential[i:i+10])
			}
		}
	}
	answering := strings.Replace(server.URL, "http://", "http://"+credential+"@", 1)
	const unreachable = "http://" + credential + "@127.0.0.1:1"
	for name, tc := range map[string]struct {
		url, want string
		code      int
	}{
		"a daemon that answers":         {answering, "legion LEGION on " + redact.URL(answering) + " — ", 0},
		"a daemon that does not answer": {unreachable, "legion state: read " + redact.URL(unreachable+"/legion/v1/state") + ": ", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", tc.url)

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "state"}, &out, &errb)
			if code != tc.code || !strings.Contains(out.String()+errb.String(), tc.want) {
				t.Fatalf("legion state = %d, stdout %q, stderr %q; want %d and %q", code, out.String(), errb.String(), tc.code, tc.want)
			}
			holdsNone(t, out.String()+errb.String())
		})
	}
}

func TestTheOperatorCommandsNameLEGIONDAEMONURLWithoutItsCredential(t *testing.T) {
	t.Run("an address that does not parse", func(t *testing.T) {
		const head = "madeUpStateHead0123"
		t.Chdir(t.TempDir())
		t.Setenv("LEGION_DAEMON_URL", "http://legion:"+head+"/tail@127.0.0.1:1")

		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "state"}, &out, &errb)
		if want := "legion state: read the daemon: its address does not parse as a URL\n"; code != 1 || errb.String() != want {
			t.Fatalf("legion state = %d, stderr %q; want 1 and %q", code, errb.String(), want)
		}
	})
	t.Run("an operator command", func(t *testing.T) {
		const token = "madeUpClaimsToken0123"
		t.Chdir(t.TempDir())
		dir := t.TempDir()
		bearer := filepath.Join(dir, "operator-token")
		if err := os.WriteFile(bearer, []byte("operator-bearer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		daemonURL := "http://" + token + "@127.0.0.1:1"
		t.Setenv("LEGION_DAEMON_URL", daemonURL)
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "claims", "list", "--operator-token-file", bearer}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), redact.URL(daemonURL+claimsRoute)) || strings.Contains(errb.String(), token[:10]) {
			t.Fatalf("legion claims list = %d, stderr %q; want 1, the daemon named by the mark, and no part of the token", code, errb.String())
		}
	})
	t.Run("a password holding an @", func(t *testing.T) {
		const head, tail = "madeUpHead0123", "madeUpTail0123.invalid"
		t.Chdir(t.TempDir())
		bearer := filepath.Join(t.TempDir(), "operator-token")
		if err := os.WriteFile(bearer, []byte("operator-bearer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		userinfo := "legion:" + head + "@"
		daemonURL := "http://" + userinfo + tail
		t.Setenv("LEGION_DAEMON_URL", daemonURL)
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "claims", "list", "--operator-token-file", bearer}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), redact.URL(daemonURL+claimsRoute)) ||
			strings.Contains(errb.String(), head[:10]) || strings.Contains(errb.String(), tail[:10]) {
			t.Fatalf("legion claims list = %d, stderr %q; want 1, the daemon named by the mark, and no part of the password", code, errb.String())
		}
	})
	t.Run("a password holding an @ and a tail that is not ASCII", func(t *testing.T) {
		const tail = "sswmadeuptail0123\u00f6rd.invalid"
		t.Chdir(t.TempDir())
		bearer := filepath.Join(t.TempDir(), "operator-token")
		if err := os.WriteFile(bearer, []byte("operator-bearer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		userinfo := "legion:p" + "@"
		t.Setenv("LEGION_DAEMON_URL", "http://"+userinfo+tail)
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "claims", "list", "--operator-token-file", bearer}, &out, &errb)
		if lower := strings.ToLower(errb.String()); code != 1 || !strings.Contains(errb.String(), "(the request failed; its error is not printed") ||
			strings.Contains(lower, "madeuptail") || strings.Contains(lower, "xn--") {
			t.Fatalf("legion claims list = %d, stderr %q; want 1, the error not printed, and no part of the password", code, errb.String())
		}
	})
	served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, "{}")
			return
		}
		fmt.Fprint(w, "<html>not the claims</html>")
	}))
	t.Cleanup(served.Close)
	for name, args := range map[string][]string{
		"claims list":           {"list"},
		"claims retry --failed": {"retry", "--failed"},
		"claims suspend":        {"suspend", "--claim", "legion-demo-1-architect"},
	} {
		t.Run("an answer that does not decode/"+name, func(t *testing.T) {
			const secret = "madeUpClaimsPassword0123"
			t.Chdir(t.TempDir())
			bearer := filepath.Join(t.TempDir(), "operator-token")
			if err := os.WriteFile(bearer, []byte("operator-bearer\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			userinfo := "legion:" + secret + "@"
			daemonURL := strings.Replace(served.URL, "://", "://"+userinfo, 1)
			t.Setenv("LEGION_DAEMON_URL", daemonURL)
			var out, errb bytes.Buffer
			code := run(context.Background(), append(append([]string{"legion", "claims"}, args...), "--operator-token-file", bearer), &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), "read the answer "+redact.URL(daemonURL+claimsRoute)+" served") ||
				strings.Contains(errb.String(), secret[:10]) {
				t.Fatalf("legion %s = %d, stderr %q; want 1, the list named by the mark, and no part of the password", name, code, errb.String())
			}
		})
	}
}

func TestPlainStateCountsTheMemoryArmsOfAProjectThatWritesNoBlock(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	issue := func(key string) string {
		return `"` + key + `":{"key":"` + key + `","generation":1,"phase":"implementing","status":"in_progress"` +
			`,"assignments":[{"experiment":"memory","variant":"","mode":"off","drawnAt":"2026-10-25T10:00:00Z"}]}`
	}
	issues := `{` + issue("LEGION-208") + `,` + issue("LEGION-209") + `}`
	settings := `,"settings":{"projects":{"LEGION":{"memory":{"config_files":[]},"experiments":[]}}}`
	served := "{" + daemon + `,"issues":` + issues + settings + "}"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	}))
	defer server.Close()
	t.Chdir(t.TempDir())
	t.Setenv("LEGION_DAEMON_URL", server.URL)

	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
		t.Fatalf("legion state = %d, stderr %q", code, errb.String())
	}
	const want = "memory: 2 issues — 2 none (off)\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("legion state printed %q, want the line %q", out.String(), want)
	}
	if strings.Contains(out.String(), "experiments: none") {
		t.Fatalf("legion state printed %q, want no `experiments: none`: every project declares the memory experiment", out.String())
	}
}

func TestPlainStateLeavesAMemoryUnitSettledAtNoArmOutOfTheMemoryLine(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	drawn := func(key, variant, mode string) string {
		return `"` + key + `":{"key":"` + key + `","generation":1,"phase":"implementing","status":"in_progress"` +
			`,"assignments":[{"experiment":"memory","variant":"` + variant + `","mode":"` + mode + `","drawnAt":"2026-10-25T10:00:00Z"}]}`
	}
	settled := `"LEGION-500":{"key":"LEGION-500","generation":1,"phase":"implementing","status":"in_progress"` +
		`,"assignments":[{"experiment":"memory","variant":"","mode":""}]}`
	issues := `{` + drawn("LEGION-208", "memory", "on") + `,` + drawn("LEGION-209", "memory", "random") + `,` +
		drawn("LEGION-210", "memory", "random") + `,` + drawn("LEGION-300", "", "off") + `,` +
		drawn("LEGION-301", "none", "random") + `,` + settled + `}`
	settings := `,"settings":{"projects":{"LEGION":{"memory":{"mode":"random",` +
		`"config_files":["/etc/legion-operator/memory.yml"]},"experiments":[]}}}`
	served := "{" + daemon + `,"issues":` + issues + settings + "}"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	}))
	defer server.Close()
	t.Chdir(t.TempDir())
	t.Setenv("LEGION_DAEMON_URL", server.URL)

	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
		t.Fatalf("legion state = %d, stderr %q", code, errb.String())
	}
	const want = "memory: 5 issues — 1 memory (on), 2 memory (random), 1 none (off), 1 none (random)\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("legion state printed %q, want the line %q, which the memory line printed before any experiment was declared", out.String(), want)
	}
}

func TestPlainStateCountsTheMemoryLineFromTheMemoryFieldsOfADaemonThatServesNoAssignments(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	fields := func(key, group, mode string) string {
		return `"` + key + `":{"key":"` + key + `","generation":1,"phase":"implementing","status":"in_progress"` +
			`,"memoryGroup":"` + group + `","memoryDrawMode":"` + mode + `","memoryDrawnAt":"2026-10-25T10:00:00Z"}`
	}
	undrawn := `"LEGION-500":{"key":"LEGION-500","generation":1,"phase":"implementing","status":"in_progress"}`
	rolledBack := `{` + fields("LEGION-208", "memory", "on") + `,` + fields("LEGION-209", "memory", "random") + `,` +
		fields("LEGION-210", "memory", "random") + `,` + fields("LEGION-300", "none", "off") + `,` +
		fields("LEGION-301", "none", "random") + `,` + undrawn + `}`
	both := `{"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"implementing","status":"in_progress"` +
		`,"memoryGroup":"memory","memoryDrawMode":"random","memoryDrawnAt":"2026-10-25T10:00:00Z"` +
		`,"assignments":[{"experiment":"memory","variant":"memory","mode":"random","drawnAt":"2026-10-25T10:00:00Z"}]}}`
	for _, tc := range []struct {
		name, issues, settings, want string
	}{
		{
			name:     "a daemon at contract 94",
			issues:   rolledBack,
			settings: `,"settings":{"projects":{"LEGION":{"memory":{"mode":"random","config_files":[]},"deploys":[]}}}`,
			want:     "memory: 5 issues — 1 memory (on), 2 memory (random), 1 none (off), 1 none (random)\n",
		},
		{
			name:   "a daemon that serves no settings",
			issues: rolledBack,
			want:   "memory: 5 issues — 1 memory (on), 2 memory (random), 1 none (off), 1 none (random)\n",
		},
		{
			name:     "an issue that carries both",
			issues:   both,
			settings: `,"settings":{"projects":{"LEGION":{"memory":{"mode":"random","config_files":[]},"experiments":[]}}}`,
			want:     "memory: 1 issue — 1 memory (random)\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + tc.issues + tc.settings + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

func TestPlainStateNamesTheClaimsNothingWillWake(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	type recorded struct{ issue, at, role, state, by string }
	status := map[string]string{"implementing": "in_progress", "testing": "testing", "reviewing": "needs_review"}
	issuesOf := func(claims []recorded) string {
		var keys []string
		phases, architects, workers := map[string]string{}, map[string]string{}, map[string][]string{}
		for _, c := range claims {
			if _, seen := phases[c.issue]; !seen {
				keys = append(keys, c.issue)
			}
			phases[c.issue] = c.at
			view := `{"session":"ses_` + strings.ToLower(c.issue) + `_` + c.role + `","state":"` + c.state + `","pluginContract":48}`
			if c.role == "architect" {
				architects[c.issue] = view
				continue
			}
			workers[c.issue] = append(workers[c.issue], `"`+c.role+`":{"claim":`+view+`}`)
		}
		records := make([]string, len(keys))
		for i, key := range keys {
			records[i] = `"` + key + `":{"key":"` + key + `","generation":1,"phase":"` + phases[key] + `","status":"` + status[phases[key]] +
				`","tree":"` + key + `","architect":` + architects[key] + `,"workers":{` + strings.Join(workers[key], ",") + `}}`
		}
		return `{` + strings.Join(records, ",") + `}`
	}
	listOf := func(claims []recorded) string {
		entries := make([]string, len(claims))
		for i, c := range claims {
			by := ""
			if c.by != "" {
				by = `,"suspendedBy":"` + c.by + `"`
			}
			entries[i] = `{"token":"legion-legion-` + strings.ToLower(c.issue) + `-` + c.role + `","issue":"` + c.issue +
				`","role":"` + c.role + `","state":"` + c.state + `"` + by + `,"pluginContract":48}`
		}
		return `{"claims":[` + strings.Join(entries, ",") + `]}`
	}
	releasedClaims := []recorded{
		{"LEGION-208", "implementing", "architect", "ready", ""},
		{"LEGION-208", "implementing", "implementer", "suspended", "released"},
		{"LEGION-209", "testing", "architect", "ready", ""},
		{"LEGION-209", "testing", "tester", "suspended", "operator"},
		{"LEGION-210", "reviewing", "architect", "ready", ""},
		{"LEGION-210", "reviewing", "reviewer", "failed", ""},
	}
	released := `[{"issue":"LEGION-208","role":"implementer","state":"suspended"},` +
		`{"issue":"LEGION-209","role":"tester","state":"suspended"},` +
		`{"issue":"LEGION-210","role":"reviewer","state":"failed"}]`
	const workflowStart = "failed or retired, needs a workflow start: the architect's retry_or_escalate of a held phase, a transition into the phase, or a tree close and re-admission"
	for _, tc := range []struct {
		name, stranded, want string
		claims               []recorded
		bearer               bool
	}{
		{
			name: "every move",
			claims: []recorded{
				{"LEGION-208", "implementing", "architect", "suspended", "operator"},
				{"LEGION-208", "implementing", "implementer", "suspended", "operator"},
				{"LEGION-210", "implementing", "architect", "failed", ""},
				{"LEGION-210", "implementing", "implementer", "working", ""},
				{"LEGION-211", "reviewing", "architect", "ready", ""},
				{"LEGION-211", "reviewing", "reviewer", "failed", ""},
			},
			stranded: `[{"issue":"LEGION-208","role":"architect","state":"suspended"},{"issue":"LEGION-208","role":"implementer","state":"suspended"},` +
				`{"issue":"LEGION-210","role":"architect","state":"failed"},{"issue":"LEGION-211","role":"reviewer","state":"failed"}]`,
			want: "claims nothing will wake: 4 — resume LEGION-208 architect; suspended workers, each brought back as its suspendedBy calls for (legion claims list --json) LEGION-208 implementer; failed, retry LEGION-210 architect; " +
				workflowStart + " LEGION-211 reviewer\n",
		},
		{
			name: "only failed",
			claims: []recorded{
				{"LEGION-210", "reviewing", "architect", "ready", ""},
				{"LEGION-210", "reviewing", "reviewer", "failed", ""},
			},
			stranded: `[{"issue":"LEGION-210","role":"reviewer","state":"failed"}]`,
			want:     "claims nothing will wake: 1 — " + workflowStart + " LEGION-210 reviewer\n",
		},
		{
			name: "a released claim apart from a suspended and a failed one", bearer: true,
			claims: releasedClaims, stranded: released,
			want: "claims nothing will wake: 3 — suspended workers, each brought back as its suspendedBy calls for (legion claims list --json) LEGION-209 tester; " +
				"released, woken over ten minutes ago and the pod never came back LEGION-208 implementer; " + workflowStart + " LEGION-210 reviewer\n",
		},
		{
			name: "no bearer to read the suspensions with", claims: releasedClaims, stranded: released,
			want: "claims nothing will wake: 3 — suspended workers, each brought back as its suspendedBy calls for (legion claims list --json) LEGION-208 implementer, LEGION-209 tester; " +
				workflowStart + " LEGION-210 reviewer\n",
		},
		{
			name: "a retired claim beside a failed one", bearer: true,
			claims: []recorded{
				{"LEGION-208", "implementing", "architect", "ready", ""},
				{"LEGION-208", "implementing", "implementer", "retired", "released"},
				{"LEGION-210", "reviewing", "architect", "ready", ""},
				{"LEGION-210", "reviewing", "reviewer", "failed", ""},
			},
			stranded: `[{"issue":"LEGION-208","role":"implementer","state":"retired"},` +
				`{"issue":"LEGION-210","role":"reviewer","state":"failed"}]`,
			want: "claims nothing will wake: 2 — " + workflowStart + " LEGION-208 implementer, LEGION-210 reviewer\n",
		},
		{name: "none", stranded: `[]`, want: "claims nothing will wake: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + issuesOf(tc.claims) + `,"strandedClaims":` + tc.stranded + "}"
			listing := listOf(tc.claims)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == claimsRoute {
					if r.Header.Get("Authorization") != "Bearer operator-token" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = w.Write([]byte(listing))
					return
				}
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())

			t.Setenv("LEGION_DAEMON_URL", server.URL)

			args := []string{"legion", "state"}
			if tc.bearer {
				args = append(args, "--operator-token-file", writeFile(t, "operator-token", "operator-token\n"))
			}

			var out, errb bytes.Buffer
			if code := run(context.Background(), args, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

func TestPlainStateNamesTheWakesThePacingHolds(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	waiting := `{"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"implementing","status":"in_progress","tree":"LEGION-208",` +
		`"architect":{"session":"ses_legion-208_architect","state":"ready","pluginContract":48},` +
		`"workers":{"implementer":{"claim":{"session":"","state":"queued","pluginContract":0,"wake":{"kind":"launch","dueAt":"2026-09-23T00:00:08Z"}}}}},` +
		`"LEGION-210":{"key":"LEGION-210","generation":1,"phase":"reviewing","status":"needs_review","tree":"LEGION-210",` +
		`"architect":{"session":"ses_legion-210_architect","state":"ready","pluginContract":48},` +
		`"workers":{"reviewer":{"claim":{"session":"ses_legion-210_reviewer","state":"idle","pluginContract":48,"wake":{"kind":"plugin-refresh","dueAt":"2026-09-23T00:00:15Z"}}}}}}`
	for _, tc := range []struct {
		name, issues, wakes, want string
	}{
		{
			name:   "a launch and a stale-plugin relaunch",
			issues: waiting,
			wakes: `[{"claim":"legion-legion-legion-208-implementer","issue":"LEGION-208","role":"implementer","kind":"launch","dueAt":"2026-09-23T00:00:08Z"},` +
				`{"claim":"legion-legion-legion-210-reviewer","issue":"LEGION-210","role":"reviewer","kind":"plugin-refresh","dueAt":"2026-09-23T00:00:15Z"}]`,
			want: "wakes waiting: 2 — legion-legion-legion-208-implementer launch due 2026-09-23T00:00:08Z; " +
				"legion-legion-legion-210-reviewer plugin-refresh due 2026-09-23T00:00:15Z\n",
		},
		{name: "none", issues: `{}`, wakes: `[]`, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + tc.issues + `,"wakesWaiting":` + tc.wakes + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if tc.want == "" {
				if strings.Contains(out.String(), "wakes waiting") {
					t.Fatalf("legion state printed %q, want no wakes-waiting line while nothing waits", out.String())
				}
				return
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (plainStateOf); it changes the whole process's working directory (plainStateOf).
func TestPlainStateNamesEachRepositoryWithoutTheWebhookApp(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"issues":` + recordsOn("acme/tools", "acme/widgets", "zeta/tools") + `,"pendingStatusWrites":[]`
	missing := "Dispatch's GitHub App is not installed on acme/widgets: GitHub sends Legion none of its events, nothing redelivers them, and no periodic pass makes up for them, so its issues stand still until the App is installed"
	failed := "the webhook App check failed: GITHUB_UNREADABLE: GitHub answered 500"
	both := `"apps":{"implement":true,"review":true}`
	live := `[{"repo":"acme/tools",` + both + `},{"repo":"acme/widgets",` + both + `},{"repo":"zeta/tools",` + both + `}]`
	for _, tc := range []struct {
		name, block, want string
	}{
		{
			name: "two repositories",
			block: `{"live":` + live + `,"withoutWebhookApp":[{"repo":"acme/widgets","reason":"` + missing + `"},` +
				`{"repo":"zeta/tools","reason":"` + failed + `"}],"caches":[]}`,
			want: "webhook App missing on acme/widgets: " + missing + "\n" +
				"webhook App missing on zeta/tools: " + failed + "\n",
		},
		{name: "none", block: `{"live":` + live + `,"withoutWebhookApp":[],"caches":[]}`, want: "webhook App missing: none\n"},
		{name: "a block with no list", block: `{"live":` + live + `,"caches":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := plainStateOf(t, "{"+daemon+`,"repositories":`+tc.block+"}")
			if tc.want == "" {
				if strings.Contains(out, "webhook App missing") {
					t.Fatalf("legion state printed %q, want no webhook App line from a block with no withoutWebhookApp", out)
				}
				return
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("legion state printed %q, want the lines %q", out, tc.want)
			}
			if strings.Contains(out, "webhook App missing on acme/tools") {
				t.Fatalf("legion state printed %q, which names acme/tools, which withoutWebhookApp does not list", out)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (plainStateOf); it changes the whole process's working directory (plainStateOf).
func TestPlainStateDoesNotSayNoWebhookAppIsMissingFromADaemonWithNoLiveBlock(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"issues":` + recordsOn("acme/widgets") + `,"pendingStatusWrites":[]`
	failed := "the webhook App check failed: GITHUB_UNREADABLE: GitHub answered 500"
	block := `{"owners":["acme"],"mapped":[{"repo":"acme/widgets","default":true,"apps":{"implement":true,"review":true}}],` +
		`"refused":[],"withoutWebhookApp":[{"repo":"acme/widgets","reason":"` + failed + `"}],"caches":[]}`
	out := plainStateOf(t, "{"+daemon+`,"repositories":`+block+"}")
	if want := "webhook App missing on acme/widgets: " + failed + "\n"; !strings.Contains(out, want) {
		t.Fatalf("legion state printed %q, want the line %q: the daemon's withoutWebhookApp names acme/widgets", out, want)
	}
	if strings.Contains(out, "webhook App missing: none") {
		t.Fatalf("legion state printed %q: it says no repository lacks the webhook App, while the daemon it read names acme/widgets as one", out)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (plainStateOf); it changes the whole process's working directory (plainStateOf).
func TestPlainStateNamesEachLiveRepositoryGitHubDidNotReadOrAnAppIsMissingFrom(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"issues":` + recordsOn("acme/fresh", "acme/gadgets", "acme/widgets", "sjawhar/legion", "zeta/archive", "zeta/gone") +
		`,"pendingStatusWrites":[]`
	unread := "the implement App's installation on zeta/archive could not be read: GitHub answered 502; Legion reads it again"
	live := `[{"repo":"acme/fresh"},` +
		`{"repo":"acme/gadgets","apps":{"implement":true,"review":false}},` +
		`{"repo":"acme/widgets","apps":{"implement":true,"review":true}},` +
		`{"repo":"sjawhar/legion","servedAs":"cybermonklabs/legion","apps":{"implement":false,"review":true}},` +
		`{"repo":"zeta/archive","readError":"` + unread + `"},` +
		`{"repo":"zeta/gone","readError":"GitHub answered 404 for zeta/gone","apps":{"implement":false,"review":false}}]`
	out := plainStateOf(t, "{"+daemon+`,"repositories":{"live":`+live+`,"caches":[]}}`)

	want := "repository acme/gadgets: the review App is not installed on acme/gadgets\n" +
		"repository sjawhar/legion (served as cybermonklabs/legion): the implement App is not installed on cybermonklabs/legion\n" +
		"repository zeta/archive: " + unread + "\n" +
		"repository zeta/gone: GitHub answered 404 for zeta/gone; the implement and review Apps are not installed on zeta/gone\n"
	if !strings.Contains(out, want) {
		t.Fatalf("legion state printed %q, want the lines %q", out, want)
	}
	for _, repo := range []string{"acme/fresh", "acme/widgets"} {
		if strings.Contains(out, "repository "+repo) {
			t.Errorf("legion state printed %q, which names %s: it has no read error and no App missing", out, repo)
		}
	}
}

//nolint:paralleltest // plainStateOf sets environment variables of the whole process and changes its working directory.
func TestPlainStateShowsAWaitsTextAsTerminalText(t *testing.T) {
	served := `{"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[],"issues":{"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"implementing","status":"in_progress",` +
		`"waits":[{"id":"wait-1","issue":"LEGION-208","generation":1,"task":"a","kind":"step","position":1,"attempt":1,` +
		`"claim":"legion-legion-legion-208-implementer","waitingOn":"the check\u001b[2J\nwait wait-2: LEGION-1 forged",` +
		`"wakeAt":"2026-11-27T22:30:00Z","declaredAt":"2026-11-27T21:30:00Z","takenEntry":1}]}}}`
	out := plainStateOf(t, served)
	want := "wait wait-1: LEGION-208 task a step 1 attempt 1, claim legion-legion-legion-208-implementer; " +
		`declared 2026-11-27T21:30:00Z; wake 2026-11-27T22:30:00Z; the check\x1b[2J\nwait wait-2: LEGION-1 forged` + "\n"
	if !strings.Contains(out, want) {
		t.Fatalf("legion state printed %q, want the line %q", out, want)
	}
	if strings.ContainsRune(out, '\x1b') || strings.Contains(out, "\nwait wait-2") {
		t.Fatalf("legion state printed %q, which holds the worker's raw ESC or its forged line", out)
	}
}

func plainStateOf(t *testing.T, served string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	}))
	defer server.Close()
	t.Chdir(t.TempDir())
	t.Setenv("LEGION_DAEMON_URL", server.URL)

	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
		t.Fatalf("legion state = %d, stderr %q", code, errb.String())
	}
	return out.String()
}

func TestPlainStateNamesTheConsumerNamingMode(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"admission":{"cap":2,"active":[],"waiting":[]},"issues":{},"pendingStatusWrites":[],` +
		`"consumers":[{"name":"legion-go-LEGION-dispatch","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false}]`
	for _, tc := range []struct {
		name, settings, want string
	}{
		{name: "fresh", settings: `,"settings":{"consumer_names":"fresh"}`, want: "durable consumer names: fresh\nconsumer legion-go-LEGION-dispatch: 0 waiting\n"},
		{name: "fixed", settings: `,"settings":{"consumer_names":"fixed"}`, want: "durable consumer names: fixed\nconsumer legion-go-LEGION-dispatch: 0 waiting\n"},
		{name: "a daemon from before the setting", want: "durable consumer names: fixed\nconsumer legion-go-LEGION-dispatch: 0 waiting\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + tc.settings + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)
			t.Setenv("LEGION_ISSUE", "")

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the lines %q", out.String(), tc.want)
			}
		})
	}
}

func recordsOn(repos ...string) string {
	records := make([]string, len(repos))
	for i, repo := range repos {
		key := "LEGION-" + strconv.Itoa(208+i)
		records[i] = `"` + key + `":{"key":"` + key + `","generation":1,"phase":"implementing","status":"in_progress","tree":"` + key +
			`","repo":"` + repo + `","defaultBranch":"main"}`
	}
	return `{` + strings.Join(records, ",") + `}`
}

func TestPlainStateGivesEachDurableConsumersLag(t *testing.T) {
	t.Parallel()
	startedAt := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	now := time.Date(2026, 10, 28, 9, 20, 30, 0, time.UTC)
	for _, tc := range []struct {
		name, consumers string
		want            []string
	}{
		{name: "none", consumers: `[]`, want: []string{"durable consumers: none"}},
		{
			name: "caught up, waiting, stalled since the last, stalled since the start",
			consumers: `[{"name":"legion-go-LEGION-dispatch","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":"2026-10-28T09:20:01Z","stalled":false},` +
				`{"name":"legion-go-LEGION-wake","waiting":2,"oldestAt":"2026-10-28T09:20:25Z","oldestAgeSeconds":5,"lastHandledAt":"2026-10-28T09:20:01Z","stalled":false},` +
				`{"name":"legion-go-LEGION-github","waiting":412,"oldestAt":"2026-10-28T09:08:00Z","oldestAgeSeconds":750,"lastHandledAt":"2026-10-28T09:10:00Z","stalled":true},` +
				`{"name":"legion-go-LEGION-other","waiting":3,"oldestAt":"2026-10-28T09:01:00Z","oldestAgeSeconds":1170,"lastHandledAt":null,"stalled":true}]`,
			want: []string{
				"consumer legion-go-LEGION-dispatch: 0 waiting",
				"consumer legion-go-LEGION-wake: 2 waiting, oldest 5s",
				"consumer legion-go-LEGION-github: 412 waiting, oldest 12m30s; STALLED: none handled for 10m30s, the last at 2026-10-28T09:10:00Z",
				"consumer legion-go-LEGION-other: 3 waiting, oldest 19m30s; STALLED: none handled for 20m30s, none since the daemon started at 2026-10-28T09:00:00Z",
			},
		},
		{
			name: "NATS did not answer",
			consumers: `[{"name":"legion-go-LEGION-dispatch","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false,"unavailable":"read the consumer's info: context deadline exceeded"},` +
				`{"name":"legion-go-LEGION-github","waiting":7,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":"2026-10-28T09:19:00Z","stalled":true,"unavailable":"read the oldest waiting message: nats: permissions violation"}]`,
			want: []string{
				"consumer legion-go-LEGION-dispatch: unavailable: read the consumer's info: context deadline exceeded",
				"consumer legion-go-LEGION-github: 7 waiting, oldest unknown; STALLED: none handled for 1m30s, the last at 2026-10-28T09:19:00Z; unavailable: read the oldest waiting message: nats: permissions violation",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var consumers []api.ConsumerLagView
			if err := json.Unmarshal([]byte(tc.consumers), &consumers); err != nil {
				t.Fatalf("decode consumers: %v", err)
			}
			if got := consumerLines(consumers, startedAt, now); !slices.Equal(got, tc.want) {
				t.Fatalf("consumerLines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestPlainStateGivesTheOpenGiveUps(t *testing.T) {
	t.Parallel()
	gaveUpAt := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	t.Run("none", func(t *testing.T) {
		if got := intakeGiveUpLines(api.IntakeGiveUpsView{}); !slices.Equal(got, []string{"intake give-ups: none"}) {
			t.Fatalf("intakeGiveUpLines = %q, want the one line saying none", got)
		}
	})
	t.Run("twelve open across two consumers print the counts and ten records", func(t *testing.T) {
		giveUps := api.IntakeGiveUpsView{Consumers: []api.IntakeGiveUpCountView{
			{Name: "legion-go-LEGION-dispatch", Open: 11, NewestSeq: 6044896},
			{Name: "legion-go-LEGION-github", Open: 1, NewestSeq: 812004},
		}}
		for i := range 12 {
			giveUps.Newest = append(giveUps.Newest, api.IntakeGiveUpView{
				ID: int64(60 - i), Consumer: "legion-go-LEGION-dispatch", Subject: fmt.Sprintf("notifications.dispatch.issue.LEGION-%d.issue.updated", 300-i),
				StreamSeq: uint64(6044896 - i), Deliveries: 21, GaveUpAt: gaveUpAt.Add(-time.Duration(i) * time.Minute), Reason: "bound",
				LastError: "apply the issue event: context deadline exceeded\ngoroutine 7 [running]",
			})
		}
		got := intakeGiveUpLines(giveUps)
		want := []string{
			"intake give-ups legion-go-LEGION-dispatch: 11 open, newest seq 6044896",
			"intake give-ups legion-go-LEGION-github: 1 open, newest seq 812004",
		}
		for i := range plainStateGiveUps {
			want = append(want, fmt.Sprintf("intake give-up %d legion-go-LEGION-dispatch notifications.dispatch.issue.LEGION-%d.issue.updated seq %d gave up %s after 21 deliveries (bound): apply the issue event: context deadline exceeded",
				60-i, 300-i, 6044896-i, gaveUpAt.Add(-time.Duration(i)*time.Minute).Format(time.RFC3339)))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("intakeGiveUpLines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func TestPlainStatePrintsNoControlCharacterOfAGiveUp(t *testing.T) {
	giveUps, err := json.Marshal(api.IntakeGiveUpsView{
		Consumers: []api.IntakeGiveUpCountView{{Name: "legion-go-LEGION-dispatch", Open: 1, NewestSeq: 48213}},
		Newest: []api.IntakeGiveUpView{{
			ID: 412, Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.\x1b[2J.issue.updated",
			StreamSeq: 48213, Deliveries: 1, GaveUpAt: time.Date(2026, 10, 3, 8, 55, 2, 0, time.UTC), Reason: "undecodable",
			LastError: "issue name \x1b]0;x\x07 is in neither form\ngoroutine 7 [running]",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	served := `{"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"admission":{"cap":2,"active":[],"waiting":[],"blocked":[]},"issues":{},"pendingStatusWrites":[],"intakeGiveUps":` + string(giveUps) + `}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	}))
	defer server.Close()
	t.Chdir(t.TempDir())
	t.Setenv("LEGION_DAEMON_URL", server.URL)

	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
		t.Fatalf("legion state = %d, stderr %q", code, errb.String())
	}
	if i := bytes.IndexAny(out.Bytes(), "\x1b\x07"); i >= 0 {
		t.Fatalf("legion state printed the byte %q of a give-up to the terminal, in %q", out.Bytes()[i], out.String())
	}
	want := `intake give-up 412 legion-go-LEGION-dispatch notifications.dispatch.issue.\x1b[2J.issue.updated seq 48213 ` +
		`gave up 2026-10-03T08:55:02Z after 1 deliveries (undecodable): issue name \x1b]0;x\a is in neither form` + "\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("legion state printed %q, want the line %q", out.String(), want)
	}
}

func TestPlainStateNamesWhatLegionIsBlockedOn(t *testing.T) {
	admission := func(active, waiting, trees, blocked, held string) string {
		return `"admission":{"cap":2,"active":` + active + `,"waiting":` + waiting + `,"trees":` + trees +
			`,"blocked":` + blocked + `,"held":` + held + `}`
	}
	running := `"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"implementing","status":"in_progress","tree":"LEGION-208",` +
		`"priority":null,"workers":{},"slot":{"index":0,"admittedAt":"2026-09-23T00:00:00Z"}}`
	heldChild := `"LEGION-209":{"key":"LEGION-209","generation":1,"phase":"admitted","status":"todo","tree":"LEGION-208","priority":null,"workers":{}}`
	queuedRoot := `"LEGION-211":{"key":"LEGION-211","generation":1,"phase":"admitted","status":"todo","tree":"LEGION-211","priority":null,"workers":{},` +
		`"waitingLine":{"place":1,"length":1,"part":"starting","kind":"queued_root","partPlace":1,"partLength":1,"holdsSlot":false,` +
		`"rootRank":"00011","ownRank":"00011","rootKey":"LEGION-211","priority":null,"reason":"It has not started. ` +
		`It has no priority, so it waits after every issue at P0 to P3. It is 1st of 1 issue with no priority that has not started, by its own Dispatch rank."}}`
	heldByLink := `[{"issue":"LEGION-209","reason":"dispatch_blocker","heldBy":["LEGION-300"]}]`
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},`
	for _, tc := range []struct {
		name, active, waiting, trees, blocked, held, issues, want string
	}{
		{
			name:    "a held child and a waiting root",
			active:  `["LEGION-208"]`,
			waiting: `["LEGION-211"]`,
			trees:   `["LEGION-208","LEGION-211"]`,
			blocked: `[{"issue":"LEGION-209","blockedBy":["LEGION-300"]},` +
				`{"issue":"LEGION-211","blockedBy":["LEGION-301","LEGION-302"]}]`,
			held:   heldByLink,
			issues: `{` + running + `,` + heldChild + `,` + queuedRoot + `}`,
			want:   "blocked on Dispatch links: 2 — LEGION-209 waits on LEGION-300; LEGION-211 waits on LEGION-301, LEGION-302\n",
		},
		{
			name:    "one",
			active:  `["LEGION-208"]`,
			waiting: `[]`,
			trees:   `["LEGION-208"]`,
			blocked: `[{"issue":"LEGION-209","blockedBy":["LEGION-300"]}]`,
			held:    heldByLink,
			issues:  `{` + running + `,` + heldChild + `}`,
			want:    "blocked on Dispatch links: 1 — LEGION-209 waits on LEGION-300\n",
		},
		{
			name:    "a blocked_by cycle",
			active:  `[]`,
			waiting: `["LEGION-211"]`,
			trees:   `["LEGION-211"]`,
			blocked: `[{"issue":"LEGION-211","blockedBy":["LEGION-212"]},` +
				`{"issue":"LEGION-212","blockedBy":["LEGION-211"],"cycle":"LEGION-211"}]`,
			held:   `[]`,
			issues: `{` + queuedRoot + `}`,
			want:   "blocked on Dispatch links: 2 — LEGION-211 waits on LEGION-212; LEGION-212 waits on LEGION-211 cycle LEGION-211\n",
		},
		{name: "none", active: `[]`, waiting: `[]`, trees: `[]`, blocked: `[]`, held: `[]`, issues: `{}`, want: "blocked on Dispatch links: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + admission(tc.active, tc.waiting, tc.trees, tc.blocked, tc.held) +
				`,"issues":` + tc.issues + `,"pendingStatusWrites":[]}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}

func TestLegionStatePrintsTheHeldIssues(t *testing.T) {
	admission := func(active, trees, held string) string {
		return `"admission":{"cap":2,"active":` + active + `,"waiting":[],"trees":` + trees + `,"blocked":[],"held":` + held + `}`
	}
	issue := func(key, tree, at, status string) string {
		return `"` + key + `":{"key":"` + key + `","generation":1,"phase":"` + at + `","status":"` + status + `","tree":"` + tree +
			`","priority":null,"workers":{}}`
	}
	slotted := func(key, tree, at, status string) string {
		return `"` + key + `":{"key":"` + key + `","generation":1,"phase":"` + at + `","status":"` + status + `","tree":"` + tree +
			`","priority":null,"workers":{},"slot":{"index":0,"admittedAt":"2026-09-23T00:00:00Z"}}`
	}
	heldFromRetro := func(key string) string {
		return `"` + key + `":{"key":"` + key + `","generation":1,"phase":"held","status":"needs_review","tree":"` + key +
			`","priority":null,"workers":{},"heldFrom":"retro"}`
	}
	records := func(issues ...string) string {
		return `{` + strings.Join(issues, ",") + `}`
	}
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},`
	for _, tc := range []struct {
		name, active, trees, held, issues, want string
	}{
		{
			name:   "two words, counted in the ladder's order",
			active: `["LEGION-208"]`,
			trees:  `["LEGION-208"]`,
			held: `[{"issue":"LEGION-209","reason":"design_gate","heldBy":["LEGION-208"]},` +
				`{"issue":"LEGION-210","reason":"tree_parked","heldBy":["LEGION-212"]},` +
				`{"issue":"LEGION-213","reason":"design_gate","heldBy":["LEGION-208"]}]`,
			issues: records(slotted("LEGION-208", "LEGION-208", "admitted", "in_progress"), issue("LEGION-209", "LEGION-208", "admitted", "todo"),
				issue("LEGION-210", "LEGION-212", "admitted", "todo"), issue("LEGION-212", "LEGION-212", "admitted", "backlog"),
				issue("LEGION-213", "LEGION-208", "admitted", "todo")),
			want: "admission.held: 3 issues — tree_parked 1, design_gate 2\n",
		},
		{
			name:   "one issue no word is true of",
			active: `[]`,
			trees:  `["LEGION-209"]`,
			held:   `[{"issue":"LEGION-209","reason":"unclassified"}]`,
			issues: records(issue("LEGION-209", "LEGION-209", "implementing", "in_progress")),
			want:   "admission.held: 1 issue — unclassified 1\n",
		},
		{
			name:   "the two holds of a plan, in the ladder's order",
			active: `["LEGION-217"]`,
			trees:  `["LEGION-214","LEGION-215","LEGION-216"]`,
			held: `[{"issue":"LEGION-214","reason":"unclassified"},` +
				`{"issue":"LEGION-215","reason":"task_stopped"},` +
				`{"issue":"LEGION-216","reason":"children_before_retro","heldBy":["LEGION-217"]}]`,
			issues: records(issue("LEGION-214", "LEGION-214", "implementing", "in_progress"), heldFromRetro("LEGION-215"),
				heldFromRetro("LEGION-216"), slotted("LEGION-217", "LEGION-216", "implementing", "in_progress")),
			want: "admission.held: 3 issues — children_before_retro 1, task_stopped 1, unclassified 1\n",
		},
		{
			name:   "other reasons follow the current ladder in lexical order",
			active: `[]`,
			trees:  `["LEGION-214","LEGION-215","LEGION-219"]`,
			held: `[{"issue":"LEGION-219","reason":"future_hold"},` +
				`{"issue":"LEGION-218","reason":"accepted_ancestor","heldBy":["LEGION-215"]},` +
				`{"issue":"LEGION-214","reason":"unclassified"}]`,
			issues: records(issue("LEGION-214", "LEGION-214", "implementing", "in_progress"),
				issue("LEGION-215", "LEGION-215", "merging", "retro"),
				issue("LEGION-218", "LEGION-215", "admitted", "todo"),
				issue("LEGION-219", "LEGION-219", "admitted", "todo")),
			want: "admission.held: 3 issues — unclassified 1, accepted_ancestor 1, future_hold 1\n",
		},
		{name: "none", active: `[]`, trees: `[]`, held: `[]`, issues: `{}`, want: "admission.held: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + admission(tc.active, tc.trees, tc.held) + `,"issues":` + tc.issues + `,"pendingStatusWrites":[]}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
			if !strings.Contains(out.String(), "held lifecycle rows: none\n") {
				t.Fatalf("legion state printed %q, want the held lifecycle rows on a line of their own: the admission list is not those rows", out.String())
			}
		})
	}
}
