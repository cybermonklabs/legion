//go:build multiprocess

package main

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
)

//nolint:paralleltest // it holds five readers' cursors to reaching a reader on the other process within liveWithin's one second, a wall-clock bound load could break; internal/dispatch/docs runs its counterpart, TestEveryReaderMovingAtOnceOnOneProcessReachesAReaderOnTheOther, alone for that bound.
func TestFiveReadersPlacingCursorsAtOnceAreAllSeenOnTheOtherProcess(t *testing.T) {
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "SIM")
	pair.a.createProject(t, project, "Simultaneous cursors")
	_, artifactID := pair.a.createIssueIn(t, project, "Five at once", "x")
	bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "x\n")
	const readers = 5
	editors := make([]*docstest.Peer, readers)
	for i := range editors {
		editors[i] = pair.openSyncedEditor(t, pair.a, fmt.Sprintf("reader%d", i), artifactID, "x\n")
	}
	carol := pair.openSyncedEditor(t, pair.a, "carol", artifactID, "x\n")
	for i, editor := range editors {
		if err := editor.SetAwareness(uint64(8000+i), cursorState(fmt.Sprintf("reader%d", i), i)); err != nil {
			t.Fatalf("reader %d's cursor: %v", i, err)
		}
	}
	all := func(states map[uint64]json.RawMessage) bool {
		for i := range readers {
			if !holdsState(uint64(8000+i), cursorState(fmt.Sprintf("reader%d", i), i))(states) {
				return false
			}
		}
		return true
	}
	if err := carol.WaitForAwareness(liveWithin, all); err != nil {
		t.Fatalf("carol on A did not see all five readers on A within %v: %v", liveWithin, err)
	}
	if err := bob.WaitForAwareness(liveWithin, all); err != nil {
		t.Fatalf("five readers on A placed their cursors at once: carol on A saw all five, bob on B did not: %v", err)
	}
}

func legionPlanted406() {
	x := 406
	x = x // planted 406
	_ = x
}
