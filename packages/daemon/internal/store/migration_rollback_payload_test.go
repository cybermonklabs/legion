package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Two migrations add issues.stopped_by, the all-tree's (stopSourceVersion) and E6's
// (IssueStoppedByVersion, #13713), and either can run first. A rollback past them lands on a release
// that reads each outbox payload through record.decodeOutboxJSON, which refuses a field it does not
// know on every retry. No release before this one reads foldedClose; a release that holds
// IssueStoppedByVersion reads approvalSeq, and one before both does not. So each way back refuses
// with stopPayloadRefusal while a queued row carries a field the release it goes back to cannot
// read, and takes the outbox's lock first, in tries bounded as the tree fence's are.
const (
	stopSourceVersion     = 20261228153503
	stopPayloadRefusal    = "LGW04"
	stopPayloadLockBudget = 15 * time.Second
	stopPayloadIssue      = "LEGION-903"
	stopPayloadEndRow     = 901
	stopPayloadQueuedRow  = 950
)

// stopPayloadQueue queues outbox row $1 of kind $2 for issue $3 with payload $4.
const stopPayloadQueue = `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
	values ($1, $2, $3, $4::text::jsonb, 0, now(), '')`

// stopPayloadSQLState answers the SQLSTATE of the PostgreSQL error err carries, "" for none.
func stopPayloadSQLState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// stopPayloadStore is a store migrated through every migration, with an issue a stop holds, the claim
// that stop released, and the stop's queued end_session row, which carries release. Dispatch shows
// the issue done and the claim has started again after the stop, so no stop refusal holds: the
// stop's values stay for the columns to keep. stopTargetLive makes the stop live. It answers the
// database's DSN too, for a second writer.
func stopPayloadStore(t *testing.T) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	st.Pool().UseProject(testProject)
	t.Cleanup(st.Close)
	migrateThrough(t, st, taskWorkflowImportsVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-903', 'LEGION-901', 'LEGION', 'Stopped branch', 'testing', 1, 'in_progress', 'A', 7)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	execAll(t, st,
		`update issues set dispatch_status = 'done', stopped_by = 'LEGION-902' where key = 'LEGION-903'`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, start_kind, last_start_row, stopped_start_row)
			values ('legion-LEGION-903-architect', 'LEGION', 'LEGION-901', 'LEGION-903', 'architect', 2, 'older', '', 'queued',
			0, 0, 0, 0, 'retro', 902, 901)`)
	end, err := json.Marshal(record.SuperviseRequest{Op: "end_session", Tree: "LEGION-901", Role: "architect",
		Claim: "legion-LEGION-903-architect", Generation: 2, Release: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, stopPayloadQueue, stopPayloadEndRow, "supervise", stopPayloadIssue, string(end)); err != nil {
		t.Fatalf("queue the stop's end_session row: %v", err)
	}
	return st, dsn
}

// stopPayloadRow is a row this release queues whose payload carries field, as kind and payload: a
// person's handover of a stopped root with its approval (approvalSeq, workflow's gate), or the
// issue_close of a cancelled child from a fold (foldedClose, workflow's leaveCancelledChild).
func stopPayloadRow(t *testing.T, field string) (string, string) {
	t.Helper()
	var payload record.OutboxPayload
	switch field {
	case "approvalSeq":
		write := record.PersonHandoverStatusWrite("todo", "backlog")
		write.ApprovalSeq = 42
		payload = write
	case "foldedClose":
		payload = record.SuperviseRequest{Op: "issue_close", Tree: "LEGION-901", Role: "architect", Claim: "legion-LEGION-903-architect",
			Generation: 2, CutsTurn: true, FoldedClose: true, Reason: "LEGION-903 was cancelled by its managing parent"}
	default:
		t.Fatalf("this release queues no row that carries %q", field)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(payload.OutboxKind()), string(encoded)
}

// stopPayloadWriter is a transaction on a second store of the database that has queued row
// stopPayloadQueuedRow, which carries foldedClose, and holds the outbox's ROW EXCLUSIVE lock until it
// ends, as a daemon left running would. It answers the writer's backend PID too.
func stopPayloadWriter(t *testing.T, dsn string) (pgx.Tx, int32) {
	t.Helper()
	ctx := context.Background()
	other, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the other writer's store: %v", err)
	}
	other.Pool().UseProject(testProject)
	t.Cleanup(other.Close)
	writer, err := other.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the other writer: %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	kind, payload := stopPayloadRow(t, "foldedClose")
	if _, err := writer.Exec(ctx, stopPayloadQueue, stopPayloadQueuedRow, kind, stopPayloadIssue, payload); err != nil {
		t.Fatalf("the other writer's row: %v", err)
	}
	return writer, int32(writer.Conn().PgConn().PID())
}

// stopVersions reads which of the two stop migrations the store records.
func stopVersions(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select 'version ' || version from schema_version where version in ($1, $2) order by version`,
		stopSourceVersion, IssueStoppedByVersion)
}

// stopColumns reads the columns the two stop migrations add, with the values the stop wrote; a
// column gone fails the read.
func stopColumns(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select line from (
		select 'issue ' || key || ' stopped by ' || stopped_by as line from issues where key = $1
		union all
		select 'claim ' || token || ' ' || start_kind || ' fenced at row ' || stopped_start_row from claims where issue = $1) lines
		order by line`, stopPayloadIssue)
}

// stopPayloadShape is what a refused way back leaves as it was: the stop migrations' version rows,
// each queued row with its payload, and the stop columns with their values.
func stopPayloadShape(t *testing.T, st *Store) []string {
	t.Helper()
	return slices.Concat(stopVersions(t, st),
		rowsAsText(t, st, `select 'outbox ' || id || ' ' || kind || ' ' || payload::text from outbox order by id`),
		stopColumns(t, st))
}

// checkStopWayBackRan holds the store after the way back of back ran, first being the stop way back
// the rollback ran before it, 0 for none: back's version row is gone and the other's stays unless
// first took it, the stop columns keep columns, and the stop's end_session row keeps release while
// the other stop migration remains.
func checkStopWayBackRan(t *testing.T, st *Store, columns []string, back, first int) {
	t.Helper()
	var want []string
	if first == 0 {
		want = []string{fmt.Sprintf("version %d", stopSourceVersion+IssueStoppedByVersion-back)}
	}
	if got := stopVersions(t, st); !slices.Equal(got, want) {
		t.Fatalf("after the way back of %d the store records %q; want %q", back, got, want)
	}
	if got := stopColumns(t, st); !slices.Equal(got, columns) {
		t.Fatalf("after the way back of %d the stop columns read %q; want %q kept for the next upgrade", back, got, columns)
	}
	release := rowsAsText(t, st, `select jsonb_exists(payload, 'release')::text from outbox where id = $1`, stopPayloadEndRow)
	if want := []string{strconv.FormatBool(first == 0)}; !slices.Equal(release, want) {
		t.Fatalf("after the way back of %d the stop's end_session row carries release: %q; want %q", back, release, want)
	}
}

// runStopWayBack runs the way back of version on conn as an operator runs it, and ends its
// transaction where it failed.
func runStopWayBack(t *testing.T, conn *wayBackConn, version int) error {
	t.Helper()
	_, err := conn.run(t, wayBackOf(t, version, fmt.Sprintf("stop migration %d", version)), "")
	return err
}

// TestTheAllTreesStopWayBackRefusesARowItsReleaseCannotRead: the all-tree's way back refuses, naming
// the row and changing nothing, while the outbox holds a row whose payload carries a field that the
// release it goes back to refuses, whichever stop way back ran first. It goes back to E6's release
// while IssueStoppedByVersion remains, which reads approvalSeq and not foldedClose, and below both once
// that row is gone. Once this release's outbox has sent the row, the way back runs and keeps the stop
// columns.
func TestTheAllTreesStopWayBackRefusesARowItsReleaseCannotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field string
		first, back int
		refused     bool
	}{
		{"approvalSeq at the all-tree's way back after E6's", "approvalSeq", IssueStoppedByVersion, stopSourceVersion, true},
		{"approvalSeq at the all-tree's way back to E6's release, which reads it", "approvalSeq", 0, stopSourceVersion, false},
		{"foldedClose at the all-tree's way back to E6's release", "foldedClose", 0, stopSourceVersion, true},
		{"foldedClose at the all-tree's way back after E6's", "foldedClose", IssueStoppedByVersion, stopSourceVersion, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkStopPayloadWayBack(t, tc.field, tc.first, tc.back, tc.refused)
		})
	}
}

// TestTheStopMarksWayBackRefusesARowTheAllTreesReleaseCannotRead: E6's way back goes back to the
// all-tree's release that holds stopSourceVersion only, or below both, and neither reads approvalSeq
// or foldedClose, so it refuses either field, whichever stop way back ran first.
func TestTheStopMarksWayBackRefusesARowTheAllTreesReleaseCannotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field string
		first       int
	}{
		{"approvalSeq at E6's way back while the all-tree's version remains", "approvalSeq", 0},
		{"approvalSeq at E6's way back after the all-tree's", "approvalSeq", stopSourceVersion},
		{"foldedClose at E6's way back while the all-tree's version remains", "foldedClose", 0},
		{"foldedClose at E6's way back after the all-tree's", "foldedClose", stopSourceVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkStopPayloadWayBack(t, tc.field, tc.first, IssueStoppedByVersion, true)
		})
	}
}

// checkStopPayloadWayBack queues a row that carries field once the stop way back first ran (0 for
// none), runs the way back of back, and holds that it refuses or runs as refused says. A refused way
// back changes nothing, and runs once this release's outbox has sent the row.
func checkStopPayloadWayBack(t *testing.T, field string, first, back int, refused bool) {
	t.Helper()
	ctx := t.Context()
	st, _ := stopPayloadStore(t)
	conn := openWayBackConn(t, st)
	if first != 0 {
		if err := runStopWayBack(t, conn, first); err != nil {
			t.Fatalf("the way back of %d with no row of this release queued: %v", first, err)
		}
	}
	kind, payload := stopPayloadRow(t, field)
	if _, err := st.Pool().Exec(ctx, stopPayloadQueue, stopPayloadQueuedRow, kind, stopPayloadIssue, payload); err != nil {
		t.Fatalf("queue the row that carries %s: %v", field, err)
	}
	carries := `select jsonb_exists(payload, $2)::text from outbox where id = $1`
	if got := rowsAsText(t, st, carries, stopPayloadQueuedRow, field); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("the queued row carries %s: %q; want true, or the way back reads no such row", field, got)
	}
	before, columns := stopPayloadShape(t, st), stopColumns(t, st)
	err := runStopWayBack(t, conn, back)
	if !refused {
		if err != nil {
			t.Fatalf("the way back of %d beside a row that carries %s, which its release reads: %v; want it run", back, field, err)
		}
		checkStopWayBackRan(t, st, columns, back, first)
		if got := rowsAsText(t, st, carries, stopPayloadQueuedRow, field); !slices.Equal(got, []string{"true"}) {
			t.Fatalf("after the way back of %d the row that carries %s reads %q; want it queued as it was", back, field, got)
		}
		return
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != stopPayloadRefusal || !strings.Contains(pgErr.Message, fmt.Sprintf("row %d,", stopPayloadQueuedRow)) ||
		!strings.Contains(pgErr.Message, field) {
		t.Fatalf("the way back of %d beside a row that carries %s returned %v; want SQLSTATE %s naming row %d and %s",
			back, field, err, stopPayloadRefusal, stopPayloadQueuedRow, field)
	}
	if after := stopPayloadShape(t, st); !slices.Equal(after, before) {
		t.Fatalf("the refused way back of %d changed the store to %q; want %q as it was", back, after, before)
	}
	// This release's outbox deletes a row once it has sent it (record's finishLease).
	if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, stopPayloadQueuedRow); err != nil {
		t.Fatalf("send the row that carries %s: %v", field, err)
	}
	if err := runStopWayBack(t, conn, back); err != nil {
		t.Fatalf("the way back of %d once the row that carried %s was sent: %v; want it run", back, field, err)
	}
	checkStopWayBackRan(t, st, columns, back, first)
}

// TestTheStopWaysBackWaitForAnOutboxWriterAndReadItsRow: a writer left running holds the outbox with
// a row that carries foldedClose not yet committed. Each stop way back waits for it in tries, and once
// the writer commits, reads the row and refuses. Without the lock it would read the outbox before
// the commit and run, and the release before would then refuse that row on every retry.
func TestTheStopWaysBackWaitForAnOutboxWriterAndReadItsRow(t *testing.T) {
	t.Parallel()
	for _, back := range []int{stopSourceVersion, IssueStoppedByVersion} {
		t.Run(strconv.Itoa(back), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st, dsn := stopPayloadStore(t)
			writer, writerPID := stopPayloadWriter(t, dsn)
			conn := openWayBackConn(t, st)
			backPID := int32(conn.conn.PgConn().PID())
			block := wayBackOf(t, back, fmt.Sprintf("stop migration %d", back))
			ended := make(chan error, 1)
			go func() {
				_, err := conn.conn.Exec(ctx, block)
				ended <- err
			}()
			var firstWait time.Time
			testwait.WithinPolling(t, stopPayloadLockBudget, testwait.Poll, "the way back to retry its lock on outbox", func() bool {
				select {
				case err := <-ended:
					t.Fatalf("the way back of %d ended while a writer held outbox with its row not committed: %v; want it to wait for the writer", back, err)
				default:
				}
				var wait time.Time
				err := st.Pool().QueryRow(ctx, `select waitstart from pg_locks where locktype = 'relation' and relation = 'outbox'::regclass
					and pid = $1 and not granted and waitstart is not null and $2::int = any(pg_blocking_pids(pid))`, backPID, writerPID).Scan(&wait)
				if errors.Is(err, pgx.ErrNoRows) {
					return false
				}
				if err != nil {
					t.Fatalf("observe the way back of %d waiting on the writer: %v", back, err)
				}
				if firstWait.IsZero() {
					firstWait = wait
				}
				return !wait.Equal(firstWait)
			})
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("the writer's commit: %v", err)
			}
			err := testwait.Receive(t, "the way back once the writer committed", ended)
			checkStopWayBackRefusedTheWriter(t, st, conn, back, err)
		})
	}
}

// checkStopWayBackRefusedTheWriter holds that the way back of back, which ended with err once the
// writer committed, refused naming the writer's row, and left both stop migrations recorded.
func checkStopWayBackRefusedTheWriter(t *testing.T, st *Store, conn *wayBackConn, back int, err error) {
	t.Helper()
	if err != nil {
		if _, rollback := conn.conn.Exec(t.Context(), "rollback"); rollback != nil {
			t.Fatalf("end the failed way back's transaction: %v", rollback)
		}
	}
	if stopPayloadSQLState(err) != stopPayloadRefusal || !strings.Contains(err.Error(), fmt.Sprintf("row %d,", stopPayloadQueuedRow)) {
		t.Fatalf("the way back of %d once the writer committed its row: %v; want SQLSTATE %s naming row %d",
			back, err, stopPayloadRefusal, stopPayloadQueuedRow)
	}
	want := []string{fmt.Sprintf("version %d", stopSourceVersion), fmt.Sprintf("version %d", IssueStoppedByVersion)}
	if got := stopVersions(t, st); !slices.Equal(got, want) {
		t.Fatalf("after the refused way back of %d the store records %q; want %q", back, got, want)
	}
}

// TestTheStopWaysBackGiveUpOnAnOutboxWriterAfterTheirBudget: beside a writer that never lets the
// outbox go, each stop way back fails with lock_timeout's 55P03 after its 15 s budget and at most
// one more try, changes nothing, and runs once the writer ends.
func TestTheStopWaysBackGiveUpOnAnOutboxWriterAfterTheirBudget(t *testing.T) {
	t.Parallel()
	for _, back := range []int{stopSourceVersion, IssueStoppedByVersion} {
		t.Run(strconv.Itoa(back), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st, dsn := stopPayloadStore(t)
			writer, _ := stopPayloadWriter(t, dsn)
			conn := openWayBackConn(t, st)
			before, columns := stopPayloadShape(t, st), stopColumns(t, st)
			block := wayBackOf(t, back, fmt.Sprintf("stop migration %d", back))
			ended := make(chan error, 1)
			start := time.Now()
			go func() {
				_, err := conn.conn.Exec(ctx, block)
				ended <- err
			}()
			err := testwait.ReceiveWithin(t, stopPayloadLockBudget+5*time.Second, "the way back beside a writer that never lets outbox go",
				"a way back that waits for the outbox's lock with no lock_timeout never gives up", ended)
			elapsed := time.Since(start)
			if err != nil {
				if _, rollback := conn.conn.Exec(ctx, "rollback"); rollback != nil {
					t.Fatalf("end the failed way back's transaction: %v", rollback)
				}
			}
			if stopPayloadSQLState(err) != "55P03" {
				t.Fatalf("the way back of %d beside a writer that never lets outbox go: %v after %s; want lock_timeout's 55P03", back, err, elapsed)
			}
			if elapsed < stopPayloadLockBudget || elapsed > stopPayloadLockBudget+2*time.Second {
				t.Errorf("the way back of %d gave up after %s; want its %s budget and at most one more try's lock wait", back, elapsed, stopPayloadLockBudget)
			}
			if after := stopPayloadShape(t, st); !slices.Equal(after, before) {
				t.Fatalf("the way back of %d that gave up changed the store to %q; want %q as it was", back, after, before)
			}
			if err := writer.Rollback(ctx); err != nil {
				t.Fatalf("end the writer: %v", err)
			}
			if err := runStopWayBack(t, conn, back); err != nil {
				t.Fatalf("the way back of %d once the writer ended: %v; want it run", back, err)
			}
			checkStopWayBackRan(t, st, columns, back, 0)
		})
	}
}
