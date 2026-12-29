package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenfd"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const testOperatorToken = "operator-bearer-for-daemon-tests"

func testDSN(t *testing.T) string {
	t.Helper()
	testdb.RequireUnderBazel(t)
	dsn := testdb.ServerDSN(t)
	if dsn != processDSN {
		return dsn
	}
	if clone, ok := testClones.Load(t); ok {
		return clone.(string)
	}
	var clone string
	if fixture := os.Getenv("LEGION_E2E_PARENT_WAITS_TEMPLATE"); fixture != "" {
		clone = testpg.ClonePrepared(t, "legion_daemon_run", fixture)
	} else {
		clone = testpg.Clone(t, "legion_daemon_run")
	}
	testClones.Store(t, clone)
	t.Cleanup(func() { testClones.Delete(t) })
	return clone
}

var testClones sync.Map

func isTestClone(t *testing.T, dsn string) bool {
	clone, ok := testClones.Load(t)
	return ok && clone == dsn
}

func migrateTestStore(t *testing.T, ctx context.Context, dsn string, st *store.Store) {
	t.Helper()
	if !isTestClone(t, dsn) {
		if _, err := st.Migrate(ctx); err != nil {
			t.Fatalf("migrate the test store: %v", err)
		}
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	return testtmp.Dir(t, streamSocket)
}

func tmuxBootEnviron(stateDir string, extra ...string) []string {
	path := "PATH=" + workerbin.LauncherDir(stateDir) + string(filepath.ListSeparator) + os.Getenv("PATH")
	return append([]string{path, "LEGION_GH_PATH=" + os.Getenv("LEGION_GH_PATH")}, extra...)
}

func tmuxCheckEnviron(stateDir string, values map[string]string) []string {
	environ := tmuxBootEnviron(stateDir)
	for name, value := range values {
		environ = append(environ, name+"="+value)
	}
	return environ
}

func bootEnviron(cfg config.Config, o overrides) overrides {
	if o.environ == nil && cfg.Runtime.Name == "tmux" {
		o.environ = tmuxBootEnviron(cfg.StateDir)
	}
	if o.paneLegion == "" && cfg.Runtime.Name == "tmux" {
		var err error
		o.paneLegion, err = os.Executable()
		if err != nil {
			panic(fmt.Errorf("resolve the test executable for the pane launcher: %w", err))
		}
	}
	if cfg.DispatchTokenBroker && (o.environ == nil || !slices.ContainsFunc(o.environ, func(entry string) bool { return strings.HasPrefix(entry, "AGENT_SECRETS_URL=") })) {
		o.environ = sharedScratchBroker().withDaemonIdentity(o.environment())
	}
	return o
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	stateDir := shortTempDir(t)
	tokenFile := filepath.Join(t.TempDir(), "operator-token")
	if err := os.WriteFile(tokenFile, []byte(testOperatorToken+"\n"), 0o600); err != nil {
		t.Fatalf("write the operator token: %v", err)
	}
	port := holdPortOn(t, "127.0.0.1")
	return config.Config{
		Project:                                 "T" + randomSuffix(t)[:9],
		Port:                                    port,
		Bind:                                    "127.0.0.1",
		PostgresDSN:                             testDSN(t),
		StateDir:                                stateDir,
		Runtime:                                 config.Runtime{Name: "tmux"},
		AdmissionCap:                            4,
		DaemonURL:                               "http://127.0.0.1:" + strconv.Itoa(port),
		WorkerStreamPort:                        0,
		WorkerBootTimeout:                       120 * time.Second,
		WorkerBootRegistrationDeadlineIntervals: 3,
		WorkerRPCTimeout:                        5 * time.Second,
		WorkerStopTimeout:                       10 * time.Second,
		TreeStopTimeout:                         60 * time.Second,
		SlowCommandTimeout:                      300 * time.Second,
		ProbeInterval:                           30 * time.Second,
		LaunchFailureLimit:                      3,
		PromptFailureLimit:                      3,
		PromptRetireLimit:                       2,
		OperatorTokenFile:                       tokenFile,
		EnvoyURL:                                "http://127.0.0.1:9020",
		ControllerLaunch:                        config.ControllerLaunchOperator,
	}
}

func randomSuffix(t *testing.T) string {
	t.Helper()
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("random suffix: %v", err)
	}
	return strings.ToUpper(hex.EncodeToString(b[:]))
}

// If this test fails because it is brittle, delete it.
func TestThePortsHandedToADaemonCannotBeTakenBeforeItBinds(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	address := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port))
	if thief, err := net.Listen("tcp", address); err == nil {
		_ = thief.Close()
		t.Fatalf("another listener took %s between the pick and the daemon's bind", address)
	}
	record := &built{}
	o := fakeRuntime(fake.NewRuntime(), record)
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, cfg, o)
	record.mu.Lock()
	streamAddress := record.address
	record.mu.Unlock()
	prefix := "tcp://" + cfg.Bind + ":"
	if !strings.HasPrefix(streamAddress, prefix) || strings.HasSuffix(streamAddress, ":0") {
		t.Fatalf("the worker stream listens on %q, want %s<bound port>", streamAddress, prefix)
	}
	if conn, err := net.DialTimeout("tcp", strings.TrimPrefix(streamAddress, "tcp://"), time.Second); err != nil {
		t.Errorf("the worker stream does not accept on %s: %v", streamAddress, err)
	} else {
		conn.Close()
	}
}

var heldPorts = struct {
	sync.Mutex
	byAddress map[string]net.Listener
}{byAddress: map[string]net.Listener{}}

func holdPortOn(t *testing.T, host string) int {
	t.Helper()
	return holdPortAt(t, host, 0)
}

func holdPortAt(t *testing.T, host string, port int) int {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("hold the port %d (0 for a free one) on %s: %v", port, host, err)
	}
	port = listener.Addr().(*net.TCPAddr).Port
	address := net.JoinHostPort(host, strconv.Itoa(port))
	heldPorts.Lock()
	heldPorts.byAddress[address] = listener
	heldPorts.Unlock()
	t.Cleanup(func() {
		heldPorts.Lock()
		if heldPorts.byAddress[address] == listener {
			delete(heldPorts.byAddress, address)
		}
		heldPorts.Unlock()
		_ = listener.Close()
	})
	return port
}

func takeSocket(address string) (*os.File, int, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	file, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		return nil, 0, fmt.Errorf("take the descriptor of %s: %w", address, err)
	}
	return file, port, nil
}

func heldSocket(t *testing.T) (*os.File, int) {
	t.Helper()
	file, port, err := takeSocket("127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold a loopback port: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file, port
}

func takeHeldSocket(t *testing.T, address string) *os.File {
	t.Helper()
	listener, err := heldListen("tcp", address)
	if err != nil {
		t.Fatalf("take the held port %s: %v", address, err)
	}
	file, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		t.Fatalf("take the descriptor of %s: %v", address, err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func heldSocketListen(socket *os.File, port int) func(network, address string) (net.Listener, error) {
	held := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	return func(network, address string) (net.Listener, error) {
		if network != "tcp" || address != held {
			return nil, &net.AddrError{Err: "the test holds no socket for " + network + " there, only for tcp " + held, Addr: address}
		}
		return net.FileListener(socket)
	}
}

func rebindHeldPorts(t *testing.T, cfg *config.Config) {
	t.Helper()
	cfg.Port = holdPortOn(t, "127.0.0.1")
	cfg.DaemonURL = "http://127.0.0.1:" + strconv.Itoa(cfg.Port)
}

func heldListen(network, address string) (net.Listener, error) {
	heldPorts.Lock()
	listener, held := heldPorts.byAddress[address]
	delete(heldPorts.byAddress, address)
	heldPorts.Unlock()
	if !held {
		return nil, &net.AddrError{Err: "no held listener: call rebindHeldPorts before starting a daemon again on the same config", Addr: address}
	}
	return listener, nil
}

var pollClient = &http.Client{Timeout: time.Second}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

type stillClock struct{}

func (stillClock) Now() time.Time { return time.Now() }

func (stillClock) AfterFunc(time.Duration, func()) supervise.Cancel { return stopped{} }

func (stillClock) At(time.Time, func()) supervise.Cancel { return stopped{} }

func (stillClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type stopped struct{}

func (stopped) Stop() bool { return true }

type built struct {
	mu         sync.Mutex
	conns      runtime.Conns
	address    string
	apps       appauth.Source
	roleApps   appauth.RoleApps
	repository func(context.Context, string) (ghrepo.Repository, string, error)
	store      *store.Store
	cached     func() []ghrepo.Repository
}

func (b *built) connected(token claim.Token) bool {
	b.mu.Lock()
	conns := b.conns
	b.mu.Unlock()
	_, ok := conns.Conn(token)
	return ok
}

func fakeRuntime(rt runtime.Runtime, record *built) overrides {
	return overrides{
		runtime: func(_ context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
			repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
			_ func() bool) (runtime.Runtime, error) {
			record.mu.Lock()
			defer record.mu.Unlock()
			record.conns, record.address, record.apps, record.roleApps, record.repository, record.store, record.cached = listener, address, apps, roleApps, repository, st, cached
			return rt, nil
		},
		clock:  stillClock{},
		listen: heldListen,
	}
}

func boots(t *testing.T, cfg config.Config) (int, time.Time) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	count, firstBootAt, err := st.Boots(ctx, cfg.Project)
	if err != nil {
		t.Fatalf("read the boots: %v", err)
	}
	return count, firstBootAt
}

func TestRunRecordsEveryBootAndKeepsTheFirstBootTime(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)

	if err := runStoppedOnceItsStoreIsOpen(cfg); err != nil {
		t.Fatalf("first run: %v", err)
	}
	count, firstBootAt := boots(t, cfg)
	if count != 1 {
		t.Fatalf("boots after one run = %d, want 1", count)
	}
	if firstBootAt.IsZero() {
		t.Fatal("the first boot has no recorded time")
	}

	rebindHeldPorts(t, &cfg)
	if err := runStoppedOnceItsStoreIsOpen(cfg); err != nil {
		t.Fatalf("second run: %v", err)
	}
	countAgain, firstBootAgain := boots(t, cfg)
	if countAgain != count+1 {
		t.Fatalf("boots after a restart = %d, want %d", countAgain, count+1)
	}
	if !firstBootAgain.Equal(firstBootAt) {
		t.Fatalf("the first boot time moved on a restart: %s, was %s", firstBootAgain, firstBootAt)
	}
}

func runStoppedOnceItsStoreIsOpen(cfg config.Config) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	build := o.runtime
	o.runtime = func(buildCtx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, mapped func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		cancel()
		return build(buildCtx, listener, address, apps, roleApps, repository, st, mapped, held)
	}
	return run(ctx, cfg, quietLogger(), bootEnviron(cfg, o))
}

func TestRunRefusesAnUnreachablePostgresByHostAndNotByPassword(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.PostgresDSN = secretDSN("127.0.0.1:1")
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.storeOpenRetry = &bootprobe.Retry{Initial: time.Millisecond, Max: time.Millisecond, Attempts: storeOpenRetry.Attempts}
	var logs syncBuffer

	refused := make(chan error, 1)
	go func() {
		refused <- run(context.Background(), cfg, slog.New(slog.NewJSONHandler(&logs, nil)), bootEnviron(cfg, o))
	}()

	select {
	case err := <-refused:
		if err == nil {
			t.Fatal("run started without a Postgres to start against")
		}
		if want := fmt.Sprintf("within its retry budget (%d attempts): connect to Postgres at 127.0.0.1:1: ", storeOpenRetry.Attempts); !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal = %v, want it to hold %q", err, want)
		}
		if want := "[postgres/store_open: transient (network)]"; !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal = %v, want it to hold %q", err, want)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the refusal leaks the DSN password: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not refuse an unreachable Postgres within 10s")
	}
	for _, field := range []string{`"msg":"daemon: could not open the store"`, `"boundary":"postgres"`, `"class":"transient"`, `"code":"network"`} {
		if !strings.Contains(logs.String(), field) {
			t.Errorf("the log does not hold %s:\n%s", field, logs.String())
		}
	}
	waits := storeOpenWaits(t, logs.String())
	if len(waits) != storeOpenRetry.Attempts-1 {
		t.Fatalf("the start logged %d waits between its %d attempts, want %d; the log holds:\n%s", len(waits), storeOpenRetry.Attempts, storeOpenRetry.Attempts-1, logs.String())
	}
	for n, wait := range waits {
		if want := fmt.Sprintf("%d/%d", n+1, storeOpenRetry.Attempts); wait["attempt"] != want {
			t.Errorf("wait %d is attempt %v, want %s", n+1, wait["attempt"], want)
		}
		detail, _ := wait["detail"].(string)
		if !strings.Contains(detail, "127.0.0.1:1") || strings.Contains(detail, "hunter2") {
			t.Errorf("wait %d's detail = %q, want the host it could not reach and not the password", n+1, detail)
		}
	}
}

func secretDSN(address string) string {
	return (&url.URL{Scheme: "postgres", User: url.UserPassword("legion", "hunter2"), Host: address, Path: "/legion", RawQuery: "sslmode=disable"}).String()
}

func refusingPostgres(t *testing.T, code, message string) (string, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	accepted := &atomic.Int32{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			go func() {
				defer conn.Close()
				backend := pgproto3.NewBackend(conn, conn)
				if _, err := backend.ReceiveStartupMessage(); err != nil {
					return
				}
				backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: message})
				_ = backend.Flush()
			}()
		}
	}()
	return listener.Addr().String(), accepted
}

func storeOpenWaits(t *testing.T, logs string) []map[string]any {
	t.Helper()
	return bootProbeWaits(t, logs, "Postgres store")
}

func bootProbeWaits(t *testing.T, logs, probe string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, logs, "boot probe failed transiently; waiting to run it again"), func(line map[string]any) bool {
		return line["probe"] != probe
	})
}

func TestRunOpensItsStoreOnTheThirdAttemptAfterTwoResets(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.PostgresDSN = testdb.Outage(t, cfg.PostgresDSN, testdb.Reset, testdb.Reset).DSN
	proxy, err := url.Parse(cfg.PostgresDSN)
	if err != nil {
		t.Fatal("the outage proxy's DSN does not parse")
	}
	var logs syncBuffer
	startDaemonLogging(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}), slog.New(slog.NewJSONHandler(&logs, nil)))

	waits := storeOpenWaits(t, logs.String())
	if len(waits) != 2 {
		t.Fatalf("the start logged %d waits to open its store, want 2, one after each reset; the log holds:\n%s", len(waits), logs.String())
	}
	for n, want := range []struct{ attempt, retryIn string }{{"1/10", "1s"}, {"2/10", "2s"}} {
		wait := waits[n]
		if wait["attempt"] != want.attempt || wait["retryIn"] != want.retryIn {
			t.Errorf("wait %d is attempt %v, retryIn %v; want attempt %s, retryIn %s", n+1, wait["attempt"], wait["retryIn"], want.attempt, want.retryIn)
		}
		detail, _ := wait["detail"].(string)
		if !strings.Contains(detail, "connect to Postgres at "+proxy.Host) || !strings.Contains(detail, "reset by peer") {
			t.Errorf("wait %d's detail = %q, want the reset at %s", n+1, detail, proxy.Host)
		}
	}
	bound := loggedMessages(t, logs.String(), "daemon: opening the store; a connection error that the next attempt can clear is tried again")
	if len(bound) != 1 {
		t.Fatalf("the start logged %d lines naming the bound of its attempts, want 1; the log holds:\n%s", len(bound), logs.String())
	}
	for key, want := range map[string]any{"attempts": float64(10), "attemptLimit": "10s", "firstWait": "1s", "longestWait": "1m4s", "longestTotal": "5m55s"} {
		if bound[0][key] != want {
			t.Errorf("the bound's %s = %v, want %v", key, bound[0][key], want)
		}
	}
}

func TestRunExitsAtOnceWhenPostgresRefusesThePassword(t *testing.T) {
	t.Parallel()
	address, connections := refusingPostgres(t, "28P01", `password authentication failed for user "legion"`)
	cfg := testConfig(t)
	cfg.PostgresDSN = secretDSN(address)
	var logs syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refused := make(chan error, 1)
	go func() {
		refused <- run(ctx, cfg, slog.New(slog.NewJSONHandler(&logs, nil)), bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{})))
	}()

	select {
	case err := <-refused:
		if err == nil {
			t.Fatal("run started against a Postgres that refuses its password")
		}
		if !strings.Contains(err.Error(), address) || !strings.Contains(err.Error(), "SQLSTATE 28P01") {
			t.Errorf("the refusal = %v, want it to name %s and the server's 28P01", err, address)
		}
		if want := "[postgres/store_open: permanent (28P01)]"; !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal = %v, want it to hold %q", err, want)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the refusal leaks the DSN password: %v", err)
		}
	case <-time.After(5 * time.Second):
		cancel()
		testwait.Receive(t, "run to return after its cancel", refused)
		t.Errorf("run did not exit within 5s of a refused password")
	}
	if n := connections.Load(); n != 1 {
		t.Errorf("the start made %d connections to a Postgres that refused its password, want 1", n)
	}
	if waits := storeOpenWaits(t, logs.String()); len(waits) != 0 {
		t.Errorf("the start waited to try a refused password again: %v", waits)
	}
}

func TestRunStopsAtOnceWhileItWaitsToOpenItsStore(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	recorded := cfg
	cfg.PostgresDSN = secretDSN("127.0.0.1:1")
	var logs syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, slog.New(slog.NewJSONHandler(&logs, nil)), bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{})))
	}()

	var ended error
	returned := false
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		select {
		case ended = <-done:
			returned = true
			return true
		default:
		}
		return strings.Contains(logs.String(), `"attempt":"2/10"`)
	}) {
		t.Fatalf("the start logged no second wait to open its store within 10s; the log holds:\n%s", logs.String())
	}
	if returned {
		t.Fatalf("run returned %v before its second wait to open its store; the log holds:\n%s", ended, logs.String())
	}
	cancel()
	stopped := time.Now()
	select {
	case err := <-done:
		took := time.Since(stopped)
		if err != nil {
			t.Fatalf("run stopped during its wait = %v, want a clean stop", err)
		}
		if took > 200*time.Millisecond {
			t.Errorf("run returned %s after its stop, want within 200ms", took)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not return within 30s of its stop")
	}
	if lines := loggedMessages(t, logs.String(), "legion daemon stopped before it opened its store"); len(lines) != 1 || lines[0]["project"] != cfg.Project {
		t.Errorf("the stop's lines = %v, want one naming project %s", lines, cfg.Project)
	}
	if count, _ := boots(t, recorded); count != 0 {
		t.Errorf("boots after a start stopped before its store opened = %d, want 0", count)
	}
}

func TestRunRecordsNoBootWhenItCannotTakeItsPort(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	address := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port))
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.listen = nil

	err := run(context.Background(), cfg, quietLogger(), bootEnviron(cfg, o))
	if err == nil {
		t.Fatal("run returned no error although another listener held its port")
	}
	if !strings.Contains(err.Error(), address) {
		t.Errorf("the refusal does not name the address it could not take: %v", err)
	}
	if count, _ := boots(t, cfg); count != 0 {
		t.Fatalf("boots after a start that never served = %d, want 0", count)
	}
}

func TestAWorkflowBootStampsTheBootItRecordedWhereverItReturns(t *testing.T) {
	t.Parallel()
	board := func(list http.HandlerFunc, listed *atomic.Pointer[time.Time]) func(t *testing.T, project string) string {
		return func(t *testing.T, project string) string {
			return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case servedBootCall(t, w, r, project):
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
					now := time.Now()
					listed.CompareAndSwap(nil, &now)
					list(w, r)
				default:
					t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
				}
			})
		}
	}
	noIssues := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	}
	daemonOverrides := func(t *testing.T) overrides {
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		o.githubAPI = repositoriesGitHub(t)
		return o
	}

	for _, tc := range []struct {
		name      string
		list      func(stop context.CancelFunc) http.HandlerFunc
		takenPort bool
		unfilled  bool
		refusal   string
	}{
		{name: "its port is another listener's", takenPort: true, refusal: "listen on ",
			list: func(context.CancelFunc) http.HandlerFunc { return noIssues }},
		{name: "its reconcile refuses Dispatch's listing", refusal: "list Dispatch issues for admission",
			list: func(context.CancelFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, "not json")
				}
			}},
		{name: "its backfill refuses Dispatch's listing", unfilled: true, refusal: "list Dispatch issues to fill the records with no repository",
			list: func(context.CancelFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, "not json")
				}
			}},
		{name: "the stop comes while its reconcile lists Dispatch's issues",
			list: func(stop context.CancelFunc) http.HandlerFunc {
				return func(_ http.ResponseWriter, r *http.Request) {
					stop()
					select {
					case <-r.Context().Done():
					case <-time.After(time.Minute):
					}
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			var listed atomic.Pointer[time.Time]
			cfg := workflowConfigOn(t, workflowNATS(t), board(tc.list(stop), &listed))
			o := daemonOverrides(t)
			if tc.takenPort {
				o.listen = nil
			}
			var beganUnstamped atomic.Bool
			o.stopBegan = func() {
				if lastBootStopped(t, cfg) == nil {
					beganUnstamped.Store(true)
				}
			}
			if tc.unfilled {
				key := cfg.Project + "-1"
				recordBeforeBoot(t, cfg, doneOn(key, cfg.Project, "acme/widgets", "main"))
				st, err := testpg.OpenStore(context.Background(), cfg.PostgresDSN)
				if err != nil {
					t.Fatalf("open the store: %v", err)
				}
				_, err = st.Pool().Exec(context.Background(), "update issues set repo = '', default_branch = '', github_repo = '' where key = $1", key)
				st.Close()
				if err != nil {
					t.Fatalf("empty the repository of %s: %v", key, err)
				}
			}

			err := run(ctx, cfg, quietLogger(), bootEnviron(cfg, o))
			if tc.refusal == "" && err != nil {
				t.Fatalf("run = %v, want a clean stop", err)
			}
			if tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)) {
				t.Fatalf("run = %v, want the refusal %q", err, tc.refusal)
			}
			if reached := listed.Load() != nil; reached == tc.takenPort {
				t.Fatalf("the boot listed Dispatch's issues: %t, want %t", reached, !tc.takenPort)
			}
			if count, _ := boots(t, cfg); count != 1 {
				t.Fatalf("boots after a workflow boot that returned before it was ready = %d, want 1: it recorded its boot before its first fact", count)
			}
			if stopped := lastBootStopped(t, cfg); stopped == nil {
				t.Fatal("the workflow boot that returned before it was ready left its daemon_boot row with no end, want it stamped as it returned")
			}
			if !beganUnstamped.Load() {
				t.Fatal("the workflow boot that returned before it was ready told run's caller of its stop after it stamped its boot's end, or never; want before")
			}
		})
	}

	t.Run("a boot that serves", func(t *testing.T) {
		t.Parallel()
		var listed atomic.Pointer[time.Time]
		cfg := workflowConfigOn(t, workflowNATS(t), board(noIssues, &listed))
		d := startDaemon(t, cfg, daemonOverrides(t))
		state := d.state()
		first := listed.Load()
		if first == nil {
			t.Fatal("the boot served before it listed Dispatch's issues")
		}
		count, recorded := boots(t, cfg)
		if count != 1 || state.Daemon.Boots != 1 || !state.Daemon.FirstBootAt.Equal(recorded) {
			t.Fatalf("the store records %d boots and the state serves %d, first at %s; want the one boot, first at its row's %s",
				count, state.Daemon.Boots, state.Daemon.FirstBootAt, recorded)
		}
		if !recorded.Before(*first) || !state.Daemon.StartedAt.After(*first) {
			t.Fatalf("the boot's row started at %s and the state serves startedAt %s, with the reconcile's listing of Dispatch's issues at %s; "+
				"want the row before the listing, when the boot recorded itself, and startedAt after it, when the daemon became ready",
				recorded, state.Daemon.StartedAt, *first)
		}
		d.stop()
		if stopped := lastBootStopped(t, cfg); stopped == nil {
			t.Fatal("the workflow boot that served left its daemon_boot row with no end after its stop, want it stamped")
		}
	})
}

func TestRunLogsTheLeakCheckLineAtBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		setting                   leakguard.Setting
		notConfigured, configured int
	}{
		{name: "no shared leak check", notConfigured: 1},
		{name: "the deployment's check", setting: leakCheckSetting, configured: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.LeakCheck = tc.setting
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.listen = nil
			var logged strings.Builder
			if err := run(context.Background(), cfg, slog.New(slog.NewJSONHandler(&logged, nil)), bootEnviron(cfg, o)); err == nil {
				t.Fatal("run returned no error although another listener held its port")
			}
			named := `"repository":"` + tc.setting.Repository.String() + `","manifest_sha256":"` + tc.setting.ManifestSHA256 + `"`
			if got := strings.Count(logged.String(), leakCheckNotConfigured); got != tc.notConfigured {
				t.Fatalf("the boot logged the not-configured line %d times, want %d; log:\n%s", got, tc.notConfigured, logged.String())
			}
			if got := strings.Count(logged.String(), leakCheckConfigured+`",`+named); got != tc.configured {
				t.Fatalf("the boot logged the configured line naming %s %d times, want %d; log:\n%s", named, got, tc.configured, logged.String())
			}
		})
	}
}

func TestRunLogsItsConsumerNamingModeBeforeAnyNATSConnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mode consumernames.Mode
		want string
	}{
		{name: "the default", want: "fixed"},
		{name: "fixed", mode: consumernames.ModeFixed, want: "fixed"},
		{name: "fresh", mode: consumernames.ModeFresh, want: "fresh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.ConsumerNames = tc.mode
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.listen = nil
			var logged strings.Builder
			if err := run(context.Background(), cfg, slog.New(slog.NewJSONHandler(&logged, nil)), bootEnviron(cfg, o)); err == nil {
				t.Fatal("run returned no error although another listener held its port")
			}
			var lines []map[string]any
			for line := range strings.Lines(logged.String()) {
				var fields map[string]any
				if json.Unmarshal([]byte(line), &fields) == nil && fields["msg"] == consumerNamesLine {
					lines = append(lines, fields)
				}
			}
			if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["consumer_names"] != tc.want {
				t.Fatalf("the boot's naming lines = %v, want one INFO line with consumer_names %s; log:\n%s", lines, tc.want, logged.String())
			}
			if strings.Contains(logged.String(), "connect Envoy NATS") {
				t.Fatalf("the boot reached its NATS connect before it failed on its port, so this row cannot show the line comes first; log:\n%s", logged.String())
			}
		})
	}
}

func TestRunServesTheSocketItIsHandedAndLogsItsAddress(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	file, _ := heldSocket(t)
	descriptor, err := syscall.Dup(int(file.Fd()))
	_ = file.Close()
	if err != nil {
		t.Fatalf("copy the held socket's descriptor: %v", err)
	}
	socket, err := listenfd.Inspect("LEGION_LISTEN_FD", strconv.Itoa(descriptor))
	if err != nil {
		_ = syscall.Close(descriptor)
		t.Fatalf("inspect the held socket: %v", err)
	}
	inherited, err := listenfd.Adopt(socket)
	if err != nil {
		t.Fatalf("adopt the held socket: %v", err)
	}
	address := socket.Addr().String()
	if thief, err := net.Listen("tcp", address); err == nil {
		_ = thief.Close()
		t.Fatalf("another listener took %s before the daemon served it", address)
	}
	cfg.Port = socket.Addr().Port
	cfg.DaemonURL = "http://" + address
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.listen = handed(inherited)
	logs := &syncBuffer{}

	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))

	if logged := bootField(t, logs.String(), "address"); logged != address {
		t.Errorf("the boot line names address %q, want %q, the socket the daemon serves on", logged, address)
	}
}

func TestRunServesTheStateOfItsOwnBoot(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))

	state := d.state()
	if state.Daemon.Project != cfg.Project {
		t.Errorf("project = %q, want %q", state.Daemon.Project, cfg.Project)
	}
	if state.Daemon.SchemaVersion < 1 {
		t.Errorf("schema version = %d, want the migrated schema", state.Daemon.SchemaVersion)
	}
	if state.Daemon.Boots != 1 {
		t.Errorf("boots = %d, want this daemon's own first boot", state.Daemon.Boots)
	}
	if state.Daemon.StartedAt.IsZero() {
		t.Error("the running daemon reports no start time")
	}
	if state.Admission.Cap != cfg.AdmissionCap {
		t.Errorf("admission cap = %d, want the configured %d", state.Admission.Cap, cfg.AdmissionCap)
	}
	if len(state.Issues) != 0 {
		t.Errorf("issues = %v, want none before a claim is spawned", state.Issues)
	}

	d.stop()
	replies, cancel := replyContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(replies, http.MethodGet, d.base+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := d.client.Do(request); err == nil {
		response.Body.Close()
		t.Error("the API still answers after run returned")
	}
}

func TestTheStateCarriesTheDaemonsSettingsAndNoSecret(t *testing.T) {
	t.Parallel()
	const privateKey = "-----BEGIN PRIVATE KEY-----\nfixture\n-----END PRIVATE KEY-----"
	cfg := testConfig(t)
	cfg.AdmissionCap = 5
	cfg.GitHubApps = config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1001", PrivateKey: privateKey, Installations: map[string]string{"sjawhar": "2001"}},
		Review:    config.GitHubApp{AppID: "1002", PrivateKey: privateKey, Installations: map[string]string{"sjawhar": "2002"}},
	}
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))

	status, body := d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d; body %s", status, body)
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	settings := state.Settings
	if settings.AdmissionCap != 5 || settings.WorkerBootTimeoutSeconds != 120 || settings.Runtime.Name != "tmux" {
		t.Errorf("settings admission_cap %d, worker_boot_timeout_seconds %d, runtime.name %q; want the configured 5, 120, tmux",
			settings.AdmissionCap, settings.WorkerBootTimeoutSeconds, settings.Runtime.Name)
	}
	if settings.GitHubApps == nil || settings.GitHubApps.Implement.AppID != "1001" || settings.GitHubApps.Review.AppID != "1002" {
		t.Errorf("settings.github_apps = %+v, want both configured Apps by id", settings.GitHubApps)
	}
	for _, secret := range []string{"BEGIN", "postgres://", cfg.PostgresDSN} {
		if bytes.Contains(body, []byte(secret)) {
			t.Errorf("the state carries %q: %s", secret, body)
		}
	}
}

func TestTheStateListsTheHeldLifecycleRowBehindItsIssuesRunningOne(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	issue := cfg.Project + "-1"
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	records := record.NewStore()
	root := runningRoot(issue, phase.Implementing)
	const entry = 1
	suspend, err := record.NewOutboxRow(issue, record.SuperviseRequest{Op: "end_session", Tree: issue, Role: claim.RolePlanner, Generation: 1}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		if _, err := recordtest.SeedEntry(ctx, tx, records, issue, claim.RoleImplementer, record.RunEntry{Entry: entry, Task: "Implement the change."}, time.Time{}); err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, suspend)
	}); err != nil {
		t.Fatalf("record the issue at implementing and its earlier suspend: %v", err)
	}
	var running int64
	if err := st.Pool().QueryRow(ctx, "select id from outbox where issue = $1", issue).Scan(&running); err != nil {
		t.Fatalf("read the suspend's row: %v", err)
	}
	leaseOutboxRow(t, st.Pool(), running)

	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	openTree(t, st.Pool(), cfg.Project, issue)
	holdSlot(t, st.Pool(), issue)
	worker, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(records, workflow.Config{Project: project, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	result, err := intake.ApplyFact(ctx, st.Pool(), "api", "retry:"+issue,
		intake.RestartPhase{Issue: issue, Role: claim.RoleImplementer, Claim: worker}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the retry = %+v, %v; want it accepted", result.Refusal, err)
	}
	starts := entryStartRows(t, st.Pool(), issue)
	if len(starts) != 1 || starts[0].request.Role != claim.RoleImplementer ||
		starts[0].request.Entry != entry || !starts[0].request.ResendEntry || starts[0].request.Task == "" {
		t.Fatalf("the retry's starts = %+v, want one implementer start resending work at entry %d", starts, entry)
	}

	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	got := d.state().HeldOutboxRows
	if len(got) != len(starts) {
		t.Fatalf("heldOutboxRows = %+v, want the retry's one start row alone", got)
	}
	for i, start := range starts {
		if got[i].WaitedSeconds < 0 {
			t.Fatalf("heldOutboxRows[%d] = %+v, want a wait of zero or more seconds", i, got[i])
		}
		got[i].WaitedSeconds = 0
		if want := (api.HeldOutboxRow{ID: start.row.ID, Kind: "supervise", Issue: issue, WaitsOn: running}); got[i] != want {
			t.Fatalf("heldOutboxRows[%d] = %+v, want %+v", i, got[i], want)
		}
	}

	if _, err := st.Pool().Exec(ctx, "update outbox set lease_until = now() - interval '1 minute' where id = $1", running); err != nil {
		t.Fatalf("end the suspend's lease: %v", err)
	}
	if got := d.state().HeldOutboxRows; got == nil || len(got) != 0 {
		t.Fatalf("heldOutboxRows once the suspend's lease ended = %+v, want an empty list", got)
	}
}

func TestTheStateNamesTheWakeThePacingHoldsUntilItRuns(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 30, 1
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-4"
	unfinished := map[claim.Token]claim.Role{}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer} {
		token, err := claim.NewToken(project, issue, role)
		if err != nil {
			t.Fatal(err)
		}
		putClaim(t, cfg, supervise.Claim{
			Token: token, Project: project, Tree: issue, Issue: issue, Role: role,
			Generation: 1, State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(),
		})
		writePrompt(t, cfg, token)
		unfinished[token] = role
	}
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.clock = nil
	d := startDaemon(t, cfg, o)

	testwait.Eventually(t, "the restart's first launch, which the burst lets out at once", func() bool {
		return len(rt.CallsOf("Spawn")) == 1
	})
	launched := rt.CallsOf("Spawn")[0].Spec.Claim
	var held api.WakeWaiting
	var startedAt time.Time
	testwait.Eventually(t, "the state to name the wake the pacing holds", func() bool {
		state := d.state()
		if len(state.WakesWaiting) != 1 {
			return false
		}
		held, startedAt = state.WakesWaiting[0], state.Daemon.StartedAt
		return true
	})
	role, mine := unfinished[held.Claim]
	if !mine || held.Claim == launched || held.Issue != issue || held.Role != role || held.Kind != "launch" {
		t.Fatalf("the wake waiting = %+v, want the launch of the restart's other claim on %s, which %s launched",
			held, issue, launched)
	}
	if due := held.DueAt; !due.After(startedAt) || due.After(startedAt.Add(time.Minute)) {
		t.Fatalf("the wake waiting is due at %s, want a moment after the daemon's start, %s, and inside the minute its pace spreads",
			due, startedAt)
	}

	testwait.Eventually(t, "the wake's turn, which runs the launch it held", func() bool {
		return len(rt.CallsOf("Spawn")) == 2
	})
	if second := rt.CallsOf("Spawn")[1].Spec.Claim; second != held.Claim {
		t.Fatalf("the launch at the wake's turn is of %s, want %s, the claim whose wake the pacing held", second, held.Claim)
	}
	if waiting := d.state().WakesWaiting; len(waiting) != 0 {
		t.Fatalf("wakesWaiting once the wake has run = %+v, want none: the wave has gone out", waiting)
	}
}

func TestTheStateNamesALaunchHeldForItsFailedLaunchesOnItsClaimAndNotAmongTheWakesWaiting(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-7"
	token, err := claim.NewToken(project, issue, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	failures := []time.Time{now.Add(-50 * time.Minute), now.Add(-40 * time.Minute), now.Add(-30 * time.Minute)}
	putClaim(t, cfg, supervise.Claim{
		Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RolePlanner,
		Generation: 1, State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(), LaunchFailureTimes: failures,
	})
	writePrompt(t, cfg, token)
	rt := fake.NewRuntime()
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))

	var state api.State
	testwait.Eventually(t, "the state to name the held launch on its claim's view", func() bool {
		state = d.state()
		return state.Issues[issue].Workers[claim.RolePlanner].Claim.Wake != nil
	})
	held := state.Issues[issue].Workers[claim.RolePlanner].Claim.Wake
	if until := failures[0].Add(time.Hour); held.Kind != supervise.WakeLaunchHeld || !held.DueAt.Equal(until) {
		t.Fatalf("the planner's view names the wake %+v, want a %s wake due at %s, when the oldest failure is an hour old", *held, supervise.WakeLaunchHeld, until)
	}
	if state.WakesWaiting == nil || len(state.WakesWaiting) != 0 {
		t.Fatalf("wakesWaiting = %+v, want an empty list: the pacing holds no wake, and the held launch is on its claim's view alone", state.WakesWaiting)
	}
	if launches := rt.CallsOf("Spawn"); len(launches) != 0 {
		t.Fatalf("the restart launched %+v, want nothing inside the hour", launches)
	}
}

func TestTheStateNamesThePacedCatchUpWaitingOnItsOutboxRow(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	issue := cfg.Project + "-6"
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	due := now.Add(30 * time.Second)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, runningRoot(issue, phase.Implementing), phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("record the running root: %v", err)
	}
	row := pacedCatchUp(t, st.Pool(), records, issue, 1, now, due)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}

	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	waiting := d.state().WakesWaiting
	if len(waiting) != 1 {
		t.Fatalf("wakesWaiting while the catch-up waits its turn = %+v, want the one row the pacing holds", waiting)
	}
	got := waiting[0]
	if got.Claim != architect || got.Issue != issue || got.Role != claim.RoleArchitect || got.Kind != "catch-up" || !got.DueAt.Equal(due) {
		t.Fatalf("the wake waiting = %+v, want the catch-up of %s due at %s", got, architect, due)
	}

	if _, err := st.Pool().Exec(ctx, "update outbox set next_at = $2 where id = $1", row, now.Add(-time.Second)); err != nil {
		t.Fatalf("bring the catch-up's moment forward: %v", err)
	}
	if waiting := d.state().WakesWaiting; len(waiting) != 0 {
		t.Fatalf("wakesWaiting once the catch-up's moment has passed = %+v, want none: its wake is out", waiting)
	}
}

func TestAControllerRegistrationIsInTheStateAndSurvivesARestart(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	if state := d.state(); state.ControllerLocator != nil {
		t.Fatalf("controllerLocator before any controller = %+v, want none", state.ControllerLocator)
	}

	status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("controller secret = %d; body %s", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	status, body = d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: "ses_controller", OmpSessionFile: "/sessions/ses_controller.jsonl",
		AgentID: "ses_controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller = %d; body %s", status, body)
	}
	var registration api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}

	want := func(state api.State) {
		t.Helper()
		locator := state.ControllerLocator
		if locator == nil || locator.Runtime != "tmux" || !locator.External || locator.SessionID != "ses_controller" ||
			locator.RegisteredAt.IsZero() {
			t.Fatalf("controllerLocator = %+v, want the external tmux record of ses_controller", locator)
		}
	}
	want(d.state())

	d.stop()
	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	want(d.state())
	status, body = d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: "ses_controller", Secret: registration.Secret}, false)
	if status != http.StatusOK {
		t.Fatalf("the controller's grant after a restart = %d; body %s", status, body)
	}
}

type daemon struct {
	t         *testing.T
	cfg       config.Config
	cancel    context.CancelFunc
	done      chan error
	transport *http.Transport
	client    *http.Client
	base      string
	logs      *syncBuffer
	stopped   atomic.Bool
	storeOnce sync.Once
	st        *store.Store
}

const testOwedPassRest = 10 * time.Millisecond

func startDaemon(t *testing.T, cfg config.Config, o overrides) *daemon {
	t.Helper()
	return startDaemonLogging(t, cfg, o, quietLogger())
}

func startDaemonLogging(t *testing.T, cfg config.Config, o overrides, log *slog.Logger) *daemon {
	t.Helper()
	return startDaemonLoggingFor(t, t, cfg, o, log)
}

func startDaemonLoggingFor(t, fail *testing.T, cfg config.Config, o overrides, log *slog.Logger) *daemon {
	t.Helper()
	fail.Helper()
	if o.githubAPI == "" {
		o.githubAPI = repositoriesGitHub(t)
	}
	o = bootEnviron(cfg, o)
	if o.owedRest == 0 {
		o.owedRest = testOwedPassRest
	}
	if o.storeTracer == nil {
		o.storeTracer = sqlcheck.Process
	} else {
		o.storeTracer = multitracer.New(o.storeTracer, sqlcheck.Process)
	}
	kept := &syncBuffer{}
	log = slog.New(slog.NewMultiHandler(log.Handler(), slog.NewJSONHandler(kept, nil)))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", kept.String())
		}
	})
	started := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	transport := &http.Transport{}
	d := &daemon{
		t: t, cfg: cfg, cancel: cancel, done: make(chan error, 1), transport: transport,
		client: &http.Client{Transport: transport},
		logs:   kept,
		base:   "http://127.0.0.1:" + strconv.Itoa(cfg.Port),
	}
	serving := make(chan struct{})
	held := o.beforeServingLatched
	o.beforeServingLatched = func(hold context.Context) {
		close(serving)
		if held != nil {
			held(hold)
		}
	}
	go func() { d.done <- run(ctx, cfg, log, o) }()
	t.Cleanup(d.stop)
	wait := testwait.Context(t)
	select {
	case <-serving:
	case exited := <-d.done:
		d.stopped.Store(true)
		fail.Fatalf("the daemon exited after %s, before it served HTTP: %v", time.Since(started).Round(time.Millisecond), exited)
	case <-wait.Done():
		fail.Fatalf("the daemon did not serve HTTP on %s before testwait.Context ended after %s", d.base, time.Since(started).Round(time.Millisecond))
	}
	request, err := http.NewRequestWithContext(wait, http.MethodGet, d.base+"/healthz", nil)
	if err != nil {
		fail.Fatal(err)
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		fail.Fatalf("the daemon serves HTTP on %s, and GET /healthz failed: %v", d.base, err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		fail.Fatalf("the daemon serves HTTP on %s, and GET /healthz answered %s", d.base, response.Status)
	}
	t.Logf("the daemon answered /healthz %s after it started; boot stages: %s", time.Since(started).Round(time.Millisecond), bootStages(kept.String(), started))
	return d
}

func bootStages(log string, started time.Time) string {
	var stages []string
	for line := range strings.Lines(log) {
		var entry struct {
			Time  time.Time `json:"time"`
			Msg   string    `json:"msg"`
			Stage string    `json:"stage"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Msg != "legion workflow boot stage" {
			continue
		}
		stages = append(stages, fmt.Sprintf("%s +%.2fs", entry.Stage, entry.Time.Sub(started).Seconds()))
	}
	return strings.Join(stages, ", ")
}

const repositoriesGitHubHead = "5ab1e0f000000000000000000000000000000000"

func repositoriesGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		if parts := strings.Split(rest, "/"); r.Method == http.MethodGet && isRepository && len(parts) == 2 {
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
			return
		}
		if answerRoleFileRead(w, r) {
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
}

func (d *daemon) stop() {
	d.t.Helper()
	if d.stopped.Swap(true) {
		return
	}
	d.transport.CloseIdleConnections()
	d.cancel()
	select {
	case err := <-d.done:
		if err != nil {
			d.t.Fatalf("run: %v", err)
		}
	case <-time.After(stopHangGuard(stopBudget)):
		d.t.Fatal("run did not return after its context was cancelled")
	}
}

func replySpare() time.Duration { return testwait.Margin() / 2 }

func replyContext(t *testing.T, spans ...testwait.Span) (context.Context, context.CancelFunc) {
	span := testwait.DefaultSpan
	switch {
	case len(spans) > 1:
		panic(fmt.Sprintf("replyContext: a call gives at most one testwait.Span, and this one gave %d", len(spans)))
	case len(spans) == 1 && time.Duration(spans[0]) <= testwait.DefaultSpan:
		panic(fmt.Sprintf("replyContext: Span %s is not longer than testwait.DefaultSpan %s", time.Duration(spans[0]), testwait.DefaultSpan))
	case len(spans) == 1:
		span = time.Duration(spans[0])
	}
	spare := replySpare()
	end := time.Now().Add(span + spare)
	if deadline, bounded := t.Deadline(); bounded && deadline.Add(-spare).Before(end) {
		end = deadline.Add(-spare)
	}
	return context.WithDeadline(context.Background(), end)
}

func (d *daemon) request(method, path string, body any, operator bool) (int, []byte) {
	d.t.Helper()
	replies, cancel := replyContext(d.t)
	defer cancel()
	return d.requestUnder(replies, method, path, body, operator)
}

func (d *daemon) requestUnder(ctx context.Context, method, path string, body any, operator bool) (int, []byte) {
	d.t.Helper()
	bearer := ""
	if operator {
		bearer = testOperatorToken
	}
	return d.requestWithBearer(ctx, method, path, body, bearer)
}

func (d *daemon) requestAs(method, path string, body any, bearer string) (int, []byte) {
	d.t.Helper()
	replies, cancel := replyContext(d.t)
	defer cancel()
	return d.requestWithBearer(replies, method, path, body, bearer)
}

func (d *daemon) requestWithBearer(ctx context.Context, method, path string, body any, bearer string) (int, []byte) {
	d.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			d.t.Fatalf("encode the request: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.base+path, reader)
	if err != nil {
		d.t.Fatalf("build the request: %v", err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if strings.HasPrefix(path, "/legion/v1/operator/") {
		req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
	}
	response, err := d.client.Do(req)
	if err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answered, err := io.ReadAll(response.Body)
	if err != nil {
		d.t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return response.StatusCode, answered
}

func operatorGet(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	return client.Do(request)
}

func operatorStateRequest(target string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	return request
}

func (d *daemon) reportActivity(token claim.Token, session, secret string, background claim.BackgroundWork) error {
	encoded, err := json.Marshal(claim.ActivityRequest{
		ClaimToken: token,
		SessionID:  session,
		Secret:     secret,
		Activity:   claim.SessionActivity{At: time.Now().UTC(), BackgroundWork: background},
	})
	if err != nil {
		return fmt.Errorf("encode the turn's report of %s: %w", token, err)
	}
	replies, cancel := replyContext(d.t)
	defer cancel()
	request, err := http.NewRequestWithContext(replies, http.MethodPost, d.base+"/legion/v1/claims/activity", bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("build the turn's report of %s: %w", token, err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := d.client.Do(request)
	if err != nil {
		return fmt.Errorf("post the turn's report of %s: %w", token, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(response.Body)
		var refusal api.Failure
		if response.StatusCode == http.StatusConflict && json.Unmarshal(body, &refusal) == nil &&
			refusal.Code == "CLAIM_RETIRED" && refusal.Error != "" {
			return nil
		}
		return fmt.Errorf("the turn's report of %s = %d %s, want 204 or CLAIM_RETIRED", token, response.StatusCode, body)
	}
	return nil
}

func TestRigActivityRefusalMatchesTheWorkerClient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		body   string
		ok     bool
	}{
		{"accepted", 204, "", true},
		{"retired", 409, `{"code":"CLAIM_RETIRED","error":"the claim is retired"}`, true},
		{"missing sentence", 409, `{"code":"CLAIM_RETIRED"}`, false},
		{"empty sentence", 409, `{"code":"CLAIM_RETIRED","error":""}`, false},
		{"wrong code", 409, `{"code":"OTHER","error":"the claim is retired"}`, false},
		{"wrong status", 403, `{"code":"CLAIM_RETIRED","error":"the claim is retired"}`, false},
		{"malformed", 409, `{`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			d := &daemon{t: t, client: server.Client(), base: server.URL}
			err := d.reportActivity("token", "session", "secret", claim.BackgroundWork{})
			if (err == nil) != tc.ok {
				t.Fatalf("reportActivity error = %v, want success %t", err, tc.ok)
			}
		})
	}
}

func TestTheStateReaderReadsAgainOnlyOnAChangedReadWithinItsBound(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	changed := "GET the state = 503; body " + stateChangedWhileReading
	refusedAs := func(text string) func(error) bool {
		return func(err error) bool { return err != nil && err.Error() == text }
	}
	for _, tc := range []struct {
		name            string
		answer          func(read int32, since time.Duration) (int, string, time.Duration)
		reads           func(n int32) bool
		atLeast, atMost time.Duration
		want            func(error) bool
		wants           string
	}{
		{name: "a changed read that clears", answer: func(read int32, _ time.Duration) (int, string, time.Duration) {
			if read < 3 {
				return http.StatusServiceUnavailable, stateChangedWhileReading, 0
			}
			return http.StatusOK, `{}`, 0
		}, reads: func(n int32) bool { return n == 3 }, want: func(err error) bool { return err == nil }, wants: "no error"},
		{name: "a changed read past the bound", answer: func(int32, time.Duration) (int, string, time.Duration) {
			return http.StatusServiceUnavailable, stateChangedWhileReading, 0
		}, reads: func(n int32) bool { return n > 1 }, atLeast: bound, want: refusedAs(changed), wants: changed},
		{name: "another refusal", answer: func(int32, time.Duration) (int, string, time.Duration) {
			return http.StatusInternalServerError, `{"error":"state unavailable"}`, 0
		}, reads: func(n int32) bool { return n == 1 },
			want: refusedAs(`GET the state = 500; body {"error":"state unavailable"}`), wants: `GET the state = 500; body {"error":"state unavailable"}`},
		{name: "a 503 with another body", answer: func(int32, time.Duration) (int, string, time.Duration) {
			return http.StatusServiceUnavailable, `{"error":"store unavailable"}`, 0
		}, reads: func(n int32) bool { return n == 1 },
			want: refusedAs(`GET the state = 503; body {"error":"store unavailable"}`), wants: `GET the state = 503; body {"error":"store unavailable"}`},
		{name: "a success read after the bound", answer: func(read int32, since time.Duration) (int, string, time.Duration) {
			if read == 1 {
				return http.StatusServiceUnavailable, stateChangedWhileReading, bound - bound/8 - since
			}
			return http.StatusOK, `{}`, 0
		}, reads: func(n int32) bool { return n == 1 }, want: refusedAs(changed), wants: changed},
		{name: "a success answered after the bound", answer: func(_ int32, since time.Duration) (int, string, time.Duration) {
			return http.StatusOK, `{}`, 2*bound - since
		}, reads: func(n int32) bool { return n == 1 }, atMost: bound + bound/2,
			want: func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }, wants: "context deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			var firstOnce sync.Once
			var first time.Time
			began := time.Now()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				firstOnce.Do(func() { first = time.Now() })
				status, body, delay := tc.answer(reads.Add(1), time.Since(first))
				if delay > 0 {
					time.Sleep(delay)
				}
				if time.Since(began) > 20*bound {
					status, body = http.StatusTeapot, `{"error":"the reader did not stop at its bound"}`
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			d := &daemon{t: t, client: server.Client(), base: server.URL}
			start := time.Now()
			_, err := d.readSettledState(bound)
			took := time.Since(start)
			if !tc.want(err) || !tc.reads(reads.Load()) || took < tc.atLeast || tc.atMost > 0 && took > tc.atMost {
				t.Fatalf("the state read = error %v after %d reads in %v, want %s in at least %v and at most %v (0: no limit)",
					err, reads.Load(), took, tc.wants, tc.atLeast, tc.atMost)
			}
		})
	}
}

func (d *daemon) state() api.State {
	d.t.Helper()
	status, body := d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		d.t.Fatalf("GET the state = %d; body %s", status, body)
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		d.t.Fatalf("decode the state %s: %v", body, err)
	}
	return state
}

func (d *daemon) readSettledState(bound time.Duration) (api.State, error) {
	d.t.Helper()
	replies, cancel := replyContext(d.t)
	defer cancel()
	deadline := time.Now().Add(bound)
	if replied, bounded := replies.Deadline(); bounded && replied.Before(deadline) {
		deadline = replied
	}
	var body []byte
	for {
		ctx, done := context.WithDeadline(replies, deadline)
		status, answered, err := d.readStateOnce(ctx)
		done()
		if err != nil {
			return api.State{}, err
		}
		body = answered
		if status == http.StatusOK {
			break
		}
		if status != http.StatusServiceUnavailable || strings.TrimSpace(string(body)) != stateChangedWhileReading {
			return api.State{}, fmt.Errorf("GET the state = %d; body %s", status, body)
		}
		time.Sleep(settledStateReadInterval)
		if !time.Now().Before(deadline) {
			return api.State{}, fmt.Errorf("GET the state = %d; body %s", status, body)
		}
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		return api.State{}, fmt.Errorf("decode the state %s: %v", body, err)
	}
	return state, nil
}

const settledStateReadInterval = 50 * time.Millisecond

func (d *daemon) readStateOnce(ctx context.Context) (int, []byte, error) {
	d.t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/legion/v1/state", nil)
	if err != nil {
		return 0, nil, fmt.Errorf("build the state read: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := d.client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("GET the state: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read the answer to GET the state: %w", err)
	}
	return response.StatusCode, body, nil
}

func (d *daemon) claims() []api.OperatorClaim {
	d.t.Helper()
	status, body := d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	if status != http.StatusOK {
		d.t.Fatalf("list the claims = %d; body %s", status, body)
	}
	var list api.OperatorClaims
	if err := json.Unmarshal(body, &list); err != nil {
		d.t.Fatalf("decode the claims %s: %v", body, err)
	}
	return list.Claims
}

func (d *daemon) claim(token claim.Token) api.OperatorClaim {
	d.t.Helper()
	status, body := d.request(http.MethodGet, "/legion/v1/operator/claims?token="+url.QueryEscape(string(token)), nil, true)
	if status != http.StatusOK {
		d.t.Fatalf("read claim %s = %d; body %s", token, status, body)
	}
	var list api.OperatorClaims
	if err := json.Unmarshal(body, &list); err != nil {
		d.t.Fatalf("decode claim %s: %v; body %s", token, err, body)
	}
	return listedClaim(d.t, list.Claims, token)
}

func claimHeldIn(served api.OperatorClaim, want supervise.ClaimState, stored func() supervise.ClaimState) bool {
	if served.State != string(api.ClaimWordOf(want)) || served.InTurn != api.InTurn(want) {
		return false
	}
	return stored == nil || stored() == want
}

func (d *daemon) stored(token claim.Token) func() supervise.ClaimState {
	return func() supervise.ClaimState {
		d.t.Helper()
		return storedClaimState(d.t, d.storePool(), token)
	}
}

func (d *daemon) storePool() *store.Pool {
	d.t.Helper()
	d.storeOnce.Do(func() {
		st, err := store.Open(context.Background(), d.cfg.PostgresDSN)
		if err != nil {
			d.t.Fatalf("open a store on the daemon's database: %v", err)
		}
		d.t.Cleanup(st.Close)
		d.st = st
	})
	if d.st == nil {
		d.t.Fatal("the store on the daemon's database did not open")
	}
	return d.st.Pool()
}

func TestTheClaimHelperReadsOneTokenAndTheInventoryStillReadsAll(t *testing.T) {
	t.Parallel()
	const token claim.Token = "legion-legion-legion-3-reviewer"
	claims := []api.OperatorClaim{
		{Token: token, State: string(api.ClaimWordOf(supervise.StateWorking)), InTurn: true, Session: "kept-session"},
		{Token: "legion-legion-legion-4-planner", State: string(api.ClaimWordOf(supervise.StateQueued))},
	}
	for _, single := range []bool{true, false} {
		t.Run(strconv.FormatBool(single), func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wantQuery := ""
				listed := claims
				if single {
					wantQuery = "token=" + string(token)
					listed = claims[:1]
				}
				if r.Method != http.MethodGet || r.URL.Path != "/legion/v1/operator/claims" ||
					r.URL.RawQuery != wantQuery || r.Header.Get("Authorization") != "Bearer "+testOperatorToken {
					t.Errorf("claims request = %s %s, want GET /legion/v1/operator/claims?%s with operator authorization", r.Method, r.URL, wantQuery)
					http.Error(w, "unexpected claims request", http.StatusBadRequest)
					return
				}
				if err := json.NewEncoder(w).Encode(api.OperatorClaims{Claims: listed}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			d := &daemon{t: t, client: server.Client(), base: server.URL}
			if single {
				if got := d.claim(token); got.Token != token || !claimHeldIn(got, supervise.StateWorking, nil) || got.Session != "kept-session" {
					t.Fatalf("single claim = %+v, want the requested working claim on its kept session", got)
				}
			} else if got := d.claims(); len(got) != 2 || got[0].Token != token || !claimHeldIn(got[1], supervise.StateQueued, nil) {
				t.Fatalf("inventory = %+v, want both working and queued claims", got)
			}
		})
	}
}

func listedClaim(t *testing.T, claims []api.OperatorClaim, token claim.Token) api.OperatorClaim {
	t.Helper()
	for _, c := range claims {
		if c.Token == token {
			return c
		}
	}
	tokens := make([]string, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, string(c.Token))
	}
	slices.Sort(tokens)
	t.Fatalf("the daemon lists no claim %s; it lists %d: %s", token, len(claims), strings.Join(tokens, " "))
	return api.OperatorClaim{}
}

func (d *daemon) spawn(req api.SpawnRequest) claim.Token {
	d.t.Helper()
	status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", req, true)
	if status != http.StatusCreated {
		d.t.Fatalf("spawn = %d; body %s", status, body)
	}
	var spawned api.OperatorClaim
	if err := json.Unmarshal(body, &spawned); err != nil {
		d.t.Fatalf("decode the spawned claim %s: %v", body, err)
	}
	return spawned.Token
}

func lastLaunch(t *testing.T, rt *fake.Runtime, token claim.Token) runtime.SpawnSpec {
	t.Helper()
	calls := rt.Calls()
	for i := len(calls) - 1; i >= 0; i-- {
		if (calls[i].Method == "Spawn" || calls[i].Method == "Resume") && calls[i].Spec.Claim == token {
			return calls[i].Spec
		}
	}
	t.Fatalf("no launch of %s was made; the runtime saw %v", token, rt.Methods())
	return runtime.SpawnSpec{}
}

type shim struct {
	t        *testing.T
	conn     net.Conn
	lines    *bufio.Reader
	writer   *shimwire.Writer
	inTurn   atomic.Bool
	stopping chan struct{}
	serving  sync.WaitGroup
}

type aloneTurnQueue struct {
	last  chan struct{}
	turns int
}

func (q *aloneTurnQueue) queue(sh *shim, mu *sync.Mutex, turn func(beforeEnd func())) {
	before, done := q.last, make(chan struct{})
	q.last = done
	q.turns++
	sh.serving.Add(1)
	go func() {
		defer sh.serving.Done()
		defer close(done)
		beforeEnd := sync.OnceFunc(func() {
			mu.Lock()
			q.turns--
			mu.Unlock()
		})
		defer beforeEnd()
		if before != nil {
			select {
			case <-before:
			case <-sh.stopping:
				return
			}
		}
		if !sh.ending() {
			turn(beforeEnd)
		}
	}()
}

func (q *aloneTurnQueue) open() <-chan struct{} {
	if q.last == nil {
		return nil
	}
	select {
	case <-q.last:
		return nil
	default:
		return q.last
	}
}

func (q *aloneTurnQueue) streaming() bool {
	return q.turns > 0
}

func dialShim(t *testing.T, address, bootToken string) *shim {
	t.Helper()
	conn, err := net.Dial("unix", strings.TrimPrefix(address, "unix://"))
	if err != nil {
		t.Fatalf("dial the worker stream %s: %v", address, err)
	}
	s := newTestShim(t, conn)
	s.send(shimwire.Hello2{BootToken: bootToken})
	if frame := s.next(); frame.FrameType() != shimwire.TypeHelloAck {
		t.Fatalf("the daemon answered the hello with %#v, want hello_ack", frame)
	}
	return s
}

func (s *shim) serve(answer func()) {
	_ = s.conn.SetReadDeadline(time.Time{})
	s.serving.Add(1)
	go func() {
		defer s.serving.Done()
		answer()
	}()
}

func (s *shim) end() {
	close(s.stopping)
	_ = s.conn.SetReadDeadline(time.Now())
	testwait.Returns(s.t, "the shim's serving goroutines to return", s.serving.Wait)
	_ = s.conn.Close()
}

func (s *shim) ending() bool {
	select {
	case <-s.stopping:
		return true
	default:
		return false
	}
}

func (s *shim) send(frame shimwire.Frame) {
	s.t.Helper()
	switch frame.(type) {
	case shimwire.AgentStart:
		s.inTurn.Store(true)
	case shimwire.AgentEnd:
		s.inTurn.Store(false)
	}
	if err := s.writer.WriteFrame(frame); err != nil {
		s.t.Fatalf("send %s: %v", frame.FrameType(), err)
	}
}

func (s *shim) next() shimwire.Frame {
	s.t.Helper()
	if err := s.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		s.t.Fatalf("set the read deadline: %v", err)
	}
	line, err := s.lines.ReadBytes('\n')
	if err != nil {
		s.t.Fatalf("read a frame from the daemon: %v", err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		s.t.Fatalf("decode %q: %v", line, err)
	}
	return frame
}

func (s *shim) closed() {
	s.t.Helper()
	if err := s.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		s.t.Fatalf("set the read deadline: %v", err)
	}
	if line, err := s.lines.ReadBytes('\n'); err == nil {
		s.t.Fatalf("the daemon sent %q where the connection should have closed", line)
	}
}

func (s *shim) answerState(id string, streaming bool) {
	s.t.Helper()
	data, err := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
	if err != nil {
		s.t.Fatalf("encode the agent's state: %v", err)
	}
	s.send(shimwire.Response{ID: id, Command: shimwire.TypeGetState, Success: true, Data: data})
}

func (s *shim) prompt() shimwire.Prompt {
	s.t.Helper()
	for {
		switch f := s.next().(type) {
		case shimwire.NegotiateProtocol:
			s.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			s.answerState(f.ID, s.inTurn.Load())
		case shimwire.Prompt:
			return f
		default:
			s.t.Fatalf("the daemon sent %#v, want a prompt", f)
		}
	}
}

func liveTreeBoard(t *testing.T, project string) string {
	t.Helper()
	return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case servedBootCall(t, w, r, project):
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]any{}); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	})
}

func bootOverALiveTree(t *testing.T, repo string, tokens appauth.Source, githubAPI string, log *slog.Logger) (string, *daemon, api.LiveRepositoryView) {
	t.Helper()
	cfg := workflowConfigOn(t, workflowNATS(t), liveTreeBoard)
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	root := seedLiveTreeOn(t, cfg, repo)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens, o.githubAPI = tokens, githubAPI
	d := startDaemonLogging(t, cfg, o, log)
	var entry api.LiveRepositoryView
	settled(t, d, "name "+repo+" with what GitHub answered for it", func(state api.State) bool {
		for _, live := range state.Repositories.Live {
			if live.Repo == repo && (live.Apps != nil || live.ReadError != "") {
				entry = live
				return true
			}
		}
		return false
	})
	return root, d, entry
}

func seedLiveTreeOn(t *testing.T, cfg config.Config, repo string) string {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	if !isTestClone(t, cfg.PostgresDSN) {
		ctx := context.Background()
		st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
		if err != nil {
			t.Fatalf("open the store: %v", err)
		}
		_, err = st.Migrate(ctx)
		st.Close()
		if err != nil {
			t.Fatalf("migrate the store: %v", err)
		}
	}
	seedWorkflowTree(t, cfg.PostgresDSN, project, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
		Project: cfg.Project, Tree: root, Title: "a tree on " + repo, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", HandedOver: true, Rank: "A"})
	return root
}

func warnLinesNaming(logged string, words ...string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if !strings.Contains(line, `"level":"WARN"`) {
			continue
		}
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(line, word) }) {
			lines = append(lines, line)
		}
	}
	return lines
}

func errorLines(logged string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, `"level":"ERROR"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestABootOverARecordOnARepositoryAnAppIsNotInstalledOnNamesTheApp(t *testing.T) {
	t.Parallel()
	tokens := &workflowTokenRecorder{missing: map[string]bool{"review acme/widgets": true}}
	_, _, entry := bootOverALiveTree(t, "acme/widgets", tokens, repositoriesGitHub(t), quietLogger())
	if entry.Apps == nil || !entry.Apps.Implement || entry.Apps.Review || entry.ReadError != "" {
		t.Fatalf("state's entry for acme/widgets = %+v, want the implement App installed and the review App not", entry)
	}
	if got, want := entry.NotInstalled(), "the review App is not installed on acme/widgets"; got != want {
		t.Fatalf("state's entry for acme/widgets says %q, want %q", got, want)
	}
}

func TestABootOverARecordWhoseInstallationReadFailsAnswersItsState(t *testing.T) {
	t.Parallel()
	failure := errors.New("read whether the implement App is installed on acme/widgets failed (403)")
	tokens := &workflowTokenRecorder{failing: map[string]error{"implement acme/widgets": failure}}
	var logged syncBuffer
	_, _, entry := bootOverALiveTree(t, "acme/widgets", tokens, repositoriesGitHub(t), slog.New(slog.NewJSONHandler(&logged, nil)))
	want := "the implement App's installation on acme/widgets could not be read: " + failure.Error()
	if entry.Apps != nil || entry.ReadError != want {
		t.Fatalf("state's entry for acme/widgets = %+v, want no Apps and the read error %q", entry, want)
	}
	if failed := errorLines(logged.String()); len(failed) != 0 {
		t.Fatalf("ERROR lines = %q, want none: one repository's failed read refuses no boot", failed)
	}
	if warned := warnLinesNaming(logged.String(), "leaves it unworkable for now", `"repo":"acme/widgets"`, failure.Error(), `"live":true`, `"retryIn":"30s"`); len(warned) != 1 {
		t.Fatalf("WARN lines naming the failed read = %q, want one", warned)
	}
}

func TestABootOverARecordOnAMissingRepositoryServes(t *testing.T) {
	t.Parallel()
	missing := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
	var logged syncBuffer
	root, d, entry := bootOverALiveTree(t, "acme/gone", &workflowTokenRecorder{}, missing, slog.New(slog.NewJSONHandler(&logged, nil)))
	if entry.Apps == nil || !entry.Apps.Implement || !entry.Apps.Review || !strings.HasPrefix(entry.ReadError, "the name and default branch of acme/gone could not be read: ") ||
		!strings.Contains(entry.ReadError, "404") {
		t.Fatalf("state's entry for acme/gone = %+v, want both Apps installed and GitHub's 404 as its read error", entry)
	}
	if status, body := d.request(http.MethodGet, "/readyz", nil, false); status != http.StatusOK {
		t.Fatalf("GET /readyz = %d %s, want 200: the daemon serves over a record on a missing repository", status, body)
	}
	if warned := warnLinesNaming(logged.String(), "leaves it unworkable for now", `"repo":"acme/gone"`, "the name and default branch of acme/gone could not be read: "); len(warned) != 1 {
		t.Fatalf("WARN lines naming acme/gone's read error = %q, want one", warned)
	}
	st, err := testpg.OpenStore(context.Background(), d.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	kept := storedIssueOf(t, context.Background(), st.Pool(), record.NewStore(), root)
	if kept.Repo != "acme/gone" || kept.GitHubRepo != "acme/gone" || kept.DefaultBranch != "main" || kept.Phase != phase.Implementing {
		t.Fatalf("%s after the boot = %+v, want it unchanged on acme/gone@main in implementing", root, kept)
	}
}

const servesNoRepositoryLine = "the daemon serves no repository until an issue names one"

func TestABootWithNoLiveRecordSaysItServesNoRepository(t *testing.T) {
	t.Parallel()
	t.Run("no live record", func(t *testing.T) {
		cfg := workflowConfig(t, workflowNATS(t))
		var logged syncBuffer
		o := fakeRuntime(fake.NewRuntime(), &built{})
		tokens := &workflowTokenRecorder{}
		o.workflowTokens = tokens
		o.githubAPI = repositoriesGitHub(t)
		o.owedRest = testOwedPassRest
		startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logged, nil)))
		if got := tokens.Roles(); len(got) != 0 {
			t.Fatalf("App token roles = %v, want none: the key proof under the App's JWT mints no token for an owner, and no record names a repository", got)
		}
		lines := loggedLines(t, logged.String(), servesNoRepositoryLine)
		if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["project"] != cfg.Project {
			t.Fatalf("lines saying %q = %v, want one at INFO naming project %s\nlog:\n%s", servesNoRepositoryLine, lines, cfg.Project, logged.String())
		}
		if line := strings.ToLower(fmt.Sprint(lines[0])); strings.Contains(line, "mapp") {
			t.Fatalf("the line %v names a mapping, want none", lines[0])
		}
	})

	t.Run("one live record", func(t *testing.T) {
		var logged syncBuffer
		bootOverALiveTree(t, "acme/widgets", &workflowTokenRecorder{}, repositoriesGitHub(t), slog.New(slog.NewJSONHandler(&logged, nil)))
		if lines := loggedLines(t, logged.String(), servesNoRepositoryLine); len(lines) != 0 {
			t.Fatalf("lines saying %q = %v, want none: a live record names acme/widgets", servesNoRepositoryLine, lines)
		}
	})
}

func TestAnIssueMovedWhileBootListsIsStillAdmitted(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	js := workflowJetStream(t, natsURL)
	captured, err := os.ReadFile("../intake/testdata/dispatch/issue-updated.json")
	if err != nil {
		t.Fatalf("read the captured Dispatch issue.updated event: %v", err)
	}
	var key, moved, stored string
	var once sync.Once
	var readsMu sync.Mutex
	var reads []string
	const viewTitle = "The title Dispatch shows now"
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		moved = strings.ReplaceAll(strings.ReplaceAll(string(captured), "CAPTURE", project), `"dispatch-15"`, `"dispatch-9015"`)
		moved = strings.Replace(moved, `"source_event_id": "15"`, `"source_event_id": "9015"`, 1)
		moved = strings.Replace(moved, `{\"id\":15,`, `{\"id\":9015,`, 1)
		moved = strings.Replace(moved, `\"labels\":[]`, `\"labels\":[\"legion\"]`, 1)
		moved = strings.Replace(moved, `\"resolved_repo\":\"sjawhar/legion\"`, `\"resolved_repo\":\"acme/widgets\"`, 1)
		var envelope struct {
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal([]byte(moved), &envelope); err != nil {
			t.Fatalf("decode the move's envelope: %v", err)
		}
		stored = envelope.Payload
		key = project + "-3"
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			if servedBootCall(t, w, r, project) {
				return
			}
			if r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues/"+key+"/events" && r.URL.Query().Has("ids") {
				readsMu.Lock()
				reads = append(reads, r.URL.Query().Get("ids"))
				readsMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("ids") != "9015" {
					_, _ = io.WriteString(w, `[]`)
					return
				}
				_, _ = io.WriteString(w, "["+stored+"]")
				return
			}
			if r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+key && r.URL.RawQuery == "exclude=artifacts" {
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{"key": key, "project": project, "title": viewTitle,
					"status": "todo", "rank": "UUU", "labels": []string{"legion"}, "last_seq": 2, "resolved_repo": "acme/widgets"}); err != nil {
					t.Errorf("write Dispatch issue: %v", err)
				}
				return
			}
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues" {
				if !strings.HasPrefix(r.URL.Path, "/api/v1/issues/"+project+"-") && !strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+project+"-") {
					t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
				}
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			once.Do(func() {
				if _, err := js.Publish(r.Context(), "notifications.dispatch.issue."+key+".issue.updated", []byte(moved)); err != nil {
					t.Errorf("publish the move: %v", err)
				}
			})
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]any{}); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		})
	})
	github := workflowBranchGitHub(t, branchExists)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, quietLogger(), bootEnviron(cfg, overrides{
			listen:  heldListen,
			runtime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, workflowTokens: &workflowTokenRecorder{},
			githubAPI: github.url, owedRest: testOwedPassRest,
		}))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("daemon did not stop")
		}
		if got := github.created(); len(got) != 0 {
			t.Errorf("GitHub saw ref creation requests %+v, want none while admitting %s", got, key)
		}
	})

	awaitHealthz(t, cfg, done)
	testwait.Until(t, "admission to hold "+key+", moved to todo while boot listed Dispatch", func() ([]string, bool) {
		var state struct {
			Admission struct {
				Active []string `json:"active"`
			} `json:"admission"`
		}
		response, err := operatorGet(context.Background(), pollClient, "http://127.0.0.1:"+strconv.Itoa(cfg.Port)+"/legion/v1/state")
		if err != nil {
			return nil, false
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&state); err != nil || response.StatusCode != http.StatusOK {
			return nil, false
		}
		return state.Admission.Active, slices.Contains(state.Admission.Active, key)
	})
	readsMu.Lock()
	read := slices.Clone(reads)
	readsMu.Unlock()
	if !slices.Equal(read, []string{"9015"}) {
		t.Fatalf("the reads of %s's events by id = %v, want one, of the delivered event 9015, and none for the issue view", key, read)
	}
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	defer st.Close()
	var title string
	var queuedBranch bool
	if err := st.Pool().QueryRow(ctx, `select title, exists (select 1 from outbox where issue = $1 and kind = 'issue_branch')
		from issues where key = $1`, key).Scan(&title, &queuedBranch); err != nil {
		t.Fatalf("read the admitted record of %s: %v", key, err)
	}
	if title != viewTitle {
		t.Errorf("the admitted record of %s has title %q, want %q from Dispatch's view", key, title, viewTitle)
	}
	if queuedBranch {
		t.Errorf("admission queued a branch write for %s, want none", key)
	}
}

func TestRunRefusesToBootWithoutTheNotificationStream(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	if err := workflowJetStream(t, natsURL).DeleteStream(context.Background(), "ENVOY_NOTIFICATIONS"); err != nil {
		t.Fatalf("delete the notification stream: %v", err)
	}
	cfg := workflowConfig(t, natsURL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, quietLogger(), bootEnviron(cfg, overrides{
			listen:  heldListen,
			runtime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, workflowTokens: &workflowTokenRecorder{},
			githubAPI: repositoriesGitHub(t), owedRest: testOwedPassRest,
		}))
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "ENVOY_NOTIFICATIONS") {
			t.Fatalf("run = %v, want a boot refusal naming ENVOY_NOTIFICATIONS", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the daemon booted with no notification stream")
	}
}

func TestRunStopsWithTheErrorWhenItsIntakeEnds(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	cfg := workflowConfig(t, natsURL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, quietLogger(), bootEnviron(cfg, overrides{
			listen:  heldListen,
			runtime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, workflowTokens: &workflowTokenRecorder{},
			githubAPI: repositoriesGitHub(t), owedRest: testOwedPassRest,
		}))
	}()
	stream, err := workflowJetStream(t, natsURL).Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	consumer := "legion-go-" + cfg.Project + "-dispatch"
	testwait.Eventually(t, "intake pulling from the durable Dispatch consumer", func() bool {
		select {
		case err := <-done:
			t.Fatalf("the daemon exited before its intake pulled from %s: %v", consumer, err)
		default:
		}
		durable, err := stream.Consumer(context.Background(), consumer)
		if err != nil {
			return false
		}
		info, err := durable.Info(context.Background())
		return err == nil && info.NumWaiting > 0
	})
	if err := stream.DeleteConsumer(context.Background(), consumer); err != nil {
		t.Fatalf("delete %s: %v", consumer, err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), consumer) {
			t.Fatalf("run = %v, want the daemon stopped by its intake naming %s", err, consumer)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the daemon kept running after its intake ended")
	}
}

//nolint:paralleltest // it writes the package variable readinessRetry (fastReadiness).
func TestRunWaitsThroughADispatch503BeforeServing(t *testing.T) {
	fastReadiness(t, bootprobe.Retry{Initial: time.Millisecond, Max: 4 * time.Millisecond})
	natsURL := workflowNATS(t)
	var requests atomic.Int64
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			if servedBootCall(t, w, r, project) {
				return
			}
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues" {
				t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
				return
			}
			if requests.Add(1) <= 2 {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]any{}); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		})
	})
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, cfg, o)

	if got := requests.Load(); got < 3 {
		t.Fatalf("Dispatch saw %d requests, want at least 3 (two 503s then the 200 the daemon booted on)", got)
	}
}

const workflowDispatchToken = "dispatch-test-token"

func workflowConfig(t *testing.T, natsURL string) config.Config {
	t.Helper()
	return workflowConfigOn(t, natsURL, workflowDispatch)
}

func workflowConfigOn(t *testing.T, natsURL string, board func(t *testing.T, project string) string) config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.DispatchURL, cfg.DispatchTokenBroker = board(t, cfg.Project), true
	cfg.DispatchTokenFile = filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(workflowDispatchToken+"\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch token: %v", err)
	}
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.NatsURLs = []string{natsURL}
	return cfg
}

func workflowDispatch(t *testing.T, project string) string {
	t.Helper()
	return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		key, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		if !ofIssue {
			key, ofIssue = strings.CutPrefix(r.URL.Path, "/api/v1/issues/")
		}
		issue, id, step := strings.Cut(key, "/steps/")
		switch {
		case servedBootCall(t, w, r, project):
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]any{}); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+project+"/outside-task-grants":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{"grants": []any{}}); err != nil {
				t.Errorf("write the empty outside-task roster: %v", err)
			}
		case r.Method == http.MethodGet && ofIssue && strings.HasSuffix(key, "/workflow"):
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{"issue": strings.TrimSuffix(key, "/workflow"), "open": false}); err != nil {
				t.Errorf("write the inactive workflow snapshot: %v", err)
			}
		case r.Method == http.MethodGet && ofIssue && key != "" && !strings.Contains(key, "/"):
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{"key": key, "external_links": []any{}}); err != nil {
				t.Errorf("write Dispatch issue %s: %v", key, err)
			}
		case r.Method == http.MethodPut && step && strings.HasPrefix(r.URL.Path, "/api/v1/issues/") &&
			issue != "" && !strings.Contains(issue, "/") && id != "" && !strings.Contains(id, "/"):
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{"id": id}); err != nil {
				t.Errorf("answer the step record %s of %s: %v", id, issue, err)
			}
		default:
			t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
		}
	})
}

func workflowJetStream(t *testing.T, natsURL string) jetstream.JetStream {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

const workflowAppToken = "workflow-test-token"

type workflowTokenRecorder struct {
	mu      sync.Mutex
	roles   []appauth.AppRole
	missing map[string]bool
	failing map[string]error
}

func (r *workflowTokenRecorder) Token(_ context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.roles = append(r.roles, role)
	return appauth.Lease{Token: workflowAppToken, ExpiresAt: time.Now().Add(time.Hour), Identity: appauth.GitIdentity{Name: "legion-" + string(role) + "[bot]"}}, nil
}

func (r *workflowTokenRecorder) AppLogin(_ context.Context, role appauth.AppRole) (string, error) {
	return "legion-" + string(role) + "[bot]", nil
}

func (r *workflowTokenRecorder) Forget(appauth.AppRole, string) {}

func (r *workflowTokenRecorder) InstalledOn(_ context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	key := string(role) + " " + repo.String()
	if err := r.failing[key]; err != nil {
		return false, err
	}
	return !r.missing[key], nil
}

func (r *workflowTokenRecorder) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return r.InstalledOn(ctx, role, repo)
}

func (r *workflowTokenRecorder) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"acme"}, nil
}

func servedBootCall(t *testing.T, w http.ResponseWriter, r *http.Request, project string) bool {
	t.Helper()
	if sharedScratchBroker().servesBrokerDaemon(w, r) {
		return true
	}
	if serveFixtureRank(t, w, r, project, nil) {
		return true
	}
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/projects/") &&
		strings.HasSuffix(r.URL.Path, "/gated-steps") {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/issues/") &&
		strings.HasSuffix(r.URL.Path, "/design-gates") {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v2/issues/") &&
		strings.HasSuffix(r.URL.Path, "/role-holder-session-set") {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	if r.Method != http.MethodGet {
		return false
	}
	var body any
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/v1/github/app-installation/"):
		body = map[string]bool{"installed": true}
	case strings.HasPrefix(r.URL.Path, "/api/v1/artifacts/") &&
		!strings.Contains(strings.TrimPrefix(r.URL.Path, "/api/v1/artifacts/"), "/"):
		body = map[string]any{"approval": map[string]any{"state": "draft", "latest_version": 1}}
	case strings.HasPrefix(r.URL.Path, "/api/v1/issues/") && strings.HasSuffix(r.URL.Path, "/events") && r.URL.Query().Has("after"):
		body = []any{}
	case r.URL.Path == "/api/v1/projects":
		body = []map[string]string{{"key": project}}
	case r.URL.Path == "/api/v2/projects/"+project+"/rank-order":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		body = map[string]string{"code": "NO_ROUTE", "error": "no route for GET " + r.URL.Path}
	case r.URL.Path == "/api/v2/projects/"+project+"/outside-task-grants":
		body = map[string]any{"grants": []any{}}
	default:
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("write %s: %v", r.URL.Path, err)
	}
	return true
}

func (r *workflowTokenRecorder) ReadToken(ctx context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	lease, err := r.Token(ctx, role, "")
	lease.Token += "-read"
	return lease, err
}

func (r *workflowTokenRecorder) Roles() []appauth.AppRole {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]appauth.AppRole(nil), r.roles...)
}

func workflowNATS(t *testing.T) string {
	t.Helper()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return url
}

func TestTheTmuxOptionsCarryTheTakeOver(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{TakeOver: config.TakeOverKubernetes}}}
	if got := tmuxOptions(cfg, "test", nil, "", "", tmuxReads{}, quietLogger(), "/test/legion").TakeOver; got != tmux.TakeOverKubernetes {
		t.Errorf("TakeOver = %q, want %q", got, tmux.TakeOverKubernetes)
	}
	for _, block := range []*config.Tmux{nil, {}} {
		cfg.Runtime.Tmux = block
		if got := tmuxOptions(cfg, "test", nil, "", "", tmuxReads{}, quietLogger(), "/test/legion").TakeOver; got != "" {
			t.Errorf("TakeOver with block %+v = %q, want none", block, got)
		}
	}
}

func TestTheDaemonSuppliesThePaneLegionExecutable(t *testing.T) {
	t.Parallel()
	opts := tmuxOptions(config.Config{}, "test", nil, "", "", tmuxReads{}, quietLogger(), "/test/legion")
	if opts.Executable == nil {
		t.Fatal("tmux has no pane legion executable and would use the daemon executable")
	}
	if got, err := opts.Executable(); err != nil || got != "/test/legion" {
		t.Fatalf("pane executable = %q, %v; want /test/legion", got, err)
	}
}

func TestTheTmuxOptionsCarryTheDispatchTokenBroker(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Runtime: config.Runtime{Name: "tmux"}, DispatchURL: "https://dispatch.example", DispatchTokenBroker: true}
	if !tmuxOptions(cfg, "test", nil, "", "/state/secrets/dispatch-token", tmuxReads{}, quietLogger(), "/test/legion").DispatchTokenBroker {
		t.Error("the tmux runtime is not told dispatch_token_broker, which the configuration sets")
	}
	cfg.DispatchTokenBroker = false
	if tmuxOptions(cfg, "test", nil, "", "/state/secrets/dispatch-token", tmuxReads{}, quietLogger(), "/test/legion").DispatchTokenBroker {
		t.Error("the tmux runtime is told dispatch_token_broker, which the configuration leaves out")
	}
}

func TestTheConfigCheckUnderTheDispatchBrokerRefusesABrokerPaneVariable(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Runtime.Tmux = &config.Tmux{PaneEnv: map[string]string{"AGENT_SECRETS_PANE_REGISTRAR": "account:example"}}
	broker := cfg
	broker.DispatchTokenBroker = true
	const want = "tmux runtime: pane variable AGENT_SECRETS_PANE_REGISTRAR is one the runtime sets on every pane itself"
	if _, _, err := checkStartWith(broker, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), thisHost(), ""); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("legion config check under dispatch_token_broker answered %v, want the refusal %q", err, want)
	}
	if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), thisHost(), ""); err != nil {
		t.Errorf("legion config check without dispatch_token_broker answered %v, want a pass", err)
	}
}

func TestEveryLaunchSecretsPointerIsRefusedAsAPaneVariable(t *testing.T) {
	t.Parallel()
	cfg := config.Config{EnvoyTokenFile: "/var/run/legion/ENVOY_TOKEN", NatsNkeySeedFile: "/var/run/legion/NATS_NKEY_SEED",
		PrivateNameRulesFile: "/etc/legion/private-names.toml", PrivateNameRulesNamedBy: "private_name_rules_file",
		GitOrigin: workspace.GitOrigin{Base: "https://git.example.test", CAFile: "/etc/legion/git-ca.pem"}}
	names := launchSecretNames(cfg, lookup(nil))
	if want := []string{"ENVOY_TOKEN", workspace.GitOriginCASecret, leakguard.RulesSecret, "NATS_NKEY_SEED"}; !slices.Equal(names, want) {
		t.Fatalf("launchSecretNames = %v, want %v, every launch secret of a daemon configured with each, in name order", names, want)
	}
	for _, name := range names {
		if runtime.PaneVariableRefusal(name+"_FILE", "/etc/acme/secret") == "" {
			t.Errorf("runtime.tmux.pane_env may set %s_FILE, the pointer every launch sets to the launch secret %s", name, name)
		}
	}
	if runtime.PaneVariableRefusal(workspace.GitBaseURLVariable, "https://git.example.test") == "" {
		t.Errorf("runtime.tmux.pane_env may set %s, the git base URL every launch of a daemon with git_base_url is told", workspace.GitBaseURLVariable)
	}
}

func answerRoleFileRead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
	parts := strings.SplitN(rest, "/", 3)
	if !isRepository || len(parts) != 3 {
		return false
	}
	switch tail := parts[2]; {
	case tail == "git/ref/heads/main":
		_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+repositoriesGitHubHead+`","type":"commit"}}`)
	case strings.HasPrefix(tail, "contents/.legion/roles/"):
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	case tail == "git/trees/"+repositoriesGitHubHead:
		_, _ = io.WriteString(w, `{"sha":"`+repositoriesGitHubHead+`","tree":[],"truncated":false}`)
	default:
		return false
	}
	return true
}
