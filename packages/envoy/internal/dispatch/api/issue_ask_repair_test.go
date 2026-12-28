package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// RepairIssueAsks runs one pass without taking the lease or retrying issues from an earlier pass.
func RepairIssueAsks(ctx context.Context, deps Deps, markedSince *time.Time) (IssueAskRepair, error) {
	s := &server{deps: deps}
	repair, _, _, err := s.repairIssueAsks(ctx, markedSince, nil)
	return repair, err
}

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

func newRepairFixtureSettlingAfter(t *testing.T, settle time.Duration) repairFixture {
	t.Helper()
	return newRepairFixtureWith(t, settle, nil, "", nil)
}

func newRepairFixtureFrom(t *testing.T, specRoots string, documentClock *clocktest.Fake) repairFixture {
	t.Helper()
	return newRepairFixtureWith(t, 0, nil, specRoots, documentClock)
}

const repairRoomsNeverIdleOut = time.Duration(1<<63 - 1)

func newRepairFixtureOn(t *testing.T, settle time.Duration, tracer pgx.QueryTracer) repairFixture {
	t.Helper()
	return newRepairFixtureWith(t, settle, tracer, "", nil)
}

func newRepairFixtureWith(t *testing.T, settle time.Duration, tracer pgx.QueryTracer, specRoots string, documentClock *clocktest.Fake) repairFixture {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	}
	documentDeps := docs.Deps{Store: database, Identity: headerIdentity(database), Settle: settle, RoomIdleTimeout: repairRoomsNeverIdleOut}
	if documentClock != nil {
		if settle != 0 {
			t.Fatalf("newRepairFixtureWith sets settle %s beside a fake document clock: a fixture on a fake settle clock runs production's settle, so leave settle zero", settle)
		}
		documentDeps.Clock = documentClock
	}
	documents := docs.New(documentDeps)
	testcleanup.Add(t, func() {
		if documentClock != nil {
			_ = docstest.Shutdown(t, testwait.Context(t), documents)
			return
		}
		_ = docstest.Shutdown(t, context.Background(), documents)
	})
	runDocumentRoomSync(t, database, documents)
	seedPeople(t, database, "alice", "bob")
	deps, err := NewDeps(DepsInput{
		Store:       database,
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
	registerQuietServerUntil(cleanupsOf(t), database, served, documents, documentClock, nil, false)
	testcleanup.Add(t, served.waitBackground)
	return repairFixture{handler: mux, database: database, documents: documents, deps: deps, served: served}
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

func eventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the events of %s: %v", issue, err)
	}
	return count
}

func latestIssueSeq(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var seq int
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from events where issue_key = $1`, issue).Scan(&seq); err != nil {
		t.Fatalf("read the newest event of %s: %v", issue, err)
	}
	return seq
}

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
	other := docs.New(docs.Deps{Store: f.database, Identity: headerIdentity(f.database), Settle: time.Hour, CloseMargin: pastTheRun})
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
	for _, peer := range peers {
		peer.appendParagraph(t, block)
		peer.barrier(t)
	}
	for document := range peers {
		awaitOwedSettlement(t, f.database, document)
		awaitLiveText(t, f.handler, document, "#other-room")
	}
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
	other := docs.New(docs.Deps{Store: f.database, Identity: headerIdentity(f.database), Settle: time.Hour, CloseMargin: pastTheRun})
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
	requireLiveTree(t, f.documents, stale.PrimaryArtifactID, `#other-room urgency="low" multiple="false"}`)
	requireLiveText(t, f.handler, stale.PrimaryArtifactID, `#other-room state="resolved"`)

	if repair := repairNow(t, f); repair.Swept != 1 {
		t.Fatalf("full repair = %+v, want the stale document's block swept", repair)
	}
	requireLiveTree(t, f.documents, stale.PrimaryArtifactID, `#other-room urgency="low" multiple="false" state="resolved"`)
}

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

func awaitLiveText(t *testing.T, handler http.Handler, document, part string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("document %s's live text to hold %q (its live text)", document, part), func() (string, bool) {
		live, _ := documentTexts(t, handler, document)
		return live, strings.Contains(live, part)
	})
}

func storedUpdateCount(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var updates int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from doc_updates where artifact_id = $1`, document).Scan(&updates); err != nil {
		t.Fatalf("count the stored updates of document %s: %v", document, err)
	}
	return updates
}

func awaitStoredUpdates(t *testing.T, database *store.Store, document string, want int) {
	t.Helper()
	testwait.UntilPolling(t, 10*time.Millisecond, fmt.Sprintf("document %s to hold %d stored updates, an append landing (the count it holds)", document, want), func() (int, bool) {
		stored := storedUpdateCount(t, database, document)
		return stored, stored >= want
	})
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
