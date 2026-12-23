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
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bootProbeDialDelay is the delay the proxy adds to each chosen dial. Three seconds exceeds the
// warm probe's two-second bound (store.HealthProbeTimeout), so the health pool's cold dial needs
// the boot probe's own bound.
const bootProbeDialDelay = 3 * time.Second

// bootProbeDeadline is the failure CI showed when the boot's probe ran out of the warm probe's
// bound - "register this server process: probe the database: context deadline exceeded"
// (dispatch://INFRA-985, 1 run in 13 at a Postgres with max_connections 400 and 4 in 16 at 100)
// - written as the binary writes it, which is slog's message and the error it wraps as two
// fields rather than one joined string.
const bootProbeDeadline = `msg="dispatch: register this server process" ` +
	`error="probe the database: context deadline exceeded"`

// registryRefusalLine is what a process logs when a live server process refuses its signing keys
// and it waits for that process's heartbeat to lapse (processes.Register).
const registryRefusalLine = "a live server process refuses this one's signing keys; waiting for its heartbeat to lapse"

// The boot's first probe of the database outlasts the bound /healthz's probe reads within, and it
// leaves that pool warm for the first /healthz a prober makes. Why that read is the one that is
// always cold, and why the warm bound is no bound for it, is on store.HealthProbe.SchemaVersionWithin; the
// boot's own bound is bootProbeTimeout, thirty seconds. The proxy delays only the health pool's
// dial. The process must still register, serve, and answer that first /healthz 200.
//
// The listening line comes after joinRegistry. Narrow the boot probe's bound to two seconds and
// the process exits 1 before it serves anything. The wait fails with the whole output and the
// hint below names the boot probe's deadline failure.
//
// The test reads /healthz once. Delete the boot probe and this read pays the three-second dial
// inside the two-second warm bound, so it answers 503 with db false. A poll could see a later
// 200 and hide that failure, so the test also checks for failed health probes in the log.
// At the listening line, a delayed dispatch-health dial proves boot paid the delay, not this
// request.
// The registration line names the step the process reached for a reader of a later failure.
func TestTheBootProbeOutlastsTheWarmProbesBoundAndLeavesTheFirstHealthzWarm(t *testing.T) {
	t.Parallel()
	checkBootWithSlowPostgres(t, false)
}

// TestBootRegistersAndServesWithEveryPostgresDialDelayed makes every pool's cold dial take
// three seconds. A boot step that cannot outlast a slow dial stops the process before it serves
// or leaves the first /healthz unable to answer 200.
// At the listening line, the proxy must have delayed at least one dial and forwarded none without
// delay.
func TestBootRegistersAndServesWithEveryPostgresDialDelayed(t *testing.T) {
	t.Parallel()
	checkBootWithSlowPostgres(t, true)
}

// checkBootWithSlowPostgres checks the proxy's dial counts at the listening line for the chosen
// delay mode. It also checks that Dispatch registers and answers the first /healthz from its warm
// pool.
func checkBootWithSlowPostgres(t *testing.T, delayEveryDial bool) {
	t.Helper()
	migrated := storetest.Open(t)
	dsn, err := url.Parse(migrated.Pool.Config().ConnString())
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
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
	// A probe that ran out of its bound exits the process with 1 before it serves anything, so
	// the wait below fails with an output holding bootProbeDeadline: this names that failure,
	// rather than leaving the reader to find the line.
	defer func() {
		if t.Failed() && strings.Contains(process.Output.String(), bootProbeDeadline) {
			t.Logf("the boot probe ran out of its bound at a dial of %s", bootProbeDialDelay)
		}
	}()
	process.awaitLog(t, process.listeningLine())
	delayedAtBoot := dials.delayed.Load()
	undelayedAtBoot := dials.undelayed.Load()

	status, health := process.healthUnder(t, testwait.Context(t))
	if status != http.StatusOK || !health.DB {
		t.Fatalf("the first /healthz answered %d with db %t, want 200 with db true: the boot's probe opened the "+
			"health pool, so this read paid no dial; a 503 says this read was that pool's first and paid the "+
			"%s dial inside store.HealthProbeTimeout's two seconds:\n%s",
			status, health.DB, bootProbeDialDelay, process.Output.String())
	}
	if failed := process.logLines("dispatch: health probe failed"); len(failed) > 0 {
		t.Fatalf("a probe of the health pool failed, so the 200 above came after a cold read rather than from a "+
			"warm pool:\n%s", strings.Join(failed, "\n"))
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
	process.WaitForOutput(t, "dispatch: registered this server process")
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
	address, holding, resume := holdFirstPostgresHealthStartup(t, dsn.Host)
	defer resume()
	dsn.Host = address
	query := dsn.Query()
	query.Set("sslmode", "disable")
	// Keep pgxpool's two-minute connect bound, not a shorter constructor timeout:
	// Acquire must reach the caller's real thirty-second bootProbeTimeout first.
	query.Del("connect_timeout")
	dsn.RawQuery = query.Encode()
	env["DATABASE_URL"] = dsn.String()
	p := stepProcess(t, db, env)
	waitReadyz(t, p, "registry")
	p.awaitLog(t, `msg="dispatch: database connection failed during registration; retrying"`,
		`error="probe the database: context deadline exceeded"`)
	select {
	case <-holding:
	default:
		t.Fatal("the probe timed out without the proxy holding a dispatch-health startup")
	}
	select {
	case <-p.Exited:
		t.Fatalf("Dispatch exited after its boot probe timed out:\n%s", p.Output.String())
	default:
	}
	if p.logged("dispatch: registered this server process") {
		t.Fatalf("Dispatch registered before the held probe answered:\n%s", p.Output.String())
	}
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Fatalf("%d processes registered before the held probe answered, want 0", n)
	}
	requireStartingRoutes(t, p)

	// Puddle may finish this same constructor after Acquire's caller times out.
	// Recovery therefore requires neither another dial nor another process.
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
	if lines := p.logLines("dispatch: registered this server process"); len(lines) != 1 {
		t.Fatalf("Dispatch logged %d successful registrations, want 1:\n%s", len(lines), p.Output.String())
	}
}

// holdFirstPostgresHealthStartup forwards ordinary startups so release prerequisites can pass,
// but keeps the health pool's first startup unanswered until resume. Its connection remains open.
func holdFirstPostgresHealthStartup(t *testing.T, upstream string) (string, <-chan struct{}, func()) {
	t.Helper()
	holding, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	t.Cleanup(resume)
	address := listenPostgresProxy(t, func(client net.Conn) {
		defer func() { _ = client.Close() }()
		first := readPostgresFirstMessage(client)
		switch slowPostgresFirstMessage(first) {
		case postgresDelay:
			if held.CompareAndSwap(false, true) {
				close(holding)
				select {
				case <-release:
				case <-t.Context().Done():
					return
				}
			}
		case postgresForward:
		default:
			return
		}
		forwardPostgresStartup(client, upstream, first)
	})
	return address, holding, resume
}

// A process refused by a live peer waits, before it serves anything, for the peer's heartbeat to
// lapse (processes.Register), up to a live window and a heartbeat. A deploy that stops it in that
// wait stops it cleanly: SIGTERM ends the wait, the process logs the stop at INFO and exits 0,
// and no supervisor reads the signal it sent as a failed start. The peer here is a running
// process with a key set of its own, so its row keeps heartbeating and the wait does not end on
// its own before the signal.
func TestAProcessStoppedWhileWaitingForAdmissionExitsCleanly(t *testing.T) {
	t.Parallel()
	// Two Dispatch processes at once: the live peer, and the one waiting for admission beside it.
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	peer := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{SigningKey: "the-live-peers-key"})
	peer.waitHealthy(t)

	waiting := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{SigningKey: "a-key-the-peer-does-not-share"})
	waiting.WaitForOutput(t, registryRefusalLine)
	waiting.Terminate(t)
	waiting.WaitExit(t, "SIGTERM")

	output := waiting.Output.String()
	if code := waiting.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("a process stopped while waiting for admission exited %d, want 0:\n%s", code, output)
	}
	if !strings.Contains(output, `level=INFO msg="dispatch: stopped while waiting for admission to the registry of live server processes"`) {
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
		{"connection exception", &pgconn.PgError{Code: "08006"}, true},
		{"admin shutdown", &pgconn.PgError{Code: "57P01"}, true},
		{"crash shutdown", &pgconn.PgError{Code: "57P02"}, true},
		{"cannot connect now", &pgconn.PgError{Code: "57P03"}, true},
		{"too many connections", &pgconn.PgError{Code: "53300"}, true},
		{"invalid password", &pgconn.PgError{Code: "28P01"}, false},
		{"missing database", &pgconn.PgError{Code: "3D000"}, false},
		{"missing connect privilege", &pgconn.PgError{Code: "42501"}, false},
		{"invalid authorization", &pgconn.PgError{Code: "28000"}, false},
		{"out of memory", &pgconn.PgError{Code: "53200"}, false},
		{"connection-wrapped invalid password", registrationRefusal(t, "28P01"), false},
		{"connection-wrapped missing database", registrationRefusal(t, "3D000"), false},
		{"connection-wrapped missing connect privilege", registrationRefusal(t, "42501"), false},
		{"connection-wrapped invalid authorization", registrationRefusal(t, "28000"), false},
		{"connection-wrapped out of memory", registrationRefusal(t, "53200"), false},
		{"connection-wrapped connection exception", registrationRefusal(t, "08006"), true},
		{"connection-wrapped admin shutdown", registrationRefusal(t, "57P01"), true},
		{"connection-wrapped crash shutdown", registrationRefusal(t, "57P02"), true},
		{"connection-wrapped cannot connect now", registrationRefusal(t, "57P03"), true},
		{"connection-wrapped too many connections", registrationRefusal(t, "53300"), true},
		{"nil", nil, false},
		{"context canceled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"key set mismatch", processes.ErrKeySetMismatch, false},
		{"missing signing key", errors.New("register this server process: it names no signing key"), false},
		{"missing assets", processes.ErrNotYet, false},
		{"undefined table", &pgconn.PgError{Code: "42P01"}, false},
		{"serialization failure", &pgconn.PgError{Code: "40001"}, false},
		{"query canceled", &pgconn.PgError{Code: "57014"}, false},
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

// registrationRefusal obtains the driver's real startup-error chain, rather than manufacturing
// a ConnectError, whose enclosed error is private to pgconn.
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
