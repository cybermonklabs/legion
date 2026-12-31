//go:build twobuild

package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const roomAppendsApplication = "dispatch-room-appends"

var appendInsertStatement = regexp.MustCompile(`insert into doc_updates`)

var transactionRoomLockStatement = regexp.MustCompile(`pg_advisory_xact_lock`)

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
// room's lock and waiting on the test (pg_locks, read as
// docs/testing/a-test-reads-a-lock-wait-from-pg_locks.md says). A paragraph typed on this build's
// page then makes this build's room batch wait for that very lock, behind that backend, which
// pg_blocking_pids names. The test lets the row go, and both builds' paragraphs are in the stored
// history and in what either build serves.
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
//
//nolint:paralleltest // it holds the first build's save open while it observes the second, within the rooms' documentStoreDeliveryLimit, a wall-clock bound parallel tests' load could push it past.
func TestTwoBuildsRoomWritersExcludeEachOther(t *testing.T) {
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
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
	waitForSettled(t, builds, artifactID)

	previousEditor := openPageEditor(t, previous.process, artifactID, previous.page, roomWriterRender)
	currentEditor := openPageEditor(t, current.process, artifactID, current.page, roomWriterRender)

	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatal(err)
	}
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
	previousPID, previousStatement := queuedBackend(t, builds.database, holder, []string{roomAppendsApplication}, appendInsertStatement)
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

func roomLockKey(t *testing.T, database *store.Store, artifactID string) (classid, objid int64) {
	t.Helper()
	var key int64
	if err := database.Pool.QueryRow(context.Background(), `select hashtext($1)::bigint`, artifactID).Scan(&key); err != nil {
		t.Fatalf("read the room lock key of document %s: %v", artifactID, err)
	}
	return int64(uint32(uint64(key) >> 32)), int64(uint32(uint64(key)))
}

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

type roomLockWaiter struct {
	PID   uint32
	Query string
}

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
