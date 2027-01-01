//go:build testhooks

package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const inFlightSettleDelay = 400 * time.Millisecond

const outsideTurnMessage = outsideTurnLine

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the test must take the issue's lock before the edit's timer fires, inFlightSettleDelay after the edit, and load could stretch the steps between past that.
func TestSIGTERMWhileARequestHoldsHTTPShutdownStillSettlesTheOwedDocument(t *testing.T) {
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SettleDelay: inFlightSettleDelay,
		Env:         map[string]string{"DISPATCH_TEST_HTTP_DRAIN": quickHTTPDrain.String()},
	})
	process.waitHealthy(t)
	key, artifactID := process.createIssue(t)
	other, _ := process.createIssueIn(t, strings.Split(key, "-")[0], "Other", "alpha\n")
	process.editOwingSettlement(t, database, artifactID)
	edited := time.Now()

	holder := lockIssue(t, database, key)
	otherHolder := lockIssue(t, database, other)
	go func() {
		_, _ = process.renameIssue(other, "Renamed")
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	waitForRenameBehind(t, database, otherHolder)
	settlements := func() []uint32 {
		t.Helper()
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, storetest.ConnOf(holder).Config().RuntimeParams["application_name"], store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		return pids
	}
	testwait.Until(t, "the edit's settlement timer to queue its settlement behind the issue lock (its backend PIDs)", func() ([]uint32, bool) {
		pids := settlements()
		if len(pids) > 1 {
			t.Fatalf("before SIGTERM, settlement backends %v queue behind the issue lock, want one", pids)
		}
		if len(pids) == 0 && !settlementOwed(t, database, artifactID) {
			number, _, _ := latestVersion(t, database, artifactID)
			t.Fatalf("the edit's settlement timer fired and its settlement committed before the row took the issue's lock: "+
				"the document owes no settlement %v after the edit, its latest version is %d, and no settlement waits on the lock, "+
				"so the signal would find nothing owed (inFlightSettleDelay %v is shorter than the row's steps from the edit to the lock)",
				time.Since(edited), number, inFlightSettleDelay)
		}
		return pids, len(pids) == 1
	})
	t.Logf("the edit's settlement queued behind the issue lock %v after the edit", time.Since(edited))

	var before time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatalf("read the time before SIGTERM: %v", err)
	}
	signalled := process.Terminate(t)
	process.awaitLoggedLine(t, logLine("dispatch: settle documents with requests still in flight"))
	t.Logf("the document service started with the request in flight %v after SIGTERM", time.Since(signalled))
	testwait.Until(t, "Shutdown's settlement to queue behind the issue lock in a transaction begun after SIGTERM (the settlement backend PIDs)", func() ([]uint32, bool) {
		pids := settlements()
		var begun bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from pg_stat_activity where pid = any($1::bigint[]) and xact_start > $2)
		`, pids, before).Scan(&begun); err != nil {
			t.Fatalf("read when the settlement began: %v", err)
		}
		if !begun {
			output := process.Output.String()
			for _, stopped := range []string{"stop document settlement before durable append drain", "document settlement stopped at the shutdown budget"} {
				if strings.Contains(output, stopped) {
					t.Fatalf("Shutdown's drain budget stopped its settlement before it queued behind the issue lock (%q, with settlement backends %v behind the lock)", stopped, pids)
				}
			}
		}
		return pids, begun
	})
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	testwait.Eventually(t, "Shutdown's settlement to store what the document owes while the rename's request is still held", func() bool {
		return !settlementOwed(t, database, artifactID)
	})
	if err := otherHolder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the other issue's lock: %v", err)
	}
	process.WaitExit(t, "SIGTERM")
	t.Logf("exited %v after SIGTERM", time.Since(signalled))
	process.checkSettledAtShutdown(t, database, artifactID)
}
