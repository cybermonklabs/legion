//go:build twobuild

// The room-writer half of the two-build suite: the document's advisory lock between a browser
// batch of each build. This build takes that lock for the length of its append's transaction
// (docs' lockRoomTxStatement, `select pg_advisory_xact_lock(hashtext($1))`), where the build
// before takes the session-level form on its room-appends connection and gives it back after the
// commit. The key is the same on both, hashtext(<document id>), so a batch of either build waits
// for the other's, which is what keeps two builds of a rolling release from appending to one
// document's history at once (internal/dispatch/docs/persistence.go, lockRoomTxStatement).
// twobuild_harness_test.go holds the harness the builds start with, and twobuild_documents_test.go
// the pages, the documents and the socket a page opens.

package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// roomAppendsApplication is the application_name the connections of a document room's batches
// carry on either build: the room-appends pool sets it on its own connections (store's
// roomAppendsApplicationName, the pools table of cmd/dispatch/README.md). It is what tells a
// room's batch from every other backend of the same process - a settlement's, a live write's, a
// load's - which run on other pools.
const roomAppendsApplication = "dispatch-room-appends"

// appendInsertStatement matches the statement a room's batch of either build stands in while it
// writes its run: the one insert into doc_updates both builds make (docs'
// appendUpdatesStatement). A batch blocked there holds the document's room lock already.
var appendInsertStatement = regexp.MustCompile(`insert into doc_updates`)

// transactionRoomLockStatement matches the statement this build's room batch waits for the
// document's lock in: the transaction-level advisory lock its opening pipeline takes right after
// its begin (docs' lockRoomTxStatement). A batch of the build before takes the session-level
// form, pg_advisory_lock, before its transaction, so a room-appends backend waiting in this
// statement is this build's.
var transactionRoomLockStatement = regexp.MustCompile(`pg_advisory_xact_lock`)

// roomWriterWait is how long the row waits for the previous build's batch to reach its insert and
// queue on the artifact row the test holds: a keystroke waits at most 50 ms in the room for the
// keystrokes after it and then queues for one of the room-appends pool's connections, so the
// whole way there is milliseconds on an idle machine. The bound is long enough that a loaded CI
// runner still makes it, and far shorter than the suite's -timeout, so a batch that never gets
// there fails this row rather than hanging the binary.
const roomWriterWait = 60 * time.Second

// The seed document both builds then type into, and what either build renders it as.
const (
	roomWriterSeed   = "Both builds batch this room"
	roomWriterRender = roomWriterSeed + "\n"
)

// One document, one browser batch of each build, and the document's advisory lock between them.
//
// The test holds the document's artifact row (`select id from artifacts where id = $1 for
// update`) on a connection of its own. A paragraph typed on the previous build's page makes that
// build's room batch take the document's lock and go for its insert into doc_updates, whose
// foreign key to artifacts waits for the row the test holds: that backend is then holding the
// room's lock and waiting on the test (pg_locks, read as docs/testing.md's "A test reads a lock
// wait from pg_locks" says). A paragraph typed on this build's page then makes this build's room
// batch wait for that very lock, behind that backend, which pg_blocking_pids names. The test lets
// the row go, and both builds' paragraphs are in the stored history and in what either build
// serves.
//
// While the two are held apart the stored history holds neither paragraph: a writer that took no
// lock of the other build's would have stored its own by then.
//
// The two batches are the two builds' room writers because a batch takes no other lock first: it
// goes straight for the document's lock and its insert, where an API edit of either build takes
// the document's owner lock before it (the issue's row or its owner lock), which the artifact row
// this test holds would queue it on before it ever reached the room. So the row needs a page
// each build admits writable, and skips where the fleet admits none (a release that raises the
// document schema manifest, admittedScope in twobuild_documents_test.go).
func TestTwoBuildsRoomWritersExcludeEachOther(t *testing.T) {
	builds := newTwoBuilds(t)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	sides := builds.documentSides(t)
	previous, current := sides[0], sides[1]

	fleet := builds.fleet(t)
	previousScope, currentScope := admittedScope(previous, previous, fleet), admittedScope(current, current, fleet)
	if previousScope != writableScope || currentScope != writableScope {
		t.Skipf("with both builds live the fleet reads schema version %d and creates up to %d, so it admits the %s's own page %s and this build's own page %s (admittedScope). A release that raises the document schema manifest holds every page read-only until the build before has left the fleet, so neither build's room takes a browser update to batch while they run together, and the two builds' room writers of such a release are their API edits, which TestTwoBuildsReadAndEditEachOthersDocuments drives.",
			fleet.minVersion, fleet.maxCreatable, builds.previousName(), previousScope, currentScope)
	}

	ctx := context.Background()
	project := uniqueProjectKey(t, "ROOM")
	current.process.createProject(t, project, "Two builds, one room")
	_, artifactID := createDocument(t, current.process, project, "Both builds batch its room", roomWriterRender)
	// The create's own settlement has run by now, so no settlement of this document is on its way
	// to the room's lock while the row holds the two batches apart.
	waitForSettled(t, builds, artifactID)

	previousEditor := openPageEditor(t, previous.process, artifactID, previous.page, roomWriterRender)
	currentEditor := openPageEditor(t, current.process, artifactID, current.page, roomWriterRender)

	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var held string
	if err := holder.QueryRow(ctx, `select id from artifacts where id = $1 for update`, artifactID).Scan(&held); err != nil {
		t.Fatalf("hold the document's artifact row: %v", err)
	}
	if held != artifactID {
		t.Fatalf("the row the test holds is artifact %s, want the document %s", held, artifactID)
	}
	classid, objid := roomLockKey(t, builds.database, artifactID)

	previousParagraph := "Typed on the " + previous.name + "."
	typeParagraph(t, previousEditor, previousParagraph)
	previousPID, previousStatement := queuedBackend(t, builds.database, holder, roomAppendsApplication, appendInsertStatement, roomWriterWait)
	if !holdsRoomLock(t, builds.database, previousPID, classid, objid) {
		t.Fatalf("the %s's room batch, backend %d, waits for the artifact row the test holds in %q, but holds no advisory lock on the document's key: a batch that reached its insert has taken the document's room lock",
			builds.previousName(), previousPID, previousStatement)
	}
	t.Logf("the %s's room batch holds the document's room lock on backend %d and waits for the artifact row the test holds, in %q",
		builds.previousName(), previousPID, previousStatement)

	currentParagraph := "Typed on the " + current.name + "."
	typeParagraph(t, currentEditor, currentParagraph)
	currentPID, currentStatement := waitForRoomLockWaiterBehind(t, builds.database, previousPID, classid, objid)
	t.Logf("this build's room batch waits for the document's room lock on backend %d, behind the %s's backend %d, in %q",
		currentPID, builds.previousName(), previousPID, currentStatement)

	if stored := storedDocumentText(t, builds, artifactID); strings.Contains(stored, previousParagraph) || strings.Contains(stored, currentParagraph) {
		t.Fatalf("with both builds' batches held apart, the document's stored history already renders\n%q\nwant neither %q nor %q in it: the %s's batch has not committed and this build's has not taken the lock",
			stored, previousParagraph, currentParagraph, builds.previousName())
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	holdsBoth := func(text string) bool {
		return strings.Contains(text, previousParagraph) && strings.Contains(text, currentParagraph)
	}
	stored := testwait.Until(t, "both builds' paragraphs to stand in the document's stored history (its last render)", func() (string, bool) {
		text := storedDocumentText(t, builds, artifactID)
		return text, holdsBoth(text)
	})
	t.Logf("once the artifact row was let go, both builds' batches committed and the stored history renders\n%s", stored)
	for _, side := range []documentSide{previous, current} {
		testwait.Until(t, "the "+side.name+" to serve the document holding both builds' paragraphs (its last render)", func() (string, bool) {
			text := side.process.documentText(t, artifactID)
			return text, holdsBoth(text)
		})
	}
}

// typeParagraph appends paragraph to the editor's copy of the document as its last block, in one
// keystroke's transaction, and sends the room the update it made, as a person typing it does
// (replaceText, which types over a paragraph that is there). The room takes it, batches it with
// whatever follows and appends it to the stored history.
func typeParagraph(t *testing.T, editor *docstest.Peer, paragraph string) {
	t.Helper()
	typed, err := pmdoc.Parse(paragraph + "\n")
	if err != nil {
		t.Fatalf("parse the paragraph %q: %v", paragraph, err)
	}
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		tree.Children = append(tree.Children, typed.Children...)
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("type the paragraph %q into the document: %v %v", paragraph, err, changeErr)
	}
}

// roomLockKey is the document's room lock as pg_locks holds it: the one-key advisory lock on
// hashtext(<document id>), which every room writer of either build takes (docs'
// lockRoomTxStatement, and the session-level form the build before takes with the same key).
// pg_locks splits a one-key advisory lock into classid, the key's high 32 bits, and objid, its
// low 32, with objsubid 1; the two-key locks of an owner, which carry objsubid 2, are other locks
// and never match it.
func roomLockKey(t *testing.T, database *store.Store, artifactID string) (classid, objid int64) {
	t.Helper()
	var key int64
	if err := database.Pool.QueryRow(context.Background(), `select hashtext($1)::bigint`, artifactID).Scan(&key); err != nil {
		t.Fatalf("read the room lock key of document %s: %v", artifactID, err)
	}
	return int64(uint32(uint64(key) >> 32)), int64(uint32(uint64(key)))
}

// holdsRoomLock reports whether the backend pid holds the document's room lock, granted.
func holdsRoomLock(t *testing.T, database *store.Store, pid uint32, classid, objid int64) bool {
	t.Helper()
	var holds bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (
			select 1 from pg_locks
			where pid = $1 and locktype = 'advisory' and granted
			  and classid::bigint = $2 and objid::bigint = $3 and objsubid = 1
		)`, pid, classid, objid).Scan(&holds); err != nil {
		t.Fatalf("read the advisory locks backend %d holds: %v", pid, err)
	}
	return holds
}

// roomLockWaiter is one backend of the room-appends pool waiting for a document's room lock, with
// the statement it waits in.
type roomLockWaiter struct {
	PID   uint32
	Query string
}

// waitForRoomLockWaiterBehind waits for a room batch of this build to wait for the document's
// room lock behind the backend blocker, and answers that backend and the statement it waits in.
// It reads the wait from pg_locks and pg_blocking_pids, never from a wait event (docs/testing.md,
// "A test reads a lock wait from pg_locks"), and names the batch by three things at once: its
// connection is the room-appends pool's, the lock it waits for is this document's own key, and it
// waits in the transaction-level statement this build's batch takes that lock with, which no
// batch of the build before sends (transactionRoomLockStatement). So neither a settlement of
// either build nor a second batch of the build before is ever taken for it.
func waitForRoomLockWaiterBehind(t *testing.T, database *store.Store, blocker uint32, classid, objid int64) (uint32, string) {
	t.Helper()
	ctx := context.Background()
	type reading struct {
		Waiting []roomLockWaiter
		Found   roomLockWaiter
	}
	found := testwait.Until(t, fmt.Sprintf("a room batch of this build to wait for the document's room lock behind backend %d (the backends of %s waiting for that lock behind it, last read)", blocker, roomAppendsApplication),
		func() (reading, bool) {
			rows, err := database.Pool.Query(ctx, `
				select activity.pid, activity.query
				from pg_stat_activity activity join pg_locks lock on lock.pid = activity.pid
				where activity.datname = current_database() and activity.application_name = $1
				  and lock.locktype = 'advisory' and not lock.granted
				  and lock.classid::bigint = $2 and lock.objid::bigint = $3 and lock.objsubid = 1
				  and $4::integer = any(pg_blocking_pids(activity.pid))`,
				roomAppendsApplication, classid, objid, blocker)
			if err != nil {
				t.Fatalf("read the backends waiting for the document's room lock: %v", err)
			}
			waiting, err := pgx.CollectRows(rows, pgx.RowToStructByPos[roomLockWaiter])
			if err != nil {
				t.Fatalf("read the backends waiting for the document's room lock: %v", err)
			}
			for _, waiter := range waiting {
				if transactionRoomLockStatement.MatchString(waiter.Query) {
					return reading{Waiting: waiting, Found: waiter}, true
				}
			}
			return reading{Waiting: waiting}, false
		}).Found
	return found.PID, found.Query
}

// storedDocumentText is the document as its stored history renders it: every update row of that
// history folded in version order, which is how a load of the document folds them (docs'
// readStoredLog), and rendered as a page renders its copy (renderDocument). The documents of this
// file are created, typed into and read inside one row, so every update they hold is a row of
// doc_updates: nothing prunes, compacts or snapshots them, and no checkpoint or snapshot state
// stands in front of those rows.
func storedDocumentText(t *testing.T, builds *twoBuilds, artifactID string) string {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), `
		select update from doc_updates where artifact_id = $1::uuid order by version
	`, artifactID)
	if err != nil {
		t.Fatalf("read the stored history of document %s: %v", artifactID, err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the stored history of document %s: %v", artifactID, err)
	}
	document := crdt.New()
	for version, update := range updates {
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("apply stored update %d of document %s: %v", version+1, artifactID, err)
		}
	}
	return renderDocument(document)
}
