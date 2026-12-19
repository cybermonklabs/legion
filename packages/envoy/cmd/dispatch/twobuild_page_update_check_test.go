//go:build twobuild

// The page update check beside an earlier build (DISPATCH_PREVIOUS_BUILD) on one database and one
// NATS:
//   - this tree applies, unchecked, an update outside the schema that an earlier build without the
//     check stored (skips in dispatch-two-builds-same where the earlier build already checks);
//   - the earlier build loads, compacts and serves a document whose parked page part this tree
//     stored with a marker, which this tree then still keeps apart and judges when P arrives;
//   - after this tree refuses a mixed frame's parked invalid part and rewrites the stored history,
//     the earlier build loads and serves the document with the valid part and without the list;
//   - the earlier build serves a room whose landing this tree committed before the landing's move
//     ran, lands and refuses parked parts there beside it, and leaves the landed part's rows and
//     markers for this tree's next load to move;
//   - two concurrent body-row deletions that break a table's count rule produce the same rooms,
//     real stored load and API answers on this tree as on the earlier build.
//
// Only the first row depends on the earlier build applying an out-of-schema page update unchecked,
// probed through a real document socket (previousBuildChecksPages); the others hold in either
// pairing and run in both.

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkedPageSettleEnv is the environment of every process of these rows: a settlement an hour
// after a change, so none writes a row a case compares.
var checkedPageSettleEnv = map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "1h"}

// previousBuildChecksPages sends, from a page of the running earlier build, an update that puts a
// list in a requirement into a document of its own, and answers whether the build refused it: its
// socket closed with the refusal code and the store held nothing of it. A build without the check
// stores it, and its API then reads the document as outside the schema.
func previousBuildChecksPages(t *testing.T, b *twoBuilds) bool {
	t.Helper()
	project := uniqueProjectKey(t, "PRB")
	b.previous().createProject(t, project, "Whether a build checks page updates")
	_, id := b.previous().createIssueIn(t, project, "The earlier build's page update check", checkedPageSeed)
	page := checkedPageRoom(t, b.previous(), id)
	base := checkedPageRoomDoc(t, page)
	update := checkedPageChild(t, checkedPageCopy(t, crdt.EncodeStateAsUpdateV1(base, nil), checkedPageInvalidClient), "requirement", "bullet_list")
	t.Logf("the %s's page sends a list in a requirement (%d bytes): %x", b.previousName(), len(update), update)
	if err := page.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send the update: %v", err)
	}
	refused := testwait.Until(t, "the earlier build to store the update or close the page", func() (bool, bool) {
		select {
		case <-page.Ended:
			return true, true
		default:
		}
		return false, checkedPageStoredHolds(t, b.database, id, checkedPageInvalidClient)
	})
	if refused {
		if code := page.CloseCode(); code != contracts.DocumentTooLargeCloseCode {
			t.Fatalf("the %s's page closed with %d, not the refusal: %s", b.previousName(), code, page.Ending())
		}
		requireCheckedPageSame(t, checkedPageStored(t, b.database, id), base, "the stored load after the earlier build's refusal")
		return true
	}
	if status, _ := checkedPageAPI(t, b.previous(), id); status == http.StatusOK {
		t.Fatalf("the %s stored a list in a requirement and still reads the document", b.previousName())
	}
	return false
}

// skipBesideAChecker skips a row whose earlier build checks page updates (previousBuildChecksPages).
func skipBesideAChecker(t *testing.T, b *twoBuilds) {
	t.Helper()
	if previousBuildChecksPages(t, b) {
		t.Skipf("the %s refuses a page's list in a requirement, so it is no build without the page update check, which this row runs beside: the multiprocess rows prove this tree's refusals", b.previousName())
	}
}

// startTwoBuildPair starts two processes of executable, serving web, on b's database and NATS, and
// returns both once healthy.
func startTwoBuildPair(t *testing.T, b *twoBuilds, executable twoBuildExecutable, web string) (*dispatchProcess, *dispatchProcess) {
	t.Helper()
	start := func() *dispatchProcess {
		options := b.options(checkedPageSettleEnv)
		options.WebDist = web
		p := executable.start(t, b.databaseURL(t), options)
		waitTwoBuildHealthy(t, p)
		return p
	}
	return start(), start()
}

// A page on the earlier build's process sends an update that puts a list in a requirement, which
// that build applies and stores. This tree's process applies it, unchecked, as the catch-up brings
// it: no refusal, no page closed, and its room equals its real stored load, which equals what the
// update leaves; the API of both builds reads the document as outside the schema.
func TestAHeadProcessAppliesAMainProcesssOutOfSchemaUpdateAsStored(t *testing.T) {
	b := newTwoBuilds(t)
	b.startPrevious(t, checkedPageSettleEnv)
	b.startCurrent(t, checkedPageSettleEnv)
	skipBesideAChecker(t, b)
	t.Logf("the earlier build is commit %s", b.build.commit)
	checkedPageLogBuild(t, b.previousName(), b.previous())
	checkedPageLogBuild(t, b.currentName(), b.current())
	project := uniqueProjectKey(t, "TRST")
	b.previous().createProject(t, project, "Durable updates")
	_, id := b.previous().createIssueIn(t, project, "This tree applies the earlier build's stored update", checkedPageSeed)
	earlierPage := checkedPageRoom(t, b.previous(), id)
	page := checkedPageRoom(t, b.current(), id)
	state := crdt.EncodeStateAsUpdateV1(checkedPageRoomDoc(t, earlierPage), nil)
	rows := logCheckedPageRows(t, b.database, id, "before the update")
	update := checkedPageChild(t, checkedPageCopy(t, state, checkedPageInvalidClient), "requirement", "bullet_list")
	want := checkedPageCopy(t, state, checkedPageControlClient)
	checkedPageApply(t, want, update)
	t.Logf("the earlier build's page sends (%d bytes): %x", len(update), update)
	if err := earlierPage.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send the update: %v", err)
	}
	awaitCheckedPageDoc(t, page.Doc, want, "this tree's page")
	room := checkedPageRoomDoc(t, page)
	requireCheckedPageSame(t, room, want, "this tree's room")
	stored := checkedPageStored(t, b.database, id)
	requireCheckedPageSame(t, room, stored, "this tree's room beside its real stored load")
	if after := logCheckedPageRows(t, b.database, id, "after the update"); len(after) == len(rows) {
		t.Fatal("the earlier build stored nothing of the update")
	}
	requireCheckedPageOpenPeer(t, page, "this tree's page")
	requireCheckedPageOpenPeer(t, earlierPage, "the earlier build's page")
	requireNoCheckedPageRefusal(t, id, b.current())
	previousStatus, previousCode := checkedPageAPI(t, b.previous(), id)
	currentStatus, currentCode := checkedPageAPI(t, b.current(), id)
	if previousStatus == http.StatusOK || previousStatus != currentStatus || previousCode != currentCode {
		t.Fatalf("the earlier build's API answers %d %s and this tree's %d %s, want one refusal of a document outside the schema",
			previousStatus, previousCode, currentStatus, currentCode)
	}
}

// This tree's process stores a page update U that parks on a predecessor P, with its marker. The
// earlier build then boots alone, its boot's compaction sweep folds the document's rows, U's
// bytes among them, into one row, and it serves the document without U's list. This tree boots
// again, loads the compacted history, still keeps U apart by its marker, which now names the
// folded row, and when a page sends P it refuses U, keeps the page open and removes U's client
// from the store.
func TestAMainProcessLoadsWhatTheHeadStoredWithAMarker(t *testing.T) {
	b := newTwoBuilds(t)
	current := b.startCurrent(t, checkedPageSettleEnv)
	t.Logf("the earlier build is commit %s", b.build.commit)
	checkedPageLogBuild(t, b.currentName(), current)
	ctx := context.Background()
	project := uniqueProjectKey(t, "MARK")
	current.createProject(t, project, "Markers beside an earlier build")
	_, id := current.createIssueIn(t, project, "The earlier build compacts a marked history", checkedPageSeed)
	page := checkedPageRoom(t, current, id)
	base := checkedPageRoomDoc(t, page)
	state := crdt.EncodeStateAsUpdateV1(base, nil)
	parking := checkedPageParked(t, state)
	t.Logf("U (%d bytes): %x\nP (%d bytes): %x", len(parking.invalid), parking.invalid, len(parking.predecessor), parking.predecessor)
	if err := page.Write(ygsync.EncodeUpdate(parking.invalid)); err != nil {
		t.Fatalf("send U: %v", err)
	}
	var markerVersion int64
	testwait.Until(t, "this tree to store U with its marker", func() (int64, bool) {
		if err := b.database.Pool.QueryRow(ctx, `select coalesce(min(version), 0) from doc_guarded_ranges where artifact_id = $1 and client = $2`, id, int64(checkedPageInvalidClient)).Scan(&markerVersion); err != nil {
			t.Fatalf("read U's marker version: %v", err)
		}
		return markerVersion, markerVersion > 0
	})
	rowsAfterU := checkedPageRows(t, b.database, id)
	// Write one ordinary edit after U so the earlier build's compaction folds U's marked row into
	// a higher version: the smallest-row-at-or-above rule must then map markerVersion to that row.
	checkedPageApply(t, page.Doc, parking.valid)
	if err := page.Write(ygsync.EncodeUpdate(parking.valid)); err != nil {
		t.Fatalf("send the edit after U: %v", err)
	}
	testwait.Until(t, "this tree to store the edit after U", func() (int, bool) {
		rows := checkedPageRows(t, b.database, id)
		return len(rows), len(rows) > len(rowsAfterU)
	})
	withValid := checkedPageCopy(t, state, checkedPageControlClient)
	checkedPageApply(t, withValid, parking.valid)
	rows := logCheckedPageRows(t, b.database, id, "once U parked and the later edit stored")
	requireCheckedPageSame(t, checkedPageRoomDoc(t, page), withValid, "this tree's room once U parked")
	requireCheckedPageOpenPeer(t, page, "the page that sent U")
	text := current.documentText(t, id)
	requireNoCheckedPageRefusal(t, id, current)
	stop(t, current)

	// The document's rows come of age, and nothing owes its settlement or holds this hour's sweep,
	// so the earlier build's boot sweep folds them, by its own code.
	for _, statement := range []string{
		`delete from doc_settlements_pending where artifact_id = $1`,
		`update doc_updates set created_at = now() - interval '1 hour' where artifact_id = $1`,
	} {
		if _, err := b.database.Pool.Exec(ctx, statement, id); err != nil {
			t.Fatalf("age the document's rows: %v", err)
		}
	}
	if _, err := b.database.Pool.Exec(ctx, `delete from duty_passes where lease = 'document-compaction'`); err != nil {
		t.Fatalf("free this hour's compaction sweep: %v", err)
	}
	earlier := b.startPrevious(t, checkedPageSettleEnv)
	checkedPageLogBuild(t, b.previousName(), earlier)
	folded := testwait.Until(t, "the earlier build's compaction sweep to fold the document", func() ([]checkedPageRow, bool) {
		folded := checkedPageRows(t, b.database, id)
		return folded, len(folded) == 1
	})
	logCheckedPageRows(t, b.database, id, "after the earlier build's compaction")
	if folded[0].version != rows[len(rows)-1].version || folded[0].version <= markerVersion {
		t.Fatalf("the compaction folded the rows into version %d (marker at %d), want the head %d above the marker", folded[0].version, markerVersion, rows[len(rows)-1].version)
	}
	if !checkedPageHasClient(t, folded[0].update, checkedPageInvalidClient) {
		t.Fatal("the earlier build's compaction dropped U's bytes")
	}
	var named int64
	if err := b.database.Pool.QueryRow(ctx, `
		select min(u.version) from doc_guarded_ranges g
		join doc_updates u on u.artifact_id = g.artifact_id and u.version >= g.version
		where g.artifact_id = $1 and g.client = $2`, id, int64(checkedPageInvalidClient)).Scan(&named); err != nil {
		t.Fatalf("read the row U's marker names: %v", err)
	}
	if named != folded[0].version {
		t.Fatalf("U's marker names row %d, want the folded row %d", named, folded[0].version)
	}
	earlierPage := checkedPageRoom(t, earlier, id)
	requireCheckedPageSame(t, checkedPageRoomDoc(t, earlierPage), withValid, "the earlier build's room")
	if got := earlier.documentText(t, id); got != text {
		t.Fatalf("the earlier build reads the document as %q, want %q", got, text)
	}
	stop(t, earlier)

	current = b.startCurrent(t, checkedPageSettleEnv)
	sender := checkedPageRoom(t, current, id)
	observer := checkedPageRoom(t, current, id)
	requireCheckedPageSame(t, checkedPageRoomDoc(t, observer), withValid, "this tree's room on the compacted history")
	requireCheckedPageSame(t, checkedPageStored(t, b.database, id), withValid, "the real stored load of the compacted history")
	want := checkedPageCopy(t, state, checkedPageControlClient)
	checkedPageApply(t, want, parking.valid, parking.predecessor)
	checkedPageApply(t, sender.Doc, parking.predecessor)
	if err := sender.Write(ygsync.EncodeUpdate(parking.predecessor)); err != nil {
		t.Fatalf("send P: %v", err)
	}
	testwait.Until(t, "P to be durable before comparing a fresh stored load", func() (bool, bool) {
		stored := checkedPageStoredHolds(t, b.database, id, checkedPagePredecessorClient)
		return stored, stored
	})
	awaitCheckedPageDoc(t, observer.Doc, want, "this tree's page once P arrived")
	requireCheckedPageSame(t, checkedPageRoomDoc(t, observer), want, "this tree's room once P arrived")
	testwait.Until(t, "the refusal to remove U's client from the store", func() (bool, bool) {
		holds := checkedPageStoredHolds(t, b.database, id, checkedPageInvalidClient)
		return holds, !holds
	})
	logCheckedPageRows(t, b.database, id, "after the refusal")
	requireCheckedPageSame(t, checkedPageStored(t, b.database, id), want, "the real stored load after the refusal")
	requireCheckedPageOpenPeer(t, sender, "the page that sent P")
	if got := current.documentText(t, id); !strings.Contains(got, checkedPageValidPart) || !strings.Contains(got, checkedPagePredecessorText) {
		t.Fatalf("this tree reads the document as %q, want both the valid edit and P's text", got)
	}
	fields := checkedPageOneLog(t, id, checkedPageParkedLog, "bullet_list", current)
	if fields["clock"] != "0" {
		t.Fatalf("the refusal line names clock %q, want U's first clock, 0: %v", fields["clock"], fields)
	}
}

// This tree's process receives the mixed frame (a valid edit and a parked invalid list), then its
// predecessor P: it keeps the valid edit, refuses the parked list and rewrites the stored history
// without the refused client's structs. The earlier build then boots alone on the same database
// and loads and serves the document through both the API and a page's socket, with the valid edit
// and P and without the list.
func TestAMainProcessServesWhatTheHeadRewroteAfterAParkedRefusal(t *testing.T) {
	b := newTwoBuilds(t)
	current := b.startCurrent(t, checkedPageSettleEnv)
	t.Logf("the earlier build is commit %s", b.build.commit)
	checkedPageLogBuild(t, b.currentName(), current)
	ctx := context.Background()
	project := uniqueProjectKey(t, "RWRT")
	current.createProject(t, project, "Rewritten history for an earlier build")
	_, id := current.createIssueIn(t, project, "The earlier build serves rewritten history", checkedPageSeed)
	sender := checkedPageRoom(t, current, id)
	supplier := checkedPageRoom(t, current, id)
	observer := checkedPageRoom(t, current, id)
	state := crdt.EncodeStateAsUpdateV1(checkedPageRoomDoc(t, sender), nil)
	parking := checkedPageParked(t, state)
	t.Logf("mixed (%d bytes): %x\nP (%d bytes): %x", len(parking.mixed), parking.mixed, len(parking.predecessor), parking.predecessor)
	if err := sender.Write(ygsync.EncodeUpdate(parking.mixed)); err != nil {
		t.Fatalf("send the mixed frame: %v", err)
	}
	withValid := checkedPageCopy(t, state, checkedPageControlClient)
	checkedPageApply(t, withValid, parking.valid)
	awaitCheckedPageDoc(t, observer.Doc, withValid, "this tree's observer once the mixed frame parked")
	testwait.Until(t, "this tree to store the parked list with its marker", func() (int, bool) {
		var markers int
		if err := b.database.Pool.QueryRow(ctx, `select count(*) from doc_guarded_ranges where artifact_id = $1 and client = $2`, id, int64(checkedPageInvalidClient)).Scan(&markers); err != nil {
			t.Fatalf("read the parked list's markers: %v", err)
		}
		return markers, markers > 0
	})
	logCheckedPageRows(t, b.database, id, "once the mixed frame parked")
	if !checkedPageStoredHolds(t, b.database, id, checkedPageInvalidClient) {
		t.Fatal("no stored row holds the parked list's client once its marker is stored")
	}
	requireNoCheckedPageRefusal(t, id, current)

	want := checkedPageCopy(t, state, checkedPageControlClient)
	checkedPageApply(t, want, parking.valid, parking.predecessor)
	checkedPageApply(t, supplier.Doc, parking.predecessor)
	if err := supplier.Write(ygsync.EncodeUpdate(parking.predecessor)); err != nil {
		t.Fatalf("send P: %v", err)
	}
	awaitCheckedPageDoc(t, observer.Doc, want, "this tree's observer once P arrived")
	requireCheckedPageSame(t, checkedPageRoomDoc(t, observer), want, "this tree's room once P arrived")
	testwait.Until(t, "the refusal to rewrite the stored history without the refused client", func() (bool, bool) {
		holds := checkedPageStoredHolds(t, b.database, id, checkedPageInvalidClient)
		return holds, !holds
	})
	logCheckedPageRows(t, b.database, id, "after the durable refusal")
	requireCheckedPageOpenPeer(t, supplier, "the page that sent P")
	fields := checkedPageOneLog(t, id, checkedPageParkedLog, "bullet_list", current)
	if fields["clock"] != "0" {
		t.Fatalf("the refusal line names clock %q, want the parked list's first clock, 0: %v", fields["clock"], fields)
	}
	headText := current.documentText(t, id)
	if !strings.Contains(headText, checkedPageValidPart) || !strings.Contains(headText, checkedPagePredecessorText) {
		t.Fatalf("this tree reads the document as %q, want the valid part and P's text", headText)
	}
	stop(t, current)

	earlier := b.startPrevious(t, checkedPageSettleEnv)
	checkedPageLogBuild(t, b.previousName(), earlier)
	earlierPage := checkedPageRoom(t, earlier, id)
	requireCheckedPageSame(t, checkedPageRoomDoc(t, earlierPage), want, "the earlier build's room on the rewritten history")
	requireCheckedPageOpenPeer(t, earlierPage, "the earlier build's page")
	if got := earlier.documentText(t, id); got != headText {
		t.Fatalf("the earlier build's API reads %q, want %q, as this tree reads it", got, headText)
	}
	if checkedPageStoredHolds(t, b.database, id, checkedPageInvalidClient) {
		t.Fatal("a stored row still holds a struct of the refused client")
	}
}

// The clients of TestAMainProcessBetweenALandingAndItsMoveLeavesTheLandedPartAlone: in each of its
// two rounds a predecessor, and a client typing into what that predecessor creates.
const (
	movedPredecessorClient   crdt.ClientID = 73011
	movedTypistClient        crdt.ClientID = 73012
	earlierPredecessorClient crdt.ClientID = 73013
	earlierTypistClient      crdt.ClientID = 73014
)

// guardedMoveRound is a predecessor that appends a requirement holding a paragraph of text, an edit
// typing into that paragraph, which parks without the predecessor and lands with it, and a list put
// into that requirement by checkedPageInvalidClient, which parks too and is refused once the
// predecessor arrives.
type guardedMoveRound struct {
	predecessor, typed, invalid []byte
}

// guardedMoveRoundFrom builds a guardedMoveRound on state, a state the room holds: the predecessor
// by client predecessor, with block id block and text, and the typed edit by client typist.
func guardedMoveRoundFrom(t *testing.T, state []byte, predecessor, typist crdt.ClientID, block, text string) guardedMoveRound {
	t.Helper()
	writer := checkedPageCopy(t, state, predecessor)
	fragment := writer.GetXmlFragment("prosemirror")
	requirement := crdt.NewYXmlElement("requirement")
	round := guardedMoveRound{predecessor: docspeer.Transact(writer, func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, fragment.Len(), requirement)
		requirement.SetAttribute(txn, pmdoc.BlockIDAttr, block)
		paragraph := crdt.NewYXmlElement("paragraph")
		requirement.InsertElement(txn, 0, paragraph)
		content := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, content)
		content.Insert(txn, 0, text, nil)
	})}
	after := crdt.EncodeStateAsUpdateV1(writer, nil)
	typing := checkedPageCopy(t, after, typist)
	typed := crafted.FirstText(&guardedMoveRequirement(t, typing).YXmlFragment)
	round.typed = docspeer.Transact(typing, func(txn *crdt.Transaction) { typed.Insert(txn, typed.Len(), " Typed.", nil) })
	listing := checkedPageCopy(t, after, checkedPageInvalidClient)
	target := guardedMoveRequirement(t, listing)
	round.invalid = docspeer.Transact(listing, func(txn *crdt.Transaction) {
		target.InsertElement(txn, target.Len(), crdt.NewYXmlElement("bullet_list"))
	})
	return round
}

// guardedMoveRequirement is doc's last block, which a guardedMoveRound's predecessor appended.
func guardedMoveRequirement(t *testing.T, doc *crdt.Doc) *crdt.YXmlElement {
	t.Helper()
	children := doc.GetXmlFragment("prosemirror").Children()
	requirement, ok := children[len(children)-1].(*crdt.YXmlElement)
	if !ok || requirement.NodeName != "requirement" {
		t.Fatalf("the predecessor's requirement is not the document's last block: %s", doc.GetXmlFragment("prosemirror").ToXML())
	}
	return requirement
}

// guardedMoveMarker is one doc_guarded_ranges row.
type guardedMoveMarker struct {
	version, client, clock, length int64
}

// guardedMoveMarkers is every marker of the document's client, in key order.
func guardedMoveMarkers(t *testing.T, db *store.Store, id string, client crdt.ClientID) []guardedMoveMarker {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select version, client, clock, length from doc_guarded_ranges where artifact_id = $1 and client = $2 order by version, clock`, id, int64(client))
	if err != nil {
		t.Fatalf("read the markers of client %d: %v", client, err)
	}
	defer rows.Close()
	var markers []guardedMoveMarker
	for rows.Next() {
		var marker guardedMoveMarker
		if err := rows.Scan(&marker.version, &marker.client, &marker.clock, &marker.length); err != nil {
			t.Fatalf("read a marker of client %d: %v", client, err)
		}
		markers = append(markers, marker)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the markers of client %d: %v", client, err)
	}
	return markers
}

// guardedMoveRowBytes is rows' bytes by version.
func guardedMoveRowBytes(rows []checkedPageRow) map[int64][]byte {
	updates := make(map[int64][]byte, len(rows))
	for _, row := range rows {
		updates[row.version] = row.update
	}
	return updates
}

// This tree's process lands a page's parked edit V once its predecessor P arrives: the landing's row
// commits with V's markers standing, and the landing's move then takes V's bytes out of the row that
// guarded them and drops the markers. An earlier build serves the room between the two when this
// tree's process ends after the commit; the test puts that state back, by the row bytes and markers
// the move changed. The earlier build then serves the document with V, lands a second parked edit in
// the same room and refuses a parked list there, and it neither refuses V's client nor rewrites a
// row this tree stored, other than as the move does where the earlier build has the move. This tree,
// booted again, finishes any move left at the room's load, which leaves the rows as the move left
// them the first time.
func TestAMainProcessBetweenALandingAndItsMoveLeavesTheLandedPartAlone(t *testing.T) {
	b := newTwoBuilds(t)
	current := b.startCurrent(t, checkedPageSettleEnv)
	t.Logf("the earlier build is commit %s", b.build.commit)
	checkedPageLogBuild(t, b.currentName(), current)
	ctx := context.Background()
	project := uniqueProjectKey(t, "MOVE")
	current.createProject(t, project, "A landing's move beside an earlier build")
	_, id := current.createIssueIn(t, project, "The earlier build meets a landing before its move", checkedPageSeed)
	sender := checkedPageRoom(t, current, id)
	observer := checkedPageRoom(t, current, id)
	state := crdt.EncodeStateAsUpdateV1(checkedPageRoomDoc(t, sender), nil)
	first := guardedMoveRoundFrom(t, state, movedPredecessorClient, movedTypistClient, "moved-requirement", "Moved.")
	if err := sender.Write(ygsync.EncodeUpdate(first.typed)); err != nil {
		t.Fatalf("send V: %v", err)
	}
	markers := testwait.Until(t, "this tree to store V with its markers", func() ([]guardedMoveMarker, bool) {
		markers := guardedMoveMarkers(t, b.database, id, movedTypistClient)
		return markers, len(markers) > 0
	})
	parked := logCheckedPageRows(t, b.database, id, "once V parked")
	want := checkedPageCopy(t, state, checkedPageControlClient)
	checkedPageApply(t, want, first.predecessor, first.typed)
	checkedPageApply(t, sender.Doc, first.predecessor)
	if err := sender.Write(ygsync.EncodeUpdate(first.predecessor)); err != nil {
		t.Fatalf("send P: %v", err)
	}
	awaitCheckedPageDoc(t, observer.Doc, want, "this tree's observer once P arrived")
	testwait.Until(t, "this tree's move to drop V's markers", func() (int, bool) {
		left := len(guardedMoveMarkers(t, b.database, id, movedTypistClient))
		return left, left == 0
	})
	moved := guardedMoveRowBytes(logCheckedPageRows(t, b.database, id, "once V landed and its move ran"))
	requireNoCheckedPageRefusal(t, id, current)
	stop(t, current)

	// The move rewrites only rows stored before the landing, so the state between the landing's
	// commit and the move is those rows' bytes from before it, with V's markers.
	var rewritten []int64
	for _, row := range parked {
		if bytes.Equal(moved[row.version], row.update) {
			continue
		}
		rewritten = append(rewritten, row.version)
		if _, err := b.database.Pool.Exec(ctx, `update doc_updates set update = $3 where artifact_id = $1 and version = $2`, id, row.version, row.update); err != nil {
			t.Fatalf("put back row %d as it stood before the move: %v", row.version, err)
		}
	}
	if len(rewritten) == 0 {
		t.Fatal("the move rewrote no row stored before the landing")
	}
	for _, marker := range markers {
		if _, err := b.database.Pool.Exec(ctx, `insert into doc_guarded_ranges (artifact_id, version, client, clock, length) values ($1, $2, $3, $4, $5)`,
			id, marker.version, marker.client, marker.clock, marker.length); err != nil {
			t.Fatalf("put back V's marker %+v: %v", marker, err)
		}
	}
	between := logCheckedPageRows(t, b.database, id, "put back between the landing and its move")
	landed := slices.ContainsFunc(between, func(row checkedPageRow) bool {
		return row.version > parked[len(parked)-1].version && checkedPageHasClient(t, row.update, movedTypistClient)
	})
	if !landed {
		t.Fatal("no row this tree stored at the landing holds V")
	}
	requireCheckedPageSame(t, checkedPageStored(t, b.database, id), want, "this tree's stored load between the landing and its move")

	earlier := b.startPrevious(t, checkedPageSettleEnv)
	checkedPageLogBuild(t, b.previousName(), earlier)
	earlierSender := checkedPageRoom(t, earlier, id)
	earlierObserver := checkedPageRoom(t, earlier, id)
	requireCheckedPageSame(t, checkedPageRoomDoc(t, earlierObserver), want, "the earlier build's room between the landing and its move")
	second := guardedMoveRoundFrom(t, crdt.EncodeStateAsUpdateV1(want, nil), earlierPredecessorClient, earlierTypistClient, "earlier-requirement", "Earlier.")
	for _, frame := range [][]byte{second.typed, second.invalid} {
		if err := earlierSender.Write(ygsync.EncodeUpdate(frame)); err != nil {
			t.Fatalf("send a parked edit to the earlier build: %v", err)
		}
	}
	testwait.Until(t, "the earlier build to store both parked edits with their markers", func() (bool, bool) {
		stored := len(guardedMoveMarkers(t, b.database, id, earlierTypistClient)) > 0 && len(guardedMoveMarkers(t, b.database, id, checkedPageInvalidClient)) > 0
		return stored, stored
	})
	checkedPageApply(t, want, second.predecessor, second.typed)
	checkedPageApply(t, earlierSender.Doc, second.predecessor)
	if err := earlierSender.Write(ygsync.EncodeUpdate(second.predecessor)); err != nil {
		t.Fatalf("send the earlier build's predecessor: %v", err)
	}
	awaitCheckedPageDoc(t, earlierObserver.Doc, want, "the earlier build's observer once its predecessor arrived")
	checkedPageOneLog(t, id, checkedPageParkedLog, "bullet_list", earlier)
	if lines := earlier.logLines(checkedPageImmediateLog, "room="+id); len(lines) > 0 {
		t.Fatalf("the earlier build refused a page's update at its apply: %q", lines)
	}
	testwait.Until(t, "the earlier build to land its edit and take the refused list out of the store", func() (bool, bool) {
		done := len(guardedMoveMarkers(t, b.database, id, earlierTypistClient)) == 0 && !checkedPageStoredHolds(t, b.database, id, checkedPageInvalidClient)
		return done, done
	})
	requireCheckedPageSame(t, checkedPageRoomDoc(t, earlierObserver), want, "the earlier build's room once it landed and refused")
	requireCheckedPageOpenPeer(t, earlierSender, "the earlier build's page")
	earlierText := earlier.documentText(t, id)
	stop(t, earlier)

	// An earlier build without the move leaves V's rows and markers as this tree left them. One
	// with it, as the same-build pairing's is, finishes the move at its own load: the rows the move
	// rewrote then hold what this tree's move left, and no marker of V stands. Either way no other
	// row this tree stored changed.
	kept := guardedMoveRowBytes(logCheckedPageRows(t, b.database, id, "once the earlier build landed, refused and stopped"))
	standing := guardedMoveMarkers(t, b.database, id, movedTypistClient)
	movedByEarlier := len(standing) == 0
	if !movedByEarlier && !slices.Equal(standing, markers) {
		t.Fatalf("V's markers are %+v once the earlier build ran, want %+v as this tree left them, or none", standing, markers)
	}
	t.Logf("the earlier build left V's markers standing: %t", !movedByEarlier)
	for _, row := range between {
		expected := row.update
		if movedByEarlier && slices.Contains(rewritten, row.version) {
			expected = moved[row.version]
		}
		if update, ok := kept[row.version]; !ok || !bytes.Equal(update, expected) {
			t.Fatalf("the earlier build rewrote or removed row %d, which this tree stored before the move ran (V's markers standing: %t)", row.version, !movedByEarlier)
		}
	}

	current = b.startCurrent(t, checkedPageSettleEnv)
	reader := checkedPageRoom(t, current, id)
	testwait.Until(t, "this tree's load of the room to finish V's move", func() (int, bool) {
		left := len(guardedMoveMarkers(t, b.database, id, movedTypistClient))
		return left, left == 0
	})
	finished := guardedMoveRowBytes(logCheckedPageRows(t, b.database, id, "once this tree's load finished the move"))
	for _, version := range rewritten {
		if !bytes.Equal(finished[version], moved[version]) {
			t.Fatalf("row %d holds %x once this tree's load finished the move, want %x, as the move left it before the earlier build ran", version, finished[version], moved[version])
		}
	}
	requireCheckedPageSame(t, checkedPageRoomDoc(t, reader), want, "this tree's room once its load finished the move")
	requireCheckedPageSame(t, checkedPageStored(t, b.database, id), want, "this tree's stored load once its load finished the move")
	if got := current.documentText(t, id); got != earlierText {
		t.Fatalf("this tree reads the document as %q once its move ran, want %q, as the earlier build read it", got, earlierText)
	}
	requireNoCheckedPageRefusal(t, id, current)
}

// checkedPageBlockID is the blockId attribute of an element's XML, which two documents seeded
// apart hold different values of.
var checkedPageBlockID = regexp.MustCompile(` ` + pmdoc.BlockIDAttr + `="[^"]*"`)

// checkedPageNormalizedXML is doc's XML with generated block IDs stripped, for comparing two
// documents seeded apart.
func checkedPageNormalizedXML(doc *crdt.Doc) string {
	return checkedPageBlockID.ReplaceAllString(doc.GetXmlFragment("prosemirror").ToXML(), "")
}

// checkedPageDeletions is what the two concurrent row deletions give on one pair of processes:
// the tree of each room and of the real stored load, each with block IDs stripped, and each
// process's API answer.
type checkedPageDeletions struct {
	roomA, roomB, stored string
	apiA, apiB           string
}

// Two concurrent body-row deletions that break a table's count rule produce the same rooms, real
// stored load and API answers on two processes of this tree as on two processes of the earlier
// build, both on one process and across two processes.
func TestTwoConcurrentRowDeletionsMatchTheEarlierBuild(t *testing.T) {
	b := newTwoBuilds(t)
	t.Logf("the earlier build is commit %s", b.build.commit)
	head := runTwoBuildRowDeletionVariants(t, b, "this-tree", b.currentName(), b.executable, "")
	earlier := runTwoBuildRowDeletionVariants(t, b, "earlier-build", b.previousName(), b.build.executable(), b.build.path("web"))
	for _, twoProcesses := range []bool{false, true} {
		got, headRan := head[twoProcesses]
		want, earlierRan := earlier[twoProcesses]
		if headRan && earlierRan && got != want {
			t.Errorf("two-processes=%t: the deletions give %+v on this tree and %+v on the %s", twoProcesses, got, want, b.previousName())
		}
	}
}

// runTwoBuildRowDeletionVariants runs, in a subtest named label, both variants of the deletions
// (runTwoBuildRowDeletions), each in a subtest of its own and on a document of its own, on one
// pair of processes of executable, serving web, which name names, and then stops the pair. It
// answers what each variant that ran to its end gave, by twoProcesses.
func runTwoBuildRowDeletionVariants(t *testing.T, b *twoBuilds, label, name string, executable twoBuildExecutable, web string) map[bool]checkedPageDeletions {
	t.Helper()
	gave := map[bool]checkedPageDeletions{}
	t.Run(label, func(t *testing.T) {
		a, other := startTwoBuildPair(t, b, executable, web)
		checkedPageLogBuild(t, name, a)
		for _, twoProcesses := range []bool{false, true} {
			t.Run(fmt.Sprintf("two-processes=%t", twoProcesses), func(t *testing.T) {
				gave[twoProcesses] = runTwoBuildRowDeletions(t, b.database, a, other, twoProcesses)
			})
		}
		stop(t, a, other)
	})
	return gave
}

// runTwoBuildRowDeletions sends the two individually valid body-row deletions on a and b (both on
// a when !twoProcesses, one on each when twoProcesses), requires no close and no refusal, and
// returns the normalized trees and API answers for cross-build comparison.
func runTwoBuildRowDeletions(t *testing.T, db *store.Store, a, b *dispatchProcess, twoProcesses bool) checkedPageDeletions {
	t.Helper()
	project := uniqueProjectKey(t, "ROWD")
	a.createProject(t, project, "Concurrent row deletions")
	_, id := a.createIssueIn(t, project, "Two concurrent body-row deletions", checkedPageTableSeed)
	first := checkedPageRoom(t, a, id)
	target := a
	if twoProcesses {
		target = b
	}
	second := checkedPageRoom(t, target, id)
	// Admitted before the deletions: a socket admitted after them is refused for the header-only
	// table on either build.
	rooms := []*docstest.Peer{checkedPageRoom(t, a, id), checkedPageRoom(t, b, id)}
	state := crdt.EncodeStateAsUpdateV1(checkedPageRoomDoc(t, first), nil)
	updates, want := checkedPageBuildRowDeletions(t, state)
	rows := logCheckedPageRows(t, db, id, "before the deletions")
	for i, page := range []*docstest.Peer{first, second} {
		t.Logf("deletion %d (%d bytes): %x", i+1, len(updates[i]), updates[i])
		checkedPageApply(t, page.Doc, updates[i])
		if err := page.Write(ygsync.EncodeUpdate(updates[i])); err != nil {
			t.Fatalf("send deletion %d: %v", i+1, err)
		}
	}
	for i, room := range rooms {
		label := []string{"A", "B"}[i]
		testwait.Until(t, "the room on "+label+" to hold both deletions without closing a page", func() (string, bool) {
			for j, page := range []*docstest.Peer{first, second, room} {
				select {
				case <-page.Ended:
					t.Fatalf("page %d closed during the concurrent deletions: %s", j, page.Ending())
				default:
				}
			}
			return checkedPageCaughtUp(room.Doc, want)
		})
	}
	var got checkedPageDeletions
	for i, room := range rooms {
		doc := checkedPageRoomDoc(t, room)
		requireCheckedPageSame(t, doc, want, fmt.Sprintf("the room on %s", []string{"A", "B"}[i]))
		requireCheckedPageOpenPeer(t, room, "the room's page")
		if i == 0 {
			got.roomA = checkedPageNormalizedXML(doc)
		} else {
			got.roomB = checkedPageNormalizedXML(doc)
		}
	}
	for i, page := range []*docstest.Peer{first, second} {
		awaitCheckedPageDoc(t, page.Doc, want, fmt.Sprintf("sender %d's document", i+1))
		requireCheckedPageOpenPeer(t, page, fmt.Sprintf("sender %d", i+1))
	}
	stored := checkedPageStored(t, db, id)
	requireCheckedPageSame(t, stored, want, "the real stored load")
	got.stored = checkedPageNormalizedXML(stored)
	if after := logCheckedPageRows(t, db, id, "after the deletions"); len(after) == len(rows) {
		t.Fatal("the deletions were not stored")
	}
	requireNoCheckedPageRefusal(t, id, a, b)
	statusA, codeA := checkedPageAPI(t, a, id)
	statusB, codeB := checkedPageAPI(t, b, id)
	got.apiA, got.apiB = fmt.Sprintf("%d %s", statusA, codeA), fmt.Sprintf("%d %s", statusB, codeB)
	t.Logf("the deletions give %+v", got)
	return got
}
