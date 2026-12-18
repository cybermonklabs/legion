package pg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The session-store retry class runs a try again at once after each *TryAgainError, up to
// SessionStoreTries tries, and then answers ErrTriesSpent wrapping the last try's error; any other
// error ends the loop at once, and DecideSessionStep never tries again once COMMIT was sent. On a
// real server, a try that met a session the server ended reopens it and commits on the new one.
//
// Control: let the loop run a fifth try: the four-failure case runs five and fails.
func TestTheSessionStoreRetryClassRepairsItsConnectionAndRetries(t *testing.T) {
	t.Parallel()
	failure := errors.New("the connection cannot be repaired")
	tries, reopens := 0, 0
	err := UntilCommitted(context.Background(), RetrySessionStore, nil, func(_ context.Context, try int) error {
		tries++
		if try > 1 {
			reopens++
		}
		if try < SessionStoreTries {
			return &TryAgainError{Err: failure}
		}
		return nil
	})
	if err != nil || tries != 4 || reopens != 3 {
		t.Fatalf("a try that passes after three repairs: %v, %d tries, %d reopens; want nil, 4, 3", err, tries, reopens)
	}

	tries = 0
	err = UntilCommitted(context.Background(), RetrySessionStore, nil, func(context.Context, int) error {
		tries++
		return &TryAgainError{Err: fmt.Errorf("try %d: %w", tries, failure)}
	})
	if !errors.Is(err, ErrTriesSpent) || !errors.Is(err, failure) || tries != 4 {
		t.Fatalf("four repairs that each fail: %v, %d tries; want ErrTriesSpent wrapping the last failure after 4", err, tries)
	}

	tries = 0
	err = UntilCommitted(context.Background(), RetrySessionStore, nil, func(context.Context, int) error {
		tries++
		return failure
	})
	if !errors.Is(err, failure) || errors.Is(err, ErrTriesSpent) || tries != 1 {
		t.Fatalf("an error that is no TryAgainError: %v, %d tries; want it returned after 1", err, tries)
	}
	if got := DecideSessionStep(SessionStep{At: SessionCommit, Try: 1, Err: failure, Closed: true}); got != SessionCloseAndReturn {
		t.Fatalf("a connection lost at COMMIT: the verdict is %d, want close and return, and no try again", got)
	}

	pool := classPool(t, 1)
	conn, err := DialSessionStore(context.Background(), pool.Config().ConnConfig, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	ended := conn.PID()
	tries = 0
	err = UntilCommitted(context.Background(), RetrySessionStore, nil, func(ctx context.Context, try int) error {
		tries++
		if try == 1 {
			var terminated bool
			if err := pool.QueryRowText(ctx, "select pg_terminate_backend($1)", ended).Scan(&terminated); err != nil || !terminated {
				t.Fatalf("terminate backend %d = %t, %v", ended, terminated, err)
			}
			tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
			if err == nil {
				_ = tx.Rollback(ctx)
				t.Fatal("a transaction opened on the ended session")
			}
			return &TryAgainError{Err: err}
		}
		if err := conn.Reopen(ctx); err != nil {
			return err
		}
		if conn.PID() == ended {
			t.Fatal("the repaired session runs on the ended backend")
		}
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return err
		}
		var one int
		if err := tx.QueryRow(ctx, "select 1").Scan(&one); err != nil || one != 1 {
			_ = tx.Rollback(ctx)
			t.Fatalf("the new session answered %d, %v; want 1", one, err)
		}
		return tx.Commit(ctx)
	})
	if err != nil || tries != 2 {
		t.Fatalf("a try after the server ended the session: %v, %d tries; want nil after 2", err, tries)
	}
}

// verdictNames is how the state table's test names what the client does next.
var verdictNames = map[SessionVerdict]string{
	SessionGoOn: "go on", SessionReopenConnection: "open a new connection", SessionRefuse: "refuse, closing nothing",
	SessionRollBack: "roll back and return", SessionTryAgain: "close and try again", SessionGiveUp: "close and return the bound",
	SessionCloseAndReturn: "close and return",
}

// ownError is an error of the transaction's own work, which is no fault of the connection.
type ownError struct{}

func (ownError) Error() string { return "the session moved under the writer" }

// The state table of one try of a session-store transaction, one row for each stage of a try and
// what it met, read from DecideSessionStep, the pure function the client asks after each stage: a
// connection its holder closed and a live connection already in a transaction are refused, nothing
// closed; a connection pgx closed is opened again from its configuration, and a refused open ends
// the call; a refused opening, any SQLSTATE, a 25006 or a 42501 of the read-only check or of the
// work, and a connection that ended before COMMIT (no server error on a connection pgx closed, or a
// FATAL or PANIC one) are closed with no ROLLBACK and tried again, and on the fourth try closed and
// returned as the bound; the read-only default, any other SQLSTATE and the work's own error roll
// back and return; a context that ended, and any error once COMMIT was sent, ErrTxCommitRollback
// included, close and return. Each row's comment names the database test of the session store
// (internal/ompsessions) that drives it on a real server, where one does.
func TestEachFailureOfATransactionIsClosedRetriedOrReturned(t *testing.T) {
	t.Parallel()
	server := func(severity, code, message string) *pgconn.PgError {
		return &pgconn.PgError{Severity: severity, SeverityUnlocalized: severity, Code: code, Message: message}
	}
	refusedRole := server("ERROR", "42501", "permission denied for table omp_session_files")
	readOnly := server("ERROR", "25006", "cannot execute INSERT in a read-only transaction")
	ended := server("FATAL", "57P01", "terminating connection due to administrator command")
	panicked := server("PANIC", "XX000", "could not write to file")
	lost := fmt.Errorf("write failed: %w", io.ErrUnexpectedEOF)
	for _, row := range []struct {
		row   int
		what  string
		steps []SessionStep
		want  SessionVerdict
	}{
		// planted_test.go's dead-connection subtest closes by its holder after; the bound test's last call.
		{1, "start: the holder closed the Conn", []SessionStep{
			{At: SessionStart, Try: 1, Held: true, Closed: true},
			{At: SessionStart, Try: 2, Held: true, Closed: true, Ended: context.Canceled},
		}, SessionRefuse},
		// planted_test.go's nested-call subtest.
		{2, "start: a live connection already in a transaction", []SessionStep{
			{At: SessionStart, Try: 1, Busy: true},
			{At: SessionStart, Try: 1, Busy: true, Ended: context.Canceled},
		}, SessionRefuse},
		// planted_test.go's dead-connection subtest; every retry of the bound test.
		{3, "start: pgx closed the connection", []SessionStep{{At: SessionStart, Try: 1, Closed: true}, {At: SessionStart, Try: 4, Closed: true}}, SessionReopenConnection},
		// TestALostConnectionIsTriedAgainBeforeCommitAndNotAfter, its login made NOLOGIN.
		{4, "reopen: the open fails", []SessionStep{
			{At: SessionReopen, Try: 2, Err: server("FATAL", "28000", `role "legion" is not permitted to log in`)},
			{At: SessionReopen, Try: 4, Err: lost},
		}, SessionRefuse},
		// Cloud SQL can refuse an opening under its locked read-only session
		// (cloudsql_session_read_only = locked), and the protocol backend of
		// TestOpeningMetadataRefusalAfterAReplacementSendsNoSQL refuses one with XX000.
		{5, "opening: the server refuses it, any SQLSTATE", []SessionStep{
			{At: SessionOpening, Try: 1, Err: server("ERROR", "42704", `unrecognized configuration parameter "restrict_nonsystem_relation_kind"`)},
			{At: SessionOpening, Try: 2, Err: readOnly},
			{At: SessionOpening, Try: 3, Err: server("ERROR", "0A000", "permission denied to set parameter")},
		}, SessionTryAgain},
		// TestALostConnectionIsTriedAgainBeforeCommitAndNotAfter, ended at the opening.
		{6, "opening: the connection ends before the answer", []SessionStep{
			{At: SessionOpening, Try: 1, Err: lost, Closed: true},
			{At: SessionOpening, Try: 3, Err: ended, Closed: true},
		}, SessionTryAgain},
		// TestAWriteUnderAReadOnlyDefaultRefusesAndKeepsItsConnection.
		{7, "read-only check: reset_val reads on", []SessionStep{{At: SessionCheck, Try: 1, ReadOnlyDefault: true}}, SessionRollBack},
		// TestTheClientClosesEachConnectionItCannotRepairAndTriesATransactionAtMostFourTimes (42501).
		{8, "check or work: 25006 or 42501", []SessionStep{
			{At: SessionWork, Try: 1, Err: refusedRole},
			{At: SessionWork, Try: 3, Err: fmt.Errorf("look up session: %w", readOnly)},
			{At: SessionCheck, Try: 2, Err: readOnly},
			{At: SessionCheck, Try: 1, Err: refusedRole},
		}, SessionTryAgain},
		// TestTheClientClosesEachConnectionItCannotRepairAndTriesATransactionAtMostFourTimes and
		// TestALostConnectionIsTriedAgainBeforeCommitAndNotAfter, ended before a work statement.
		{9, "check or work: the connection ends", []SessionStep{
			{At: SessionWork, Try: 1, Err: lost, Closed: true},
			{At: SessionWork, Try: 2, Err: ended, Closed: true},
			{At: SessionWork, Try: 2, Err: ended},
			{At: SessionWork, Try: 3, Err: panicked},
			{At: SessionCheck, Try: 1, Err: lost, Closed: true},
		}, SessionTryAgain},
		// ompsessions_test.go's TestImportRefusesContentNoTextValueHolds and TestWrittenFindsOnly….
		{10, "work: another SQLSTATE", []SessionStep{
			{At: SessionWork, Try: 1, Err: server("ERROR", "42P01", `relation "public.omp_session_files" does not exist`)},
			{At: SessionWork, Try: 4, Err: server("ERROR", "22021", `invalid byte sequence for encoding "UTF8": 0x00`)},
			{At: SessionWork, Try: 2, Err: server("ERROR", "23505", "duplicate key value violates unique constraint")},
			{At: SessionWork, Try: 1, Err: server("ERROR", "55000", `access to non-system view "omp_session_files" is restricted`)},
			{At: SessionCheck, Try: 1, Err: server("ERROR", "57014", "canceling statement due to statement timeout")},
		}, SessionRollBack},
		// ompsessions_test.go's TestAClaudeSaveRefusesAStaleWriter; Written of a session the table lacks.
		{11, "work: the work's own error", []SessionStep{
			{At: SessionWork, Try: 1, Err: ownError{}},
			{At: SessionWork, Try: 4, Err: pgx.ErrNoRows},
			{At: SessionWork, Try: 1, Err: errors.New("public.omp_session_files is a view, not a table")},
		}, SessionRollBack},
		// TestALostConnectionIsTriedAgainBeforeCommitAndNotAfter, its context cancelled inside a try.
		{12, "any stage: the context ended", []SessionStep{
			{At: SessionStart, Try: 1, Ended: context.Canceled},
			{At: SessionStart, Try: 2, Closed: true, Ended: context.DeadlineExceeded},
			{At: SessionReopen, Try: 2, Err: context.Canceled, Ended: context.Canceled},
			{At: SessionOpening, Try: 1, Err: lost, Closed: true, Ended: context.DeadlineExceeded},
			{At: SessionCheck, Try: 1, Err: context.Canceled, Ended: context.Canceled},
			{At: SessionWork, Try: 4, Err: refusedRole, Ended: context.Canceled},
			{At: SessionWork, Try: 1, Err: ownError{}, Ended: context.Canceled},
			{At: SessionCommit, Try: 1, Err: lost, Closed: true, Ended: context.Canceled},
		}, SessionCloseAndReturn},
		// TestALostConnectionIsTriedAgainBeforeCommitAndNotAfter, ended at COMMIT.
		{13, "commit: the connection ends, or any error after the mark", []SessionStep{
			{At: SessionCommit, Try: 1, Err: lost, Closed: true},
			{At: SessionCommit, Try: 2, Err: ended, Closed: true},
			{At: SessionCommit, Try: 1, Err: refusedRole},
			{At: SessionCommit, Try: 1, Err: server("ERROR", "40001", "could not serialize access")},
		}, SessionCloseAndReturn},
		{14, "commit: ErrTxCommitRollback", []SessionStep{{At: SessionCommit, Try: 1, Err: pgx.ErrTxCommitRollback}}, SessionCloseAndReturn},
		// TestTheClientClosesEachConnectionItCannotRepairAndTriesATransactionAtMostFourTimes, its login without rights.
		{15, "try 4: an unusable connection", []SessionStep{
			{At: SessionOpening, Try: SessionStoreTries, Err: readOnly},
			{At: SessionOpening, Try: SessionStoreTries, Err: lost, Closed: true},
			{At: SessionCheck, Try: SessionStoreTries, Err: readOnly},
			{At: SessionWork, Try: SessionStoreTries, Err: refusedRole},
			{At: SessionWork, Try: SessionStoreTries, Err: ended, Closed: true},
		}, SessionGiveUp},
		// Every passing test.
		{16, "commit: success", []SessionStep{{At: SessionCommit, Try: 1}, {At: SessionCommit, Try: SessionStoreTries}}, SessionGoOn},
	} {
		for i, s := range row.steps {
			if got := DecideSessionStep(s); got != row.want {
				t.Errorf("row %d, %s, case %d (%+v): the client would %s, want %s", row.row, row.what, i+1, s, verdictNames[got], verdictNames[row.want])
			}
		}
	}

	// A start on a live idle connection, and each stage that met no error, go on to the next.
	for _, s := range []SessionStep{{At: SessionStart, Try: 1}, {At: SessionReopen, Try: 2}, {At: SessionOpening, Try: 1}, {At: SessionCheck, Try: 1}, {At: SessionWork, Try: 3}} {
		if got := DecideSessionStep(s); got != SessionGoOn {
			t.Errorf("%+v: the client would %s, want it to go on", s, verdictNames[got])
		}
	}
}
