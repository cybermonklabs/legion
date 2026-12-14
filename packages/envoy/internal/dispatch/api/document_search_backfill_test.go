package api

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// applyStoreMigration applies one migration of the store's set, as the runner applies it: the
// whole file in one statement batch.
func applyStoreMigration(t *testing.T, database *store.Store, name string) {
	t.Helper()
	sql, err := os.ReadFile("../store/migrations/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if _, err := database.Pool.Exec(context.Background(), string(sql)); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}

// countRows answers the one count statement asks of the test's database, with the arguments it
// names.
func countRows(t *testing.T, database *store.Store, statement string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := database.Pool.QueryRow(context.Background(), statement, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return count
}

// Writes after migration keep the latest version in document_search, and the weighted keyword
// statement, which reads document_search for a document's words, answers the same as the previous
// statement over that data without a boot fill. It is the statement a search at a cut and the
// related-item check build on (searchQueryBody over searchKeywordLegsSQL); a search of the present
// reads search_items instead.
func TestDocumentSearchAnswersWhatMainsStatementDoesAfterWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "FILL", "Range survey", "The herd crosses the plateau in spring.")

	// Documents with several versions, one holding a word in its first version alone.
	notes := uploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nQuagga sightings in the north.\n")
	uploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nZebra sightings in the north.\n")
	uploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nZebra sightings on the plateau.\n")
	atlas := uploadIssueDocument(t, handler, issue.Key, "atlas.md", "# Atlas\n\nOryx ranges of the plateau.\n")

	uploadIssueDocument(t, handler, issue.Key, "atlas.md", "# Atlas\n\nZebra ranges of the plateau.\n")
	requireDocumentSearchRow(t, database, notes.ID, 3, "plateau", "quagga")
	requireDocumentSearchRow(t, database, atlas.ID, 2, "zebra", "oryx")
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze the database: %v", err)
	}

	weighted := searchQOpener(9, false) + searchQueryBody(searchKeywordLegsSQL, searchFusedSQL, "", searchSeenParam)
	for _, word := range []string{"zebra", "plateau", "quagga"} {
		t.Run(word, func(t *testing.T) {
			subject := searchParameters{text: word, project: "FILL", limit: searchDefaultLimit, viewer: everyProjectViewer}
			arguments := searchQueryArguments(subject)
			// main's text takes the eight parameters it knew, the first eight of this build's.
			want := readStatementAnswer(t, ctx, database, mainSearchQuery, arguments[:8], nil).rows
			// This build's page carries total_capped last (searchPageAndTailReading), which main's
			// text predates, so the rows are compared without it.
			got := readStatementAnswer(t, ctx, database, weighted, arguments, nil).uncapped
			if !slices.Equal(got, want) {
				t.Fatalf("search for %q answered\n%v\nwant main's rows\n%v", word, got, want)
			}
			answer := strings.Join(want, "\n")
			switch word {
			case "quagga":
				if strings.Contains(answer, notes.ID) {
					t.Fatalf("search for %q named the field notes, whose first version alone holds it:\n%v", word, want)
				}
			default:
				if !strings.Contains(answer, notes.ID) || !strings.Contains(answer, atlas.ID) {
					t.Fatalf("search for %q named neither document, so the comparison decided nothing:\n%v", word, want)
				}
			}
		})
	}
}
