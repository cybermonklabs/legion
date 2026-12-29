package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

const foreignHolder = "legion daemon test foreign holder"

const tookHoldLine = "legion daemon took its project's hold"

func holdTries(tries int) *bootprobe.Retry {
	return &bootprobe.Retry{Initial: time.Millisecond, Max: time.Millisecond, Attempts: tries}
}

func withPoolMaxConns(dsn string) string {
	if strings.Contains(dsn, "pool_max_conns=") {
		return dsn
	}
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	return dsn + separator + "pool_max_conns=4"
}

func databaseSession(t *testing.T, dsn, name string) *pgx.Conn {
	t.Helper()
	parsed, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("the test database's DSN does not parse")
	}
	config := parsed.ConnConfig.Copy()
	config.RuntimeParams["application_name"] = name
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the session %q: %v", name, err)
	}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = conn.Close(ctx)
	})
	return conn
}

const projectKey = `hashtextextended('legion.daemon:' || $1::text, 0)`

func projectKeyHolder(t *testing.T, observer *pgx.Conn, project string) (int32, string) {
	t.Helper()
	pid, name, err := readKeyHolder(observer, project)
	if err != nil {
		t.Fatal(err)
	}
	return pid, name
}

func readKeyHolder(observer *pgx.Conn, project string) (int32, string, error) {
	var pid int32
	var name string
	err := observer.QueryRow(context.Background(), `select l.pid, a.application_name
		from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.granted and l.objsubid = 1
		and l.database = (select oid from pg_database where datname = current_database())
		and l.classid::bigint = (`+projectKey+` >> 32) & 4294967295
		and l.objid::bigint = `+projectKey+` & 4294967295`, project).Scan(&pid, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", fmt.Errorf("read the holder of project %s's key: %w", project, err)
	}
	return pid, name, nil
}

func tryProjectKey(conn *pgx.Conn, project string) (bool, error) {
	var took bool
	if err := conn.QueryRow(context.Background(), `select pg_try_advisory_lock(`+projectKey+`)`, project).Scan(&took); err != nil {
		return false, fmt.Errorf("try project %s's key: %w", project, err)
	}
	return took, nil
}

func awaitProjectKey(t *testing.T, observer, conn *pgx.Conn, project string) <-chan error {
	t.Helper()
	pid := conn.PgConn().PID()
	taken := make(chan error, 1)
	go func() {
		_, err := conn.Exec(context.Background(), `select pg_advisory_lock(`+projectKey+`)`, project)
		taken <- err
	}()
	testwait.Eventually(t, "the foreign session waits for the project's key", func() bool {
		var waiting bool
		if err := observer.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
			where pid = $1 and `+lockwaittest.WaitingOn("advisory")+`)`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read whether backend %d waits on a lock: %v", pid, err)
		}
		return waiting
	})
	return taken
}

func endBackend(observer *pgx.Conn, pid int32) error {
	var ended bool
	if err := observer.QueryRow(context.Background(), `select pg_terminate_backend($1, 10000)`, pid).Scan(&ended); err != nil {
		return fmt.Errorf("terminate backend %d: %w", pid, err)
	}
	if !ended {
		return fmt.Errorf("backend %d did not end within 10 s of its termination", pid)
	}
	return nil
}

func projectBoots(t *testing.T, observer *pgx.Conn, project string) []int64 {
	t.Helper()
	rows, err := observer.Query(context.Background(), `select id from daemon_boot where project = $1 order by id`, project)
	if err != nil {
		t.Fatalf("read the boots of %s: %v", project, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the boots of %s: %v", project, err)
	}
	return ids
}

func projectRows(t *testing.T, observer *pgx.Conn, project string) string {
	t.Helper()
	var boots, versions, claims string
	if err := observer.QueryRow(context.Background(), `select
		(select coalesce(string_agg(id || ' ' || started_at || ' ' || coalesce(stopped_at::text, '-'), ', ' order by id), '')
			from daemon_boot where project = $1),
		(select coalesce(string_agg(version || ' ' || applied_at, ', ' order by version), '') from schema_version),
		(select coalesce(string_agg(token || ' ' || state || ' ' || updated_at, ', ' order by token), '') from claims)`,
		project).Scan(&boots, &versions, &claims); err != nil {
		t.Fatalf("read the rows of %s: %v", project, err)
	}
	return "daemon_boot: " + boots + "\nschema_version: " + versions + "\nclaims: " + claims
}

var errServed = errors.New("the daemon serves")

type separateBoot struct {
	cancel  context.CancelFunc
	answers chan error
	done    chan struct{}
	err     error
}

func startBoot(t *testing.T, cfg config.Config, o overrides, log *slog.Logger) *separateBoot {
	t.Helper()
	o = bootEnviron(cfg, o)
	ctx, cancel := context.WithCancel(context.Background())
	b := &separateBoot{cancel: cancel, answers: make(chan error, 2), done: make(chan struct{})}
	held := o.beforeServingLatched
	o.beforeServingLatched = func(hold context.Context) {
		b.answers <- errServed
		if held != nil {
			held(hold)
		}
	}
	go func() {
		b.err = run(ctx, cfg, log, o)
		close(b.done)
		b.answers <- b.err
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the daemon's return once the test ended", b.done)
	})
	return b
}

func (b *separateBoot) returned() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

func (b *separateBoot) stop(t *testing.T) error {
	t.Helper()
	b.cancel()
	testwait.Receive(t, "the daemon's return after its stop", b.done)
	return b.err
}

func secondOf(t *testing.T, cfg config.Config) config.Config {
	t.Helper()
	second := cfg
	rebindHeldPorts(t, &second)
	second.StateDir = shortTempDir(t)
	return second
}

func TestASecondDaemonOfAProjectIsRefusedNamingTheLiveOne(t *testing.T) {
	t.Parallel()
	plain := func(*testing.T) overrides { return fakeRuntime(fake.NewRuntime(), &built{}) }
	workflowOverrides := func(t *testing.T) overrides {
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		o.githubAPI = repositoriesGitHub(t)
		return o
	}
	for _, row := range []struct {
		name          string
		config        func(t *testing.T) config.Config
		overrides     func(t *testing.T) overrides
		migrationHeld bool
	}{
		{name: "a daemon without the workflow", config: testConfig, overrides: plain},
		{name: "a daemon with the workflow", config: func(t *testing.T) config.Config {
			return workflowConfigOn(t, workflowNATS(t), workflowDispatch)
		}, overrides: workflowOverrides},
		{name: "a daemon without the workflow while a foreign session holds the migration lock", config: testConfig, overrides: plain, migrationHeld: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := row.config(t)
			cfg.PostgresDSN = withPoolMaxConns(cfg.PostgresDSN)
			live := startDaemon(t, cfg, row.overrides(t))
			observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
			boots := projectBoots(t, observer, cfg.Project)
			if len(boots) != 1 {
				t.Fatalf("the live daemon of %s recorded boots %v, want one", cfg.Project, boots)
			}
			liveSession, _ := projectKeyHolder(t, observer, cfg.Project)
			before := projectRows(t, observer, cfg.Project)
			if row.migrationHeld {
				migrator := databaseSession(t, cfg.PostgresDSN, foreignHolder)
				if _, err := migrator.Exec(context.Background(), `select pg_advisory_lock(1208001)`); err != nil {
					t.Fatalf("hold the migration lock: %v", err)
				}
			}

			o := row.overrides(t)
			o.projectLockWait = holdTries(2)
			second := startBoot(t, secondOf(t, cfg), o, quietLogger())
			refused := testwait.Receive(t, "the second daemon's boot", second.answers)

			if errors.Is(refused, errServed) {
				t.Fatalf("the second daemon of %s served beside the live one", cfg.Project)
			}
			if !errors.Is(refused, store.ErrProjectHeld) {
				t.Fatalf("the second daemon's boot = %v, want the project's hold refused (store.ErrProjectHeld)", refused)
			}
			for _, want := range []string{
				fmt.Sprintf("project %s is held by another live daemon on this database: daemon_boot row %d (started ", cfg.Project, boots[0]),
				fmt.Sprintf(", server session %d since ", liveSession),
			} {
				if !strings.Contains(refused.Error(), want) {
					t.Errorf("the refusal reads %q, want it to hold %q", refused, want)
				}
			}
			if after := projectRows(t, observer, cfg.Project); after != before {
				t.Errorf("the refused boot changed the store:\nbefore\n%s\nafter\n%s", before, after)
			}
			if !answersHealthz("http://127.0.0.1:" + strconv.Itoa(live.cfg.Port)) {
				t.Fatalf("the live daemon on port %d does not answer GET /healthz with 200", live.cfg.Port)
			}
		})
	}
}

func TestADaemonOfAnotherProjectBootsBesideALiveOne(t *testing.T) {
	t.Parallel()
	first := testConfig(t)
	startDaemon(t, first, fakeRuntime(fake.NewRuntime(), &built{}))
	second := testConfig(t)
	if second.PostgresDSN != first.PostgresDSN || second.Project == first.Project {
		t.Fatalf("the second daemon is of project %s on %q, want another project on the first's database", second.Project, second.PostgresDSN)
	}
	startDaemon(t, second, fakeRuntime(fake.NewRuntime(), &built{}))

	observer := databaseSession(t, first.PostgresDSN, "legion daemon test observer")
	firstSession, _ := projectKeyHolder(t, observer, first.Project)
	secondSession, _ := projectKeyHolder(t, observer, second.Project)
	if firstSession == 0 || secondSession == 0 || firstSession == secondSession {
		t.Fatalf("project %s's key is held by server session %d and %s's by %d, want each held by a session of its own",
			first.Project, firstSession, second.Project, secondSession)
	}
}

func TestABootWaitsForTheDaemonBeforeItToLetGo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		liveStops bool
	}{
		{name: "the live daemon stops while the boot waits", liveStops: true},
		{name: "the boot is stopped while it waits"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			live := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
			boots := projectBoots(t, observer, cfg.Project)
			if len(boots) != 1 {
				t.Fatalf("the live daemon of %s recorded boots %v, want one", cfg.Project, boots)
			}

			logs := &testlog.Buffer{}
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.projectLockWait = &bootprobe.Retry{Initial: 100 * time.Millisecond, Max: 100 * time.Millisecond, Attempts: 301}
			second := secondOf(t, cfg)
			waiting := startBoot(t, second, o, slog.New(slog.NewJSONHandler(logs, nil)))
			named := fmt.Sprintf("daemon_boot row %d (started ", boots[0])
			testwait.Eventually(t, "the boot's wait for the project's hold naming the live daemon's boot", func() bool {
				if waiting.returned() {
					return true
				}
				for _, wait := range loggedMessages(t, logs.String(), "boot probe failed transiently; waiting to run it again") {
					if detail, _ := wait["detail"].(string); wait["probe"] == "project lock" && strings.Contains(detail, named) {
						return true
					}
				}
				return false
			})
			if waiting.returned() {
				t.Fatalf("the boot returned %v before it logged a wait naming %q; the log holds:\n%s", waiting.err, named, logs.String())
			}

			if !row.liveStops {
				if err := waiting.stop(t); err != nil {
					t.Fatalf("the boot stopped while it waited = %v, want a clean stop", err)
				}
				if lines := loggedMessages(t, logs.String(), "legion daemon stopped while it waited for its project's hold"); len(lines) != 1 {
					t.Errorf("the boot logged %d lines of its stop while it waited, want 1; the log holds:\n%s", len(lines), logs.String())
				}
				if after := projectBoots(t, observer, cfg.Project); len(after) != 1 {
					t.Errorf("the project's boots are %v, want the live daemon's one", after)
				}
				return
			}
			live.stop()
			if answer := testwait.Receive(t, "the boot's start once the live daemon stopped", waiting.answers); !errors.Is(answer, errServed) {
				t.Fatalf("the boot = %v once the live daemon stopped, want it to serve", answer)
			}
			if !answersHealthz("http://127.0.0.1:" + strconv.Itoa(second.Port)) {
				t.Fatalf("the boot that served on port %d does not answer GET /healthz with 200", second.Port)
			}
			if after := projectBoots(t, observer, cfg.Project); len(after) != 2 {
				t.Errorf("the project's boots are %v, want 2", after)
			}
			if err := waiting.stop(t); err != nil {
				t.Errorf("the boot that served = %v at its stop, want a clean stop", err)
			}
		})
	}
}

func TestEveryReturnOfABootLetsItsProjectGo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		boot   func(t *testing.T, cfg config.Config, log *slog.Logger)
		logged bool
	}{
		{name: "a boot refused at its port", logged: true, boot: func(t *testing.T, cfg config.Config, log *slog.Logger) {
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.listen = nil
			address := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port))
			if err := run(context.Background(), cfg, log, bootEnviron(cfg, o)); err == nil || !strings.Contains(err.Error(), address) {
				t.Fatalf("run = %v, want the refusal of %s", err, address)
			}
		}},
		{name: "a boot stopped once its store is open", boot: func(t *testing.T, cfg config.Config, _ *slog.Logger) {
			if err := runStoppedOnceItsStoreIsOpen(cfg); err != nil {
				t.Fatalf("run = %v, want a clean stop", err)
			}
		}},
		{name: "a boot that served and stopped", logged: true, boot: func(t *testing.T, cfg config.Config, log *slog.Logger) {
			startDaemonLogging(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}), log).stop()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			next := databaseSession(t, cfg.PostgresDSN, foreignHolder)
			logs := &testlog.Buffer{}

			row.boot(t, cfg, slog.New(slog.NewJSONHandler(logs, nil)))

			took, err := tryProjectKey(next, cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			if !took {
				t.Errorf("a take of project %s right after run returned was refused", cfg.Project)
			}
			if row.logged {
				if lines := loggedMessages(t, logs.String(), tookHoldLine); len(lines) != 1 {
					t.Errorf("the boot logged %d takes of its project's hold, want 1; the log holds:\n%s", len(lines), logs.String())
				}
			}
		})
	}
}

type exitCall struct {
	code    int
	holder  string
	stopped *time.Time
	read    error
	log     string
}

func TestADaemonThatLosesItsProjectToAnotherExitsAtOnce(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	logs := &testlog.Buffer{}
	exits := make(chan exitCall, 1)
	recorder := databaseSession(t, cfg.PostgresDSN, "legion daemon test exit recorder")
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.projectLockCheck = 100 * time.Millisecond
	o.exitProcess = func(code int, holder string) {
		call := exitCall{code: code, holder: holder, log: logs.String()}
		call.read = recorder.QueryRow(context.Background(), `select stopped_at from daemon_boot where project = $1`, cfg.Project).Scan(&call.stopped)
		select {
		case exits <- call:
		default:
		}
	}
	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
	session, _ := projectKeyHolder(t, observer, cfg.Project)
	if session == 0 {
		t.Fatalf("no session holds project %s's key while its daemon serves", cfg.Project)
	}
	foreign := databaseSession(t, cfg.PostgresDSN, foreignHolder)
	taken := awaitProjectKey(t, observer, foreign, cfg.Project)

	if err := endBackend(observer, session); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the foreign session's take of the key", taken); err != nil {
		t.Fatalf("the foreign session's take: %v", err)
	}
	call := testwait.Receive(t, "the daemon's exit", exits)

	if call.code != 1 || call.holder != foreignHolder {
		t.Errorf("the daemon exited with status %d naming %q, want status 1 naming %q", call.code, call.holder, foreignHolder)
	}
	if call.read != nil || call.stopped != nil {
		t.Errorf("at its exit the daemon's boot reads stopped_at %v (%v), want no end: an exit stamps nothing", call.stopped, call.read)
	}
	lost := loggedMessages(t, call.log, "legion daemon lost its project's hold to another daemon")
	if len(lost) != 1 || lost[0]["level"] != "ERROR" || lost[0]["holder"] != foreignHolder {
		t.Errorf("before its exit the daemon logged %v, want one ERROR line naming %q; the log holds:\n%s", lost, foreignHolder, call.log)
	}
	if again := loggedMessages(t, call.log, "legion daemon took its project's hold again"); len(again) != 0 {
		t.Errorf("the daemon took its hold again before it exited: %v", again)
	}
}

func TestADaemonWhoseLockSessionEndsTakesItAgainAndServes(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	logs := &testlog.Buffer{}
	var exited atomic.Bool
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.projectLockCheck = 100 * time.Millisecond
	o.exitProcess = func(int, string) { exited.Store(true) }
	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
	boots := projectBoots(t, observer, cfg.Project)
	if len(boots) != 1 {
		t.Fatalf("the daemon of %s recorded boots %v, want one", cfg.Project, boots)
	}
	session, _ := projectKeyHolder(t, observer, cfg.Project)
	if session == 0 {
		t.Fatalf("no session holds project %s's key while its daemon serves", cfg.Project)
	}

	if err := endBackend(observer, session); err != nil {
		t.Fatal(err)
	}
	named := fmt.Sprintf("legion %s boot %d pid %d host ", cfg.Project, boots[0], os.Getpid())
	again := testwait.Until(t, "the project's key held by a new session named for the daemon's boot", func() (int32, bool) {
		pid, name := projectKeyHolder(t, observer, cfg.Project)
		return pid, pid != 0 && pid != session && strings.HasPrefix(name, named)
	})

	if !answersHealthz("http://127.0.0.1:" + strconv.Itoa(cfg.Port)) {
		t.Fatalf("the daemon that took its hold again on port %d does not answer GET /healthz with 200", cfg.Port)
	}
	foreign := databaseSession(t, cfg.PostgresDSN, foreignHolder)
	if took, err := tryProjectKey(foreign, cfg.Project); err != nil || took {
		t.Errorf("a foreign take of the key the daemon took again = %t, %v; want it refused", took, err)
	}
	if exited.Load() {
		t.Error("the daemon called its exit, with no other daemon holding its project")
	}
	log := logs.String()
	lossAt := strings.Index(log, `"msg":"legion daemon lost its project's hold's session; it takes the hold again on a new one"`)
	againAt := strings.Index(log, `"msg":"legion daemon took its project's hold again after its session ended"`)
	if lossAt < 0 || againAt < lossAt {
		t.Fatalf("the daemon's log holds the loss at %d and the take again at %d, want the loss and then the take; the log holds:\n%s", lossAt, againAt, log)
	}
	if loss := loggedMessages(t, log, "legion daemon lost its project's hold's session")[0]; loss["level"] != "WARN" ||
		!strings.Contains(fmt.Sprint(loss["loss"]), fmt.Sprintf("server session %d", session)) {
		t.Errorf("the loss line = %v, want a WARN line naming server session %d", loss, session)
	}
	if took := loggedMessages(t, log, "legion daemon took its project's hold again after its session ended"); len(took) != 1 ||
		took[0]["level"] != "WARN" || took[0]["serverPid"] != float64(again) {
		t.Errorf("the take again logged %v, want one WARN line naming server session %d", took, again)
	}
}

type stopSteps struct {
	mu               sync.Mutex
	steps            []string
	failed           []error
	tookAtRelease    bool
	stampedAtRelease bool
	beganAtStop      int32
	checkAtStop      string
}

func (s *stopSteps) record(step string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, step)
	if err != nil {
		s.failed = append(s.failed, fmt.Errorf("%s: %w", step, err))
	}
}

var (
	dumpedGoroutine = regexp.MustCompile(`^goroutine (\d+) \[([^\]]*)\]:`)
	dumpedStarter   = regexp.MustCompile(`(?m)^created by \S+ in goroutine (\d+)$`)
)

func currentGoroutine() int {
	buf := make([]byte, 64)
	id, _ := strconv.Atoi(dumpedGoroutine.FindStringSubmatch(string(buf[:runtime.Stack(buf, false)]))[1])
	return id
}

func holdCheckOf(test int) (entry string, inLoop, found bool) {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = runtime.Stack(buf, true)
	}
	entries := strings.Split(string(buf[:n]), "\n\n")
	starter := map[int]int{}
	for _, e := range entries {
		header, created := dumpedGoroutine.FindStringSubmatch(e), dumpedStarter.FindStringSubmatch(e)
		if header == nil || created == nil {
			continue
		}
		id, _ := strconv.Atoi(header[1])
		starter[id], _ = strconv.Atoi(created[1])
	}
	for _, e := range entries {
		header := dumpedGoroutine.FindStringSubmatch(e)
		if header == nil || !strings.Contains(e, "daemon.(*projectHold).watch(") {
			continue
		}
		id, _ := strconv.Atoi(header[1])
		for started, ok := starter[id]; ok; started, ok = starter[started] {
			if started == test {
				return e, strings.HasPrefix(header[2], "select") || strings.Contains(e, "daemon.(*projectHold).check("), true
			}
		}
	}
	return "", false, false
}

func TestADaemonsStopStopsItsCheckFirstAndReleasesItsHoldLast(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		atStop        func(t *testing.T, project string, observer *pgx.Conn, taken <-chan error, holder int32, exits *atomic.Int32, clock *clocktest.Fake) error
		foreignWaits  bool
		servesEnd     bool
		heldAtRelease bool
	}{
		{name: "a hold another session takes at the stop's first step is not read", foreignWaits: true,
			atStop: func(t *testing.T, _ string, observer *pgx.Conn, taken <-chan error, holder int32, exits *atomic.Int32, clock *clocktest.Fake) error {
				if err := endBackend(observer, holder); err != nil {
					return err
				}
				select {
				case err := <-taken:
					if err != nil {
						return fmt.Errorf("the foreign session's take: %w", err)
					}
				case <-time.After(10 * time.Second):
					return errors.New("the foreign session did not take the key within 10 s of the daemon's session's end")
				}
				clock.Advance(3 * projectLockCheck)
				if n := exits.Load(); n != 0 {
					t.Errorf("the daemon called its exit %d times in its stop, want none", n)
				}
				return nil
			}},
		{name: "at the release the boot is stamped and the hold is the daemon's", heldAtRelease: true},
		{name: "a stop that begins at serve's end stops the check", servesEnd: true,
			atStop: func(t *testing.T, project string, observer *pgx.Conn, _ <-chan error, holder int32, _ *atomic.Int32, clock *clocktest.Fake) error {
				if err := endBackend(observer, holder); err != nil {
					return err
				}
				clock.Advance(3 * projectLockCheck)
				pid, _, err := readKeyHolder(observer, project)
				if err == nil && pid != 0 {
					t.Errorf("server session %d took the key again three checks after the stop's first step, want the check stopped", pid)
				}
				return err
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			test := currentGoroutine()
			cfg := testConfig(t)
			observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
			foreign := databaseSession(t, cfg.PostgresDSN, foreignHolder)
			clock := clocktest.New(time.Now())
			stopReader := databaseSession(t, cfg.PostgresDSN, "legion daemon test stop reader")
			releaseReader := databaseSession(t, cfg.PostgresDSN, "legion daemon test release reader")
			releaseTaker := databaseSession(t, cfg.PostgresDSN, "legion daemon test release taker")
			steps := &stopSteps{}
			var exits atomic.Int32
			var holder atomic.Int32
			var began atomic.Int32
			var taken <-chan error
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.projectLockClock = clock
			o.exitProcess = func(int, string) { exits.Add(1) }
			o.stopBegan = func() { began.Add(1) }
			o.holdStep = func(step string) {
				var err error
				switch step {
				case "stop":
					steps.mu.Lock()
					steps.beganAtStop = began.Load()
					steps.mu.Unlock()
					entry, inLoop, _ := holdCheckOf(test)
					if inLoop {
						steps.mu.Lock()
						steps.checkAtStop = entry
						steps.mu.Unlock()
					}
					if armed := clock.Armed(); len(armed) != 0 {
						err = fmt.Errorf("the hold's check still has a tick armed for %v at the stop's first step", armed)
					} else if row.atStop != nil {
						err = row.atStop(t, cfg.Project, stopReader, taken, holder.Load(), &exits, clock)
					}
				case "release":
					var stopped *time.Time
					err = releaseReader.QueryRow(context.Background(), `select stopped_at from daemon_boot where project = $1`, cfg.Project).Scan(&stopped)
					took, takeErr := tryProjectKey(releaseTaker, cfg.Project)
					steps.mu.Lock()
					steps.stampedAtRelease, steps.tookAtRelease = stopped != nil, took
					steps.mu.Unlock()
					err = errors.Join(err, takeErr)
				}
				steps.record(step, err)
			}
			var listener net.Listener
			if row.servesEnd {
				o.listen = func(network, address string) (net.Listener, error) {
					held, err := heldListen(network, address)
					listener = held
					return held, err
				}
			}
			daemon := startBoot(t, cfg, o, quietLogger())
			if answer := testwait.Receive(t, "the daemon's start", daemon.answers); !errors.Is(answer, errServed) {
				t.Fatalf("the daemon's boot = %v, want it to serve", answer)
			}
			session, _ := projectKeyHolder(t, observer, cfg.Project)
			if session == 0 {
				t.Fatalf("no session holds project %s's key while its daemon serves", cfg.Project)
			}
			holder.Store(session)
			testwait.Until(t, "the hold's check of this boot in its loop", func() (string, bool) {
				entry, inLoop, found := holdCheckOf(test)
				return entry, found && inLoop
			})
			if row.foreignWaits {
				taken = awaitProjectKey(t, observer, foreign, cfg.Project)
			}
			if armed := clock.AwaitArmed(t, "the hold's check to tick on its clock while the daemon serves", 1); len(armed) != 1 || !armed[0].Equal(clock.Now().Add(projectLockCheck)) {
				t.Fatalf("the hold's clock has %v armed while the daemon serves, want the check's one tick at %s", armed, clock.Now().Add(projectLockCheck))
			}

			var stopped error
			if row.servesEnd {
				if err := listener.Close(); err != nil {
					t.Fatalf("close the daemon's API listener: %v", err)
				}
				stopped = testwait.Receive(t, "the daemon's return once its API listener closed", daemon.answers)
				if stopped == nil || !strings.Contains(stopped.Error(), "serve the API on ") {
					t.Errorf("the daemon whose listener closed returned %v, want serve's error", stopped)
				}
			} else if stopped = daemon.stop(t); stopped != nil {
				t.Errorf("the daemon's stop = %v, want a clean stop", stopped)
			}

			steps.mu.Lock()
			defer steps.mu.Unlock()
			if strings.Join(steps.steps, ", ") != "stop, release" {
				t.Fatalf("the stop's steps = %v, want stop, then release", steps.steps)
			}
			for _, err := range steps.failed {
				t.Error(err)
			}
			if n := exits.Load(); n != 0 {
				t.Errorf("the daemon called its exit %d times in its stop, want none", n)
			}
			if lastBootStopped(t, cfg) == nil {
				t.Error("the daemon's boot was not stamped at its stop")
			}
			if !steps.stampedAtRelease {
				t.Error("the daemon's boot was not stamped by the step before the hold's release")
			}
			if row.heldAtRelease && steps.tookAtRelease {
				t.Error("a foreign take of the key succeeded at the step before the release, want it the daemon's until then")
			}
			if steps.checkAtStop != "" {
				t.Errorf("the hold's check was still in its loop as the stop's first step began, want it stopped before:\n%s", steps.checkAtStop)
			}
			if steps.beganAtStop != 1 {
				t.Errorf("the stop had told run's caller %d times that it began by its first step, want once", steps.beganAtStop)
			}
			if n := began.Load(); n != 1 {
				t.Errorf("the stop told run's caller %d times that it began, want once", n)
			}
		})
	}
}

func TestABootLogsItsHoldBeforeItMigrates(t *testing.T) {
	t.Parallel()
	cfg := workflowConfigOn(t, workflowNATS(t), workflowDispatch)
	logs := &testlog.Buffer{}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
	session, _ := projectKeyHolder(t, observer, cfg.Project)
	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("read the host name: %v", err)
	}

	var order []string
	var held map[string]any
	for line := range strings.Lines(logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		msg, _ := entry["msg"].(string)
		switch {
		case strings.HasPrefix(msg, "daemon: opening the store"):
			order = append(order, "opening the store")
		case msg == tookHoldLine:
			order = append(order, "took the hold")
			held = entry
		case msg == "legion workflow boot stage" && entry["stage"] == "store":
			order = append(order, "store stage")
		}
	}
	if strings.Join(order, ", ") != "opening the store, took the hold, store stage" {
		t.Fatalf("the boot logged %v, want opening the store, took the hold, store stage, each once; the log holds:\n%s", order, logs.String())
	}
	for key, want := range map[string]any{"level": "INFO", "project": cfg.Project, "host": host, "pid": float64(os.Getpid()), "serverPid": float64(session)} {
		if held[key] != want {
			t.Errorf("the hold's line has %s %v, want %v", key, held[key], want)
		}
	}
}

func TestABootTakesItsHoldBeforeItChecksItsClaims(t *testing.T) {
	t.Parallel()
	var requests []string
	var requestsMu sync.Mutex
	cfg := kubernetesConfig(t, agentSandboxCluster(t, &requests, &requestsMu).URL)
	observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-1"
	token, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := observer.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session,
		session_file, locator, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'implementer', 1, 'ses-legacy', '', $4::jsonb, 'idle', 0, 0, 0, 0)`,
		string(token), project, issue,
		`{"runtime": "sandbox", "sandbox": {"name": "legion-legacy-implementer", "namespace": "legion"}}`); err != nil {
		t.Fatalf("seed the legacy claim: %v", err)
	}
	foreign := databaseSession(t, cfg.PostgresDSN, foreignHolder)
	if took, err := tryProjectKey(foreign, cfg.Project); err != nil || !took {
		t.Fatalf("the foreign take of project %s's key = %t, %v; want it taken", cfg.Project, took, err)
	}
	boot := func() error {
		t.Helper()
		refused := make(chan error, 1)
		go func() {
			refused <- run(context.Background(), cfg, quietLogger(), overrides{clock: stillClock{}, listen: heldListen, projectLockWait: holdTries(1)})
		}()
		return testwait.Receive(t, "the Kubernetes daemon's boot", refused)
	}

	const legacy = "refuse the Kubernetes runtime before any schema write"
	if err := boot(); !errors.Is(err, store.ErrProjectHeld) || strings.Contains(err.Error(), legacy) {
		t.Fatalf("the boot = %v, want the project's hold refused (store.ErrProjectHeld) before the claims check", err)
	}
	if _, err := foreign.Exec(context.Background(), `select pg_advisory_unlock(`+projectKey+`)`, cfg.Project); err != nil {
		t.Fatalf("let project %s's key go: %v", cfg.Project, err)
	}
	if err := boot(); err == nil || !strings.Contains(err.Error(), legacy) {
		t.Fatalf("the boot once the foreign session let go = %v, want the claims check's refusal %q", err, legacy)
	}
}
