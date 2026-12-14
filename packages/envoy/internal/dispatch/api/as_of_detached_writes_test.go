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

// TestACountedAsOfReadReturnsAfterTheWorkItDetaches pins what the as_of harness takes for one
// read. TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen reads each row with asOfRig.read
// and hands markedStatements.take to asOfReadWrites at once, so a write the read leaves to the
// server's detached work, such as the search's record that storeSearchRecord inserts on a
// goroutine of its own once the handler has written its answer, is in that window only if the
// goroutine happened to send it first. A record store that also wrote asks was named by the
// equality test in 7 of its search reads one run and in none the next (INFRA-3786's tester,
// rounds 2 and 3), so the check that an as_of read writes nothing R3 forbids held only by chance.
//
// A counted read must return only once the work it detached has ended, so the statements the
// harness takes for it hold that work's writes. The record's insert is held back here by a share
// lock on search_records, which its row-exclusive lock waits on; the lock is released only once
// the insert is seen waiting and a second more has passed, so a read that returns before its
// detached work ends finds that work still running every time, and a read that waits for it
// returns once the lock is gone.
func TestACountedAsOfReadReturnsAfterTheWorkItDetaches(t *testing.T) {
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
	released := make(chan error, 1)
	go func() {
		waits := testwait.InHelper("TestACountedAsOfReadReturnsAfterTheWorkItDetaches",
			"the search's record insert to wait on the share lock", func() bool {
				var waiting int
				err := rig.database.Pool.QueryRow(context.Background(), `
					select count(*) from pg_locks l join pg_class c on c.oid = l.relation
					where c.relname = 'search_records' and not l.granted`).Scan(&waiting)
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
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	stillRunning := rig.served.detached.WaitContext(ended) != nil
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
