//go:build twobuild

// The history floor across a roll: a rebuild supersedes a document's stored history under a floor
// (internal/dispatch/docs' RebuildTx) that the release before this one does not read
// (twobuild_harness_test.go holds the harness).

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// floorRows is what the store holds of one document's history: its rows, those of them below its
// floor, and the floor, nil where none is set.
type floorRows struct {
	rows, below int64
	floor       *int64
}

func readFloorRows(t *testing.T, builds *twoBuilds, artifactID string) floorRows {
	t.Helper()
	var read floorRows
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from doc_updates where artifact_id = $1),
			(select count(*) from doc_updates u join doc_history_floors f using (artifact_id) where u.artifact_id = $1 and u.version < f.floor),
			(select floor from doc_history_floors where artifact_id = $1)
	`, artifactID).Scan(&read.rows, &read.below, &read.floor); err != nil {
		t.Fatalf("read the document's rows and floor: %v", err)
	}
	return read
}

// storedRow is one doc_updates row of a document as the store holds it.
type storedRow struct {
	version int64
	update  []byte
	changed bool
}

// A rebuild supersedes a document's history under a floor that the release before this one does
// not read: that release reads every stored row of a document. So no history is superseded while
// a process of it is registered: a person's rebuild through this build is refused as DOCUMENT_LIVE
// with the step that works next, every row stays as stored and no floor is set, and the earlier
// build goes on reading the whole history both builds wrote. Once its process has left the
// registry, the same rebuild supersedes a history that does not load above a floor, and this build
// reads the seed alone while the superseded rows, the undecodable one among them, stand below the
// floor as a deletion that has not reached them leaves them.
func TestTheEarlierBuildReadsNoSupersededHistoryAndThisBuildRebuildsOnceItHasGone(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	current, previous := builds.current(), builds.previous()
	ctx := context.Background()
	project := uniqueProjectKey(t, "XHF")
	current.createProject(t, project, "A rebuild across a roll")
	_, artifactID := createDocument(t, current, project, "A document rebuilt across a roll", "Written by this build.\n")
	appendParagraph(t, previous, artifactID, "Appended by the earlier build.")
	text := current.documentText(t, artifactID)
	if !strings.Contains(text, "Written by this build.") || !strings.Contains(text, "Appended by the earlier build.") {
		t.Fatalf("the current build reads the document as %q, want both builds' paragraphs", text)
	}
	whole := previous.documentText(t, artifactID)
	path := "/api/v1/artifacts/" + artifactID + "/rebuild"

	stored := readFloorRows(t, builds, artifactID)
	refused := current.send(t, http.MethodPost, path, `{}`, asUser(dispatchTestLogin))
	if refused.status != http.StatusConflict || refused.code() != "DOCUMENT_LIVE" || !strings.Contains(string(refused.body), "Rebuild it again once the deploy has ended") {
		t.Fatalf("a rebuild through the current build with the %s live answered %v, want 409 DOCUMENT_LIVE naming the deploy's end", builds.previousName(), refused)
	}
	if after := readFloorRows(t, builds, artifactID); after.rows != stored.rows || after.floor != nil {
		t.Fatalf("the refused rebuild left %d rows and floor %v, want the %d rows as stored and no floor", after.rows, after.floor, stored.rows)
	}
	if read := previous.documentText(t, artifactID); read != whole {
		t.Fatalf("the %s reads the document as %q after the refused rebuild, want the whole history's %q", builds.previousName(), read, whole)
	}

	stop(t, previous)
	waitForThePreviousBuildToLeaveTheFleet(t, builds)
	// The route rebuilds only a history that does not load, so an update no build decodes goes on
	// its head, with no content change for a settlement to read.
	if _, err := builds.database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed)
		select $1, max(version) + 1, decode('deadbeef', 'hex'), false from doc_updates where artifact_id = $1
	`, artifactID); err != nil {
		t.Fatalf("store an update no build decodes on the document's head: %v", err)
	}
	rows, err := builds.database.Pool.Query(ctx, `select version, update, content_changed from doc_updates where artifact_id = $1 order by version`, artifactID)
	if err != nil {
		t.Fatalf("read the history the rebuild supersedes: %v", err)
	}
	superseded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRow, error) {
		var r storedRow
		return r, row.Scan(&r.version, &r.update, &r.changed)
	})
	if err != nil {
		t.Fatalf("read the history the rebuild supersedes: %v", err)
	}
	head := superseded[len(superseded)-1].version

	rebuilt := current.send(t, http.MethodPost, path, `{}`, asUser(dispatchTestLogin))
	if rebuilt.status != http.StatusOK {
		t.Fatalf("a rebuild through the current build once the %s had gone answered %v, want 200", builds.previousName(), rebuilt)
	}
	if after := readFloorRows(t, builds, artifactID); after.floor == nil || *after.floor <= head {
		t.Fatalf("the rebuild once the %s had gone left floor %v, want one above the superseded head %d", builds.previousName(), after.floor, head)
	}
	testwait.Until(t, "the deleter to delete the rows below the floor", func() (int64, bool) {
		below := readFloorRows(t, builds, artifactID).below
		return below, below == 0
	})
	batch := &pgx.Batch{}
	for _, r := range superseded {
		batch.Queue(`insert into doc_updates (artifact_id, version, update, content_changed) values ($1, $2, $3, $4)`, artifactID, r.version, r.update, r.changed)
	}
	if err := builds.database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("put the superseded rows back below the floor: %v", err)
	}
	if read := current.documentText(t, artifactID); read != text {
		t.Fatalf("with the superseded rows below the floor the current build reads the rebuilt document as %q, want the seed's %q", read, text)
	}
	if standing := readFloorRows(t, builds, artifactID); standing.below != int64(len(superseded)) {
		t.Fatalf("after the read %d rows stand below the floor, want the %d superseded rows the read ran beside", standing.below, len(superseded))
	}
}
