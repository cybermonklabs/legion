//go:build testhooks

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	process.editOwingSettlement(t, database, artifactID)
	edited := time.Now()

	holder := lockIssue(t, database, key)
	go func() {
		_, _ = process.renameIssue(key, "Renamed")
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	titlePID := waitForRenameBehind(t, database, holder)
	t.Logf("the title change queued behind the issue lock %v after the edit", time.Since(edited))
	timer := testwait.Until(t, "the edit's settlement timer to queue its named settlement behind the issue lock beside the title change (its backend PIDs)", func() ([]uint32, bool) {
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, docs.SettlementApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		if len(pids) == 0 && !settlementOwed(t, database, artifactID) {
			number, _, _ := latestVersion(t, database, artifactID)
			t.Fatalf("the edit's settlement timer fired and its settlement committed before the row took the issue's lock: "+
				"the document owes no settlement %v after the edit, its latest version is %d, and no settlement waits on the lock, "+
				"so the signal would find nothing owed (inFlightSettleDelay %v is shorter than the row's steps from the edit to the lock)",
				time.Since(edited), number, inFlightSettleDelay)
		}
		if len(pids) > 1 {
			t.Fatalf("before SIGTERM, settlement backends %v queue behind the issue lock, want exactly the timer's one settlement", pids)
		}
		return pids, len(pids) == 1
	})
	timerPID := timer[0]
	t.Logf("the edit's settlement queued behind the issue lock %v after the edit", time.Since(edited))

	signalled := process.Terminate(t)
	process.awaitLoggedLine(t, logLine("dispatch: settle documents with requests still in flight"))
	t.Logf("the document service started with the request in flight %v after SIGTERM", time.Since(signalled))
	notTimer := func(pid uint32) bool { return pid != timerPID }
	waiting := testwait.Until(t, "Shutdown's named settlement to queue behind the issue lock on a backend other than the timer's (the settlement backend PIDs)", func() ([]uint32, bool) {
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, docs.SettlementApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		queued := slices.ContainsFunc(pids, notTimer)
		if !queued {
			output := process.Output.String()
			for _, stopped := range []string{"stop document settlement before durable append drain", "document settlement stopped at the shutdown budget"} {
				if strings.Contains(output, stopped) {
					t.Fatalf("Shutdown's drain budget stopped its settlement before it queued behind the issue lock (%q, with settlement backends %v behind the lock)", stopped, pids)
				}
			}
		}
		return pids, queued
	})
	shutdownPID := waiting[slices.IndexFunc(waiting, notTimer)]
	if titlePID == timerPID || titlePID == shutdownPID || timerPID == shutdownPID {
		t.Fatalf("the title change, timer's settlement and Shutdown's settlement must use different backends, got %d, %d and %d", titlePID, timerPID, shutdownPID)
	}
	t.Logf("the title change pid %d", titlePID)
	t.Logf("the timer's settlement pid %d", timerPID)
	t.Logf("Shutdown's settlement pid %d", shutdownPID)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	process.WaitExit(t, "SIGTERM")
	t.Logf("released the issue lock with settlement backends %v waiting; exited %v after SIGTERM", waiting, time.Since(signalled))
	process.checkSettledAtShutdown(t, database, artifactID)
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAStopStoresTheEditsQueuedBehindAHeldOne(t *testing.T) {
	stop := newStopWithQueuedEdits(t)
	stop.start()
	looks := stop.passDocuments(t).Add(stop.plan.probes.pause)
	stop.clock.AwaitArmedAt(t, "the pause after the stop's first look at what is still open", looks)
	stop.storeTheHeldEdit(t)
	stop.clock.Set(looks)
	if awaitArmedUnlessReturned(t, stop.clock, stop.done, "the stop to look again", looks.Add(stop.plan.probes.pause)) {
		t.Fatalf("the stop ended between two appends, with an edit still in the room's queue:\n%s", stop.logged.String())
	}
	stop.storeTheQueuedEdit(t)
	stop.clock.Advance(stop.plan.probes.pause)
	testwait.Receive(t, "the stop to end once the room has stored its queue", stop.done)
	text, err := docs.New(docs.Deps{Store: stop.reader}).Text(context.Background(), stop.artifactID)
	if err != nil || strings.Count(text, "held") != 1 || strings.Count(text, "queued") != 1 {
		t.Fatalf("after the stop the stored document reads %q, %v; want the edit that waited at the lock and the one behind it, once each", text, err)
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAStopPastItsExitDeadlineNamesTheEditsItLeaves(t *testing.T) {
	stop := newStopWithQueuedEdits(t)
	stop.plan.probes.pause = time.Hour
	stop.storeTheHeldEdit(t)
	stop.start()
	stop.heldSince = stop.passDocuments(t)
	stop.clock.AwaitArmedAt(t, "the pause after the stop's first look at what is still open", stop.heldSince.Add(stop.plan.probes.pause))
	stop.requireReport(t, editsNotStored, "")
	stop.clock.Advance(stop.plan.probes.pause)
	stop.requireGivenUp(t, editsNotStored)
	testwait.Receive(t, "the stop to end at its exit deadline", stop.done)
	stop.storeTheQueuedEdit(t)
}

type stopWithQueuedEdits struct {
	*heldStop
	reader     *store.Store
	artifactID string
	gate       pgx.Tx
}

func newStopWithQueuedEdits(t *testing.T) *stopWithQueuedEdits {
	t.Helper()
	database := storetest.Open(t)
	stopping := storetest.SecondProcess(t, database)
	stop := &stopWithQueuedEdits{reader: database, heldStop: newHeldStopOf(t, stopping, docs.New(docs.Deps{
		Store: stopping, Events: events.NewBroker(), Identity: apitest.HeaderIdentity(stopping), Settle: apitest.PastTheRun, TestHooks: true,
	}))}
	stop.plan.background, stop.plan.probes.clock = nil, stop.clock
	stop.artifactID = seedStopDocument(t, stopping, stop.plan.documents)
	browser := apitest.ConnectBrowserPeer(t, stop.plan.documents, stop.artifactID)

	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction that holds doc_updates: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(context.Background(), `lock table doc_updates in share mode`); err != nil {
		t.Fatalf("lock doc_updates: %v", err)
	}
	stop.gate = gate
	browser.AppendParagraph(t, "held")
	storetest.WaitForLockWaiters(t, gate, 1)
	if err := stop.plan.documents.HoldRoomPersistence(stop.artifactID, testwait.UntilGiveUp(t)); err != nil {
		t.Fatal(err)
	}
	browser.AppendParagraph(t, "queued")
	stop.awaitUnstored(t, 2, 1)
	return stop
}

func (s *stopWithQueuedEdits) awaitUnstored(t *testing.T, edits int64, connections int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the room to have %d edits not stored yet and the pool %d connections in use", edits, connections), func() (string, bool) {
		unstored, inUse := s.plan.documents.RoomFigures().DurableAppends, int(s.plan.pool.Use().InUse)
		return fmt.Sprintf("%d edits, %d connections", unstored, inUse), unstored == edits && inUse == connections
	})
}

func (s *stopWithQueuedEdits) passDocuments(t *testing.T) time.Time {
	t.Helper()
	end := stopBegan.Add(documentShutdownTimeout)
	s.clock.AwaitArmedAt(t, "the end of the time the stop gives open documents", end)
	s.clock.Set(end)
	return end
}

func (s *stopWithQueuedEdits) storeTheHeldEdit(t *testing.T) {
	t.Helper()
	if err := s.gate.Rollback(context.Background()); err != nil {
		t.Fatalf("let the lock on doc_updates go: %v", err)
	}
	s.awaitUnstored(t, 1, 0)
}

func (s *stopWithQueuedEdits) storeTheQueuedEdit(t *testing.T) {
	t.Helper()
	if err := s.plan.documents.ReleaseRoomPersistenceHold(s.artifactID); err != nil {
		t.Fatal(err)
	}
	s.awaitUnstored(t, 0, 0)
}

func seedStopDocument(t *testing.T, database *store.Store, documents *docs.Service) string {
	t.Helper()
	apitest.SeedPeople(t, database, "alice")
	apitest.SeedExec(t, database, "the project", `insert into projects (key, name, default_assignee) values ('STOP', 'Stop', 'alice')`)
	apitest.SeedExec(t, database, "the issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('STOP-1', 'STOP', 1, 'A stop with an edit in the queue', '{"kind":"user","id":"alice"}', 'U')`)
	var artifactID string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('STOP-1', 'STOP', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&artifactID); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	backfillJoinedWrite(t, database, documents, func(ctx context.Context, _ pgx.Tx) error {
		_, err := documents.SeedText(ctx, artifactID, "Notes.", model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	return artifactID
}
