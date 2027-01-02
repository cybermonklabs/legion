//go:build twobuild

package main

import (
	"fmt"
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTwoBuildsSaveTheLinksOfTextsWhileTheOlderTablesAreClosed rolls this build out as a release does. The previous
// release saves texts with links, runs alone and compares both places of a link, and serves on while this build's
// migrations close the older tables. Every link stands after them. Then both builds save documents, comments and
// messages that link to one issue, and each changes what the other saved. text_links has each link once, and no save
// adds a row to a closed table or a fact that repeats a link. Then the previous release migrates the database that this
// build has migrated, starts on it and saves again, as it does in a rollback.
func TestTwoBuildsSaveTheLinksOfTextsWhileTheOlderTablesAreClosed(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, map[string]string{"DISPATCH_TEST_TABLE_COPY_INTERVAL": "100ms"})
	project := uniqueProjectKey(t, "TL")
	previous.createProject(t, project, "Links saved in turn")
	target, _ := createDocument(t, previous, project, "The target", "# The target\n\n:::requirement{#r1}\nA requirement.\n:::\n")
	other, _ := createDocument(t, previous, project, "The other target", "# The other target\n")

	linksTo := func(issue string) (links int) {
		t.Helper()
		if err := builds.database.Pool.QueryRow(testwait.Context(t), `select count(*) from text_links where to_kind = 'issue' and to_id = $1`, issue).Scan(&links); err != nil {
			t.Fatalf("count the links to %s: %v", issue, err)
		}
		return links
	}
	cite := func(writer *dispatchProcess, round int) string {
		t.Helper()
		issue, _ := createDocument(t, writer, project, fmt.Sprintf("Cites in round %d", round), "# Cites\n\nSee dispatch://"+target+".\n\nAgain: dispatch://"+target+"\n")
		for _, kind := range blockItemKinds {
			kind.write(t, writer, issue, "See dispatch://"+target+".")
		}
		return issue
	}
	cite(previous, 0)
	testwait.Eventually(t, "a clean comparison of the links that began after the previous release ran alone", func() bool {
		var clean bool
		if err := builds.database.Pool.QueryRow(t.Context(), `
			select copied_at is not null and compared_at is not null and coalesce(place ->> 'stage' = 'both-ways', false)
			from table_copies where copy = 'text_links'`).Scan(&clean); err != nil {
			t.Fatalf("read the copy of the links: %v", err)
		}
		return clean
	})
	saved := linksTo(target)
	if want := 2 + len(blockItemKinds); saved != want {
		t.Fatalf("the saves of the previous release left %d links in text_links, want %d", saved, want)
	}
	builds.migrateLane(t, builds.executable)
	if left := linksTo(target); left != saved {
		t.Errorf("after this build's migrations text_links has %d links to the target, want the %d from before", left, saved)
	}
	current := builds.startCurrent(t, nil)

	save := func(writer, editor *dispatchProcess, round int) {
		t.Helper()
		before, beforeOther := linksTo(target), linksTo(other)
		issue := cite(writer, round)
		if added, want := linksTo(target)-before, 2+len(blockItemKinds); added != want {
			t.Errorf("round %d: the saves of the %s added %d links to text_links, want %d", round, builds.buildName(writer), added, want)
		}
		owner := "/api/v1/issues/" + issue + "/artifacts"
		uploadText(t, editor, owner, "spec.md", "# Cites\n\nSee dispatch://"+other+" now.\n", editor.uploadBase(t, owner, "spec.md"))
		if added, want := linksTo(target)-before, len(blockItemKinds); added != want {
			t.Errorf("round %d: after the edit of the %s text_links has %d of the links to the first target, want %d", round, builds.buildName(editor), added, want)
		}
		if added := linksTo(other) - beforeOther; added != 1 {
			t.Errorf("round %d: the edit of the %s added %d links to the other target, want 1", round, builds.buildName(editor), added)
		}
	}
	closedRows := func() map[string]int {
		t.Helper()
		held := map[string]int{}
		for _, table := range []string{"refs", "block_refs", "comment_block_refs", "ask_block_refs", "reference_excerpt_owed", "reference_excerpt_backoff", "reference_excerpt_freshness",
			"graph_tuples where repeats_text_link(from_kind, from_id, kind, to_kind)"} {
			var rows int
			if err := builds.database.Pool.QueryRow(testwait.Context(t), `select count(*) from `+table).Scan(&rows); err != nil {
				t.Fatalf("count the rows of %s: %v", table, err)
			}
			held[table] = rows
		}
		return held
	}
	first := closedRows()
	requireClosed := func(when string) {
		t.Helper()
		if held := closedRows(); !maps.Equal(held, first) {
			t.Errorf("%s the closed tables have the rows %v, want the rows that the previous release had written before: %v", when, held, first)
		}
	}
	for round := range 3 {
		save(previous, current, 2*round+1)
		save(current, previous, 2*round+2)
	}
	requireClosed("after both builds saved")

	previous.Terminate(t)
	previous.WaitExit(t, "SIGTERM")
	builds.migrateLane(t, builds.build.executable())
	previous = builds.startPrevious(t, nil)
	save(previous, current, 7)
	save(current, previous, 8)
	requireClosed("after the previous release migrated and started again")
}
