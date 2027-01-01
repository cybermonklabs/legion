//go:build testhooks

package main

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const inFlightSettleDelay = 400 * time.Millisecond

const (
	outsideTurnMessage  = outsideTurnLine
	outsideFenceMessage = outsideFenceLine
)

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
func TestAStopStoresAnEditThatCameBeforeTheOneItBuildsOn(t *testing.T) {
	database := storetest.Open(t)
	stopping := storetest.SecondProcess(t, database)
	var switches safedeletehooks.Switches
	stop := newHeldStopOf(t, stopping, docs.New(docs.Deps{
		Store: stopping, Events: events.NewBroker(), Identity: apitest.HeaderIdentity(stopping), Settle: apitest.PastTheRun,
		TestHooks: true, SafeDeleteHooks: &switches,
	}))
	stop.plan.background, stop.plan.probes.clock = nil, stop.clock
	artifactID := seedStopDocument(t, stopping, stop.plan.documents)
	page := apitest.ConnectBrowserPeer(t, stop.plan.documents, artifactID)
	switches.Set(safedeletehooks.Settings{ParkedAppendPause: artifactID})
	sendSecondEditAlone(t, page, "never sent", "came early")
	if _, err := page.Connection().AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("the room's answer to the sign-in that the page sent behind its edit: %v", err)
	}
	storedEdits := func() (stored int) {
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from doc_updates where artifact_id = $1 and position(convert_to('came early', 'UTF8') in update) > 0`,
			artifactID).Scan(&stored); err != nil {
			t.Fatalf("count the stored rows that hold the early edit: %v", err)
		}
		return stored
	}

	stop.start()
	look := stopBegan.Add(documentShutdownTimeout)
	stop.clock.AwaitArmedAt(t, "the end of the time the stop gives open documents", look)
	stop.clock.Set(look)
	for look = look.Add(stop.plan.probes.pause); look.Before(stop.exitDeadline().Add(-5 * time.Second)); look = look.Add(stop.plan.probes.pause) {
		if awaitArmedUnlessReturned(t, stop.clock, stop.done, "the stop to look again", look) {
			t.Fatalf("the stop ended with %d stored rows that hold the early edit, before its save went on:\n%s", storedEdits(), stop.logged.String())
		}
		stop.clock.Set(look)
	}
	switches.Set(safedeletehooks.Settings{})
	testwait.Until(t, "the stop to store the early edit", func() (int, bool) {
		stored := storedEdits()
		return stored, stored == 1
	})
	for !awaitArmedUnlessReturned(t, stop.clock, stop.done, "the stop to look again or to end", look) {
		stop.clock.Set(look)
		look = look.Add(stop.plan.probes.pause)
	}
	if !look.Before(stop.exitDeadline()) {
		t.Fatalf("the stop ended only at its exit deadline, with the early edit stored:\n%s", stop.logged.String())
	}
}

func sendSecondEditAlone(t *testing.T, page *apitest.SyncedPeer, first, second string) {
	t.Helper()
	fragment := page.Doc.GetXmlFragment("prosemirror")
	edit := func(text string) []byte {
		var failed error
		update := docspeer.Transact(page.Doc, func(txn *crdt.Transaction) {
			failed = apitest.TreeChange(apitest.ParagraphAppended(t, text))(txn, fragment)
		})
		if failed != nil || update == nil {
			t.Fatalf("write %q in the page: %d bytes, %v", text, len(update), failed)
		}
		return update
	}
	edit(first)
	if err := page.Connection().Write(ygsync.EncodeUpdate(edit(second))); err != nil {
		t.Fatalf("send %q without the edit before it: %v", second, err)
	}
}

func seedStopDocument(t *testing.T, database *store.Store, documents *docs.Service) string {
	t.Helper()
	apitest.SeedPeople(t, database, "alice")
	apitest.SeedExec(t, database, "the project", `insert into projects (key, name, default_assignee) values ('STOP', 'Stop', 'alice')`)
	apitest.SeedExec(t, database, "the issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('STOP-1', 'STOP', 1, 'A stop with an edit to store', '{"kind":"user","id":"alice"}', 'U')`)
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
