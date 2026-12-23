package fault_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// TestThePostgresPolicySortsEachErrorTheServerGives does not generate policy
// answers by parsing messages. Its live cases ask PostgreSQL or pgx for the
// actual error. The companion cases hold the identities that are expensive or
// unsafe to produce on a shared test server.
func TestThePostgresPolicySortsEachErrorTheServerGives(t *testing.T) {
	t.Parallel()
	t.Run("live PostgreSQL", testLivePostgresPolicy)
	t.Run("server codes", testPostgresCodes)
	t.Run("open transport", testPostgresOpenTransport)
	t.Run("commit evidence", testPostgresCommitReply)
	t.Run("session repair", testSessionStoreRepair)
	t.Run("tree lock fallback", testTreeLockFallback)
}

// testLivePostgresPolicy puts the real server's replies through each operation
// that uses them. Only connections and tables in this test's database are used.
func testLivePostgresPolicy(t *testing.T) {
	testdb.RequireUnderBazel(t)
	dsn := testdb.PlainDatabase(t, "fault_policy")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	conn := connect()
	mustExec := func(c *pgx.Conn, sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(conn, `CREATE TABLE boundary_rows (
		id integer CONSTRAINT boundary_id PRIMARY KEY,
		n integer CONSTRAINT boundary_positive CHECK (n >= 0),
		dropped integer
	)`)
	mustExec(conn, `INSERT INTO boundary_rows VALUES (1, 10, 0)`)

	t.Run("wrong password at open and at claim write", func(t *testing.T) {
		cfg, err := pgconn.ParseConfig(dsn)
		if err != nil {
			t.Fatal("parse the test database DSN")
		}
		cfg.Password += "-deliberately-wrong"
		bad, err := pgconn.ConnectConfig(ctx, cfg)
		if err == nil {
			_ = bad.Close(ctx)
			// The issue pod sets trust for every non-superuser on loopback.
			// Do not modify pg_hba.conf or start a second server to force a password check.
			t.Log("the test server accepts a wrong password under loopback trust; exercise the real pgx ConnectError with a startup ErrorResponse instead")
			err = startupRefusal(t, "28P01")
		}
		var connectErr *pgconn.ConnectError
		if !errors.As(err, &connectErr) {
			t.Fatalf("open returned %v, want a ConnectError", err)
		}
		checkSQLState(t, err, "28P01", "")
		checkPostgres(t, fault.StoreOpen, err, fault.Permanent, "28P01")
		checkPostgres(t, fault.ClaimWrite, err, fault.Transient, "28P01")
	})

	t.Run("terminated backend", func(t *testing.T) {
		victim := connect()
		pid := victim.PgConn().PID()
		var ended bool
		if err := conn.QueryRow(ctx, "SELECT pg_terminate_backend($1, 5000)", pid).Scan(&ended); err != nil || !ended {
			t.Fatalf("terminate backend: %t, %v", ended, err)
		}
		_, err := victim.Exec(ctx, "SELECT 1")
		checkSQLState(t, err, "57P01", "")
		checkPostgres(t, fault.StoreOpen, err, fault.Transient, "57P01")
		checkPostgres(t, fault.Transact, err, fault.Transient, "57P01")
		checkPostgres(t, fault.ClaimWrite, err, fault.Transient, "57P01")
		checkPostgres(t, fault.SessionStoreRepair, err, fault.Permanent, "57P01")
	})

	t.Run("serialization conflict", func(t *testing.T) {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var n int
		if err := tx.QueryRow(ctx, "SELECT n FROM boundary_rows WHERE id = 1").Scan(&n); err != nil {
			t.Fatal(err)
		}
		mustExec(connect(), "UPDATE boundary_rows SET n = n+1 WHERE id = 1")
		_, err = tx.Exec(ctx, "UPDATE boundary_rows SET n = n+1 WHERE id = 1")
		checkSQLState(t, err, "40001", "")
		checkPostgres(t, fault.Transact, err, fault.Transient, "40001")
		checkPostgres(t, fault.ClaimWrite, err, fault.Transient, "40001")
	})

	t.Run("read only transaction", func(t *testing.T) {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, "UPDATE boundary_rows SET n = 5")
		checkSQLState(t, err, "25006", "")
		checkPostgres(t, fault.ClaimWrite, err, fault.Transient, "25006")
		checkPostgres(t, fault.SessionStoreRepair, err, fault.Permanent, "25006")
	})

	for _, row := range []struct{ name, sql, code, constraint string }{
		{"check constraint", "INSERT INTO boundary_rows VALUES (2,-1,0)", "23514", "boundary_positive"},
		{"unique constraint", "INSERT INTO boundary_rows VALUES (1,0,0)", "23505", "boundary_id"},
		{"dropped column", "UPDATE boundary_rows SET dropped = 0", "42703", ""},
		{"missing table", "UPDATE boundary_rows SET n = 1", "42P01", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := fault.Permanent
			switch row.code {
			case "42703":
				mustExec(conn, "ALTER TABLE boundary_rows DROP COLUMN dropped")
				want = fault.Transient
			case "42P01":
				mustExec(conn, "DROP TABLE boundary_rows")
				want = fault.Transient
			}
			_, err := conn.Exec(ctx, row.sql)
			checkSQLState(t, err, row.code, row.constraint)
			checkPostgres(t, fault.ClaimWrite, err, want, row.code)
			if got := fault.ClaimWriteConstraint(err); got != row.constraint {
				t.Errorf("classified write's constraint = %q, want %q", got, row.constraint)
			}
			if row.code == "42P01" {
				checkPostgres(t, fault.SchemaProbe, err, fault.Gone, row.code)
				checkPostgres(t, fault.SessionStoreRepair, err, fault.Gone, row.code)
			}
		})
	}
}

// checkSQLState proves a live test obtained the outside answer it was meant to get.
func checkSQLState(t *testing.T, err error, code, constraint string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code || pgErr.ConstraintName != constraint {
		t.Fatalf("server returned %v, want SQLSTATE %s with constraint %q", err, code, constraint)
	}
}

func checkPostgres(t *testing.T, op fault.Op, err error, class fault.Class, code string) {
	t.Helper()
	checkFault(t, fault.Postgres(op, err), fault.PostgresBoundary, op, class, code, err)
}

// startupRefusal drives the real pgx startup path with a single server packet.
// It does not change the authentication settings of the pod's server.
func startupRefusal(t *testing.T, code string) error {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		wire := pgproto3.NewBackend(conn, conn)
		if _, err := wire.ReceiveStartupMessage(); err != nil {
			done <- err
			return
		}
		wire.Send(&pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: code, Message: "startup refused"})
		done <- wire.Flush()
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pgconn.Connect(ctx, "postgres://test@"+listener.Addr().String()+"/test?sslmode=disable")
	if err == nil {
		_ = conn.Close(ctx)
		t.Fatal("pgx connected to an endpoint that sends only an ErrorResponse")
	}
	select {
	case refused := <-done:
		if refused != nil {
			t.Fatal(refused)
		}
	case <-ctx.Done():
		t.Fatal("waiting for startup ErrorResponse:", ctx.Err())
	}
	return err
}

// testPostgresCodes checks each operation's SQLSTATE or passed-code rows.
func testPostgresCodes(t *testing.T) {
	for _, row := range []struct {
		code            string
		open, tx, claim fault.Class
	}{
		{"08006", fault.Transient, fault.Transient, fault.Transient},
		{"53300", fault.Transient, fault.Transient, fault.Transient},
		{"53100", fault.Permanent, fault.Transient, fault.Transient},
		{"57P01", fault.Transient, fault.Transient, fault.Transient},
		{"57P02", fault.Transient, fault.Transient, fault.Transient},
		{"57P03", fault.Transient, fault.Transient, fault.Transient},
		{"57P04", fault.Permanent, fault.Permanent, fault.Transient},
		{"28P01", fault.Permanent, fault.Permanent, fault.Permanent},
		{"28000", fault.Permanent, fault.Permanent, fault.Permanent},
		{"3D000", fault.Permanent, fault.Permanent, fault.Permanent},
		{"40001", fault.Permanent, fault.Transient, fault.Transient},
		{"40P01", fault.Permanent, fault.Transient, fault.Transient},
		{"55P03", fault.Permanent, fault.Permanent, fault.Transient},
		{"58030", fault.Permanent, fault.Permanent, fault.Transient},
		{"25006", fault.Permanent, fault.Permanent, fault.Transient},
		{"42703", fault.Permanent, fault.Permanent, fault.Transient},
		{"42P01", fault.Permanent, fault.Permanent, fault.Transient},
		{"23503", fault.Permanent, fault.Permanent, fault.Permanent},
		{"23505", fault.Permanent, fault.Permanent, fault.Permanent},
		{"23514", fault.Permanent, fault.Permanent, fault.Permanent},
	} {
		t.Run(row.code, func(t *testing.T) {
			err := &pgconn.PgError{Code: row.code, Severity: "ERROR"}
			checkPostgres(t, fault.StoreOpen, err, row.open, row.code)
			checkPostgres(t, fault.Transact, err, row.tx, row.code)
			checkPostgres(t, fault.ClaimWrite, err, row.claim, row.code)
		})
	}
	for _, code := range []string{"57P03", "28P01"} {
		err := startupRefusal(t, code)
		checkSQLState(t, err, code, "")
		checkPostgres(t, fault.ClaimWrite, err, fault.Transient, code)
		checkFault(t, fault.PostgresCode(fault.ClaimWrite, "row_rule", err),
			fault.PostgresBoundary, fault.ClaimWrite, fault.Transient, code, err)
	}
	checkPostgres(t, fault.ClaimWrite, &pgconn.PgError{Code: "4"}, fault.Transient, fault.UnknownCode)
	checkPostgres(t, fault.ClaimWrite, context.DeadlineExceeded, fault.Transient, "deadline_exceeded")
	refusal := errors.Join(context.DeadlineExceeded, &pgconn.PgError{Code: "23514"})
	checkPostgres(t, fault.ClaimWrite, refusal, fault.Permanent, "23514")
	serialization := &pgconn.PgError{Code: "40001"}
	checkFault(t, fault.PostgresCode(fault.Transact, fault.NestedAcquire, serialization),
		fault.PostgresBoundary, fault.Transact, fault.Transient, "40001", serialization)
	for _, rule := range []string{"int4-fit", "bigint-fit", "other-delivery"} {
		err := errors.New("the claim writer refused its row")
		checkFault(t, fault.PostgresCode(fault.ClaimWrite, rule, err), fault.PostgresBoundary, fault.ClaimWrite, fault.CallerFault, rule, err)
	}
	checkFault(t, fault.PostgresCode(fault.ClaimWrite, fault.WritesWait, io.EOF), fault.PostgresBoundary, fault.ClaimWrite, fault.Transient, fault.WritesWait, io.EOF)
	checkPostgres(t, fault.SchemaProbe, &pgconn.PgError{Code: "42703"}, fault.Transient, fault.UnknownCode)

	noState := &pgconn.PgError{}
	checkPostgres(t, fault.StoreOpen, noState, fault.Permanent, "server_refused")
	checkPostgres(t, fault.Transact, noState, fault.Permanent, "server_error")
}

// testPostgresOpenTransport covers non-SQL store-open failures, including
// both orders of mixed TLS and network refusal. The local refused connection
// is from pgx, not a constructed ConnectError.
func testPostgresOpenTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// Port zero cannot have a listener. pgx's DSN parser rejects it, so set
	// the port on the parsed configuration and let pgx try the real dial.
	cfg, err := pgconn.ParseConfig("postgres://test@127.0.0.1:5432/test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port = 0
	conn, refused := pgconn.ConnectConfig(ctx, cfg)
	if refused == nil {
		_ = conn.Close(ctx)
		t.Fatal("pgx connected to port zero")
	}
	var dial *net.OpError
	if !errors.As(refused, &dial) || !errors.Is(refused, syscall.ECONNREFUSED) {
		t.Fatalf("want connection refused, got %v", refused)
	}
	checkPostgres(t, fault.StoreOpen, refused, fault.Transient, "network")
	checkPostgres(t, fault.ClaimWrite, refused, fault.Transient, "connect_error")

	_, parseErr := pgconn.ParseConfig("postgres://test@127.0.0.1/test?sslmode=bogus")
	remote := &net.OpError{Op: "remote error", Err: tls.AlertError(116)}
	network := &net.OpError{Op: "dial", Err: syscall.ECONNRESET}
	for _, row := range []struct {
		name  string
		err   error
		class fault.Class
		code  string
	}{
		{"reset", network, fault.Transient, "network"},
		{"closed after startup", io.ErrUnexpectedEOF, fault.Transient, "eof"},
		{"EOF", io.EOF, fault.Transient, "eof"},
		{"silent to deadline", context.DeadlineExceeded, fault.Transient, "deadline_exceeded"},
		{"unresolvable host", &net.DNSError{IsNotFound: true}, fault.Transient, "dns"},
		{"parse", parseErr, fault.Permanent, "parse_config"},
		{"verify-full before refused dial", errors.Join(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, network), fault.Permanent, "tls_refused"},
		{"untrusted authority", x509.UnknownAuthorityError{}, fault.Permanent, "tls_refused"},
		{"wrong host", x509.HostnameError{Certificate: &x509.Certificate{}}, fault.Permanent, "tls_refused"},
		{"invalid certificate", x509.CertificateInvalidError{}, fault.Permanent, "tls_refused"},
		{"TLS record header", tls.RecordHeaderError{}, fault.Permanent, "tls_refused"},
		{"certificate required", remote, fault.Permanent, "tls_refused"},
		{"TLS 1.1", &net.OpError{Op: "remote error", Err: errors.New("protocol version")}, fault.Permanent, "tls_refused"},
		{"invalid handshake", &net.OpError{Op: "local error", Err: errors.New("unexpected message")}, fault.Permanent, "tls_refused"},
		{"certificate required after refused dial", errors.Join(network, remote), fault.Permanent, "tls_refused"},
		{"QUIC alert", tls.AlertError(40), fault.Permanent, "tls_refused"},
		{"server answer before TLS and network", errors.Join(network, remote, &pgconn.PgError{Code: "53300"}), fault.Transient, "53300"},
		{"caller stopped", context.Canceled, fault.Permanent, "canceled"},
		{"unrecognized open failure", errors.New("no recognized cause"), fault.Permanent, "open_refused"},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkPostgres(t, fault.StoreOpen, fmt.Errorf("opening: %w", row.err), row.class, row.code)
		})
	}
}

// unsentError implements pgconn's safe-to-retry evidence without a server reply.
type unsentError struct{}

func (unsentError) Error() string     { return "nothing reached the server" }
func (unsentError) SafeToRetry() bool { return true }

// testPostgresCommitReply holds the transaction policy's distinction between
// an answered but retryable 40001, a safe unsent write, and a lost reply.
func testPostgresCommitReply(t *testing.T) {
	for _, row := range []struct {
		name  string
		err   error
		reply fault.CommitReply
		class fault.Class
		code  string
	}{
		{"ROLLBACK", pgx.ErrTxCommitRollback, fault.CommitAnswered, fault.Permanent, "commit_rollback"},
		{"ERROR", &pgconn.PgError{Severity: "ERROR", Code: "23505"}, fault.CommitAnswered, fault.Permanent, "23505"},
		{"wrapped ERROR", fmt.Errorf("commit: %w", &pgconn.PgError{Severity: "ERROR"}), fault.CommitAnswered, fault.Permanent, "ERROR"},
		{"localized ERROR", &pgconn.PgError{Severity: "FEHLER", SeverityUnlocalized: "ERROR"}, fault.CommitAnswered, fault.Permanent, "ERROR"},
		{"serialization failure", &pgconn.PgError{Severity: "ERROR", Code: "40001"}, fault.CommitAnswered, fault.Transient, "40001"},
		{"FATAL", &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "FATAL", Code: "57P01"}, fault.CommitAmbiguous, fault.Transient, "57P01"},
		{"PANIC without a SQLSTATE", &pgconn.PgError{Severity: "PANIC"}, fault.CommitAmbiguous, fault.Permanent, "PANIC"},
		{"unsent", unsentError{}, fault.CommitUnsent, fault.Transient, "safe_to_retry"},
		{"lost connection", io.ErrUnexpectedEOF, fault.CommitAmbiguous, fault.CallerFault, fault.NotPostgres},
		{"lost to deadline", fmt.Errorf("timeout: %w", context.DeadlineExceeded), fault.CommitAmbiguous, fault.CallerFault, fault.NotPostgres},
		{"write's own error", errors.New("the write refused the input"), fault.CommitAmbiguous, fault.CallerFault, fault.NotPostgres},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := fault.TransactCommitReply(row.err); got != row.reply {
				t.Fatalf("commit reply = %v, want %v", got, row.reply)
			}
			checkPostgres(t, fault.Transact, row.err, row.class, row.code)
		})
	}
	checkFault(t, fault.PostgresCode(fault.Transact, fault.NotCommitted, io.ErrUnexpectedEOF), fault.PostgresBoundary, fault.Transact, fault.Transient, fault.NotCommitted, io.ErrUnexpectedEOF)
	checkFault(t, fault.PostgresCode(fault.Transact, fault.NestedAcquire, io.ErrUnexpectedEOF), fault.PostgresBoundary, fault.Transact, fault.Permanent, fault.NestedAcquire, io.ErrUnexpectedEOF)
}

// testSessionStoreRepair covers the error inputs of the session-store repair
// table. The caller keeps stage, connection state and its retry bound.
func testSessionStoreRepair(t *testing.T) {
	for _, row := range []struct {
		severity, unlocalized, state string
		class                        fault.Class
		code                         string
	}{
		{"ERROR", "", "25006", fault.Permanent, "25006"},
		{"ERROR", "", "42501", fault.Permanent, "42501"},
		{"FATAL", "", "57P01", fault.Permanent, "57P01"},
		{"PANIC", "", "XX000", fault.Permanent, "XX000"},
		{"ERROR", "FATAL", "", fault.Permanent, "FATAL"},
		{"FATAL", "", "42P01", fault.Permanent, "42P01"},
		{"FATAL", "ERROR", "42P01", fault.Gone, "42P01"},
		{"ERROR", "", "42P01", fault.Gone, "42P01"},
		{"ERROR", "", "42704", fault.Transient, "unknown"},
		{"ERROR", "", "0A000", fault.Transient, "unknown"},
		{"ERROR", "", "22021", fault.Transient, "unknown"},
		{"ERROR", "", "23505", fault.Transient, "unknown"},
		{"ERROR", "", "55000", fault.Transient, "unknown"},
		{"ERROR", "", "57014", fault.Transient, "unknown"},
	} {
		err := fmt.Errorf("session work: %w", &pgconn.PgError{Severity: row.severity, SeverityUnlocalized: row.unlocalized, Code: row.state})
		checkPostgres(t, fault.SessionStoreRepair, err, row.class, row.code)
		if got := fault.SessionConnectionUnusable(err); got != (row.class == fault.Permanent) {
			t.Errorf("SessionConnectionUnusable(%v) = %t", err, got)
		}
	}
	// SQLSTATE text is not an outside answer. ompsessions' own step wrappers
	// intentionally preserve the text but do not unwrap to the SQL error.
	for _, err := range []error{errors.New("step failed: SQLSTATE 42P01"), pgx.ErrNoRows, io.ErrUnexpectedEOF, context.Canceled} {
		checkPostgres(t, fault.SessionStoreRepair, err, fault.Transient, fault.UnknownCode)
	}
	for _, row := range []struct {
		err              error
		closed, answered bool
	}{
		{pgx.ErrTxCommitRollback, false, true},
		{&pgconn.PgError{Severity: "ERROR", Code: "P0001"}, false, true},
		{&pgconn.PgError{Severity: "ERROR", Code: "23505"}, false, true},
		{fmt.Errorf("commit: %w", &pgconn.PgError{Severity: "ERROR", Code: "40001"}), false, true},
		{&pgconn.PgError{Severity: "ERROR", Code: "42501"}, true, false},
		{&pgconn.PgError{Severity: "FATAL", Code: "57P01"}, true, false},
		{&pgconn.PgError{Severity: "FATAL", Code: "57P01"}, false, false},
		{&pgconn.PgError{Severity: "PANIC", Code: "XX000"}, false, false},
		{io.ErrUnexpectedEOF, true, false},
	} {
		if got := fault.SessionCommitAnswered(row.err, row.closed); got != row.answered {
			t.Errorf("SessionCommitAnswered(%v, %t) = %t, want %t", row.err, row.closed, got, row.answered)
		}
	}
}

// testTreeLockFallback covers the fallbacks a write that held a scope of the project barrier takes
// (treelock.Next): Transient where the same scope may clear, Permanent where only the exclusive
// barrier serves the write, each named by its code, and no fallback for any other failure.
func testTreeLockFallback(t *testing.T) {
	for _, row := range []struct {
		state string
		class fault.Class
		code  string
	}{
		{"LGT02", fault.Transient, "placement"},
		{"40P01", fault.Transient, "deadlock"},
		{"40001", fault.Transient, "aborted"},
		{"LGT01", fault.Permanent, "fence"},
		{"LGT03", fault.Permanent, "unrecorded"},
		{"25P02", fault.Permanent, "aborted"},
	} {
		checkPostgres(t, fault.TreeLockFallback, fmt.Errorf("apply fact: %w", &pgconn.PgError{Code: row.state}), row.class, row.code)
	}
	for _, err := range []error{&pgconn.PgError{Code: "23505"}, &pgconn.PgError{Code: "57P01"}, errors.New("tree lock: LGT02"), io.ErrUnexpectedEOF} {
		if got := fault.Postgres(fault.TreeLockFallback, err); got != nil {
			t.Errorf("Postgres(TreeLockFallback, %v) = %v, want no fallback", err, got)
		}
	}
}

func TestSessionLogAppendPolicy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		state string
		class fault.Class
		code  string
	}{
		{"P1001", fault.CallerFault, "invalid_write"},
		{"P1002", fault.Permanent, "not_planned"},
		{"P1003", fault.Permanent, "already_started"},
		{"P1004", fault.Permanent, "result_exists"},
		{"P1005", fault.Permanent, "cancelled"},
	} {
		checkPostgres(t, fault.SessionLogAppend, fmt.Errorf("append: %w", &pgconn.PgError{Code: row.state}), row.class, row.code)
	}
	for _, err := range []error{nil, &pgconn.PgError{Code: "23505"}, &pgconn.PgError{Code: "P1006"}, errors.New("append: P1005")} {
		if got := fault.Postgres(fault.SessionLogAppend, err); got != nil {
			t.Errorf("Postgres(SessionLogAppend, %v) = %v, want no classification", err, got)
		}
	}
}

func TestTheServerSQLStateSurvivesWrapping(t *testing.T) {
	t.Parallel()
	server := &pgconn.PgError{Code: "P0001"}
	for _, row := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("commit: %w", server), "P0001"},
		{errors.New("no server error, only text: SQLSTATE P0001"), ""},
	} {
		if got := fault.SQLState(row.err); got != row.want {
			t.Errorf("SQLState(%v) = %q, want %q", row.err, got, row.want)
		}
	}
}
