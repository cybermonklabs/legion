package intake

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
)

// An open that has ended leaves its logical name's count of opens in flight at 0 (opening), so a
// reader's abandon after it closes the abandoned candidate's connection (closeRetired). Two opens
// run and end (a first create, then an update of the current); a create another boot left open
// is planted, and a reader abandons it. The count must be empty, and the daemon must hold no
// connection of the abandoned candidate. The control is opened's decrement removed: the count
// stays at 2 and the reader closes nothing, which no other row catches, since the leak row reads
// on a creator that never opened and the interleaving rows assert only that nothing closes.
func TestAnEndedOpenLeavesAReaderFreeToClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, _, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	d, err := newDurableNames(js, pool, spec, &remadeFailures{})
	if err != nil {
		t.Fatalf("the daemon's creator: %v", err)
	}
	defer d.close()
	github := tableRow(spec.Project, "github")
	for i := range 2 {
		if _, _, err := d.open(context.Background(), github, nil); err != nil {
			t.Fatalf("open %d of %s: %v", i+1, github.Name, err)
		}
	}
	rec := selectionOf(t, pool, github.Name)
	abandoned := consumernames.FreshName(github.Name)
	rec.Op = &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another boot", Candidate: abandoned, Native: consumernames.NativeNew, ReservedAt: time.Now().Add(-time.Hour)}
	putRecord(t, pool, github.Name, rec)
	if _, err := d.info(context.Background(), github.Name); err != nil {
		t.Fatalf("the reader's info of %s: %v", github.Name, err)
	}
	if !slices.Contains(selectionOf(t, pool, github.Name).Retired, abandoned) {
		t.Fatalf("the reader retired nothing of %s, so the row tests nothing", abandoned)
	}
	d.mu.Lock()
	held := slices.Collect(maps.Keys(d.generations))
	count := d.opening[github.Name]
	d.mu.Unlock()
	if slices.Contains(held, abandoned) || count != 0 {
		t.Fatalf("after two opens ended, opening = %d and the daemon holds %v; want 0 and no connection of %s", count, held, abandoned)
	}
}
