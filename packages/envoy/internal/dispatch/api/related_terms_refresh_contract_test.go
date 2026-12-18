package api

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// termStatsRefreshLines are the lines a refresh pass wrote after mark: every line naming the
// search term statistics.
func termStatsRefreshLines(logged *logBuffer, mark int) []string {
	var lines []string
	for _, line := range strings.Split(logged.String()[mark:], "\n") {
		if strings.Contains(line, "search term statistics") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestTheTermStatisticsRefreshReadsAndWritesNothingOnceAnInputIsGone: the refresh outlives the
// contract step's drops of what it reads. With any one of its inputs gone - a search column the
// keyword triggers keep, document_search, the queue or a table of counts - a pass reads and writes
// nothing and fails nothing: no line is a WARN, and a project holds no totals row the pass would
// otherwise have claimed. The process says which input is gone once, not once a pass. The control,
// with every input there, writes the project's totals row and says nothing is gone.
func TestTheTermStatisticsRefreshReadsAndWritesNothingOnceAnInputIsGone(t *testing.T) {
	// Not parallel: it reads the lines the refresh writes to the default logger.
	logged := captureLog(t)
	ctx := context.Background()
	const skipped = `msg="dispatch: the search term statistics refresh reads and writes nothing, since an input it reads is gone"`
	open := func(t *testing.T) *store.Store {
		t.Helper()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('GONE', 'Gone', 'alice')`); err != nil {
			t.Fatalf("seed the project: %v", err)
		}
		return database
	}

	t.Run("every input there", func(t *testing.T) {
		database := open(t)
		mark := len(logged.String())
		refreshEverySearchTermStats(ctx, database.Pool, &searchTermStatsSkip{})
		for _, line := range termStatsRefreshLines(logged, mark) {
			if strings.Contains(line, "level=WARN") || strings.Contains(line, skipped) {
				t.Fatalf("the pass with every input there wrote %q", line)
			}
		}
		if rows := countRows(t, database, `select count(*) from search_term_totals`); rows != 1 {
			t.Fatalf("search_term_totals holds %d rows after the pass, want the project's one", rows)
		}
	})

	for _, input := range []struct{ name, drop string }{
		{"issues.search", `alter table issues drop column search cascade`},
		{"document_search.search", `drop table document_search cascade`},
		{"comments.search", `alter table comments drop column search cascade`},
		{"asks.search", `alter table asks drop column search cascade`},
		{"messages.search", `alter table messages drop column search cascade`},
		{"search_term_queue.old_search", `drop table search_term_queue cascade`},
		{"search_term_stats.ndoc", `drop table search_term_stats cascade`},
		{"search_term_totals.snapshot", `drop table search_term_totals cascade`},
	} {
		t.Run(input.name+" gone", func(t *testing.T) {
			database := open(t)
			if _, err := database.Pool.Exec(ctx, input.drop); err != nil {
				t.Fatalf("drop %s: %v", input.name, err)
			}
			mark := len(logged.String())
			skip := &searchTermStatsSkip{}
			refreshEverySearchTermStats(ctx, database.Pool, skip)
			refreshEverySearchTermStats(ctx, database.Pool, skip)
			lines := termStatsRefreshLines(logged, mark)
			said := 0
			for _, line := range lines {
				if strings.Contains(line, "level=WARN") {
					t.Fatalf("a pass with %s gone wrote %q", input.name, line)
				}
				if strings.Contains(line, skipped) {
					said++
					if !strings.Contains(line, input.name) {
						t.Fatalf("the line %q does not name %s", line, input.name)
					}
				}
			}
			if said != 1 || len(lines) != 1 {
				t.Fatalf("two passes with %s gone wrote %q, want the one line saying so", input.name, lines)
			}
			if input.name != "search_term_totals.snapshot" {
				if rows := countRows(t, database, `select count(*) from search_term_totals`); rows != 0 {
					t.Fatalf("search_term_totals holds %d rows after passes with %s gone, want none written", rows, input.name)
				}
			}
		})
	}
}

// TestADocumentsRemovalLeavesItsQueuedTermChangeToTheRefreshsSweep: a document's removal no
// longer deletes its rows of search_term_queue. Its first version queued one (20261101182522's
// trigger on document_search), the removal leaves it, and the refresh's next pass sweeps it, the
// document being gone. Once the contract step has dropped the queue, a removal still answers 204.
func TestADocumentsRemovalLeavesItsQueuedTermChangeToTheRefreshsSweep(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createSuggestionProject(t, handler, "SWEEP")
	key := createSearchIssue(t, handler, "SWEEP", "Astrolabe survey", "")
	ctx := context.Background()
	queued := func(artifactID string) bool {
		t.Helper()
		var held bool
		if err := database.Pool.QueryRow(ctx,
			`select exists (select 1 from search_term_queue where artifact_id = $1::uuid)`, artifactID).Scan(&held); err != nil {
			t.Fatalf("read the queue for %s: %v", artifactID, err)
		}
		return held
	}

	notes := emptyDocument(t, handler, key, "Survey notes")
	if !queued(notes.ID) {
		t.Fatalf("the queue holds no row of %s before its removal, so the removal has nothing to leave", notes.ID)
	}
	removedDocument(t, handler, notes.ID)
	if !queued(notes.ID) {
		t.Fatalf("the removal of %s deleted its queued row, want it left to the refresh's sweep", notes.ID)
	}
	RefreshEverySearchTermStats(ctx, database.Pool)
	if queued(notes.ID) {
		t.Fatalf("the queue still holds a row of the removed %s after a pass, want the sweep to drop it", notes.ID)
	}

	later := emptyDocument(t, handler, key, "Later notes")
	if _, err := database.Pool.Exec(ctx, `drop table search_term_queue cascade`); err != nil {
		t.Fatalf("drop search_term_queue as the contract step does: %v", err)
	}
	removedDocument(t, handler, later.ID)
}
