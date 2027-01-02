//go:build testhooks

package artifacts_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

type documentSearchTriggerFixture struct {
	handler  http.Handler
	database *store.Store
	issueKey string
	document string
}

const (
	triggerOldWord = "quagga"
	triggerWord    = "zebra"
)

func newDocumentSearchTriggerFixture(t *testing.T) documentSearchTriggerFixture {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TRIG", "Range survey", "The herd crosses in spring.")
	document := testserver.UploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nQuagga sightings in the north.\n")
	testserver.UploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nZebra sightings in the north.\n")
	return documentSearchTriggerFixture{handler: handler, database: database, issueKey: issue.Key, document: document.ID}
}

type documentSearchStored struct {
	number    int
	createdAt time.Time
	lexemes   []string
}

func readDocumentSearchRow(t *testing.T, database *store.Store, artifactID string) (documentSearchStored, bool) {
	t.Helper()
	storetest.MakeVersionWords(t, database)
	var row documentSearchStored
	err := database.Pool.QueryRow(context.Background(), `
		select number, created_at, (select array_agg(u.lexeme order by u.lexeme) from unnest(search) u)
		  from document_search where artifact_id = $1
	`, artifactID).Scan(&row.number, &row.createdAt, &row.lexemes)
	if errors.Is(err, pgx.ErrNoRows) {
		return documentSearchStored{}, false
	}
	if err != nil {
		t.Fatalf("read document_search(%s): %v", artifactID, err)
	}
	return row, true
}

func requireDocumentSearchRow(t *testing.T, database *store.Store, artifactID string, number int, holds, lacks string) documentSearchStored {
	t.Helper()
	row, found := readDocumentSearchRow(t, database, artifactID)
	if !found {
		t.Fatalf("document %s has no document_search row", artifactID)
	}
	if row.number != number {
		t.Fatalf("document_search names version %d, want %d (lexemes %v)", row.number, number, row.lexemes)
	}
	if holds != "" && !slices.Contains(row.lexemes, holds) {
		t.Fatalf("document_search's lexemes %v do not hold %q", row.lexemes, holds)
	}
	if lacks != "" && slices.Contains(row.lexemes, lacks) {
		t.Fatalf("document_search's lexemes %v still hold %q", row.lexemes, lacks)
	}
	return row
}

func TestAWordOnlyAnOldVersionHoldsFindsNothing(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, triggerOldWord)
	if response := apitest.SearchResponse(t, fixture.handler, "q="+triggerOldWord); len(response.Results) != 0 {
		t.Fatalf("search for %q answered %+v, want nothing: only the document's first version holds it",
			triggerOldWord, response.Results)
	}
	if response := apitest.SearchResponse(t, fixture.handler, "q="+triggerWord); len(response.Results) != 1 ||
		response.Results[0].ID != fixture.document {
		t.Fatalf("search for %q answered %+v, want the document %s alone", triggerWord, response.Results, fixture.document)
	}
}

func TestAVersionAnOlderBuildWritesReachesDocumentSearch(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	if _, err := fixture.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 3, '# Field notes' || chr(10) || chr(10) || 'Oryx sightings in the north.' || chr(10), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write a version as an older build would: %v", err)
	}
	requireDocumentSearchRow(t, fixture.database, fixture.document, 3, "oryx", triggerWord)
}

func TestAnEditOfTheLatestVersionUpdatesDocumentSearch(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	if _, err := fixture.database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = '# Field notes' || chr(10) || chr(10) || 'Oryx sightings in the north.' || chr(10)
		 where artifact_id = $1 and number = 2
	`, fixture.document); err != nil {
		t.Fatalf("edit the latest version: %v", err)
	}
	requireDocumentSearchRow(t, fixture.database, fixture.document, 2, "oryx", triggerWord)
}

func TestAnEditOfAnOlderVersionLeavesDocumentSearchAsItWas(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	before := requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, "")
	if _, err := fixture.database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = '# Field notes' || chr(10) || chr(10) || 'Oryx sightings in the north.' || chr(10)
		 where artifact_id = $1 and number = 1
	`, fixture.document); err != nil {
		t.Fatalf("edit the older version: %v", err)
	}
	after := requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, "oryx")
	if !after.createdAt.Equal(before.createdAt) || !slices.Equal(after.lexemes, before.lexemes) {
		t.Fatalf("document_search moved from %+v to %+v on an edit of an older version", before, after)
	}
}

func TestAnOlderVersionCommittedLastLeavesTheHigherNumber(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	ctx := context.Background()
	late, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the late writer's transaction: %v", err)
	}
	defer late.Rollback(ctx)
	if _, err := fixture.database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 4, '# Field notes' || chr(10) || chr(10) || 'Oryx sightings in the north.' || chr(10), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write version 4: %v", err)
	}
	if _, err := late.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 3, '# Field notes' || chr(10) || chr(10) || 'Gemsbok sightings in the north.' || chr(10), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write version 3 in the transaction opened first: %v", err)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatalf("commit the late writer: %v", err)
	}
	requireDocumentSearchRow(t, fixture.database, fixture.document, 4, "oryx", "gemsbok")
}

func TestABinaryVersionLeavesTheDocumentsRowAsItWas(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	before := requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, "")
	if _, err := fixture.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 3, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write a version with no markdown: %v", err)
	}
	after := requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, "")
	if !after.createdAt.Equal(before.createdAt) || !slices.Equal(after.lexemes, before.lexemes) {
		t.Fatalf("document_search moved from %+v to %+v on a version with no markdown", before, after)
	}
}
