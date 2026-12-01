package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A closed issue's document settles like any other, and its settlement changes no ask of the
// issue: the asks stand as the close left them, and an ask block with no row is saved resolved
// with none until the issue reopens, when it becomes an open ask credited to its author. The
// close and the reopen go through PATCH /api/v1/issues/{key}, as a person's do, and the close
// stays in the past, where the PATCH stamped closed_at (closeArtifactIssue). No room sync runs
// here, so the issue's rooms never hear of the close, and a browser connected before it goes on
// writing into its room: the store admits each update the room takes after the close as made
// inside the close margin, a window past any run that each document service of these tests sets
// (closedSettlementHandlerOn). Each document service of these tests runs its timers on a fake
// clock (newClosedSettlementHandler), so a settlement runs only where the test runs it.

// closedSettlementSpec is the spec of TestASettlementAfterACloseChangesNoAsk: a decision the
// close withdraws, and a decision a person answers before the close.
const closedSettlementSpec = "Context\n\n" +
	":::ask{#withdrawn-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
	":::ask{#answered-decision urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"

// newClosedSettlementHandler is the API over a document service whose timers run on settles, the
// fake clock it answers (docs.Deps.Clock), at production's settle delay (docs.DefaultSettle), and
// whose identity admits a browser peer's socket (connectBrowserPeer). Nothing moves settles but
// the test, so a settlement a write arms runs only where the test runs it: at once (settleNow),
// once the test has moved settles past it (awaitSettledOn), or on the test's own goroutine
// (SettleIssueDocuments, which a close through PATCH runs too). The same clock runs the service's
// other waits. No room sync runs here, so a room query asks no other process and arms no wait
// for its answers (room_query.go). SettleIssueDocuments pauses on settles before each retry
// (issueSettleRetryPause), so a retry on the test's goroutine would wait for a move that never
// comes; it settles a document no settlement or edit of these tests touches while it runs, on its
// first attempt, and takes no pause.
func newClosedSettlementHandler(t *testing.T) (http.Handler, *store.Store, *docs.Service, *clocktest.Fake) {
	t.Helper()
	settles := clocktest.New(time.Now())
	handler, database, documentService := closedSettlementHandlerOn(t, docs.Deps{Clock: settles})
	return handler, database, documentService, settles
}

// closedSettlementHandlerSettlingAfter is the API over a document service on the real clock whose
// settle delay is settle, whose identity admits a browser peer's socket (connectBrowserPeer).
func closedSettlementHandlerSettlingAfter(t *testing.T, settle time.Duration) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	return closedSettlementHandlerOn(t, docs.Deps{Settle: settle})
}

// closedSettlementHandlerOn is the API over a document service built from deps on the test's own
// database, with the header identity (headerIdentity) and a close margin of pastTheRun
// (docs.Deps.CloseMargin). The close margin is a window the test sets, past any run: the store's
// append gate admits a browser's update its room took no later than the margin after the issue's
// close (observedBeforeClose), so an update a room takes after the close, however long a loaded
// machine takes, is admitted as made inside the margin, while the close stays in the past, where
// the PATCH stamped closed_at (closeArtifactIssue). The test's cleanup shuts the service down
// through the shared wait (docstest.Shutdown), on a context that ends where that wait gives up
// (testwait.Context): Shutdown's drain budget (docs.ShutdownDrainBudget) runs on the service's
// clock, which on a fake nothing moves at the cleanup, so that give-up is its one bound there.
func closedSettlementHandlerOn(t *testing.T, deps docs.Deps) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		deps.Store, deps.Identity, deps.CloseMargin = database, headerIdentity(database), pastTheRun
		documentService = docs.New(deps)
		t.Cleanup(func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	return handler, database, documentService
}

// documentSettleReach is how far ahead of a document service's fake clock (docs.Deps.Clock) a
// deadline may stand for awaitSettledOn to move the clock to it, as time passing would: the settle
// delay the services it moves run with (docs.DefaultSettle). A write arms its room's settlement
// that far ahead, and a settlement that stops short, or whose own write leaves its document owed,
// arms the next one as far again, so the reach takes in every settlement a write set going and
// nothing armed further ahead: the compaction queue's first check (two minutes), a cold read's
// fold (a minute), a published write's loss check (ten seconds). The service's shorter waits
// stand within it too, a mark's (a second) and a room query's for the other processes' answers
// (500 ms), and a move past one of them ends it as a machine too slow for it would: a test that
// moves a clock here while a room query of its service waits says why that wait has its answers.
const documentSettleReach = docs.DefaultSettle

// settleReading is one reading of awaitSettledOn: what its read answered, and how far ahead of
// each clock, in the order awaitSettledOn was given them, each deadline armed on it stood.
type settleReading[T any] struct {
	Read  T
	Ahead [][]time.Duration
}

// awaitSettledOn waits until read holds and no deadline stands armed within documentSettleReach on
// any of clocks, the fake clocks of the document services under test, and answers what read
// answered then. Time passes for those services only as this moves their clocks: at each reading
// (testwait.Until) read is asked first, and then each clock on which a deadline stands armed
// within reach of its present is moved to the earliest such deadline (clocktest.Fake.SetWhen),
// which runs the settlement armed for then. A move returns once the function of each timer it
// fired has returned, so the reading after it sees what that settlement did, and a reading at
// which a clock moved never ends the wait. A settlement that never brings read about, or that
// arms the next within reach for ever, fails the test where the shared wait gives up, with the
// last reading: what read answered, and the deadlines left armed on each clock. Given no clock,
// it waits for read alone, as testwait.Until does.
func awaitSettledOn[T any](t testing.TB, what string, read func() (T, bool), clocks ...*clocktest.Fake) T {
	t.Helper()
	last := testwait.Until(t, what+", with no settlement armed within reach on the document services' clocks "+
		"(what was read, then how far ahead of each clock each deadline armed on it stood)", func() (settleReading[T], bool) {
		value, holds := read()
		reading := settleReading[T]{Read: value, Ahead: make([][]time.Duration, len(clocks))}
		moved := false
		for index, settles := range clocks {
			_, moves := settles.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				for _, at := range armed {
					reading.Ahead[index] = append(reading.Ahead[index], at.Sub(now))
				}
				if len(armed) == 0 || armed[0].Sub(now) > documentSettleReach {
					return time.Time{}, false
				}
				return armed[0], true
			})
			moved = moved || moves
		}
		return reading, holds && !moved
	})
	return last.Read
}

// awaitOwingNothingOn waits until document owes no settlement, as awaitSettled reads it, moving
// clocks through every settlement armed within reach meanwhile (awaitSettledOn).
func awaitOwingNothingOn(t *testing.T, database *store.Store, document string, clocks ...*clocktest.Fake) {
	t.Helper()
	awaitSettledOn(t, fmt.Sprintf("document %s to owe no settlement (whether it owes one)", document), func() (bool, bool) {
		owed := documentOwesSettlement(t, database, document)
		return owed, !owed
	}, clocks...)
}

// settleNow runs the settlement document owes at once, in place of the one a write armed on
// settles (docs.Service.SettleNow, whose arm with no delay a fake clock fires as it is armed), and
// waits until document owes none, moving settles through any settlement within reach that one
// leaves armed (awaitOwingNothingOn): a settlement that stops short, or whose own write leaves
// its document owed, arms the next.
func settleNow(t *testing.T, documents *docs.Service, database *store.Store, document string, settles *clocktest.Fake) {
	t.Helper()
	documents.SettleNow(document)
	awaitOwingNothingOn(t, database, document, settles)
}

// closeIssueThroughPatch closes issue through PATCH /api/v1/issues/{key} as alice
// (closeArtifactIssue), which withdraws its open asks and sweeps its documents' ask blocks before
// it answers, and then moves the close pastTheRun ahead in the database: the issue reads closed,
// and the store's close margin, which admits a browser's update its room took no later than the
// margin after closed_at (observedBeforeClose), admits every browser update the issue's rooms take
// for the whole run, whatever margin the store keeps. So a test that calls it does not check the
// close margin: a planted defect that drops the margin from the append gate still passes such a
// test. The tests of the closed_settlement files close in the past instead (closeArtifactIssue),
// where the PATCH stamped closed_at, inside the margin their document service sets
// (closedSettlementHandlerOn).
func closeIssueThroughPatch(t *testing.T, handler http.Handler, database *store.Store, issue string) {
	t.Helper()
	closeArtifactIssue(t, handler, issue)
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() + make_interval(secs => $2) where key = $1`, issue, pastTheRun.Seconds()); err != nil {
		t.Fatalf("move the close of %s past the run: %v", issue, err)
	}
}

// issueAskEventCount counts issue's ask.* events.
func issueAskEventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and type like 'ask.%'
	`, issue).Scan(&count); err != nil {
		t.Fatalf("count the ask events of %s: %v", issue, err)
	}
	return count
}

// issueAskCount counts issue's ask rows.
func issueAskCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the asks of %s: %v", issue, err)
	}
	return count
}

// recordedAskAuthor is the author doc_ask_block_authors records for document's ask block
// blockID, and whether it records one.
func recordedAskAuthor(t *testing.T, database *store.Store, document, blockID string) (model.Actor, bool) {
	t.Helper()
	var raw []byte
	err := database.Pool.QueryRow(context.Background(), `
		select actor from doc_ask_block_authors where artifact_id = $1 and block_id = $2
	`, document, blockID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Actor{}, false
	}
	if err != nil {
		t.Fatalf("read the recorded author of block %s: %v", blockID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatalf("decode the recorded author of block %s: %v", blockID, err)
	}
	return actor, true
}

// documentOwesSettlement is whether document has a pending-settlement row.
func documentOwesSettlement(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select from doc_settlements_pending where artifact_id = $1)
	`, document).Scan(&owed); err != nil {
		t.Fatalf("read whether %s owes a settlement: %v", document, err)
	}
	return owed
}

// awaitSettledVersionHolding waits until document owes no settlement and its latest version holds
// part, moving clocks through every settlement armed within reach meanwhile (awaitSettledOn), and
// answers that version's markdown. Its failure prints the latest version it read.
func awaitSettledVersionHolding(t *testing.T, handler http.Handler, database *store.Store, document, part string, clocks ...*clocktest.Fake) string {
	t.Helper()
	return awaitSettledOn(t, fmt.Sprintf("document %s to settle a version holding %q (its latest version)", document, part), func() (string, bool) {
		_, version := documentTexts(t, handler, document)
		return version, strings.Contains(version, part) && !documentOwesSettlement(t, database, document)
	}, clocks...)
}

// A settlement that runs after an issue's close leaves every ask of the issue as the close left
// it (R2). The spec holds a decision the close withdraws and one alice answered before the close,
// and alice's browser, connected before the close, writes a third decision into the room once the
// close has swept the documents. Each settlement before then runs at once (settleNow), and the
// closed issue's documents then settle on the test's goroutine (SettleIssueDocuments). Each ask
// row is the row the close left, the issue has no ask.* event and no ask row more than after the
// close, the third block has no ask, the newest version holds the third block and none of the
// server-owned ask attributes, and the text an agent reads shows the withdrawn decision and the
// third block resolved, and the answered decision answered.
func TestASettlementAfterACloseChangesNoAsk(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "A settlement after the close", closedSettlementSpec)
	spec := issue.PrimaryArtifactID
	settleNow(t, documentService, database, spec, settles)
	awaitIndexedAskBlock(t, handler, spec, "withdrawn-decision", "Ship it?")
	awaitIndexedAskBlock(t, handler, spec, "answered-decision", "Ship on Monday?")
	withdrawn := requireBlockAsk(t, handler, issue.Key, spec, "withdrawn-decision")
	answered := requireBlockAsk(t, handler, issue.Key, spec, "answered-decision")
	if reply := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{
		"selected": []string{"Yes"},
	}, "alice"); reply.Code != http.StatusOK {
		t.Fatalf("answer the decision: status=%d body=%s", reply.Code, reply.Body.String())
	}
	settleNow(t, documentService, database, spec, settles)
	peer := connectBrowserPeer(t, documentService, spec)

	closeArtifactIssue(t, handler, issue.Key)
	alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
	requireWithdrawn(t, handler, issue.Key, withdrawn, alice)
	if got := readBlockAsk(t, handler, answered); got.State != "answered" {
		t.Fatalf("the decision answered before the close reads %s after it, want answered", got.State)
	}
	rows := askRowTexts(t, database, withdrawn, answered)
	askEvents := issueAskEventCount(t, database, issue.Key)
	asks := issueAskCount(t, database, issue.Key)

	// The close's ask-state write left the spec owed, and its settlement may store updates of its
	// own: it is done before the count the browser's edit is waited for against.
	settleNow(t, documentService, database, spec, settles)
	stored := storedUpdateCount(t, database, spec)
	peer.appendParagraph(t, ":::ask{#late-decision urgency=\"low\" multiple=\"false\"}\nWritten after the close's sweep?\n:::\n")
	peer.barrier(t)
	awaitStoredUpdates(t, database, spec, stored+1)
	if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	version := awaitSettledVersionHolding(t, handler, database, spec, "#late-decision", settles)

	if id := findBlockAsk(t, handler, issue.Key, spec, "late-decision"); id != "" {
		t.Fatalf("the block written after the close's sweep is ask %s, want no ask on a closed issue", id)
	}
	if got := askRowTexts(t, database, withdrawn, answered); !reflect.DeepEqual(got, rows) {
		t.Fatalf("the settlement after the close changed the asks:\n%v\nwant them as the close left them\n%v", got, rows)
	}
	if got := issueAskEventCount(t, database, issue.Key); got != askEvents {
		t.Fatalf("the settlement after the close appended %d ask events, want none", got-askEvents)
	}
	if got := issueAskCount(t, database, issue.Key); got != asks {
		t.Fatalf("the issue has %d asks after the settlement, want the %d the close left", got, asks)
	}
	requireWithdrawn(t, handler, issue.Key, withdrawn, alice)
	// An ask's state is held on its node, not in the document: the
	// newest version holds none of the seven attributes, and the asks member of the text an agent
	// reads holds the withdrawn decision resolved and the answered one answered from their rows,
	// and the block with no row resolved from the issue's close, since it opens no ask while the
	// issue is closed (docs.TextWithAsks).
	requireNoAnswerAttributes(t, "the newest version", version)
	text := awaitTextShows(t, handler, spec, "the decisions as the close left them", contains(
		`#withdrawn-decision state="resolved"`,
		`#answered-decision state="answered"`,
		`#late-decision state="resolved"`+"\n",
	), nil)
	if !strings.Contains(text, "Written after the close's sweep?") {
		t.Fatalf("the document's text reads:\n%s\nwant it to hold the block written after the close", text)
	}
}

// An ask block that lands in a closed issue's document after the close's sweep, and has no ask
// row, is resolved while the issue is closed - it opens no ask and gets no row - and the issue's
// reopen through PATCH makes it an open ask credited to its author (R2). alice's browser,
// connected before the close, writes the block. The resumption, run once the store holds the
// block, arms the document's settlement, which the test runs by moving the service's clock past
// it (awaitSettledOn), on the closed issue: the version holds the block with no state, since on a
// fleet of one build no stored version holds an ask's state, the asks member of the text an agent
// reads holds it resolved from the issue's close (docs.TextWithAsks), no ask row names it, and
// doc_ask_block_authors records its author. The document holds no block of an ask the close
// withdrew, so the reopen's ask-state write leaves the document's own markdown, as the writes to
// its live tree left it (liveTree), and its stored updates as they were, and the reopen marks it
// owing a settlement instead (docs.MarkReopenOwedAskDocuments). The settlement the resumption
// after the reopen arms opens the block's ask, credited to the recorded author, and the text an
// agent reads shows it open.
func TestAnAskBlockWithNoRowIsResolvedWhileClosedAndOpensAtTheReopen(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "An ask block across a close", "Context\n")
	spec := issue.PrimaryArtifactID
	settleNow(t, documentService, database, spec, settles)
	peer := connectBrowserPeer(t, documentService, spec)
	closeArtifactIssue(t, handler, issue.Key)

	settleNow(t, documentService, database, spec, settles)
	stored := storedUpdateCount(t, database, spec)
	peer.appendParagraph(t, ":::ask{#closed-decision urgency=\"med\" multiple=\"false\"}\nAsked while the issue is closed?\n:::\n")
	peer.barrier(t)
	awaitStoredUpdates(t, database, spec, stored+1)
	author := model.Actor{Kind: "user", ID: "alice"}
	if err := documentService.ResumeOwedSettlementsForTest(ctx, 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlements: %v", err)
	}
	version := awaitSettledVersionHolding(t, handler, database, spec, "#closed-decision", settles)
	if id := findBlockAsk(t, handler, issue.Key, spec, "closed-decision"); id != "" {
		t.Fatalf("the block written on the closed issue is ask %s, want no ask while the issue is closed", id)
	}
	requireNoAnswerAttributes(t, "the saved version", version)
	if !strings.Contains(version, `#closed-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the saved version reads:\n%s\nwant the block saved with no state: an ask's state is held on its node alone", version)
	}
	if recorded, ok := recordedAskAuthor(t, database, spec, "closed-decision"); !ok || !recorded.SameAs(author) {
		t.Fatalf("the block's recorded author is %+v (recorded %t), want %+v, whose browser wrote it", recorded, ok, author)
	}
	requireLiveText(t, handler, spec, `#closed-decision state="resolved"`+"\n")
	live := liveTree(t, documentService, spec)

	updates := storedUpdateCount(t, database, spec)
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if after := liveTree(t, documentService, spec); after == "" || after != live {
		t.Fatalf("the reopen's ask-state write changed the document:\n%s\nwant it as it was:\n%s", after, live)
	}
	if after := storedUpdateCount(t, database, spec); after != updates {
		t.Fatalf("the reopen's ask-state write stored %d updates, want none", after-updates)
	}
	if !documentOwesSettlement(t, database, spec) {
		t.Fatal("the reopen left the document owing no settlement, so nothing opens the block's ask")
	}

	if err := documentService.ResumeOwedSettlementsForTest(ctx, 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	opened := awaitSettledOn(t, "the reopened issue's settlement to open the block's ask (the ask last read)", func() (model.Ask, bool) {
		var ask model.Ask
		if id := findBlockAsk(t, handler, issue.Key, spec, "closed-decision"); id != "" {
			ask = readBlockAsk(t, handler, id)
		}
		return ask, ask.State == "open"
	}, settles)
	if !opened.Author.SameAs(author) {
		t.Fatalf("the block's ask is credited to %+v, want %+v, its recorded author", opened.Author, author)
	}
	requireLiveText(t, handler, spec, `#closed-decision state="open"`)
}
