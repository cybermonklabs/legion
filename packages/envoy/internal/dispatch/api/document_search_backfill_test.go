package api

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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

// Writes after migration keep the latest version in document_search, and search answers the
// same as the previous statement over that data without a boot fill.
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

	for _, word := range []string{"zebra", "plateau", "quagga"} {
		t.Run(word, func(t *testing.T) {
			// main's text takes the eight parameters it knew; search's own binds the bar's
			// filters and the issues a query names by key beside them (searchQueryArguments),
			// which this subject leaves empty.
			arguments := []any{word, "FILL", searchDefaultLimit, firstTerm(word), headlineOptions,
				0, contracts.SearchKindDepth, searchFusionK}
			want := documentSearchRows(t, ctx, database, mainSearchQuery, arguments, nil)
			got := documentSearchRows(t, ctx, database, searchQuery, searchQueryArguments(
				searchParameters{text: word, project: "FILL", limit: searchDefaultLimit}), nil)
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
