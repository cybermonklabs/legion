//go:build twobuild

package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTwoBuildsSaveTheLinksOfTextsWithoutTheOlderTables: the previous release and this build save documents, comments
// and messages that link to one issue, and each changes what the other saved. text_links has each link once, and no save
// states a fact that repeats a link. Then the previous release migrates the database that this build has migrated, starts
// on it and saves again, as it does in a rollback.
func TestTwoBuildsSaveTheLinksOfTextsWithoutTheOlderTables(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous, current := builds.startPrevious(t, nil), builds.startCurrent(t, nil)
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
	save := func(writer, editor *dispatchProcess, round int) {
		t.Helper()
		before, beforeOther := linksTo(target), linksTo(other)
		issue, _ := createDocument(t, writer, project, fmt.Sprintf("Cites in round %d", round), "# Cites\n\nSee dispatch://"+target+".\n\nAgain: dispatch://"+target+"\n")
		for _, kind := range blockItemKinds {
			kind.write(t, writer, issue, "See dispatch://"+target+".")
		}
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
	requireNoFact := func(when string) {
		t.Helper()
		var facts int
		if err := builds.database.Pool.QueryRow(testwait.Context(t), `select count(*) from graph_tuples
			where repeats_text_link(from_kind, from_id, kind, to_kind)`).Scan(&facts); err != nil {
			t.Fatalf("count the facts that repeat a link: %v", err)
		}
		if facts != 0 {
			t.Errorf("%s %d facts repeat a link of a text", when, facts)
		}
	}
	for round := range 3 {
		save(previous, current, 2*round)
		save(current, previous, 2*round+1)
	}
	requireNoFact("after both builds saved")

	previous.Terminate(t)
	previous.WaitExit(t, "SIGTERM")
	builds.migrateLane(t, builds.build.executable())
	previous = builds.startPrevious(t, nil)
	save(previous, current, 6)
	save(current, previous, 7)
	requireNoFact("after the previous release migrated and started again")
}
