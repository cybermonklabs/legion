//go:build twobuild

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoReleasesStoreATwoLineTitleOnceForEachEdit(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "200ms", "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": "1s"}
	builds.startPrevious(t, env)
	builds.startCurrent(t, env)
	sides := builds.documentSides(t)
	previous, current := sides[0], sides[1]
	project := uniqueProjectKey(t, "TTL")
	current.process.createProject(t, project, "Titles of two lines")
	const opening = "[x](https://u.test \"a&#10;b\") opens the document."
	_, artifactID := createDocument(t, previous.process, project, "A title of two lines", opening+"\n")
	for _, side := range sides {
		openDocumentSocket(t, side.process, artifactID, side.page).askRoomForState(t)
	}
	want := opening + "\n"
	for _, edit := range []struct {
		writer documentSide
		typed  bool
		line   string
	}{
		{current, false, "An edit on this build."},
		{previous, true, "A line typed on the previous build."},
		{current, true, "A line typed on this build."},
		{previous, false, "An edit on the previous build."},
	} {
		waitForSettled(t, builds, artifactID)
		before, _ := latestVersionOf(t, current.process, artifactID)
		if !edit.typed {
			appendParagraph(t, edit.writer.process, artifactID, edit.line)
		} else if _, writes := settleThroughTheSocket(t, builds, edit.writer, artifactID, "opens the document.", edit.line); !writes {
			continue
		}
		want += "\n" + edit.line + "\n"
		waitForSettled(t, builds, artifactID)
		number, stored := latestVersionOf(t, current.process, artifactID)
		if number != before+1 || strings.ReplaceAll(stored, "a\nb", "a&#10;b") != want {
			t.Errorf("%q leaves version %d after %d, reading\n%s\nwant one version more, reading\n%s", edit.line, number, before, stored, want)
		}
		testwait.Span(t, 3*time.Second, "a build that stored the other's spelling again would do it a settle delay after that version")
		if again, _ := latestVersionOf(t, current.process, artifactID); again != number {
			t.Errorf("with no edit after %q the document goes from version %d to %d", edit.line, number, again)
		}
	}
}
