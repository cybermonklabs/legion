package api

import (
	"context"
	"errors"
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
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// The repair pass (RepairIssueAsks) brings the asks of an issue a release older than the
// withdrawal closed or reopened to what the close or the reopen leaves them: withdrawn by its
// latest closer, restored by its reopener, and, on a closed issue whose document another
// process's room wrote, the close's final sweep.

// RepairIssueAsks runs one pass without taking the lease or retrying issues from an earlier pass.
func RepairIssueAsks(ctx context.Context, deps Deps, markedSince *time.Time) (IssueAskRepair, error) {
	s := &server{deps: deps}
	repair, _, _, err := s.repairIssueAsks(ctx, markedSince, nil)
	return repair, err
}

// repairFixture is a server the repair runs against, with the dependencies it is handed and the
// server register mounted, whose background work a test may run on.
type repairFixture struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	deps      Deps
	served    *server
}

func newRepairFixture(t *testing.T) repairFixture {
	t.Helper()
	return newRepairFixtureSettlingAfter(t, 20*time.Millisecond)
}

// newRepairFixtureSettlingAfter is newRepairFixture with a document service whose settle delay is
// settle.
func newRepairFixtureSettlingAfter(t *testing.T, settle time.Duration) repairFixture {
	t.Helper()
	return newRepairFixtureWith(t, settle, nil, "")
}

// newRepairFixtureFrom is newRepairFixtureSettlingAfter on a server whose setting names specRoots
// as the roots of The Spec (DISPATCH_SPEC_ROOTS), "" for none.
func newRepairFixtureFrom(t *testing.T, settle time.Duration, specRoots string) repairFixture {
	t.Helper()
	return newRepairFixtureWith(t, settle, nil, specRoots)
}

// repairRoomsNeverIdleOut is the repair fixture's room idle timeout (docs.Deps.RoomIdleTimeout):
// ygo's idle sweeper, comparing a room's idle time with it on the real clock, never reaches it.
const repairRoomsNeverIdleOut = time.Duration(1<<63 - 1)

// newRepairFixtureOn is newRepairFixtureSettlingAfter on a pool tracer traces (storetest.Traced),
// so the repair's xid window can be measured on it (issue_ask_repair_xid_window_test.go); a nil
// tracer leaves the pool untraced. Its rooms never idle out (repairRoomsNeverIdleOut), so a room
// of the fixture leaves residency only through a close. Its server is registered for the quiet
// wait (registerQuietServer), which that measurement waits on first, and its background work is
// waited out once the test ends, as Register's Wait waits it out.
func newRepairFixtureOn(t *testing.T, settle time.Duration, tracer pgx.QueryTracer) repairFixture {
	t.Helper()
	return newRepairFixtureWith(t, settle, tracer, "")
}

// newRepairFixtureWith is the fixture on a pool tracer traces (nil for none) and a server whose
// setting names specRoots as the roots of The Spec ("" for none).
func newRepairFixtureWith(t *testing.T, settle time.Duration, tracer pgx.QueryTracer, specRoots string) repairFixture {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	}
	documents := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Identity: headerIdentity(database), Settle: settle, RoomIdleTimeout: repairRoomsNeverIdleOut})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	// A close or reopen reaches the document rooms from its commit (migration 20261101181500's
	// trigger), whoever wrote it, an older release's SQL below included.
	runDocumentRoomSync(t, database, documents)
	seedPeople(t, database, "alice", "bob")
	deps, err := NewDeps(DepsInput{
		Store:       database,
		Listen:      storetest.ListenerPool(t, database.Pool),
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs:        documents,
		ServerURL:   "https://dispatch.example",
		SpecForm:    specFormOn(t, specRoots, testOrigins, documents),
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	registerQuietServer(t, database, served, documents)
	testcleanup.Add(t, served.waitBackground)
	return repairFixture{handler: mux, database: database, documents: documents, deps: deps, served: served}
}

// repairActor is a session actor with every field an actor carries, so a record naming it proves
// the repair kept each one.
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

// closeWithoutWithdrawing closes issue as a release older than the withdrawal did: the issue's
// row reads done and closed at closedAt, an issue.closed event names actor, and every ask and
// block is left as it was. With no actor it appends no event. The rooms hear of the close from
// its commit (runDocumentRoomSync), and it returns once they have closed.
func closeWithoutWithdrawing(t *testing.T, f repairFixture, issue string, actor *model.Actor, closedAt time.Time) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	if _, err := f.database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = $2, updated_at = now() where key = $1`, issue, closedAt); err != nil {
		t.Fatalf("close %s: %v", issue, err)
	}
	if actor != nil {
		appendIssueEvent(t, f, issue, "issue.closed", "done", *actor)
	}
	awaitIssueRoomsClosed(t, f, issue)
}

// reopenWithoutRestoring reopens issue as a release older than the withdrawal did: the issue's
// row reads status, an issue.updated event names actor, and its withdrawn asks stay withdrawn.
// The rooms hear of the reopen from its commit (runDocumentRoomSync), and it returns once they
// have closed, for their next load to read the issue open.
func reopenWithoutRestoring(t *testing.T, f repairFixture, issue, status string, actor model.Actor) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	if _, err := f.database.Pool.Exec(ctx, `update issues set status = $2, closed_at = null, updated_at = now() where key = $1`, issue, status); err != nil {
		t.Fatalf("reopen %s: %v", issue, err)
	}
	appendIssueEvent(t, f, issue, "issue.updated", status, actor)
	awaitIssueRoomsClosed(t, f, issue)
}

// awaitIssueRoomsClosed waits for this process to hold no room of issue's documents: the close or
// reopen just committed reaches this process from its commit (migration 20261101181500's trigger
// and the room-sync lane the fixture runs, runDocumentRoomSync), and that lane closes every room
// the issue's documents held, storing what each had taken first (setRoomIssueOpen, then
// closeRoomForIssue in internal/dispatch/docs/service.go). Nothing here loads one again meanwhile
// (a settlement armed before a reopen would, once the reopen has closed its room: docs'
// settlement.take; so a caller whose own writes armed one settles the issue's documents first),
// and the fixture's rooms never idle out (repairRoomsNeverIdleOut), so that close is the only way
// the rooms empty: a close or reopen that closed none of them fails here by name, with the issue's
// documents and the rooms still resident when the wait gave up, rather than passing once ygo's
// idle sweep evicted them. Its one bound is the test binary's deadline (testwait.Until): a room
// sync a loaded machine runs late still ends the wait.
func awaitIssueRoomsClosed(t *testing.T, f repairFixture, issue string) {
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
	testwait.Until(t, fmt.Sprintf("every room of %s's documents %v to leave residency (the rooms resident)", issue, documents), func() ([]string, bool) {
		resident := f.documents.ResidentRooms()
		return resident, !slices.ContainsFunc(documents, func(document string) bool { return slices.Contains(resident, document) })
	})
}

// appendIssueEvent appends an eventType event of issue naming actor, its payload the issue's
// key and status.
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

// eventCount counts every event of issue.
func eventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the events of %s: %v", issue, err)
	}
	return count
}

// latestIssueSeq is the seq of issue's newest event, 0 for none.
func latestIssueSeq(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var seq int
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from events where issue_key = $1`, issue).Scan(&seq); err != nil {
		t.Fatalf("read the newest event of %s: %v", issue, err)
	}
	return seq
}

// requireQuietVersionEvents fails t unless the events of issue whose seq is above seq are exactly
// want artifact.version events, none of which notifies anyone (events.Broker.Notify): the
// versions settlements wrote of documents nobody named a version of (events.Quiet), and nothing
// else.
func requireQuietVersionEvents(t *testing.T, database *store.Store, issue string, seq, want int) {
	t.Helper()
	type appendedEvent struct {
		Type   string
		Notify bool
	}
	rows, err := database.Pool.Query(context.Background(), `
		select type, notify from events where issue_key = $1 and seq > $2 order by seq
	`, issue, seq)
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", issue, seq, err)
	}
	appended, err := pgx.CollectRows(rows, pgx.RowToStructByPos[appendedEvent])
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", issue, seq, err)
	}
	if len(appended) != want {
		t.Fatalf("%s appended %+v after seq %d, want %d artifact.version events", issue, appended, seq, want)
	}
	for _, event := range appended {
		if event.Type != "artifact.version" || event.Notify {
			t.Fatalf("%s appended %+v after seq %d, want only artifact.version events that notify nobody", issue, appended, seq)
		}
	}
}

func repairNow(t *testing.T, f repairFixture) IssueAskRepair {
	t.Helper()
	repair, err := RepairIssueAsks(context.Background(), f.deps, nil)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	return repair
}

// captureLogs records what the default logger writes until the test ends.
func captureLogs(t *testing.T) *storetest.LockedLog {
	t.Helper()
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	return logs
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
	leases := storetest.Leases(t, f.database.Pool)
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
		RunIssueAskRepair(ctx, f.deps, leases, time.Minute)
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

// A closed issue still holding a plain ask, an ask block and an approval request has each
// withdrawn by the repair, naming the issue's latest closer with every field the close event
// stores, dated when the repair ran. A second repair changes nothing, and a later reopen restores
// them.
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

	// An earlier closer, then the latest one, whom the records must name.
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

	// The repair's write of the blocks left the document owing a settlement, which runs on the
	// closed issue; it is done before the second repair's snapshot, which counts that repair's
	// writes alone.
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

// Two repairs started together serialise on the issue's row: each ask is withdrawn once.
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

// A closed issue with no issue.closed event has no closer to name: the repair logs it and leaves
// its asks open, writing nothing.
func TestRepairSkipsAClosedIssueWithNoClosingEvent(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	// The repair runs on the fixture's Deps (repairNow), so it writes its lines to this logger.
	logs, logger := serverLog()
	f.deps.Logger = logger
	issue := createInteractionIssue(t, f.handler, "TEST", "Closed with no event", "Context\n")
	ask := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	// The creation's settlement is done before the close: one still running at the close would
	// commit on the closed issue, as a closed issue's document settles too, and its version's
	// event would land in the count below.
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

// An open issue still holding the asks its close withdrew - reopened by a release older than the
// restoration - gets them back, credited to the actor of the event that reopened it, not to a
// later editor.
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
	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	for _, ask := range asks {
		requireWithdrawn(t, f.handler, issue.Key, ask, model.Actor{Kind: "user", ID: "alice", Proven: true})
	}
	// The close's writes leave the spec's settlement armed, and a settlement armed before a reopen
	// outlives the reopen's close of the room and loads the room again (docs' settlement.take), so
	// it runs here, before the reopen whose close awaitIssueRoomsClosed waits for.
	// That re-warm is the product's design (settlement.take's own comment), not a defect.
	if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	reopener := repairActor("session-reopener")
	reopenWithoutRestoring(t, f, issue.Key, "in_progress", reopener)
	// A later edit of the reopened issue is no reopen.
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

	// The restoration writes no block on a fleet of one build and marks
	// the document owing the settlement that reconciles the restored ask's block, which it arms
	// nothing to run (docs.MarkReopenOwedAskDocuments): the resumption runs it, before the second
	// repair's snapshot, which counts that repair's events alone.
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

// A browser on another process's room - one that never hears of the close, as a process of an
// older build does not, or has not yet when its room stores the write - writes an ask block into a
// closed issue's document, leaving it owing a settlement that the other process, whose settle
// delay is an hour, does not run here. The repair gives that issue the close's final sweep, so the
// block reads resolved, and the sweep's write arms this process's settlement of the document,
// which runs on the closed issue as on an open one and saves what the sweep wrote: the block still
// has no ask, the latest version shows it resolved, and the one event the issue gains is that
// version's artifact.version, which notifies nobody. A closed issue whose document owes no
// settlement is not touched. The sweep writes the state only while another build serves, for that
// build's pages (docs.WriteIssueAskStates), so the test registers a process of each of two builds.
func TestRepairSweepsAClosedIssuesDocumentWrittenByAnotherProcess(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	registerTwoBuilds(t, f.database)
	swept := createInteractionIssue(t, f.handler, "TEST", "Written after its close", "Context\n")
	untouched := createInteractionIssue(t, f.handler, "OTHER", "Settled after its close", "Context\n")
	awaitSettled(t, f.database, swept.PrimaryArtifactID, untouched.PrimaryArtifactID)
	// The other process's append gate keeps a close margin of pastTheRun (docs.Deps.CloseMargin):
	// it stands for a process that never hears of the close, whose rooms store the writes below. On
	// the deployment's two seconds (the docs package's closeMargin) a loaded machine that took that
	// long over the closes' answers and the writes had the gate refuse a write, which was then never
	// stored and never owed, and the row failed for nothing the repair did.
	other := docs.New(docs.Deps{Store: f.database, Dedicated: storetest.Dedicated(t, f.database.Pool), Identity: headerIdentity(f.database), Settle: time.Hour, CloseMargin: pastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), other) })
	peers := map[string]*syncedPeer{
		swept.PrimaryArtifactID:     connectBrowserPeer(t, other, swept.PrimaryArtifactID),
		untouched.PrimaryArtifactID: connectBrowserPeer(t, other, untouched.PrimaryArtifactID),
	}
	for _, issue := range []string{swept.Key, untouched.Key} {
		if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
			t.Fatalf("close %s: status=%d body=%s", issue, closed.Code, closed.Body.String())
		}
	}
	block := `:::ask{#other-room urgency="low" multiple="false"}` + "\nWritten in the other room?\n:::\n"
	// Both browsers write before either write is waited for. The other process's gate stores each,
	// though the issue is closed, within its pastTheRun margin of the close.
	for _, peer := range peers {
		peer.appendParagraph(t, block)
		peer.barrier(t)
	}
	for document := range peers {
		awaitOwedSettlement(t, f.database, document)
		awaitLiveText(t, f.handler, document, "#other-room")
	}
	// The untouched issue's document no longer owes its settlement.
	if _, err := f.database.Pool.Exec(context.Background(), `delete from doc_settlements_pending where artifact_id = $1`, untouched.PrimaryArtifactID); err != nil {
		t.Fatalf("clear the untouched document's settlement: %v", err)
	}
	requireLiveText(t, f.handler, swept.PrimaryArtifactID, `#other-room urgency="low" multiple="false"`)
	untouchedText, _ := documentTexts(t, f.handler, untouched.PrimaryArtifactID)
	untouchedVersions := versionHashes(t, f.database, untouched.PrimaryArtifactID)
	sweptSeq := latestIssueSeq(t, f.database, swept.Key)
	untouchedEvents := eventCount(t, f.database, untouched.Key)

	repair := repairNow(t, f)
	if repair.Swept != 1 || repair.Withdrawn != 0 || repair.Restored != 0 {
		t.Fatalf("repair = %+v, want one block swept", repair)
	}
	requireLiveText(t, f.handler, swept.PrimaryArtifactID, `#other-room state="resolved"`)
	awaitSettled(t, f.database, swept.PrimaryArtifactID)
	if id := findBlockAsk(t, f.handler, swept.Key, swept.PrimaryArtifactID, "other-room"); id != "" {
		t.Fatalf("the other room's block is ask %s on a closed issue", id)
	}
	if _, version := documentTexts(t, f.handler, swept.PrimaryArtifactID); !strings.Contains(version, `#other-room urgency="low" multiple="false" state="resolved"`) {
		t.Fatalf("the settlement after the sweep left the latest version reading:\n%s\nwant the block saved resolved", version)
	}
	requireQuietVersionEvents(t, f.database, swept.Key, sweptSeq, 1)
	if got, _ := documentTexts(t, f.handler, untouched.PrimaryArtifactID); got != untouchedText {
		t.Fatalf("the repair changed the untouched document:\n%s\nwant\n%s", got, untouchedText)
	}
	if got := versionHashes(t, f.database, untouched.PrimaryArtifactID); !reflect.DeepEqual(got, untouchedVersions) {
		t.Fatalf("the untouched document's versions changed:\n%v\nwant\n%v", got, untouchedVersions)
	}
	if got := eventCount(t, f.database, untouched.Key); got != untouchedEvents {
		t.Fatalf("the repair appended %d events to the untouched issue", got-untouchedEvents)
	}
}

// TestAnIntervalRepairSweepsOnlyTheDocumentsMarkedSinceItsLastPass proves the interval pass
// does not read every closed issue's documents again each interval: a document whose owed
// settlement was marked before the pass's bound is left for a full pass, while one marked after
// it is swept. The sweep writes only while another build serves (docs.WriteIssueAskStates), so
// the test registers a process of each of two builds.
func TestAnIntervalRepairSweepsOnlyTheDocumentsMarkedSinceItsLastPass(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	registerTwoBuilds(t, f.database)
	stale := createInteractionIssue(t, f.handler, "TEST", "Marked before the bound", "Context\n")
	fresh := createInteractionIssue(t, f.handler, "OTHER", "Marked after the bound", "Context\n")
	awaitSettled(t, f.database, stale.PrimaryArtifactID, fresh.PrimaryArtifactID)
	// The other process's close margin is pastTheRun, as in
	// TestRepairSweepsAClosedIssuesDocumentWrittenByAnotherProcess.
	other := docs.New(docs.Deps{Store: f.database, Dedicated: storetest.Dedicated(t, f.database.Pool), Identity: headerIdentity(f.database), Settle: time.Hour, CloseMargin: pastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), other) })
	peers := map[string]*syncedPeer{
		stale.PrimaryArtifactID: connectBrowserPeer(t, other, stale.PrimaryArtifactID),
		fresh.PrimaryArtifactID: connectBrowserPeer(t, other, fresh.PrimaryArtifactID),
	}
	for _, issue := range []string{stale.Key, fresh.Key} {
		if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
			t.Fatalf("close %s: status=%d body=%s", issue, closed.Code, closed.Body.String())
		}
	}
	block := `:::ask{#other-room urgency="low" multiple="false"}` + "\nWritten in the other room?\n:::\n"
	// Both browsers write before either write is waited for, on the other process's gate with its
	// pastTheRun margin, as in TestRepairSweepsAClosedIssuesDocumentWrittenByAnotherProcess.
	for _, peer := range peers {
		peer.appendParagraph(t, block)
		peer.barrier(t)
	}
	for document := range peers {
		awaitOwedSettlement(t, f.database, document)
		awaitLiveText(t, f.handler, document, "#other-room")
	}
	if _, err := f.database.Pool.Exec(context.Background(), `
		update doc_settlements_pending set marked_at = now() - interval '1 day' where artifact_id = $1
	`, stale.PrimaryArtifactID); err != nil {
		t.Fatalf("age the stale document's mark: %v", err)
	}
	s := &server{deps: f.deps}
	bound := time.Now().Add(-time.Hour)
	repair, _, _, err := s.repairIssueAsks(context.Background(), &bound, nil)
	if err != nil {
		t.Fatalf("bounded repair: %v", err)
	}
	if repair.Swept != 1 {
		t.Fatalf("bounded repair = %+v, want the fresh document's block alone swept", repair)
	}
	requireLiveTree(t, f.documents, fresh.PrimaryArtifactID, `#other-room urgency="low" multiple="false" state="resolved"`)
	// The stale document's block is left as the browser wrote it, with no state: the bounded pass
	// did not sweep it, and no settlement indexed it. The asks member of the text an agent reads
	// holds it resolved all the same, from its issue's close (docs.TextWithAsks), so its live tree
	// is read.
	requireLiveTree(t, f.documents, stale.PrimaryArtifactID, `#other-room urgency="low" multiple="false"}`)
	requireLiveText(t, f.handler, stale.PrimaryArtifactID, `#other-room state="resolved"`)

	if repair := repairNow(t, f); repair.Swept != 1 {
		t.Fatalf("full repair = %+v, want the stale document's block swept", repair)
	}
	requireLiveTree(t, f.documents, stale.PrimaryArtifactID, `#other-room urgency="low" multiple="false" state="resolved"`)
}

// A repair pass that finds nothing to change writes nothing, so the interval passes' bound keeps
// what it swept out of the next sweep. One issue is closed by this release, its document owing
// the settlement its close's own block-state write left and its ask block reading resolved;
// another is closed by an older release, holding a plain ask and an ask block a browser wrote
// that no settlement indexed, which the first pass withdraws and sweeps. A second full pass, and
// then an interval pass bounded one interval back, each change nothing, append no update to
// either document, and leave each document's owed settlement marked when it was. The close and
// the sweep write block states only while another build serves (docs.WriteIssueAskStates), so the
// test registers a process of each of two builds.
func TestARepairThatChangesNothingAppendsNoUpdateAndMarksNoDocument(t *testing.T) {
	t.Parallel()
	// An hour, so the only settlement is the one the close through PATCH runs.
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
	// The room holds the block, and its room stores it in a batch of its own that goes a linger
	// after the room took it (docs.roomAppendLinger). The close below is backdated an hour, and
	// the append gate refuses a browser update its room took that long after the issue closed,
	// so a block still waiting to be stored then would be dropped rather than stored - and the
	// repair, which reads the document the store holds once the room has closed, would have
	// nothing to sweep. The row is what says the block is the store's.
	awaitStoredUpdates(t, f.database, older.PrimaryArtifactID, stored+1)
	if id := findBlockAsk(t, f.handler, older.Key, older.PrimaryArtifactID, "browser-decision"); id != "" {
		t.Fatalf("the browser's block is ask %s, want it unindexed", id)
	}
	closer := repairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, older.Key, &closer, time.Now().Add(-time.Hour))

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

// issueAskFailingDocs is a document service whose writes of ask states into one issue's documents
// always fail, as a repair of an issue whose documents cannot be written fails every pass, and
// which counts the writes it is asked for, by issue.
type issueAskFailingDocs struct {
	docs.API
	failing string
	mu      sync.Mutex
	writes  map[string]int
}

func (d *issueAskFailingDocs) WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]docs.BlockRef, error) {
	d.mu.Lock()
	d.writes[issueKey]++
	d.mu.Unlock()
	if issueKey == d.failing {
		return nil, errors.New("the issue's documents cannot be written")
	}
	return d.API.WriteIssueAskStates(ctx, issueKey, asks, actor, markUnindexed)
}

// takeWrites is the writes counted since the last call, by issue; counting starts again from none.
func (d *issueAskFailingDocs) takeWrites() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	writes := d.writes
	d.writes = map[string]int{}
	return writes
}

// One issue whose repair fails every pass does not hold the interval passes' window back: the pass
// it fails in still moves the window to one interval before its own start, so the next pass sweeps
// only the documents marked owing since, and the failed issue, carried into that pass, is tried
// again. Three closed issues' documents owe a settlement marked a day ago: one issue's repair
// fails, one document is marked again after the first pass, and one is left as it is. The first
// pass, bounded by nothing, reaches all three issues; the second reaches the failed issue and the
// one marked again, never the third. A close leaves its documents owing a settlement by writing
// its block states, which it does only while another build serves (docs.WriteIssueAskStates), so
// the test registers a process of each of two builds.
func TestARepairPassThatFailsOneIssueStillMovesTheWindowAndRetriesIt(t *testing.T) {
	t.Parallel()
	// An hour, so the only settlement is the one each close through PATCH runs.
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	registerTwoBuilds(t, f.database)
	failing := createInteractionIssue(t, f.handler, "FAIL", "Fails every pass", closeDecision)
	remarked := createInteractionIssue(t, f.handler, "MARK", "Marked again", closeDecision)
	untouched := createInteractionIssue(t, f.handler, "LEFT", "Left as it is", closeDecision)
	documents := []string{failing.PrimaryArtifactID, remarked.PrimaryArtifactID, untouched.PrimaryArtifactID}
	for _, issue := range []string{failing.Key, remarked.Key, untouched.Key} {
		if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
			t.Fatalf("close %s: status=%d body=%s", issue, closed.Code, closed.Body.String())
		}
	}
	ctx := context.Background()
	for _, document := range documents {
		awaitOwedSettlement(t, f.database, document)
	}
	if _, err := f.database.Pool.Exec(ctx, `
		update doc_settlements_pending set marked_at = now() - interval '1 day' where artifact_id = any($1::uuid[])
	`, documents); err != nil {
		t.Fatalf("age the documents' marks: %v", err)
	}
	wrapper := &issueAskFailingDocs{API: f.documents, failing: failing.Key, writes: map[string]int{}}
	deps := f.deps
	deps.Docs = wrapper
	s := &server{deps: deps}

	markedSince, retry := s.repairIssueAsksOnTick(ctx, nil, nil)
	if markedSince == nil {
		t.Fatal("the pass that failed one issue left the window unbounded")
	}
	if !reflect.DeepEqual(retry, []string{failing.Key}) {
		t.Fatalf("the first pass carries %v, want the failed issue %s alone", retry, failing.Key)
	}
	if got, want := wrapper.takeWrites(), map[string]int{failing.Key: 1, remarked.Key: 1, untouched.Key: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the first pass wrote the issues' documents %v times, want %v", got, want)
	}
	if _, err := f.database.Pool.Exec(ctx, `update doc_settlements_pending set marked_at = now() where artifact_id = $1`, remarked.PrimaryArtifactID); err != nil {
		t.Fatalf("mark the remarked document again: %v", err)
	}

	next, retry := s.repairIssueAsksOnTick(ctx, markedSince, retry)
	if got, want := wrapper.takeWrites(), map[string]int{failing.Key: 1, remarked.Key: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the second pass wrote the issues' documents %v times, want %v: the failed issue again and the document marked since", got, want)
	}
	if next == nil || !next.After(*markedSince) {
		t.Fatalf("the second pass moved the window from %v to %v, want it later", *markedSince, next)
	}
	if !reflect.DeepEqual(retry, []string{failing.Key}) {
		t.Fatalf("the second pass carries %v, want the failed issue %s alone", retry, failing.Key)
	}
}

// unreadableRepairFixture leaves a closed issue with an open ask and an unreadable stored enum.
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

// A real closed-issue sweep preserves its document refusal for the caller, but neither the
// per-issue log nor the interval's joined-error log may contain the refused enum value.
//
//nolint:paralleltest // captureLogs replaces the default logger through logtest.SetDefault.
func TestAnAskRepairRefusalIsLoggedWithoutDocumentText(t *testing.T) {
	const address = "person-7@example.com"
	ctx := context.Background()
	f, issueKey, askID := unreadableRepairFixture(t, address)

	if _, err := RepairIssueAsks(ctx, f.deps, nil); !errors.Is(err, docs.ErrDocNewerContent) || !strings.Contains(err.Error(), address) {
		t.Fatalf("repair returned %v, want the full newer-content refusal quoting the stored value", err)
	}
	logs := captureLogs(t)
	since, retry := f.served.repairIssueAsksOnTick(ctx, nil, nil)
	if since == nil || !slices.Equal(retry, []string{issueKey}) {
		t.Fatalf("the failed interval returned since=%v retry=%v, want its window and the unreadable issue", since, retry)
	}
	for _, line := range []struct{ message, attribute string }{
		{"dispatch: repair the asks of an issue", "error"},
		{"dispatch: repair the asks of closed and reopened issues", "error.refusal"},
	} {
		message := line.message
		lines := logs.Lines(message)
		if strings.Count(lines, "\n") != 1 {
			t.Fatalf("repair log for %q = %q, want one record; all logs:\n%s", message, lines, logs.String())
		}
		if strings.Contains(lines, address) {
			t.Errorf("repair log for %q contains document text:\n%s", message, lines)
		}
		if want := fmt.Sprintf("%s=%q", line.attribute, pmdoc.ErrUnknownElement.Error()); !strings.Contains(lines, want) {
			t.Errorf("repair log for %q = %q, want the refusal class %s", message, lines, want)
		}
	}
	if ask := readBlockAsk(t, f.handler, askID); ask.State != "open" {
		t.Fatalf("the refused repair left the ask %s, want its original open state", ask.State)
	}
}

// expireRepairOnFailure advances only the repair's clock, synchronously after its first refusal.
// The next issue is therefore still unvisited when the pass's deadline is reached.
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
	// Both issues have open asks, so the repair visits them in key order: PRIV before ZZZZ.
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

// The deploy of the block index: migration 0121 marks every document owed a block index, with no
// block indexed. This test runs one ask repair pass before starting the block-index loop
// (RunBlockIndexReconciliation) to exercise that ordering.
// An issue an older release closed without withdrawing still holds an open ask block,
// which the repair withdraws, writing its state into the live document and no version - while
// another build serves, for that build's pages (docs.WriteIssueAskStates), so the test registers
// a process of each of two builds. That write leaves the document owing a settlement, which runs
// on the closed issue as on an open one: it writes the version after the latest, showing the block
// resolved, and changes no ask. The loop leaves the document to that settlement while its live
// text is ahead of its version, as it leaves an open issue's, so the document ends indexed at the
// new version with nothing owed, the ask is still withdrawn with its one ask.resolved, and every
// block of the document resolves by its dispatch://KEY/spec#b- reference.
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
	// Migration 0121: no block is indexed, and every document is owed its block index.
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
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		f.documents.RunBlockIndexReconciliation(loopCtx, leases)
	}()
	defer func() {
		stopLoop()
		<-loopDone
	}()
	testwait.UntilPolling(t, 20*time.Millisecond, "the block-index loop to index the closed issue's document, with no document owed (its indexed version and the count owed)", func() (string, bool) {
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
		node, found, err := refs.Node(ctx, f.database.Pool, model.Actor{}, "block", text.TargetID(ref), true)
		if err != nil || !found || node.BlockID != block.ID {
			t.Fatalf("%s resolves to %#v, found %v (%v), want block %s", reference, node, found, err, block.ID)
		}
	}
}

// awaitOwedSettlement waits until document owes a settlement. Its one bound is the test binary's
// deadline (testwait.UntilPolling): a write a loaded machine stores late still ends the wait.
func awaitOwedSettlement(t *testing.T, database *store.Store, document string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("document %s to owe a settlement", document), func() (bool, bool) {
		var owed bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from doc_settlements_pending where artifact_id = $1)
		`, document).Scan(&owed); err != nil {
			t.Fatalf("read the pending settlement: %v", err)
		}
		return owed, owed
	})
}

// awaitLiveText waits until document's live text, as this server reads it, holds part. Its one
// bound is the test binary's deadline (testwait.UntilPolling), and its failure prints the live
// text it last read.
func awaitLiveText(t *testing.T, handler http.Handler, document, part string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("document %s's live text to hold %q (its live text)", document, part), func() (string, bool) {
		live, _ := documentTexts(t, handler, document)
		return live, strings.Contains(live, part)
	})
}

// storedUpdateCount is how many updates document's stored history holds now.
func storedUpdateCount(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var updates int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from doc_updates where artifact_id = $1`, document).Scan(&updates); err != nil {
		t.Fatalf("count the stored updates of document %s: %v", document, err)
	}
	return updates
}

// awaitStoredUpdates waits until document's stored history holds at least want updates, which is
// how a test waits for a browser's update to be durable: its room stores it in a batch of its
// own, after the linger that gathers the room's next keystrokes into the same one. Its one bound
// is the test binary's deadline (testwait.UntilPolling): a batch a loaded machine stores late
// still ends the wait, and an append that never lands fails it by name.
func awaitStoredUpdates(t *testing.T, database *store.Store, document string, want int) {
	t.Helper()
	testwait.UntilPolling(t, 10*time.Millisecond, fmt.Sprintf("document %s to hold %d stored updates, an append landing (the count it holds)", document, want), func() (int, bool) {
		stored := storedUpdateCount(t, database, document)
		return stored, stored >= want
	})
}

// documentWrites is, for each of documents, how many updates it holds and when its owed
// settlement was marked, or that it owes none.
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
