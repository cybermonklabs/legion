//go:build testhooks

package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func newRepairFixtureOn(t *testing.T, settle time.Duration, tracer pgx.QueryTracer) repairFixture {
	t.Helper()
	return newRepairFixtureWith(t, settle, tracer, "", nil)
}

func repairActor(id string) model.Actor {
	owner, service := "alice", "legion"
	return model.Actor{
		Kind: "session",
		ID:   id,
		Origin: &model.ActorOrigin{
			Host: "devbox", Machine: "machine-1", Cwd: "/work", Tmux: "main", Pane: "%1", SessionTitle: "Closer",
		},
		Owner:   &owner,
		Service: &service,
	}
}

func closeWithoutWithdrawing(t *testing.T, f repairFixture, issue string, actor *model.Actor, closedAt time.Time) {
	t.Helper()
	handled := handledIssueWakes(t, f, issue)
	ctx := poolguard.WithTransactionTracking(context.Background())
	if _, err := f.database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = $2, updated_at = now() where key = $1`, issue, closedAt); err != nil {
		t.Fatalf("close %s: %v", issue, err)
	}
	if actor != nil {
		appendIssueEvent(t, f, issue, "issue.closed", "done", *actor)
	}
	awaitIssueWake(t, f, issue, handled)
}

func reopenWithoutRestoring(t *testing.T, f repairFixture, issue, status string, actor model.Actor) {
	t.Helper()
	handled := handledIssueWakes(t, f, issue)
	ctx := poolguard.WithTransactionTracking(context.Background())
	if _, err := f.database.Pool.Exec(ctx, `update issues set status = $2, closed_at = null, updated_at = now() where key = $1`, issue, status); err != nil {
		t.Fatalf("reopen %s: %v", issue, err)
	}
	appendIssueEvent(t, f, issue, "issue.updated", status, actor)
	awaitIssueWake(t, f, issue, handled)
}

func handledIssueWakes(t *testing.T, f repairFixture, issue string) map[string]int64 {
	t.Helper()
	rows, err := f.database.Pool.Query(poolguard.WithTransactionTracking(context.Background()),
		`select id::text from artifacts where issue_key = $1 and kind = 'doc'`, issue)
	if err != nil {
		t.Fatalf("list the documents of %s: %v", issue, err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the documents of %s: %v", issue, err)
	}
	handled := make(map[string]int64, len(documents))
	for _, document := range documents {
		handled[document] = notifiedIssueCloses(t, f, document)
	}
	return handled
}

func notifiedIssueCloses(t *testing.T, f repairFixture, document string) int64 {
	t.Helper()
	counters, err := f.documents.RoomCounters(document)
	if err != nil {
		t.Fatalf("read the room counters of document %s: %v", document, err)
	}
	return counters.NotifiedIssueCloses
}

func issueWakeHandledSince(t *testing.T, f repairFixture, before map[string]int64) (map[string]int64, bool) {
	t.Helper()
	handled, every := make(map[string]int64, len(before)), true
	for document, count := range before {
		handled[document] = notifiedIssueCloses(t, f, document)
		every = every && handled[document] > count
	}
	return handled, every
}

func awaitIssueWake(t *testing.T, f repairFixture, issue string, before map[string]int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the wake of %s to be handled for each of its documents, past the counts %v (the counts handled)", issue, before), func() (map[string]int64, bool) {
		return issueWakeHandledSince(t, f, before)
	})
}

func closeIssueUnheard(t *testing.T, f repairFixture, issue string) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the close of %s: %v", issue, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `alter table issues disable trigger issues_open_notify`); err != nil {
		t.Fatalf("turn off the issue-open notification: %v", err)
	}
	closed, err := tx.Exec(ctx, `update issues set status = 'done', closed_at = now(), updated_at = now() where key = $1`, issue)
	if err != nil || closed.RowsAffected() != 1 {
		t.Fatalf("close %s: %v (%d rows)", issue, err, closed.RowsAffected())
	}
	if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
		t.Fatalf("run the deferred triggers of the close of %s: %v", issue, err)
	}
	if _, err := tx.Exec(ctx, `alter table issues enable trigger issues_open_notify`); err != nil {
		t.Fatalf("turn on the issue-open notification: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the close of %s: %v", issue, err)
	}
}

func TestTheIssueWakeWaitNeedsEachWakeHandledAndNoRoomGone(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	issue := createInteractionIssue(t, f.handler, "TEST", "Closed before its room loads", closeDecision)
	document := issue.PrimaryArtifactID
	if err := f.documents.Evict(context.Background(), document); err != nil {
		t.Fatalf("evict the spec: %v", err)
	}
	closeIssueUnheard(t, f, issue.Key)
	if !documentOwesSettlement(t, f.database, document) {
		t.Fatal("the spec owes no settlement after the close, so settling the issue's documents loads no room")
	}
	if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	if rooms := f.documents.ResidentRooms(); !slices.Contains(rooms, document) {
		t.Fatalf("the settlement of the closed issue left the rooms %v, want the spec's %s among them", rooms, document)
	}
	for _, wake := range []string{"first", "repeated"} {
		before := handledIssueWakes(t, f, issue.Key)
		if handled, every := issueWakeHandledSince(t, f, before); every {
			t.Fatalf("the wait for the %s wake ends before it is sent: counts %v past %v", wake, handled, before)
		}
		notifyChannel(t, f.database, "dispatch_issue_open_changed", issue.Key)
		awaitIssueWake(t, f, issue.Key, before)
		if rooms := f.documents.ResidentRooms(); !slices.Contains(rooms, document) {
			t.Fatalf("the %s wake left the rooms %v, want the spec's %s among them", wake, rooms, document)
		}
	}
}

func appendIssueEvent(t *testing.T, f repairFixture, issue, eventType, status string, actor model.Actor) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the %s event: %v", eventType, err)
	}
	defer tx.Rollback(ctx)
	if _, err := f.deps.Events.Append(ctx, tx, issueOwner(issue).event(eventType, actor, map[string]any{"key": issue, "status": status})); err != nil {
		t.Fatalf("append the %s event of %s: %v", eventType, issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s event of %s: %v", eventType, issue, err)
	}
}

func issueAskRepairLeases(t *testing.T, database *store.Store) duty.Leases {
	t.Helper()
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("issue ask repair")
	if err != nil {
		t.Fatal(err)
	}
	return leases
}
func TestTheIssueAskRepairRunsItsFirstLeasedPassWhenItsLoopStarts(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := createInteractionIssue(t, f.handler, "TEST", "Closed by an older release", "Context")
	ask := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	closer := repairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	leases := issueAskRepairLeases(t, f.database)
	hold, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(ctx, `select id from asks where id = $1 for no key update`, ask); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunIssueAskRepair(ctx, f.deps, leases, time.Minute, 0)
	}()
	testwait.Eventually(t, "the first pass to take the issue ask repair lease", func() bool {
		held, err := duty.LeaseHeld(ctx, f.database.Pool, IssueAskRepairLease)
		if err != nil {
			t.Fatal(err)
		}
		return held
	})
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the first leased pass to withdraw the ask", func() bool {
		return readBlockAsk(t, f.handler, ask).State == "resolved"
	})
	requireWithdrawn(t, f.handler, issue.Key, ask, closer)
	cancel()
	testwait.Receive(t, "the issue ask repair loop to stop", stopped)
}

func TestTheIssueAskRepairLoopReturnsOnceItsHeldTreeStoreEnded(t *testing.T) {
	t.Parallel()
	const repairing = "issue-ask-repair-loop"
	f := newRepairFixture(t)
	issue := createInteractionIssue(t, f.handler, "TEST", "Closed by an older release", "Context")
	ask := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	closer := repairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	deps := f.deps
	deps.Store = storetest.Reopened(t, f.database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = repairing
	})
	leases := issueAskRepairLeases(t, f.database)
	holder := lockedTable(t, f.database, "text_trees")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunIssueAskRepair(ctx, deps, leases, time.Minute, 0)
	}()
	testwait.Until(t, "the first pass to commit the ask's withdrawal (the ask's resolved rows)", func() (int64, bool) {
		resolved := countRows(t, f.database, `select count(*) from asks where id = $1 and state = 'resolved'`, ask)
		return resolved, resolved == 1
	})
	testwait.Until(t, "the repair's tree store to queue behind the test's lock of text_trees (the repair's backends queued)", func() (int, bool) {
		queued, err := storetest.LockWaitersFrom(t.Context(), holder, repairing)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued > 0
	})
	cancel()
	testwait.Quiet(t, "the issue ask repair loop's return", stopped, heldTreeStoreQuiet,
		"the loop's context has ended after its pass committed the withdrawal, its tree store waits on the test's lock of text_trees, and no state shows a return that the store's end did not precede")
	releaseLock(t, holder)
	testwait.Receive(t, "the issue ask repair loop to return once its tree store ended", stopped)
	reason := "Withdrawn by the close of " + issue.Key + "."
	if _, held := tableTreeIn(t, f.database, pmdoc.DisplayLatest, reason); !held {
		t.Fatalf("the loop returned with no display tree of the withdrawal's reason %q stored, want its tree store ended before it returned", reason)
	}
}

func TestRepairWithdrawsTheOpenAsksOfAnIssueClosedWithoutWithdrawing(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := createInteractionIssue(t, f.handler, "TEST", "Closed by an older release", closeDecision)
	awaitIndexedAskBlock(t, f.handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	blockAsk := requireBlockAsk(t, f.handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	plainAsk := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	approvalAsk := requestApproval(t, f.handler, issue.PrimaryArtifactID).ID
	asks := []string{plainAsk, blockAsk, approvalAsk}
	awaitSettled(t, f.database, issue.PrimaryArtifactID)

	earlier := model.Actor{Kind: "user", ID: "bob"}
	closeWithoutWithdrawing(t, f, issue.Key, &earlier, time.Now().Add(-2*time.Hour))
	reopenWithoutRestoring(t, f, issue.Key, "todo", earlier)
	closer := repairActor("session-latest-closer")
	closedAt := time.Now().Add(-time.Hour).UTC()
	closeWithoutWithdrawing(t, f, issue.Key, &closer, closedAt)
	for _, ask := range asks {
		if got := readBlockAsk(t, f.handler, ask); got.State != "open" {
			t.Fatalf("seeded ask %s = %s, want open on the closed issue", ask, got.State)
		}
	}
	requireLiveText(t, f.handler, issue.PrimaryArtifactID, `#close-decision state="open"`)

	started := time.Now()
	repair := repairNow(t, f)
	finished := time.Now()
	if repair.Withdrawn != len(asks) || repair.Restored != 0 {
		t.Fatalf("repair = %+v, want %d withdrawn and none restored", repair, len(asks))
	}
	for _, ask := range asks {
		requireWithdrawn(t, f.handler, issue.Key, ask, closer)
		at := readBlockAsk(t, f.handler, ask).Resolution.At
		if at.Before(started.Add(-time.Second)) || at.After(finished.Add(time.Second)) || !at.After(closedAt) {
			t.Fatalf("ask %s withdrawn at %s, want when the repair ran (%s - %s), not at the close %s", ask, at, started, finished, closedAt)
		}
		if count := askEventCount(t, f.database, ask, "ask.resolved"); count != 1 {
			t.Fatalf("ask %s has %d ask.resolved events, want 1", ask, count)
		}
		if actor := latestAskEventActor(t, f.database, ask, "ask.resolved"); !reflect.DeepEqual(actor, closer) {
			t.Fatalf("ask %s withdrawal event by %#v, want the closer %#v", ask, actor, closer)
		}
	}
	if detail := readIssueDetail(t, f.handler, issue.Key); len(detail.OpenAsks) != 0 {
		t.Fatalf("open asks after the repair = %d, want none", len(detail.OpenAsks))
	}
	if approval := readApproval(t, f.handler, issue.PrimaryArtifactID).Approval; approval != nil && approval.State == "awaiting" {
		t.Fatalf("the spec's approval = %#v, want no request awaiting", approval)
	}
	requireLiveText(t, f.handler, issue.PrimaryArtifactID, `#close-decision state="resolved"`)

	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	rows := askRowTexts(t, f.database, asks...)
	events := eventCount(t, f.database, issue.Key)
	live, _ := documentTexts(t, f.handler, issue.PrimaryArtifactID)
	if again := repairNow(t, f); again.Changed() {
		t.Fatalf("second repair = %+v, want nothing changed", again)
	}
	if got := eventCount(t, f.database, issue.Key); got != events {
		t.Fatalf("the second repair appended %d events", got-events)
	}
	if got := askRowTexts(t, f.database, asks...); !reflect.DeepEqual(got, rows) {
		t.Fatalf("the second repair changed the asks:\n%v\nwant\n%v", got, rows)
	}
	if got, _ := documentTexts(t, f.handler, issue.PrimaryArtifactID); got != live {
		t.Fatalf("the second repair changed the document:\n%s\nwant\n%s", got, live)
	}

	reopened := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if got, want := openAskIDs(readIssueDetail(t, f.handler, issue.Key)), sorted(asks); !reflect.DeepEqual(got, want) {
		t.Fatalf("open asks after the reopen = %v, want the repaired %v", got, want)
	}
	for _, ask := range asks {
		if actor := latestAskEventActor(t, f.database, ask, "ask.opened"); actor.Kind != "user" || actor.ID != "alice" {
			t.Fatalf("restoration of %s credited to %#v, want the reopener", ask, actor)
		}
	}
	requireLiveText(t, f.handler, issue.PrimaryArtifactID, `#close-decision state="open"`)
}

func TestTwoRepairsAtOnceWithdrawEachAskOnce(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := createInteractionIssue(t, f.handler, "TEST", "Repaired twice at once", closeDecision)
	awaitIndexedAskBlock(t, f.handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		requireBlockAsk(t, f.handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		createSessionAsk(t, f.handler, issue.Key, "Which region?"),
		createSessionAsk(t, f.handler, issue.Key, "Which owner?"),
	}
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	closer := repairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))

	start := make(chan struct{})
	var wait sync.WaitGroup
	repairs := make([]IssueAskRepair, 2)
	failures := make([]error, 2)
	for index := range repairs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			repairs[index], failures[index] = RepairIssueAsks(context.Background(), f.deps, nil)
		}()
	}
	close(start)
	wait.Wait()
	for index, err := range failures {
		if err != nil {
			t.Fatalf("repair %d: %v", index, err)
		}
	}
	if withdrawn := repairs[0].Withdrawn + repairs[1].Withdrawn; withdrawn != len(asks) {
		t.Fatalf("repairs = %+v, want %d withdrawn between them", repairs, len(asks))
	}
	for _, ask := range asks {
		requireWithdrawn(t, f.handler, issue.Key, ask, closer)
		if count := askEventCount(t, f.database, ask, "ask.resolved"); count != 1 {
			t.Fatalf("ask %s has %d ask.resolved events, want 1", ask, count)
		}
	}
}

func TestRepairSkipsAClosedIssueWithNoClosingEvent(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	logs, logger := serverLog()
	f.deps.Logger = logger
	issue := createInteractionIssue(t, f.handler, "TEST", "Closed with no event", "Context\n")
	ask := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	closeWithoutWithdrawing(t, f, issue.Key, nil, time.Now().Add(-time.Hour))
	rows := askRowTexts(t, f.database, ask)
	events := eventCount(t, f.database, issue.Key)

	if repair := repairNow(t, f); repair.Changed() {
		t.Fatalf("repair = %+v, want nothing changed", repair)
	}
	if got := askRowTexts(t, f.database, ask); !reflect.DeepEqual(got, rows) {
		t.Fatalf("the repair changed the ask:\n%v\nwant\n%v", got, rows)
	}
	if got := eventCount(t, f.database, issue.Key); got != events {
		t.Fatalf("the repair appended %d events", got-events)
	}
	if logged := logs.String(); !strings.Contains(logged, "no issue.closed event") || !strings.Contains(logged, "issue="+issue.Key) {
		t.Fatalf("the repair logged:\n%s\nwant the skipped issue %s", logged, issue.Key)
	}
}

func TestARepairThatChangesNothingAppendsNoUpdateAndMarksNoDocument(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	registerTwoBuilds(t, f.database)
	closed := createInteractionIssue(t, f.handler, "TEST", "Closed by this release", closeDecision)
	older := createInteractionIssue(t, f.handler, "OTHER", "Closed by an older release", "Context\n")
	if response := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+closed.Key, map[string]string{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed.Key, response.Code, response.Body.String())
	}
	requireLiveText(t, f.handler, closed.PrimaryArtifactID, `#close-decision state="resolved"`)
	plainAsk := createSessionAsk(t, f.handler, older.Key, "Which region?")
	peer := connectBrowserPeer(t, f.documents, older.PrimaryArtifactID)
	stored := storedUpdateCount(t, f.database, older.PrimaryArtifactID)
	peer.appendParagraph(t, `:::ask{#browser-decision urgency="low" multiple="false"}`+"\nWritten in a browser?\n:::\n")
	peer.barrier(t)
	awaitLiveText(t, f.handler, older.PrimaryArtifactID, "#browser-decision")
	awaitStoredUpdates(t, f.database, older.PrimaryArtifactID, stored+1)
	if id := findBlockAsk(t, f.handler, older.Key, older.PrimaryArtifactID, "browser-decision"); id != "" {
		t.Fatalf("the browser's block is ask %s, want it unindexed", id)
	}
	closer := repairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, older.Key, &closer, time.Now().Add(-time.Hour))
	peer.awaitLetGo(t)

	if first := repairNow(t, f); first.Withdrawn != 1 || first.Swept != 1 || first.Restored != 0 {
		t.Fatalf("first repair = %+v, want the plain ask withdrawn and the unindexed block swept", first)
	}
	requireWithdrawn(t, f.handler, older.Key, plainAsk, closer)
	requireLiveText(t, f.handler, older.PrimaryArtifactID, `#browser-decision state="resolved"`)
	documents := []string{closed.PrimaryArtifactID, older.PrimaryArtifactID}
	for _, document := range documents {
		awaitOwedSettlement(t, f.database, document)
	}

	bound := time.Now().Add(-IssueAskRepairInterval)
	for _, pass := range []struct {
		name        string
		markedSince *time.Time
	}{
		{name: "a second full pass", markedSince: nil},
		{name: "an interval pass bounded one interval back", markedSince: &bound},
	} {
		writes := documentWrites(t, f.database, documents...)
		events := eventCount(t, f.database, closed.Key) + eventCount(t, f.database, older.Key)
		repair, err := RepairIssueAsks(context.Background(), f.deps, pass.markedSince)
		if err != nil {
			t.Fatalf("%s: %v", pass.name, err)
		}
		if repair != (IssueAskRepair{}) {
			t.Fatalf("%s = %+v, want nothing changed", pass.name, repair)
		}
		if got := documentWrites(t, f.database, documents...); !reflect.DeepEqual(got, writes) {
			t.Fatalf("%s wrote the documents:\n%v\nwant\n%v", pass.name, got, writes)
		}
		if got := eventCount(t, f.database, closed.Key) + eventCount(t, f.database, older.Key); got != events {
			t.Fatalf("%s appended %d events", pass.name, got-events)
		}
	}
}

func unreadableRepairFixture(t *testing.T, address string) (repairFixture, string, string) {
	t.Helper()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	registerTwoBuilds(t, f.database)
	issue := createInteractionIssue(t, f.handler, "PRIV", "Repair an unreadable document", "Before.\n")
	askID := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	corruptDocument(t, f.database, f.deps, issue.PrimaryArtifactID, func(ctx context.Context, database *store.Store, artifactID string) error {
		return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			callout := crdt.NewYXmlElement("callout")
			fragment.InsertElement(transaction, len(fragment.Children()), callout)
			callout.SetAttributeValue(transaction, pmdoc.BlockIDAttr, "repair-private-value")
			callout.SetAttributeValue(transaction, "kind", address)
			callout.InsertElement(transaction, 0, crdt.NewYXmlElement("paragraph"))
			return nil
		})
	})
	closer := model.Actor{Kind: "user", ID: "alice"}
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	return f, issue.Key, askID
}

type expireRepairOnFailure struct {
	*logtest.Recorder
	clock *clocktest.Fake
	issue string
}

func (h *expireRepairOnFailure) Handle(ctx context.Context, record slog.Record) error {
	if err := h.Recorder.Handle(ctx, record); err != nil {
		return err
	}
	if record.Message == "dispatch: repair the asks of an issue" {
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key == "issue" && attribute.Value.String() == h.issue {
				h.clock.Advance(issueAskRepairTimeout)
			}
			return true
		})
	}
	return nil
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestAnAskRepairDeadlineKeepsItsRefusalAndDeadlineInTheLog(t *testing.T) {
	const address = "person-7@example.com"
	f, unreadable, _ := unreadableRepairFixture(t, address)
	next := createInteractionIssue(t, f.handler, "ZZZZ", "Not reached before the deadline", "Before.\n")
	nextAsk := createSessionAsk(t, f.handler, next.Key, "Should this remain open?")
	closer := model.Actor{Kind: "user", ID: "alice"}
	closeWithoutWithdrawing(t, f, next.Key, &closer, time.Now().Add(-time.Hour))
	fake := clocktest.New(time.Now())
	recorded := &logtest.Recorder{}
	logtest.SetDefault(t, &expireRepairOnFailure{Recorder: recorded, clock: fake, issue: unreadable})
	deps := f.deps
	deps.Clock = fake
	served := &server{deps: deps}
	since, retry := served.repairIssueAsksOnTick(context.Background(), nil, nil)
	if since == nil || !slices.Equal(retry, []string{unreadable, next.Key}) {
		t.Fatalf("the expired pass returned since=%v retry=%v, want the refused and unvisited issues", since, retry)
	}
	var joined slog.Value
	count := 0
	for _, record := range recorded.Records() {
		if strings.Contains(record.Message, address) {
			t.Errorf("repair message contains document text: %q", record.Message)
		}
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("repair field %s contains document text: %s", attribute.Key, attribute.Value)
			}
			if record.Message == "dispatch: repair the asks of closed and reopened issues" && attribute.Key == "error" {
				joined = attribute.Value
				count++
			}
			return true
		})
	}
	if count != 1 {
		t.Fatalf("logged %d joined repair errors, want one", count)
	}
	fields := map[string]string{}
	if joined.Kind() == slog.KindGroup {
		for _, attribute := range joined.Group() {
			fields[attribute.Key] = attribute.Value.String()
		}
	} else {
		fields["refusal"] = joined.String()
	}
	if got := fields["refusal"]; got != pmdoc.ErrUnknownElement.Error() {
		t.Errorf("joined repair log omits document refusal: %s", joined)
	}
	if !strings.Contains(fields["sentinel"], context.DeadlineExceeded.Error()) {
		t.Errorf("joined repair log omits pass deadline: %s", joined)
	}
	if ask := readBlockAsk(t, f.handler, nextAsk); ask.State != "open" {
		t.Fatalf("the unvisited ask is %s, want open", ask.State)
	}
}

func TestTheBlockIndexAfterTheBootRepairIndexesAClosedIssuesDocument(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	registerTwoBuilds(t, f.database)
	issue := createInteractionIssue(t, f.handler, "TEST", "Closed by an older release", closeDecision)
	awaitIndexedAskBlock(t, f.handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	ask := requireBlockAsk(t, f.handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	closer := repairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	requireLiveText(t, f.handler, issue.PrimaryArtifactID, `#close-decision state="open"`)

	ctx := context.Background()
	if _, err := f.database.Pool.Exec(ctx, `
		delete from block_refs;
		delete from document_block_texts;
		delete from document_indexed_versions;
		delete from document_blocks;
		insert into document_block_versions (artifact_id) select id from artifacts where kind = 'doc'
		on conflict (artifact_id) do update set version = null;
	`); err != nil {
		t.Fatalf("mark every document owed a block index: %v", err)
	}
	latest := latestVersion(t, f.database, issue.PrimaryArtifactID).Number

	markedSince := time.Now().Add(-IssueAskRepairInterval)
	repair, err := RepairIssueAsks(ctx, f.deps, &markedSince)
	if err != nil {
		t.Fatalf("boot repair: %v", err)
	}
	if repair.Withdrawn != 1 {
		t.Fatalf("boot repair = %+v, want the ask block's ask withdrawn", repair)
	}
	requireWithdrawn(t, f.handler, issue.Key, ask, closer)
	requireLiveText(t, f.handler, issue.PrimaryArtifactID, `#close-decision state="resolved"`)

	leases := storetest.Leases(t, f.database.Pool)
	loopCtx, stopLoop := context.WithCancel(ctx)
	wake := make(chan struct{}, 1)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		f.documents.RunBlockIndexReconciliationOnWake(loopCtx, leases, wake)
	}()
	defer func() {
		stopLoop()
		<-loopDone
	}()
	testwait.UntilPolling(t, 20*time.Millisecond, "the block-index loop to index the closed issue's document, with no document owed (its indexed version and the count owed)", func() (string, bool) {
		signal(wake)
		var indexed *int
		var owed int
		if err := f.database.Pool.QueryRow(ctx, `
			select (select version from document_block_versions where artifact_id = $1),
			       (select count(*) from document_block_versions where version is null)
		`, issue.PrimaryArtifactID).Scan(&indexed, &owed); err != nil {
			t.Fatalf("read the block index: %v", err)
		}
		if indexed == nil {
			return fmt.Sprintf("not indexed, %d owed", owed), false
		}
		return fmt.Sprintf("indexed at %d, %d owed", *indexed, owed), owed == 0
	})
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	settled := latest + 1
	if got := latestVersion(t, f.database, issue.PrimaryArtifactID).Number; got != settled {
		t.Fatalf("the document's latest version is %d, want %d, the one the settlement after the repair writes", got, settled)
	}
	requireIndexedAt(t, f.database, issue.PrimaryArtifactID, settled)
	if _, version := documentTexts(t, f.handler, issue.PrimaryArtifactID); !strings.Contains(version, `#close-decision urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("version %d reads:\n%s\nwant the withdrawn decision's block resolved", settled, version)
	}
	requireWithdrawn(t, f.handler, issue.Key, ask, closer)
	if count := askEventCount(t, f.database, ask, "ask.resolved"); count != 1 {
		t.Fatalf("ask %s has %d ask.resolved events after the settlement, want the repair's one", ask, count)
	}

	_, blocks, err := f.documents.TextWithBlocks(ctx, issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("read the document's blocks: %v", err)
	}
	if len(blocks) == 0 {
		t.Fatal("the document has no blocks")
	}
	for _, block := range blocks {
		reference := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(block.ID)
		ref, ok := text.ParseRef(reference, testOrigins)
		if !ok {
			t.Fatalf("%s is no reference", reference)
		}
		node, found, err := refs.Node(ctx, f.database.Pool, model.ServerReader, "block", text.TargetID(ref), true)
		if err != nil || !found || node.BlockID != block.ID {
			t.Fatalf("%s resolves to %#v, found %v (%v), want block %s", reference, node, found, err, block.ID)
		}
	}
}

func documentWrites(t *testing.T, database *store.Store, documents ...string) map[string]string {
	t.Helper()
	writes := make(map[string]string, len(documents))
	for _, document := range documents {
		var updates int
		var marked string
		if err := database.Pool.QueryRow(context.Background(), `
			select
				(select count(*) from doc_updates where artifact_id = $1),
				coalesce((select marked_at::text from doc_settlements_pending where artifact_id = $1), 'none')
		`, document).Scan(&updates, &marked); err != nil {
			t.Fatalf("read the writes of document %s: %v", document, err)
		}
		writes[document] = fmt.Sprintf("updates=%d marked_at=%s", updates, marked)
	}
	return writes
}

func TestRepairRestoresTheWithdrawnAsksOfAnIssueReopenedWithoutRestoring(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := createInteractionIssue(t, f.handler, "TEST", "Reopened by an older release", closeDecision)
	awaitIndexedAskBlock(t, f.handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		requireBlockAsk(t, f.handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		createSessionAsk(t, f.handler, issue.Key, "Which region?"),
	}
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	handled := handledIssueWakes(t, f, issue.Key)
	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	awaitIssueWake(t, f, issue.Key, handled)
	for _, ask := range asks {
		requireWithdrawn(t, f.handler, issue.Key, ask, model.Actor{Kind: "user", ID: "alice", Proven: true})
	}
	if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	reopener := repairActor("session-reopener")
	reopenWithoutRestoring(t, f, issue.Key, "in_progress", reopener)
	appendIssueEvent(t, f, issue.Key, "issue.updated", "in_progress", model.Actor{Kind: "user", ID: "bob"})
	opened := map[string]int{}
	for _, ask := range asks {
		opened[ask] = askEventCount(t, f.database, ask, "ask.opened")
	}

	repair := repairNow(t, f)
	if repair.Restored != len(asks) || repair.Withdrawn != 0 {
		t.Fatalf("repair = %+v, want %d restored and none withdrawn", repair, len(asks))
	}
	for _, ask := range asks {
		if got := readBlockAsk(t, f.handler, ask); got.State != "open" || got.Resolution != nil || got.Answer != nil {
			t.Fatalf("restored ask %s = %s %#v, want open with no record", ask, got.State, got.Resolution)
		}
		if count := askEventCount(t, f.database, ask, "ask.opened"); count != opened[ask]+1 {
			t.Fatalf("ask %s has %d ask.opened events, want %d", ask, count, opened[ask]+1)
		}
		if actor := latestAskEventActor(t, f.database, ask, "ask.opened"); !reflect.DeepEqual(actor, reopener) {
			t.Fatalf("restoration of %s credited to %#v, want the reopener %#v", ask, actor, reopener)
		}
	}
	if got, want := openAskIDs(readIssueDetail(t, f.handler, issue.Key)), sorted(asks); !reflect.DeepEqual(got, want) {
		t.Fatalf("open asks after the repair = %v, want %v", got, want)
	}
	requireLiveText(t, f.handler, issue.PrimaryArtifactID, `#close-decision state="open"`)

	if err := f.documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	events := eventCount(t, f.database, issue.Key)
	if again := repairNow(t, f); again.Changed() {
		t.Fatalf("second repair = %+v, want nothing changed", again)
	}
	if got := eventCount(t, f.database, issue.Key); got != events {
		t.Fatalf("the second repair appended %d events", got-events)
	}
}
