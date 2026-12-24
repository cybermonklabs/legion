package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestACountedAsOfReadReturnsAfterTheWorkItDetaches pins the window the as_of harness takes for
// one read. TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen reads each row with
// asOfRig.read and hands asOfReadWrites the statements markedStatements.take then returns. A write
// the read leaves to the server's detached work, such as the search's record that
// storeSearchRecord inserts on a goroutine of its own once the handler has written its answer, is
// judged with the read only because a counted read returns once the work it detached has ended,
// so the statements the harness takes for it hold that work's writes.
//
// The record's insert is held back here by a share lock on search_records, which its row-exclusive
// lock waits on; the lock is released only once that insert is seen waiting behind the test's
// lock and a second more has passed, so a read that returns before its detached work ends finds
// that work still running every time, and a read that waits for it returns once the lock is gone.
func TestACountedAsOfReadReturnsAfterTheWorkItDetaches(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	caller := rig.callers(t)[1]
	awaitBackgroundWrites(t, rig.served)

	lock, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `lock table search_records in share mode`); err != nil {
		t.Fatalf("lock search_records in share mode: %v", err)
	}
	var holder uint32
	if err := lock.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatalf("read the lock's backend: %v", err)
	}
	released := make(chan error, 1)
	go func() {
		waits := testwait.InHelper("TestACountedAsOfReadReturnsAfterTheWorkItDetaches",
			"the search's record insert to wait on the share lock", func() bool {
				var waiting int
				err := rig.database.Pool.QueryRow(context.Background(), `
					select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
					where not l.granted and l.relation = 'search_records'::regclass
					  and l.database = (select oid from pg_database where datname = current_database())
					  and $1 = any(pg_blocking_pids(l.pid))
					  and lower(a.query) like '%insert into search_records%'`, holder).Scan(&waiting)
				return err == nil && waiting > 0
			})
		// The second is the margin a read that returns before its detached work ends has to be
		// read as one: nothing the read does tells the test it returned while the insert waits,
		// since a read that waits for its detached work does not return before the release.
		testwait.Pause(time.Second)
		released <- waits
		_ = lock.Rollback(context.Background())
	}()

	rig.statements.take()
	answer := rig.read(t, caller, "/api/v1/search?q=detachedwrites", true)
	stillRunning := detachedWorkRuns(rig.served)
	statements := rig.statements.take()
	if err := testwait.Receive(t, "the share lock's release", released); err != nil {
		t.Fatalf("the record's insert never waited on the share lock: %v", err)
	}
	awaitBackgroundWrites(t, rig.served)

	if answer.status != http.StatusOK {
		t.Fatalf("the search answered %d %s, want 200", answer.status, answer.body)
	}
	if stillRunning {
		t.Errorf("the counted read returned with the server's detached work still running: the statements the harness takes for it close before that work writes")
	}
	for _, statement := range statements {
		if strings.Contains(strings.ToLower(statement), "insert into search_records") {
			return
		}
	}
	t.Errorf("the harness took %d statements for the read and no insert into search_records, the search's own record: a write the read leaves to the server's detached work is outside the window asOfReadWrites reads; statements: %q", len(statements), statements)
}
