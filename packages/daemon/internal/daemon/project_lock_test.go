package daemon

// The daemon's hold on its project (projectHold), through run in the test's process against the
// PostgreSQL LEGION_TEST_PG_DSN names. Each row reads the hold from its database's pg_locks on a
// bare session of its own (databaseSession), and a session that is no daemon's names itself
// foreignHolder.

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

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// foreignHolder is the application_name of a session that is no daemon's: the session on which a
// row takes a project's key, or waits for it, in place of another daemon.
const foreignHolder = "legion daemon test foreign holder"

// tookHoldLine is the line a daemon logs once it took its project's hold.
const tookHoldLine = "legion daemon took its project's hold"

// holdTries is a wait for the project's hold of tries tries a millisecond apart, so a boot the hold
// refuses returns at once.
func holdTries(tries int) *bootprobe.Retry {
	return &bootprobe.Retry{Initial: time.Millisecond, Max: time.Millisecond, Attempts: tries}
}

// withPoolMaxConns is dsn carrying pgxpool's pool_max_conns, as a deployment's postgres_dsn does,
// which a server refuses as a startup parameter: a hold dialled from the raw DSN rather than the
// pool's parsed configuration is refused by the server. A clone's DSN carries it already
// (testpg.Clone).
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

// databaseSession is a bare pgx connection to dsn's database, outside any pool and any hold, named
// name, closed when the test ends. dsn's pool keys are taken out as the daemon's pool takes them
// out (pgxpool.ParseConfig), since the server refuses them as startup parameters.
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

// projectKey is the SQL of a project's key, $1 the project: the key every release's daemon takes
// (store.ProjectLock).
const projectKey = `hashtextextended('legion.daemon:' || $1::text, 0)`

// projectKeyHolder is the backend pid and application_name of the session that holds project's
// key on observer's database, 0 and "" for none.
func projectKeyHolder(t *testing.T, observer *pgx.Conn, project string) (int32, string) {
	t.Helper()
	pid, name, err := readKeyHolder(observer, project)
	if err != nil {
		t.Fatal(err)
	}
	return pid, name
}

// readKeyHolder is projectKeyHolder for a goroutine that may not fail the test.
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

// tryProjectKey is a take of project's key on conn, the take an operator or another release's
// daemon makes by hand: whether it took the key.
func tryProjectKey(conn *pgx.Conn, project string) (bool, error) {
	var took bool
	if err := conn.QueryRow(context.Background(), `select pg_try_advisory_lock(`+projectKey+`)`, project).Scan(&took); err != nil {
		return false, fmt.Errorf("try project %s's key: %w", project, err)
	}
	return took, nil
}

// awaitProjectKey starts a wait for project's key on conn, which answers on the channel once conn
// holds it, and returns once the server shows conn waiting on it, so a hold that ends after it is
// conn's. conn is the wait's until it answers; observer reads the wait.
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

// endBackend ends the backend pid through pg_terminate_backend and waits until it has ended, which
// frees its locks, for at most ten seconds.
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

// projectBoots is the ids of project's daemon_boot rows, in order.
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

// projectRows is what a boot that writes nothing leaves as it found: project's daemon_boot rows,
// the schema's recorded versions, and the claims of the database, which is the test's own.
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

// errServed is what a separateBoot answers once its daemon serves.
var errServed = errors.New("the daemon serves")

// separateBoot is a daemon run of the test's own, for a row that reads the daemon's boot itself,
// whatever it answers: one that serves, one that is refused, and one that waits.
type separateBoot struct {
	cancel context.CancelFunc
	// answers is told errServed once the daemon serves, and run's error once it returns.
	answers chan error
	done    chan struct{}
	err     error
}

// startBoot runs a daemon of cfg until the test stops it (stop), or the test ends. A tmux daemon
// is given the boot environment it needs where the test set none (bootEnviron).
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

// returned reports whether the daemon's run has returned.
func (b *separateBoot) returned() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

// stop cancels the daemon's run and answers what it returned.
func (b *separateBoot) stop(t *testing.T) error {
	t.Helper()
	b.cancel()
	testwait.Receive(t, "the daemon's return after its stop", b.done)
	return b.err
}

// secondOf is cfg as a second daemon of its project runs it: on the same database, on a port and a
// state directory of its own, so nothing but the project's hold can refuse it.
func secondOf(t *testing.T, cfg config.Config) config.Config {
	t.Helper()
	second := cfg
	rebindHeldPorts(t, &second)
	second.StateDir = shortTempDir(t)
	return second
}

// A second daemon of a live daemon's project, on the same database, with a port and a state
// directory of its own, waits its tries and is refused by the hold, naming the live daemon's boot:
// it writes no boot, migrates nothing and touches no claim, and the live one serves on. Both
// daemons' DSN carries pool_max_conns, so a hold dialled from the raw DSN would fail the live one's
// own boot. The last row holds the migration lock with a foreign session while the second boots,
// so a take after the migrations would wait on that lock rather than refuse.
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
		name      string
		config    func(t *testing.T) config.Config
		overrides func(t *testing.T) overrides
		// migrationHeld has a foreign session hold the migration lock (pg.KeyMigrate) once
		// the live daemon serves.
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

// A daemon of another project boots beside a live one on the same database: each holds its own
// project's key.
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

// A boot of a live daemon's project waits for its hold, each wait naming the live daemon's boot,
// and serves once that daemon stops; a stop while it waits ends it cleanly, with no boot of its
// own.
func TestABootWaitsForTheDaemonBeforeItToLetGo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// liveStops stops the live daemon while the boot waits, and the boot is stopped otherwise.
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
			// Tries 100 ms apart for 30 s.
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

// Every return of a boot that took its project's hold lets it go before run returns: at that
// moment a take of the project from a session of its own is taken at once.
func TestEveryReturnOfABootLetsItsProjectGo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// boot runs the daemon until it returns, logging to log, or to a log of its own.
		boot func(t *testing.T, cfg config.Config, log *slog.Logger)
		// logged is whether the boot's log is log, which then holds its take of the hold.
		logged bool
	}{
		{name: "a boot refused at its port", logged: true, boot: func(t *testing.T, cfg config.Config, log *slog.Logger) {
			// The listener testConfig holds for the port refuses the daemon's own bind
			// (TestRunRecordsNoBootWhenItCannotTakeItsPort).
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

// exitCall is one call of a daemon's exitProcess, with what the row read at the call: the
// daemon's boot's stopped_at and its log so far.
type exitCall struct {
	code    int
	holder  string
	stopped *time.Time
	read    error
	log     string
}

// A daemon whose hold's session ends while another session waits for the project's key, which
// that session then takes, exits with status 1 at the first check that finds it, naming that
// session: its boot is not stamped at the exit, and its log names the session before it.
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

// A daemon whose hold's session ends with no one waiting for the project's key takes it again on a
// session named for its boot, logs the loss and the take, and serves on: a foreign take is refused.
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

// stopSteps is what a row read at each step of a daemon's stop around its hold (overrides.holdStep),
// from the goroutine that ran the step.
type stopSteps struct {
	mu    sync.Mutex
	steps []string
	// failed is each read a step could not make, which the row reports.
	failed []error
	// tookAtRelease is whether a foreign take succeeded at "release"; stampedAtRelease whether the
	// boot was stamped by then.
	tookAtRelease    bool
	stampedAtRelease bool
	// checkAtStop is the goroutine dump's entry of the hold's check still in its loop as the "stop"
	// step began (holdCheckOf), empty where the check had left it.
	checkAtStop string
}

func (s *stopSteps) record(step string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, step)
	if err != nil {
		s.failed = append(s.failed, fmt.Errorf("%s: %w", step, err))
	}
}

// dumpedGoroutine and dumpedStarter read a goroutine's entry of the dump runtime.Stack writes: its
// id and state, and the goroutine that started it.
var (
	dumpedGoroutine = regexp.MustCompile(`^goroutine (\d+) \[([^\]]*)\]:`)
	dumpedStarter   = regexp.MustCompile(`(?m)^created by \S+ in goroutine (\d+)$`)
)

// currentGoroutine is the id of the goroutine that calls it.
func currentGoroutine() int {
	buf := make([]byte, 64)
	id, _ := strconv.Atoi(dumpedGoroutine.FindStringSubmatch(string(buf[:runtime.Stack(buf, false)]))[1])
	return id
}

// holdCheckOf is the goroutine dump's entry of the hold check (projectHold.watch) of the boot that
// the goroutine test started, through the goroutines each started in turn ("created by ... in
// goroutine N"), and whether that check is in its loop: parked in the select between two checks,
// or running one (projectHold.check). A check that has left its loop is running its return, in
// neither. found is false where no goroutine of that boot is in watch.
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

// A daemon's stop stops its hold's check before anything else of the stop, and lets the hold go
// after everything else: a hold lost at the stop's first step goes unread, whether or not another
// session takes the key, and at the release the boot is stamped while the key is still the
// daemon's. A stop that begins at serve's end, which cancels no context, stops the check too.
func TestADaemonsStopStopsItsCheckFirstAndReleasesItsHoldLast(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// atStop is the row's work at the stop's first step, on a session of its own (observer).
		atStop func(t *testing.T, project string, observer *pgx.Conn, taken <-chan error, holder int32, exits *atomic.Int32, clock *clocktest.Fake) error
		// foreignWaits starts a foreign wait for the key before the stop.
		foreignWaits bool
		// servesEnd begins the stop by closing the daemon's API listener rather than by its
		// context.
		servesEnd bool
		// heldAtRelease is whether the key is still the daemon's at the step before the release.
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
				// The span is the test's subject: no exit may happen over it.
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
				// The span is the test's subject: no server session may take the key again over it.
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
			// The steps read the store on sessions of their own, since they run on the daemon's
			// goroutines while the row reads on its own.
			stopReader := databaseSession(t, cfg.PostgresDSN, "legion daemon test stop reader")
			releaseReader := databaseSession(t, cfg.PostgresDSN, "legion daemon test release reader")
			releaseTaker := databaseSession(t, cfg.PostgresDSN, "legion daemon test release taker")
			steps := &stopSteps{}
			var exits atomic.Int32
			var holder atomic.Int32
			var taken <-chan error
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.projectLockClock = clock
			o.exitProcess = func(int, string) { exits.Add(1) }
			o.holdStep = func(step string) {
				var err error
				switch step {
				case "stop":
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
			// The check's goroutine is read in its loop before the stop, so the read at the stop's
			// first step can tell a check that left its loop from one it no longer finds.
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
		})
	}
}

// A workflow daemon logs its take of the hold, naming the project, its host, its pid and the
// hold's server session, after it began to open its store and before it migrated.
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

// A Kubernetes daemon whose store holds a claim of the layout before issue pods, which its claims
// check refuses, is refused by the project's hold first, which a foreign session holds: the hold
// is taken before the claims check. Once the foreign session lets go, the same boot is refused by
// the claims check, so the claim is one the check counts.
func TestABootTakesItsHoldBeforeItChecksItsClaims(t *testing.T) {
	t.Parallel()
	// The cluster's install check and census pass at once: Agent Sandbox is installed and the
	// project has no Sandbox of an earlier layout (agentSandboxCluster).
	var requests []string
	var requestsMu sync.Mutex
	cfg := kubernetesConfig(t, agentSandboxCluster(t, &requests, &requestsMu).URL)
	observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
	// A per-claim Sandbox locator of the layout before issue pods, no podUid
	// (store.HasLegacySandboxClaims), on a claim of the project's token, as the store files claims.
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
	// The unlock frees the key before it answers, as the daemon's own release does.
	if _, err := foreign.Exec(context.Background(), `select pg_advisory_unlock(`+projectKey+`)`, cfg.Project); err != nil {
		t.Fatalf("let project %s's key go: %v", cfg.Project, err)
	}
	if err := boot(); err == nil || !strings.Contains(err.Error(), legacy) {
		t.Fatalf("the boot once the foreign session let go = %v, want the claims check's refusal %q", err, legacy)
	}
}
