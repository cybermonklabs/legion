package admit

import (
	"bytes"
	"log/slog"
	"slices"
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
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	seedWaiting(t, pool, root, "A")
	seedMirror(t, pool, root, "todo", first)
	seedMirror(t, pool, first, "in_progress")
	seedMirror(t, pool, second, "in_progress")
	// names says whether line, a line of the log, names root as its issue and blockers, in whatever
	// order, as its blockers.
	names := func(line map[string]any, blockers ...string) bool {
		listed, _ := line["blockers"].([]any)
		got := make([]string, 0, len(listed))
		for _, blocker := range listed {
			key, _ := blocker.(string)
			got = append(got, key)
		}
		slices.Sort(got)
		return line["issue"] == root && slices.Equal(got, slices.Sorted(slices.Values(blockers)))
	}

	tick(t, pool, admission, "tick-1")
	tick(t, pool, admission, "tick-2")

	if got := loggedAs(t, &logged, waits); len(got) != 1 || !names(got[0], first) {
		t.Fatalf("two passes over %s waiting on %s wrote %v, want one line naming both: the wait did not change: %s", root, first, got, logged.String())
	}

	applyMirrored(t, pool, admission, "second-blocker", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: handed, Blockers: []string{first, second}}, engineStub{})

	if got := loggedAs(t, &logged, waits); len(got) != 2 || !names(got[1], first, second) {
		t.Fatalf("the wait lines after %s gained the blocker %s = %v, want a second line naming %s and %s: %s", root, second, got, first, second, logged.String())
	}

	dispatchEvent(t, pool, admission, "first-done", first, "done")

	if got := loggedAs(t, &logged, waits); len(got) != 3 || !names(got[2], second) {
		t.Fatalf("the wait lines after %s is done = %v, want a third line naming %s alone, which %s still waits on: %s", first, got, second, root, logged.String())
	}
	if got := loggedAs(t, &logged, ended); len(got) != 0 {
		t.Fatalf("the end lines while %s still waits on %s = %v, want none: %s", root, second, got, logged.String())
	}

	dispatchEvent(t, pool, admission, "second-done", second, "done")

	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	if got := loggedAs(t, &logged, ended); len(got) != 1 || !names(got[0], second) {
		t.Fatalf("the end lines once every blocker of %s is done = %v, want one naming %s and %s, what it waited on: %s", root, got, root, second, logged.String())
	}

	tick(t, pool, admission, "tick-after")

	if got, end := loggedAs(t, &logged, waits), loggedAs(t, &logged, ended); len(got) != 3 || len(end) != 1 {
		t.Fatalf("a pass after the wait ended brought the wait lines to %d and the end lines to %d, want 3 and 1: the wait is over: %s", len(got), len(end), logged.String())
	}
}
