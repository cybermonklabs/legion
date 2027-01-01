//go:build twobuild

package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTwoReleasesStoreATwoLineTitleOnceForEachEdit(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "200ms", "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": "1s", "DISPATCH_PPROF_PORT": "0"}
	const previous, current = 0, 1
	start := func() []documentSide {
		builds.startPrevious(t, env)
		builds.startCurrent(t, env)
		return builds.documentSides(t)
	}
	sides := start()
	project := uniqueProjectKey(t, "TTL")
	sides[current].process.createProject(t, project, "Titles of two lines")
	const opening = "[x](https://u.test \"a&#10;b\") opens the document."
	_, artifactID := createDocument(t, sides[previous].process, project, "A title of two lines", opening+"\n")
	want := opening + "\n"
	for round, edit := range []struct {
		writer int
		typed  bool
		line   string
	}{
		{current, false, "An edit on this build."},
		{previous, true, "A line typed on the previous build."},
		{current, true, "A line typed on this build."},
		{previous, false, "An edit on the previous build."},
	} {
		if round > 0 {
			sides = start()
		}
		writer := sides[edit.writer]
		waitForSettlementOwed(t, builds.database, artifactID, false)
		var watching []*documentSocket
		for _, side := range sides {
			socket := openDocumentSocket(t, side.process, artifactID, side.page)
			socket.askRoomForState(t)
			watching = append(watching, socket)
		}
		before, _ := latestVersionOf(t, sides[current].process, artifactID)
		if !edit.typed {
			appendParagraph(t, writer.process, artifactID, edit.line)
		} else if _, writes := settleThroughTheSocket(t, builds, writer, artifactID, "opens the document.", edit.line); !writes {
			stop(t, builds.previous(), builds.current())
			continue
		}
		want += "\n" + edit.line + "\n"
		waitForSettlementOwed(t, builds.database, artifactID, false)
		number, stored := latestVersionOf(t, sides[current].process, artifactID)
		if number != before+1 || strings.ReplaceAll(stored, "a\nb", "a&#10;b") != want {
			t.Errorf("%q leaves version %d after %d, reading\n%s\nwant one version more, reading\n%s", edit.line, number, before, stored, want)
		}
		for _, side := range sides {
			testwait.Until(t, "the room of the "+side.name+" to hold the edit", func() (string, bool) {
				text := side.process.documentText(t, artifactID)
				return text, strings.Contains(text, edit.line)
			})
		}
		for _, socket := range watching {
			_ = socket.connection.Close()
		}
		for _, side := range sides {
			testwait.Until(t, "the "+side.name+" to have seen its last page leave the document, on which it runs a settlement whose timer is armed", func() (int64, bool) {
				connections := side.process.roomFigures(t).Connections
				return connections, connections == 0
			})
		}
		stop(t, builds.previous(), builds.current())
		var again int
		if err := builds.database.Pool.QueryRow(t.Context(),
			`select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&again); err != nil {
			t.Fatal(err)
		}
		if again != number {
			t.Errorf("with no edit after %q the document goes from version %d to %d", edit.line, number, again)
		}
	}
}
