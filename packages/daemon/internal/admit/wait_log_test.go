package admit

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A root that waits on unfinished Dispatch issues is logged waiting once for each set of issues it
// waits on, not on every pass that passes over it: a second pass over the same wait writes
// nothing, and a blocker added and a blocker done each change the set and write the line again,
// naming the issues it waits on now. The pass that promotes it once every blocker is done writes
// the end of its wait once, naming the issue it last waited on, and a pass after that writes
// neither line (logWaits, waitsLogged).
func TestAWaitIsLoggedOncePerSetOfBlockersAndOnceAtItsEnd(t *testing.T) {
	const (
		root   = "LEGION-ROOT"
		first  = "LEGION-FIRST"
		second = "LEGION-SECOND"
		waits  = "admission waits for what this issue waits on"
		ended  = "admission no longer waits for what this issue waited on"
	)
	pool := migratedPool(t)
	var lines strings.Builder
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(&lines, nil)))
	seedWaiting(t, pool, root, "A")
	seedMirror(t, pool, root, "todo", first)
	seedMirror(t, pool, first, "in_progress")
	seedMirror(t, pool, second, "in_progress")
	// written is every line the daemon has written so far that says msg.
	written := func(msg string) []string {
		var found []string
		for line := range strings.Lines(lines.String()) {
			if strings.Contains(line, msg) {
				found = append(found, line)
			}
		}
		return found
	}

	tick(t, pool, admission, "tick-1")
	tick(t, pool, admission, "tick-2")

	if got := written(waits); len(got) != 1 || !strings.Contains(got[0], root) || !strings.Contains(got[0], first) {
		t.Fatalf("two passes over %s waiting on %s wrote %q, want one line naming both: the wait did not change: %s", root, first, got, lines.String())
	}

	applyMirrored(t, pool, admission, "second-blocker", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: handed, Blockers: []string{first, second}}, engineStub{})

	if got := written(waits); len(got) != 2 || !strings.Contains(got[1], first) || !strings.Contains(got[1], second) {
		t.Fatalf("the wait lines after %s gained the blocker %s = %q, want a second line naming %s and %s: %s", root, second, got, first, second, lines.String())
	}

	dispatchEvent(t, pool, admission, "first-done", first, "done")

	if got := written(waits); len(got) != 3 || strings.Contains(got[2], first) || !strings.Contains(got[2], second) {
		t.Fatalf("the wait lines after %s is done = %q, want a third line naming %s alone, which %s still waits on: %s", first, got, second, root, lines.String())
	}
	if got := written(ended); len(got) != 0 {
		t.Fatalf("the end lines while %s still waits on %s = %q, want none: %s", root, second, got, lines.String())
	}

	dispatchEvent(t, pool, admission, "second-done", second, "done")

	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	if got := written(ended); len(got) != 1 || !strings.Contains(got[0], root) || !strings.Contains(got[0], second) {
		t.Fatalf("the end lines once every blocker of %s is done = %q, want one naming %s and %s, what it waited on: %s", root, got, root, second, lines.String())
	}

	tick(t, pool, admission, "tick-after")

	if got, end := written(waits), written(ended); len(got) != 3 || len(end) != 1 {
		t.Fatalf("a pass after the wait ended brought the wait lines to %d and the end lines to %d, want 3 and 1: the wait is over: %s", len(got), len(end), lines.String())
	}
}
