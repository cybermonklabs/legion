package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// mainEntriesBelowTheFloor are the ids of the merged entries that sort below the floor's entry,
// state-read-credential (20261130025255): the 24 entries main held below reviewer-own-clone
// (20261130013039), the floor's entry before it, at cef0916a, and reviewer-own-clone itself. Every
// new entry takes the UTC second its script ran (scripts/daemon-contract-entry.sh), so a new entry
// sorts above every merged one. A change that raises the floor (version.go's rule) adds here each
// merged entry that then sorts below the new floor's entry, since a merged entry is never renamed
// (CONTRIBUTING.md).
var mainEntriesBelowTheFloor = []int{
	20261125161152, // gate-basis
	20261125161436, // role-identities
	20261125170509, // replaces
	20261125170906, // drop-unserved-state-keys
	20261125174131, // state-seq
	20261125174555, // running-step
	20261125174608, // cyber-policy
	20261125180842, // launcher-workspace-read
	20261125181047, // p-0-bound
	20261125181104, // repository-correction
	20261125181543, // look-names-its-check
	20261125182642, // agent-actions
	20261125211005, // wake-due-earliest-moment
	20261126014218, // retro-after-close
	20261126071719, // workspace-init-direct-clone
	20261127094305, // claim-start
	20261127185859, // report-gives-its-look-id
	20261127193422, // watched-workflows
	20261127202231, // claim-left
	20261128003114, // hash-gate-verdict
	20261128211104, // adoption-branch
	20261129150644, // pod-held-by-pause-after-resume
	20261129180443, // test-postgres-disk
	20261129202346, // status-writes-name-their-reading
	20261130013039, // reviewer-own-clone
}

// floorEntry is the id of the entry this build numbers DaemonAPIFloor(), the floor's entry.
func floorEntry(t *testing.T) int {
	t.Helper()
	for _, entry := range NumberedEntries() {
		if entry.Number == DaemonAPIFloor() {
			return entry.ID
		}
	}
	t.Fatalf("no entry of this build is numbered the floor, %d", DaemonAPIFloor())
	return 0
}

// refusedBelowTheFloor is a refusal for each of entries whose id sorts below floor, the floor's
// entry's id, and that mainEntriesBelowTheFloor does not name. Each refusal names the entry's
// file and both ways out: an entry of this change takes a new id, and a merged one joins the list.
func refusedBelowTheFloor(entries []contractEntry, floor int) []string {
	var refusals []string
	for _, entry := range entries {
		if entry.id >= floor || slices.Contains(mainEntriesBelowTheFloor, entry.id) {
			continue
		}
		refusals = append(refusals, fmt.Sprintf("%s sorts below %d, the floor's entry: a build with no stamp ranks its entries by id, so it moves DaemonAPIFloor() and every number above it. If this change adds the entry, run `scripts/daemon-contract-entry.sh %s` again for an id above main's newest entry; if main has merged it, as after a change that raises the floor, add its id to mainEntriesBelowTheFloor, since a merged entry is never renamed",
			entry.fileName(), floor, entry.slug))
	}
	return refusals
}

// No entry sorts below the floor's entry but the merged ones the list names. A build with no stamp,
// such as every `go test`, ranks its entries by id (entryOrder), so an entry whose id sorts below
// the floor's entry moves DaemonAPIFloor() and every number above it by one. A test that makes a
// pod at a fixed contract then finds that pod below the floor. A stamped build numbers its entries
// in main's merge order, so no release meets this. The control adds an entry below the floor to
// the registered ones, and it is refused by name.
func TestNoEntrySortsBelowTheFloorsEntry(t *testing.T) {
	floor := floorEntry(t)
	for _, refusal := range refusedBelowTheFloor(registeredEntries, floor) {
		t.Error(refusal)
	}

	t.Run("an entry made below the floor's entry is refused", func(t *testing.T) {
		below := contractEntry{id: 20261129000000, slug: "below-the-floor"}
		refusals := refusedBelowTheFloor(slices.Concat(registeredEntries, []contractEntry{below}), floor)
		if !slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(refusal, below.fileName()) }) {
			t.Errorf("the refusals %q name no %s, want it refused", refusals, below.fileName())
		}
	})
}
