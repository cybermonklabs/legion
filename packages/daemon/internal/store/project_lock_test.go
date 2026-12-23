package store

// The project's hold (ProjectLock), measured against the PostgreSQL LEGION_TEST_PG_DSN names. Each
// row opens its second session on the hold's own database as a bare pgx connection under an
// application_name of its own (otherSession), and reads the key's holder from pg_locks there.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/lockwaittest"
	envoytestwait "github.com/sjawhar/envoy/testwait"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// checkBound is the bound a row gives each check, the daemon's own (projectLockCheckBound in
// internal/daemon).
const checkBound = 5 * time.Second

// letGoBound is how long a row waits for a session the server ends to let its key go.
const letGoBound = 10 * time.Second

// holderOptions is a hold's options in a row that names no holder of its own: the daemon's idle
// bound and a holder the row can read back.
func holderOptions() ProjectLockOptions {
	return ProjectLockOptions{IdleBound: time.Minute, pid: 4242, host: "holder.example"}
}

// otherSession is a bare pgx connection to st's database, outside its pool and outside any hold,
// named name, closed when the test ends.
func otherSession(t *testing.T, st *Store, name string) *pgx.Conn {
	t.Helper()
	return sessionOn(t, st.Pool().Config().ConnConfig, name)
}

// sessionOn is a bare pgx connection made from config, named name, closed when the test ends.
func sessionOn(t *testing.T, config *pgx.ConnConfig, name string) *pgx.Conn {
	t.Helper()
	config = config.Copy()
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

// takeHeld is st's hold on project, released when the test ends. A refusal fails the test.
func takeHeld(t *testing.T, st *Store, project string, options ProjectLockOptions) *ProjectLock {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), checkBound)
	defer cancel()
	hold, err := st.TakeProject(ctx, project, options)
	if err != nil {
		t.Fatalf("take project %s: %v", project, err)
	}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = hold.Release(ctx)
	})
	return hold
}

// check is one check of hold under the daemon's bound.
func check(t *testing.T, hold *ProjectLock) (ProjectCheckOutcome, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), checkBound)
	defer cancel()
	return hold.Check(ctx)
}

// serverPID is the backend pid of conn's session.
func serverPID(conn *pgx.Conn) int32 {
	return int32(conn.PgConn().PID())
}

// keyHolder is the backend pid of the session that holds project's key on observer's database, 0
// for none.
func keyHolder(t *testing.T, observer *pgx.Conn, project string) int32 {
	t.Helper()
	var pid int32
	err := observer.QueryRow(context.Background(), `select pid from pg_locks
		where locktype = 'advisory' and granted and objsubid = 1
		and database = (select oid from pg_database where datname = current_database())
		and classid::bigint = (hashtextextended('legion.daemon:' || $1::text, 0) >> 32) & 4294967295
		and objid::bigint = hashtextextended('legion.daemon:' || $1::text, 0) & 4294967295`, project).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the holder of project %s's key: %v", project, err)
	}
	return pid
}

// tryKey is a take of project's key on conn, the take another release's daemon or an operator
// makes by hand: whether it took the key.
func tryKey(t *testing.T, conn *pgx.Conn, project string) bool {
	t.Helper()
	var took bool
	if err := conn.QueryRow(context.Background(), `select pg_try_advisory_lock(hashtextextended('legion.daemon:' || $1::text, 0))`,
		project).Scan(&took); err != nil {
		t.Fatalf("try project %s's key: %v", project, err)
	}
	return took
}

// waitForKey starts a wait for project's key on conn, which answers on the channel once conn
// holds it. conn is the goroutine's until then.
func waitForKey(conn *pgx.Conn, project string) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(context.Background(), `select pg_advisory_lock(hashtextextended('legion.daemon:' || $1::text, 0))`, project)
		done <- err
	}()
	return done
}

// waitsOnLock reports whether the backend pid waits on an advisory lock, read from pg_locks
// (lockwaittest).
func waitsOnLock(t *testing.T, observer *pgx.Conn, pid int32) bool {
	t.Helper()
	var waiting bool
	if err := observer.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where pid = $1 and `+lockwaittest.WaitingOn("advisory")+`)`, pid).Scan(&waiting); err != nil {
		t.Fatalf("read whether backend %d waits on a lock: %v", pid, err)
	}
	return waiting
}

// backendAlive reports whether the backend pid still runs.
func backendAlive(t *testing.T, observer *pgx.Conn, pid int32) bool {
	t.Helper()
	var alive bool
	if err := observer.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity where pid = $1)`,
		pid).Scan(&alive); err != nil {
		t.Fatalf("read whether backend %d runs: %v", pid, err)
	}
	return alive
}

// backendStart is the backend pid's backend_start, as a refusal prints it.
func backendStart(t *testing.T, observer *pgx.Conn, pid int32) string {
	t.Helper()
	return sessionOf(t, observer, pid).start.UTC().Format(time.RFC3339)
}

// sessionOf is the backend pid's session as the hold records one: its pid and its backend_start,
// read from pg_stat_activity.
func sessionOf(t *testing.T, observer *pgx.Conn, pid int32) sessionID {
	t.Helper()
	session := sessionID{pid: pid}
	if err := observer.QueryRow(context.Background(), `select backend_start from pg_stat_activity where pid = $1`,
		pid).Scan(&session.start); err != nil {
		t.Fatalf("read backend %d's start: %v", pid, err)
	}
	return session
}

// terminateBackend ends the backend pid through pg_terminate_backend and waits for it to have
// ended, which frees its locks.
func terminateBackend(t *testing.T, observer *pgx.Conn, pid int32) {
	t.Helper()
	var ended bool
	if err := observer.QueryRow(context.Background(), `select pg_terminate_backend($1, $2)`,
		pid, letGoBound.Milliseconds()).Scan(&ended); err != nil {
		t.Fatalf("terminate backend %d: %v", pid, err)
	}
	if !ended {
		t.Fatalf("backend %d did not end within %s of its termination", pid, letGoBound)
	}
}

func TestASecondTakeOfAProjectIsRefusedNamingItsHolder(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	observer := otherSession(t, st, "legion store test observer")
	// Each row takes a project of its own on the one database.
	for _, row := range []struct {
		name, project string
		// seedOpenBoot seeds a daemon_boot row of the project with no end before the holder's take:
		// an earlier boot that never stopped.
		seedOpenBoot bool
		// recordsBoot has the holder record its boot, and namesBoot name that boot on its hold.
		recordsBoot, namesBoot bool
	}{
		{name: "the holder named its boot", project: "NAMED", seedOpenBoot: true, recordsBoot: true, namesBoot: true},
		// The daemon names its boot on its hold after it records it, and a failed name only logs,
		// so a holder can have recorded a boot that its session does not name.
		{name: "the holder recorded its boot and its session names none", project: "UNNAMED", recordsBoot: true},
		{name: "an open daemon_boot row of the project seeded first is never named", project: "SEEDED", seedOpenBoot: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			var seeded int64
			if row.seedOpenBoot {
				var err error
				if seeded, err = st.RecordBoot(ctx, row.project, time.Now().Add(-time.Hour)); err != nil {
					t.Fatalf("seed an open boot of %s: %v", row.project, err)
				}
			}
			holder := takeHeld(t, st, row.project, holderOptions())
			wantBoot := "a holder whose session names no boot"
			if row.recordsBoot {
				started := time.Now().Add(-time.Minute)
				boot, err := st.RecordBoot(ctx, row.project, started)
				if err != nil {
					t.Fatalf("record the holder's boot: %v", err)
				}
				if row.namesBoot {
					if err := holder.NameBoot(ctx, boot); err != nil {
						t.Fatalf("name the holder's boot: %v", err)
					}
					wantBoot = fmt.Sprintf("daemon_boot row %d (started %s)", boot, started.UTC().Format(time.RFC3339))
				}
			}

			_, err := st.TakeProject(ctx, row.project, ProjectLockOptions{IdleBound: time.Minute, pid: 5151, host: "second.example"})
			if !errors.Is(err, ErrProjectHeld) {
				t.Fatalf("the second take of %s answered %v, want ErrProjectHeld", row.project, err)
			}
			want := fmt.Sprintf("project %s is held by another live daemon on this database: %s, pid 4242, host holder.example, server session %d since %s",
				row.project, wantBoot, holder.ServerPID(), backendStart(t, observer, holder.ServerPID()))
			if err.Error() != want {
				t.Errorf("the refusal reads\n%s\nwant\n%s", err, want)
			}
			if row.seedOpenBoot && strings.Contains(err.Error(), fmt.Sprintf("daemon_boot row %d ", seeded)) {
				t.Errorf("the refusal names the open boot %d seeded before the holder's take: %s", seeded, err)
			}
		})
	}
}

// A take that another holder refuses closes the session it dialled: once TakeProject answers
// ErrProjectHeld, class hold counts only the holder's session, and the refused take's backend ends
// within letGoBound, well before the idle bound its session carries from the pool's configuration
// would end a session the take left open.
//
// Control: skip the close on the refused path of ProjectLock.take: hold counts two sessions, and
// the test fails. The check that the backend ends can still pass, since Go's finalizer may close
// the leaked socket, so the count is the assertion that catches the leak.
func TestARefusedTakeOfAProjectClosesItsSession(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	observer := otherSession(t, st, "legion store test observer")
	takeHeld(t, st, "LEGION", holderOptions())
	ctx, cancel := context.WithTimeout(context.Background(), checkBound)
	defer cancel()
	refused := ProjectLockOptions{IdleBound: time.Minute, pid: 5151, host: "refused.example"}
	if _, err := st.TakeProject(ctx, "LEGION", refused); !errors.Is(err, ErrProjectHeld) {
		t.Fatalf("the second take answered %v, want ErrProjectHeld", err)
	}
	if inUse := st.PG().ClassCounts()[pg.ClassHold].InUse; inUse != 1 {
		t.Errorf("class hold counts %d sessions after the refused take, want the holder's one", inUse)
	}
	name := "legion LEGION boot - pid 5151 host refused.example"
	envoytestwait.WithinPolling(t, letGoBound, envoytestwait.Poll, "the refused take's backend to end", func() bool {
		var left int
		if err := observer.QueryRow(context.Background(),
			"select count(*) from pg_stat_activity where application_name = $1", name).Scan(&left); err != nil {
			t.Fatalf("count the refused take's backends: %v", err)
		}
		return left == 0
	})
}

func TestATakeOfAnotherProjectOnTheSameDatabaseIsNotRefused(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	observer := otherSession(t, st, "legion store test observer")
	legion := takeHeld(t, st, "LEGION", holderOptions())
	widgets := takeHeld(t, st, "WIDGETS", holderOptions())
	if got := keyHolder(t, observer, "LEGION"); got != legion.ServerPID() {
		t.Errorf("LEGION's key is held by backend %d, want its hold's %d", got, legion.ServerPID())
	}
	if got := keyHolder(t, observer, "WIDGETS"); got != widgets.ServerPID() {
		t.Errorf("WIDGETS' key is held by backend %d, want its hold's %d", got, widgets.ServerPID())
	}
}

func TestAProjectIsFreeOnceItsHolderLetsGo(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	observer := otherSession(t, st, "legion store test observer")
	// Each row takes a project of its own on the one database.
	for _, row := range []struct {
		name, project string
		takeAndLetGo  func(t *testing.T, project string)
		// atOnce is a row whose next take must be taken at its first try.
		atOnce bool
	}{
		{name: "Release", project: "RELEASED", atOnce: true, takeAndLetGo: func(t *testing.T, project string) {
			hold := takeHeld(t, st, project, holderOptions())
			ctx, cancel := context.WithTimeout(context.Background(), checkBound)
			defer cancel()
			if err := hold.Release(ctx); err != nil {
				t.Fatalf("release the hold: %v", err)
			}
		}},
		{name: "the client closes its socket with no Terminate", project: "DROPPED", takeAndLetGo: func(t *testing.T, project string) {
			transport := takeHeldTransport(t, st, project)
			if err := transport.Close(); err != nil {
				t.Fatalf("close the hold's socket: %v", err)
			}
		}},
		{name: "pg_terminate_backend of the holder's backend", project: "TERMINATED", takeAndLetGo: func(t *testing.T, project string) {
			hold := takeHeld(t, st, project, holderOptions())
			var signalled bool
			if err := observer.QueryRow(context.Background(), `select pg_terminate_backend($1)`, hold.ServerPID()).Scan(&signalled); err != nil || !signalled {
				t.Fatalf("terminate the holder's backend: %v, %v", signalled, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.takeAndLetGo(t, row.project)

			take := func() bool {
				ctx, cancel := context.WithTimeout(context.Background(), checkBound)
				defer cancel()
				next, err := st.TakeProject(ctx, row.project, holderOptions())
				if errors.Is(err, ErrProjectHeld) {
					return false
				}
				if err != nil {
					t.Fatalf("take %s again: %v", row.project, err)
				}
				t.Cleanup(func() {
					ctx, cancel := testwait.TeardownContext(t)
					defer cancel()
					_ = next.Release(ctx)
				})
				return true
			}
			if row.atOnce {
				if !take() {
					t.Fatalf("a take of %s right after its holder's release was refused", row.project)
				}
				return
			}
			envoytestwait.WithinPolling(t, letGoBound, 100*time.Millisecond, "a take of "+row.project+" after its holder let go", take)
		})
	}
}

// takeHeldTransport captures the hold's socket without exposing the driver's connection.
func takeHeldTransport(t *testing.T, st *Store, project string) net.Conn {
	t.Helper()
	config := st.Pool().Config()
	// Only the hold may dial while capture is active, even with a positive pool minimum.
	config.MinConns, config.MinIdleConns = 0, 0
	// A prefer-TLS configuration can dial again for plain TCP.
	config.ConnConfig.TLSConfig = nil
	config.ConnConfig.Fallbacks = nil
	dial := config.ConnConfig.DialFunc
	transports := make(chan net.Conn, 1)
	config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err == nil {
			select {
			case transports <- conn:
			default:
			}
		}
		return conn, err
	}
	raw, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	isolated := &Store{pool: NewPool(raw)}
	t.Cleanup(isolated.Close)
	takeHeld(t, isolated, project, holderOptions())
	return testwait.Receive(t, "the hold's client transport", transports)
}

//nolint:paralleltest // the hold's 1 s idle bound, which the server ends a silent session at and which checks 200 ms apart must keep a live one from, is a wall-clock bound the parallel tests' load could make either side miss.
func TestASilentHolderLosesItsProjectWithinItsIdleBound(t *testing.T) {
	st := emptyStore(t)
	silent := ProjectLockOptions{IdleBound: time.Second, pid: 4242, host: "holder.example"}

	t.Run("no check: a take 2 s later is taken", func(t *testing.T) {
		takeHeld(t, st, "SILENT", silent)
		// The silence under test: the holder sends nothing for twice its idle bound.
		time.Sleep(2 * time.Second)
		takeHeld(t, st, "SILENT", holderOptions())
	})

	t.Run("a check every 200 ms: a take 3 s later is refused", func(t *testing.T) {
		hold := takeHeld(t, st, "CHECKED", silent)
		stop := make(chan struct{})
		checked := make(chan []string, 1)
		go func() {
			var unheld []string
			tick := time.NewTicker(200 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-stop:
					checked <- unheld
					return
				case <-tick.C:
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				outcome, err := hold.Check(ctx)
				cancel()
				if err != nil || outcome.State != ProjectCheckHeld {
					unheld = append(unheld, fmt.Sprintf("%+v, %v", outcome, err))
				}
			}
		}()
		// The span under test: three idle bounds of checks.
		time.Sleep(3 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), checkBound)
		defer cancel()
		_, err := st.TakeProject(ctx, "CHECKED", holderOptions())
		close(stop)
		if !errors.Is(err, ErrProjectHeld) {
			t.Errorf("a take while the holder checks every 200 ms answered %v, want ErrProjectHeld", err)
		}
		if unheld := testwait.Receive(t, "the checks to stop", checked); len(unheld) > 0 {
			t.Errorf("checks that did not find the key held: %s", strings.Join(unheld, "; "))
		}
	})
}

func TestTheIdleBoundIsAskedOnlyOfAServerThatHasIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version string
		has     bool
	}{
		{"13.16", false},
		{"14.0", true},
		// A server's server_version text with a distribution suffix.
		{"18.7 (Debian 18.7-1.pgdg13+5)", true},
		{"devel", false},
	} {
		if got := idleBoundSupported(row.version); got != row.has {
			t.Errorf("idleBoundSupported(%q) = %v, want %v", row.version, got, row.has)
		}
	}
}

func TestAnOlderServerGivesTheHoldNoIdleBoundAndAWarning(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	var log testlog.Buffer
	options := holderOptions()
	options.Log = slog.New(slog.NewTextHandler(&log, nil))
	options.serverVersion = func(*pg.Conn) string { return "13.16" }
	hold := takeHeld(t, st, "LEGION", options)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log:\n%s", log.String())
		}
	})

	if n := logged(&log, "level=WARN"); n != 1 {
		t.Errorf("the take logged %d WARN lines, want 1", n)
	}
	if n := logged(&log, "a silent holder keeps the hold until TCP ends its session", "level=WARN", "13.16"); n != 1 {
		t.Errorf("the take logged %d WARN lines naming 13.16 and a silent holder's hold until TCP ends its session, want 1", n)
	}
	hold.mu.Lock()
	defer hold.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), checkBound)
	defer cancel()
	setting, err := ReadOnly(ctx, hold.conn, "read the hold's idle_session_timeout", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var setting string
		err := tx.QueryRow(ctx, `select current_setting('idle_session_timeout')`).Scan(&setting)
		return setting, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if setting != "0" {
		t.Errorf("the hold's session has idle_session_timeout %s, want 0", setting)
	}
}

func TestACheckTakesItsProjectAgainAfterItsSessionEnded(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	observer := otherSession(t, st, "legion store test observer")
	hold := takeHeld(t, st, "LEGION", holderOptions())
	before := hold.ServerPID()
	terminateBackend(t, observer, before)

	outcome, err := check(t, hold)
	if err != nil {
		t.Fatalf("the check answered %v", err)
	}
	if outcome.State != ProjectCheckTakenAgain || outcome.Loss == nil {
		t.Fatalf("the check answered %+v, want the key taken again after a loss", outcome)
	}
	if outcome.ServerPID == before || outcome.ServerPID != hold.ServerPID() {
		t.Errorf("the check took the key again on backend %d, the hold says %d, its ended session's was %d", outcome.ServerPID, hold.ServerPID(), before)
	}
	if got := keyHolder(t, observer, "LEGION"); got != outcome.ServerPID {
		t.Errorf("the key is held by backend %d, want the new session's %d", got, outcome.ServerPID)
	}
	if tryKey(t, otherSession(t, st, "legion store test foreign session"), "LEGION") {
		t.Error("a foreign take of the key after the check took it again was taken")
	}
}

func TestACheckWaitsOutItsOwnEarlierSession(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	observer := otherSession(t, st, "legion store test observer")
	hold := takeHeld(t, st, "LEGION", holderOptions())
	earlier := otherSession(t, st, "legion store test earlier session")
	waited := waitForKey(earlier, "LEGION")
	testwait.Eventually(t, "the earlier session to wait on the key", func() bool {
		return waitsOnLock(t, observer, serverPID(earlier))
	})
	// The earlier session stands for a session of the hold's own the server has yet to end: the
	// hold records its server pid and backend_start as a session it dialled, and its own session
	// ends.
	earlierSession := sessionOf(t, observer, serverPID(earlier))
	hold.mu.Lock()
	_ = hold.conn.Close(context.Background())
	hold.own = append(hold.own, earlierSession)
	hold.mu.Unlock()
	if err := testwait.Receive(t, "the earlier session to take the key", waited); err != nil {
		t.Fatalf("the earlier session's wait for the key: %v", err)
	}

	outcome, err := check(t, hold)
	if err != nil {
		t.Fatalf("the check while the earlier session holds the key answered %v, want no error", err)
	}
	if outcome.State != ProjectCheckOwnEarlierSession || outcome.ServerPID != serverPID(earlier) {
		t.Fatalf("the check answered %+v, want a wait for the earlier session %d", outcome, serverPID(earlier))
	}

	if err := earlier.Close(context.Background()); err != nil {
		t.Fatalf("end the earlier session: %v", err)
	}
	testwait.Eventually(t, "the earlier session to let the key go", func() bool { return keyHolder(t, observer, "LEGION") == 0 })
	outcome, err = check(t, hold)
	if err != nil {
		t.Fatalf("the check once the earlier session ended answered %v", err)
	}
	if outcome.State != ProjectCheckTakenAgain {
		t.Fatalf("the check once the earlier session ended answered %+v, want the key taken again", outcome)
	}
	if got := keyHolder(t, observer, "LEGION"); got != outcome.ServerPID || got != hold.ServerPID() {
		t.Errorf("the key is held by backend %d, want the hold's new session %d", got, outcome.ServerPID)
	}
}

func TestACheckTellsItsOwnSessionByItsPidAndItsStart(t *testing.T) {
	t.Parallel()
	t.Run("a holder with the recorded pid and another backend_start is another daemon's", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		observer := otherSession(t, st, "legion store test observer")
		hold := takeHeld(t, st, "LEGION", holderOptions())
		terminateBackend(t, observer, hold.ServerPID())
		const foreignName = "legion store test foreign session"
		foreign := otherSession(t, st, foreignName)
		if !tryKey(t, foreign, "LEGION") {
			t.Fatal("the foreign session did not take the key the hold's ended session let go")
		}
		// The server gave the foreign session a pid the hold recorded, for a session of its own that
		// started an hour earlier and has ended, and that took the key last.
		taken := sessionOf(t, observer, serverPID(foreign))
		hold.mu.Lock()
		hold.own = []sessionID{{pid: taken.pid, start: taken.start.Add(-time.Hour)}}
		hold.serverPID = taken.pid
		hold.mu.Unlock()

		_, err := check(t, hold)
		if !errors.Is(err, ErrProjectLost) {
			t.Fatalf("the check answered %v, want ErrProjectLost", err)
		}
		if !strings.Contains(err.Error(), foreignName) {
			t.Errorf("the loss does not name the foreign session %q: %s", foreignName, err)
		}
		var lost *ProjectLostError
		if !errors.As(err, &lost) || lost.Holder.ServerPID != taken.pid || lost.Holder.ApplicationName != foreignName {
			t.Errorf("the loss names %+v, want the foreign session %d %q", lost, taken.pid, foreignName)
		}
	})
	t.Run("a session the hold dialled and recorded, whose take answer it never read, is its own", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		observer := otherSession(t, st, "legion store test observer")
		hold := takeHeld(t, st, "LEGION", holderOptions())
		terminateBackend(t, observer, hold.ServerPID())
		// The hold dials and records a session, and the key is taken on it outside take, as a take
		// whose answer is lost takes it: the hold's conn and serverPID stay its ended session's.
		dialling, cancel := context.WithTimeout(context.Background(), checkBound)
		defer cancel()
		hold.mu.Lock()
		dialled, err := hold.dial(dialling)
		hold.mu.Unlock()
		if err != nil {
			t.Fatalf("dial a session of the hold: %v", err)
		}
		t.Cleanup(func() {
			ctx, cancel := testwait.TeardownContext(t)
			defer cancel()
			_ = dialled.Close(ctx)
		})
		taken, err := ReadOnly(dialling, dialled, "take the key", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var taken bool
			err := tx.QueryRow(ctx, `select pg_try_advisory_lock(hashtextextended('legion.daemon:' || $1::text, 0))`, "LEGION").Scan(&taken)
			return taken, err
		})
		if err != nil || !taken {
			t.Fatalf("the dialled session did not take the key: %v", err)
		}

		outcome, err := check(t, hold)
		if err != nil {
			t.Fatalf("the check while the dialled session holds the key answered %v, want no error", err)
		}
		if outcome.State != ProjectCheckOwnEarlierSession || outcome.ServerPID != int32(dialled.PID()) {
			t.Fatalf("the check answered %+v, want a wait for the dialled session %d", outcome, dialled.PID())
		}

		pid := int32(dialled.PID())
		closing, cancelClose := context.WithTimeout(context.Background(), checkBound)
		defer cancelClose()
		if err := dialled.Close(closing); err != nil {
			t.Fatalf("end the dialled session: %v", err)
		}
		testwait.Eventually(t, "the dialled session's backend to end", func() bool { return !backendAlive(t, observer, pid) })
		outcome, err = check(t, hold)
		if err != nil {
			t.Fatalf("the check once the dialled session ended answered %v", err)
		}
		if outcome.State != ProjectCheckTakenAgain {
			t.Fatalf("the check once the dialled session ended answered %+v, want the key taken again", outcome)
		}
	})
}

func TestACheckThatFindsItsProjectTakenNamesTheNewHolder(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	observer := otherSession(t, st, "legion store test observer")
	hold := takeHeld(t, st, "LEGION", holderOptions())
	const foreignName = "legion store test new holder"
	foreign := otherSession(t, st, foreignName)
	waited := waitForKey(foreign, "LEGION")
	testwait.Eventually(t, "the foreign session to wait on the key", func() bool {
		return waitsOnLock(t, observer, serverPID(foreign))
	})
	terminateBackend(t, observer, hold.ServerPID())
	if err := testwait.Receive(t, "the foreign session to take the key", waited); err != nil {
		t.Fatalf("the foreign session's wait for the key: %v", err)
	}

	_, err := check(t, hold)
	if !errors.Is(err, ErrProjectLost) {
		t.Fatalf("the check answered %v, want ErrProjectLost", err)
	}
	if !strings.Contains(err.Error(), foreignName) {
		t.Errorf("the loss does not name the new holder %q: %s", foreignName, err)
	}
	var lost *ProjectLostError
	if !errors.As(err, &lost) || lost.Holder.ServerPID != serverPID(foreign) || lost.Holder.ApplicationName != foreignName {
		t.Errorf("the loss names %+v, want the foreign session %d %q", lost, serverPID(foreign), foreignName)
	}
}

func TestTheHoldersNameKeepsItsBootAndPidWhenItsHostIsLong(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	host := "pod-" + strings.Repeat("x", 96)
	holder := takeHeld(t, st, "LEGION", ProjectLockOptions{IdleBound: time.Minute, pid: 1234567, host: host})
	boot, err := st.RecordBoot(ctx, "LEGION", time.Now())
	if err != nil {
		t.Fatalf("record the holder's boot: %v", err)
	}
	if err := holder.NameBoot(ctx, boot); err != nil {
		t.Fatalf("name the holder's boot: %v", err)
	}

	_, err = st.TakeProject(ctx, "LEGION", ProjectLockOptions{IdleBound: time.Minute, pid: 5151, host: "second.example"})
	var held *ProjectHeldError
	if !errors.As(err, &held) {
		t.Fatalf("the second take answered %v, want a *ProjectHeldError", err)
	}
	if n := len(held.Holder.ApplicationName); n != 63 {
		t.Errorf("the holder's name reads %d bytes, want the server's 63: %q", n, held.Holder.ApplicationName)
	}
	if held.Holder.Boot != boot || held.Holder.PID != 1234567 {
		t.Errorf("the refusal reads boot %d and pid %d, want %d and 1234567", held.Holder.Boot, held.Holder.PID, boot)
	}
	for _, part := range []string{fmt.Sprintf("daemon_boot row %d (started ", boot), "pid 1234567, host pod-x"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the refusal does not hold %q: %s", part, err)
		}
	}
}

func TestTheProjectKeyIsTheOneEveryReleaseTakes(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	observer := otherSession(t, st, "legion store test observer")
	hold := takeHeld(t, st, "LEGION", holderOptions())
	var classid, objid int64
	if err := observer.QueryRow(context.Background(), `select classid::bigint, objid::bigint from pg_locks
		where locktype = 'advisory' and granted and objsubid = 1 and pid = $1`, hold.ServerPID()).Scan(&classid, &objid); err != nil {
		t.Fatalf("read the hold's advisory lock: %v", err)
	}
	// hashtextextended('legion.daemon:LEGION', 0).
	const want int64 = -2446634756137243157
	if got := int64(uint64(classid)<<32 | uint64(objid)); got != want {
		t.Errorf("the hold took key %d, want %d", got, want)
	}
}

func TestACheckOfASessionThatStopsAnsweringReturnsWithinItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testdb.Database(t, "legion_store_project_lock")
	outage := testdb.Outage(t, dsn)
	st, err := Open(ctx, outage.DSN)
	if err != nil {
		t.Fatalf("open the store through the outage proxy: %v", err)
	}
	t.Cleanup(st.Close)
	direct, err := pg.PoolConfig(dsn)
	if err != nil {
		t.Fatalf("parse the direct DSN: %v", err)
	}
	observer := sessionOn(t, direct.ConnConfig, "legion store test observer")
	hold := takeHeld(t, st, "LEGION", ProjectLockOptions{IdleBound: time.Second, pid: 4242, host: "holder.example"})
	before := hold.ServerPID()

	outage.Silence()
	const bound, margin = 300 * time.Millisecond, 2 * time.Second
	type checked struct {
		outcome ProjectCheckOutcome
		err     error
	}
	done := make(chan checked, 1)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		outcome, err := hold.Check(ctx)
		done <- checked{outcome, err}
	}()
	got := testwait.ReceiveWithin(t, bound+margin, "the check of a session that stopped answering",
		"the check waited for the session past its bound", done)
	if got.err != nil {
		t.Fatalf("the check answered %v, want no error", got.err)
	}
	if got.outcome.State != ProjectCheckNotTaken || got.outcome.Loss == nil {
		t.Fatalf("the check answered %+v, want a loss and no take", got.outcome)
	}

	// The proxy answers nothing from now on, so the next dial goes to the database itself.
	hold.mu.Lock()
	hold.config = direct.ConnConfig
	hold.mu.Unlock()
	// The silenced session's backend waits inside the check's transaction, where its idle bound
	// does not reach it. It ends at the Terminate of the closed connection, which pgx sends once its
	// cancel request, which the silent proxy holds, gives up, or else at
	// idle_in_transaction_session_timeout (30 s, the pool's), whichever comes first.
	envoytestwait.WithinPolling(t, 35*time.Second, 100*time.Millisecond, "the silenced session's backend to end",
		func() bool { return !backendAlive(t, observer, before) })
	outcome, err := check(t, hold)
	if err != nil {
		t.Fatalf("the check once the silenced session ended answered %v", err)
	}
	if outcome.State != ProjectCheckTakenAgain || outcome.ServerPID == before {
		t.Fatalf("the check once the silenced session ended answered %+v, want the key taken again on a new backend", outcome)
	}
	if got := keyHolder(t, observer, "LEGION"); got != outcome.ServerPID {
		t.Errorf("the key is held by backend %d, want the new session's %d", got, outcome.ServerPID)
	}
}

func TestATakeHeldUnderAnotherProjectsNameIsNamedACollision(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	observer := otherSession(t, st, "legion store test observer")
	foreign := otherSession(t, st, "legion WIDGETS boot - pid 7 host h")
	if !tryKey(t, foreign, "LEGION") {
		t.Fatal("the foreign session did not take LEGION's key")
	}

	ctx, cancel := context.WithTimeout(context.Background(), checkBound)
	defer cancel()
	_, err := st.TakeProject(ctx, "LEGION", holderOptions())
	if !errors.Is(err, ErrProjectHeld) {
		t.Fatalf("the take answered %v, want ErrProjectHeld", err)
	}
	want := fmt.Sprintf("the hold keys of projects LEGION and WIDGETS collide on this database: a holder whose session names no boot, pid 7, host h, server session %d since %s",
		serverPID(foreign), backendStart(t, observer, serverPID(foreign)))
	if err.Error() != want {
		t.Errorf("the refusal reads\n%s\nwant\n%s", err, want)
	}
}
