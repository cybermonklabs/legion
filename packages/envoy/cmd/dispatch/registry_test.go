package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const bootProbeDialDelay = 3 * time.Second

var bootProbeDeadline = logLine("dispatch: register this server process", "error", "probe the database: context deadline exceeded")

var registryRefusalLine = logLineStarting("dispatch: a live server process refuses this one's signing keys; waiting for its heartbeat to lapse")

var registrationRetryLine = logLine("dispatch: database connection failed during registration; retrying")

// heldBootProbe bounds the boot probe of a test whose first probe Postgres never answers, in place
// of a deployment's bootProbeTimeout, which the test would otherwise wait out.
const heldBootProbe = 2 * time.Second

// heldBootProbeLimit tells a boot probe that ended at heldBootProbe from one that waited a
// deployment's bootProbeTimeout out: halfway between the two.
const heldBootProbeLimit = (heldBootProbe + bootProbeTimeout) / 2

func TestTheBootProbeOutlastsTheWarmProbesBoundAndLeavesTheFirstHealthzWarm(t *testing.T) {
	t.Parallel()
	checkBootWithSlowPostgres(t, false)
}

func TestBootRegistersAndServesWithEveryPostgresDialDelayed(t *testing.T) {
	t.Parallel()
	checkBootWithSlowPostgres(t, true)
}

func checkBootWithSlowPostgres(t *testing.T, delayEveryDial bool) {
	t.Helper()
	migrated := storetest.Open(t)
	dsn, err := url.Parse(migrated.Pool.Config().ConnString())
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	host, dials := slowPostgres(t, dsn.Host, bootProbeDialDelay, delayEveryDial)
	dsn.Host = host
	query := dsn.Query()
	query.Set("sslmode", "disable")
	dsn.RawQuery = query.Encode()
	defer func() {
		if count := dials.sslRequests.Load(); count != 0 {
			t.Errorf("the slow Postgres proxy received %d SSLRequest(s) despite sslmode=disable; they hide the startup message", count)
		}
	}()

	process := startDispatchProcessWith(t, dsn.String(), dispatchOptions{})
	defer func() {
		if t.Failed() && process.loggedLine(bootProbeDeadline) {
			t.Logf("the boot probe ran out of its bound at a dial of %s", bootProbeDialDelay)
		}
	}()
	process.awaitLoggedLine(t, process.listeningWant())
	delayedAtBoot := dials.delayed.Load()
	undelayedAtBoot := dials.undelayed.Load()

	status, health := process.healthUnder(t, testwait.Context(t))
	if status != http.StatusOK || !health.DB {
		t.Fatalf("the first /healthz answered %d with db %t, want 200 with db true: the boot's probe opened the "+
			"health pool, so this read paid no dial; a 503 says this read was that pool's first and paid the "+
			"%s dial inside store.HealthProbeTimeout's two seconds:\n%s",
			status, health.DB, bootProbeDialDelay, process.Output.String())
	}
	process.awaitLinesQueuedSoFar(t)
	if failed := process.linesMatching(logLine("dispatch: health probe failed")); len(failed) > 0 {
		t.Fatalf("a probe of the health pool failed, so the 200 above came after a cold read rather than from a "+
			"warm pool:\n%s", rawLines(failed))
	}
	if delayEveryDial {
		if delayedAtBoot == 0 || undelayedAtBoot != 0 {
			t.Fatalf("in every-dial mode the slow Postgres proxy delayed %d dials and forwarded %d without delay "+
				"before Dispatch started listening; want at least one delayed dial and no undelayed dials",
				delayedAtBoot, undelayedAtBoot)
		}
	} else if delayedAtBoot == 0 {
		t.Fatal("the slow Postgres proxy delayed no dials before Dispatch started listening; want at least one dial named dispatch-health")
	}
	process.awaitLoggedLine(t, logLine("dispatch: registered this server process"))
}

func TestAStepOnProcessWhoseBootProbeTimesOutRegistersOnceTheDatabaseAnswers(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	dsn, err := url.Parse(env["DATABASE_URL"])
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	address, holding, resume := holdPostgresHealthStartups(t, dsn.Host)
	defer resume()
	dsn.Host = address
	query := dsn.Query()
	query.Set("sslmode", "disable")
	query.Del("connect_timeout")
	dsn.RawQuery = query.Encode()
	env["DATABASE_URL"] = dsn.String()
	env["DISPATCH_TEST_BOOT_PROBE_TIMEOUT"] = heldBootProbe.String()
	p := stepProcess(t, db, env)
	heldAt := testwait.Receive(t, "the proxy to hold the boot probe's dispatch-health startup", holding)
	waitReadyz(t, p, "registry")
	p.awaitLoggedLine(t, registrationRetryLine.with("error", "probe the database: context deadline exceeded"))
	if waited := time.Since(heldAt); waited >= heldBootProbeLimit {
		t.Fatalf("the boot probe timed out %s after the proxy held its startup, want under %s: the probe waited past "+
			"DISPATCH_TEST_BOOT_PROBE_TIMEOUT=%s, toward a deployment's %s:\n%s",
			waited.Round(time.Millisecond), heldBootProbeLimit, heldBootProbe, bootProbeTimeout, p.Output.String())
	}
	select {
	case <-p.Exited:
		t.Fatalf("Dispatch exited after its boot probe timed out:\n%s", p.Output.String())
	default:
	}
	if p.loggedLine(registeredLine) {
		t.Fatalf("Dispatch registered before the held probe answered:\n%s", p.Output.String())
	}
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Fatalf("%d processes registered before the held probe answered, want 0", n)
	}
	requireStartingRoutes(t, p)

	resume()
	waitReadyz(t, p)
	p.waitHealthy(t)
	requireServedAsset(t, p)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 1 {
		t.Fatalf("%d processes registered after the database answered, want 1", n)
	}
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("Dispatch exited %d after SIGTERM, want 0:\n%s", code, p.Output.String())
	}
	if lines := p.linesMatching(registeredLine); len(lines) != 1 {
		t.Fatalf("Dispatch logged %d successful registrations, want 1:\n%s", len(lines), p.Output.String())
	}
}

// holdPostgresHealthStartups relays Postgres through a proxy that holds every dispatch-health
// startup until resume, so no probe of the health pool answers before the test releases them. The
// channel receives the time the first startup was held.
func holdPostgresHealthStartups(t *testing.T, upstream string) (string, <-chan time.Time, func()) {
	t.Helper()
	holding, release := make(chan time.Time, 1), make(chan struct{})
	var first sync.Once
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	t.Cleanup(resume)
	address := listenPostgresProxy(t, func(client net.Conn) {
		defer func() { _ = client.Close() }()
		message := readPostgresFirstMessage(client)
		switch slowPostgresFirstMessage(message) {
		case postgresDelay:
			first.Do(func() { holding <- time.Now() })
			select {
			case <-release:
			case <-t.Context().Done():
				return
			}
		case postgresForward:
		default:
			return
		}
		forwardPostgresStartup(client, upstream, message)
	})
	return address, holding, resume
}

func TestAProcessStoppedWhileWaitingForAdmissionExitsCleanly(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	peer := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{SigningKey: "the-live-peers-key"})
	peer.waitHealthy(t)

	waiting := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{SigningKey: "a-key-the-peer-does-not-share"})
	waiting.awaitLoggedLine(t, registryRefusalLine)
	waiting.Terminate(t)
	waiting.WaitExit(t, "SIGTERM")

	output := waiting.Output.String()
	if code := waiting.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("a process stopped while waiting for admission exited %d, want 0:\n%s", code, output)
	}
	if !waiting.loggedLine(logLine("dispatch: stopped while waiting for admission to the registry of live server processes").at("INFO")) {
		t.Fatalf("a process stopped while waiting for admission did not log the stop at INFO:\n%s", output)
	}
}

func TestIsConnectionError(t *testing.T) {
	t.Parallel()
	config, err := pgconn.ParseConfig("host=127.0.0.1 port=5432 user=dispatch dbname=dispatch sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	dialErr := errors.New("test dial failed")
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		return nil, dialErr
	}
	_, connectErr := pgconn.ConnectConfig(t.Context(), config)
	if connectErr == nil {
		t.Fatal("pgconn connected despite the failed dial")
	}

	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"connect error", connectErr, true},
		{"pgconn closed connection", pgconn.ErrConnClosed, true},
		{"unexpected EOF", io.ErrUnexpectedEOF, true},
		{"EOF", io.EOF, true},
		{"connection refused", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, true},
		{"connection reset", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, true},
		{"network timeout", &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, true},
		{"connection exception", &pgconn.PgError{Code: pgerrcode.ConnectionFailure}, true},
		{"admin shutdown", &pgconn.PgError{Code: pgerrcode.AdminShutdown}, true},
		{"crash shutdown", &pgconn.PgError{Code: pgerrcode.CrashShutdown}, true},
		{"cannot connect now", &pgconn.PgError{Code: pgerrcode.CannotConnectNow}, true},
		{"too many connections", &pgconn.PgError{Code: pgerrcode.TooManyConnections}, true},
		{"invalid password", &pgconn.PgError{Code: pgerrcode.InvalidPassword}, false},
		{"missing database", &pgconn.PgError{Code: pgerrcode.InvalidCatalogName}, false},
		{"missing connect privilege", &pgconn.PgError{Code: pgerrcode.InsufficientPrivilege}, false},
		{"invalid authorization", &pgconn.PgError{Code: pgerrcode.InvalidAuthorizationSpecification}, false},
		{"out of memory", &pgconn.PgError{Code: pgerrcode.OutOfMemory}, false},
		{"connection-wrapped invalid password", registrationRefusal(t, pgerrcode.InvalidPassword), false},
		{"connection-wrapped missing database", registrationRefusal(t, pgerrcode.InvalidCatalogName), false},
		{"connection-wrapped missing connect privilege", registrationRefusal(t, pgerrcode.InsufficientPrivilege), false},
		{"connection-wrapped invalid authorization", registrationRefusal(t, pgerrcode.InvalidAuthorizationSpecification), false},
		{"connection-wrapped out of memory", registrationRefusal(t, pgerrcode.OutOfMemory), false},
		{"connection-wrapped connection exception", registrationRefusal(t, pgerrcode.ConnectionFailure), true},
		{"connection-wrapped admin shutdown", registrationRefusal(t, pgerrcode.AdminShutdown), true},
		{"connection-wrapped crash shutdown", registrationRefusal(t, pgerrcode.CrashShutdown), true},
		{"connection-wrapped cannot connect now", registrationRefusal(t, pgerrcode.CannotConnectNow), true},
		{"connection-wrapped too many connections", registrationRefusal(t, pgerrcode.TooManyConnections), true},
		{"nil", nil, false},
		{"context canceled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"key set mismatch", processes.ErrKeySetMismatch, false},
		{"missing signing key", errors.New("register this server process: it names no signing key"), false},
		{"missing assets", processes.ErrNotYet, false},
		{"undefined table", &pgconn.PgError{Code: pgerrcode.UndefinedTable}, false},
		{"serialization failure", &pgconn.PgError{Code: pgerrcode.SerializationFailure}, false},
		{"query canceled", &pgconn.PgError{Code: pgerrcode.QueryCanceled}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isConnectionError(tc.err); got != tc.want {
				t.Errorf("isConnectionError(%v) = %t, want %t", tc.err, got, tc.want)
			}
			if tc.err != nil {
				wrapped := fmt.Errorf("register this server process: %w", tc.err)
				if got := isConnectionError(wrapped); got != tc.want {
					t.Errorf("isConnectionError(%v) = %t, want %t", wrapped, got, tc.want)
				}
			}
		})
	}
}

func registrationRefusal(t *testing.T, code string) error {
	t.Helper()
	address := listenPostgresProxy(t, func(client net.Conn) {
		defer func() { _ = client.Close() }()
		backend := pgproto3.NewBackend(client, client)
		for {
			startup, err := backend.ReceiveStartupMessage()
			if err != nil {
				return
			}
			switch startup.(type) {
			case *pgproto3.SSLRequest, *pgproto3.GSSEncRequest:
				if _, err := client.Write([]byte("N")); err != nil {
					return
				}
			case *pgproto3.StartupMessage:
				backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: "startup refused"})
				_ = backend.Flush()
				return
			default:
				return
			}
		}
	})
	conn, err := pgconn.Connect(testwait.Context(t), "postgres://dispatch@"+address+"/dispatch?sslmode=disable")
	if conn != nil {
		_ = conn.Close(t.Context())
	}
	_, isConnectError := errors.AsType[*pgconn.ConnectError](err)
	carried, isServerError := errors.AsType[*pgconn.PgError](err)
	if !isConnectError || !isServerError || carried.Code != code {
		t.Fatalf("startup refusal = %T (%v), want a *pgconn.ConnectError carrying a *pgconn.PgError with SQLSTATE %s",
			err, err, code)
	}
	return err
}
