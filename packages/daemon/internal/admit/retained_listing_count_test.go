package admit

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
)

const (
	countedListingFailedMsg  = "admission: a retained listing failed and rolled back alone; it stays retained for the next owed pass"
	countedListingDroppedMsg = "admission: a retained listing failed in owed passes in a row and is dropped; a later listing of its issue queues it again"
)

type countRig struct {
	t         *testing.T
	admission *Admission
	logs      *testlog.Buffer
	mu        sync.Mutex
	drops     [][]string
}

const countedKey = "LEGION-215"

var errCountedRefusal = errors.New("the store refuses the listing")

func newCountRig(t *testing.T) *countRig {
	t.Helper()
	r := &countRig{t: t, logs: &testlog.Buffer{}}
	r.admission = newAdmission(t, 1, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.admission.UseRetainedListingDrop(func(keys []string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.drops = append(r.drops, keys)
	})
	return r
}

func (r *countRig) list(seq int64) {
	r.admission.QueueRetainedListings(context.Background(), []intake.DispatchIssue{{Key: countedKey, ResolvedRepo: "acme/widgets", Seq: seq,
		Type: "issue.updated", Status: "todo", Title: countedKey, StatusChanged: true}})
}

func (r *countRig) take() heldSummary {
	r.admission.mu.Lock()
	defer r.admission.mu.Unlock()
	return r.admission.retainedListings[countedKey]
}

func (r *countRig) fail(taken heldSummary) {
	r.admission.clearRetainedListings(map[string]heldSummary{countedKey: taken}, map[string]error{countedKey: errCountedRefusal})
}

func (r *countRig) counted() (int, int64, bool) {
	r.admission.mu.Lock()
	defer r.admission.mu.Unlock()
	held, found := r.admission.retainedListings[countedKey]
	return r.admission.retainedFailures[countedKey], held.summary.Seq, found
}

func (r *countRig) told() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.drops)
}

// TestANewerRetainedListingStartsItsFailuresInARowAtNone: LEGION-215's retained listing at seq 2 fails in five owed
// passes in a row. A listing of the issue at seq 3 then replaces it, and fails in the next pass. That is the newer
// listing's first failure in a row: one warning naming one failure, and it stays retained. It is not dropped as the
// sixth failure of the listing it replaced: the drop is after 6 failures in a row of the same listing (INFRA-9179).
func TestANewerRetainedListingStartsItsFailuresInARowAtNone(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.list(2)
	for range 5 {
		r.fail(r.take())
	}
	if count, seq, found := r.counted(); count != 5 || seq != 2 || !found {
		t.Fatalf("after five failed passes the listing is at seq %d (retained %t) with %d failures in a row, want seq 2, retained, 5", seq, found, count)
	}
	r.list(3)
	if count, seq, _ := r.counted(); count != 0 || seq != 3 {
		t.Fatalf("after the listing at seq 3 replaced it, the retained listing is at seq %d with %d failures in a row, want seq 3 and none", seq, count)
	}
	r.fail(r.take())
	warned := loggedAs(t, r.logs, countedListingFailedMsg)
	if len(warned) != 6 {
		t.Fatalf("six failed passes wrote %d warnings, want one per failure: %s", len(warned), r.logs.String())
	}
	if last := warned[5]; last["level"] != "WARN" || last["issue"] != countedKey || last["seq"] != float64(3) || last["failures"] != float64(1) {
		t.Fatalf("the newer listing's failure wrote %v, want a warning for %s at seq 3 naming one failure in a row", last, countedKey)
	}
	if dropped := loggedAs(t, r.logs, countedListingDroppedMsg); len(dropped) != 0 || r.told() != 0 {
		t.Fatalf("the newer listing's first failure dropped it (%d lines, %d drops told), want it retained: %s", len(dropped), r.told(), r.logs.String())
	}
	if count, seq, found := r.counted(); count != 1 || seq != 3 || !found {
		t.Fatalf("after its first failure the listing is at seq %d (retained %t) with %d failures in a row, want seq 3, retained, 1", seq, found, count)
	}
}

func TestAPassThatAppliedAReplacedListingKeepsTheNewerListingsCount(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.list(2)
	for range 3 {
		r.fail(r.take())
	}
	taken := r.take()
	r.list(2)
	if r.take().stamp == taken.stamp {
		t.Fatal("UNKNOWN: the second listing at seq 2 did not replace the one the pass took")
	}
	r.admission.clearRetainedListings(map[string]heldSummary{countedKey: taken}, nil)
	if count, seq, found := r.counted(); count != 3 || seq != 2 || !found {
		t.Fatalf("after the pass applied the replaced listing, the retained listing is at seq %d (retained %t) with %d failures in a row, want seq 2, retained, 3",
			seq, found, count)
	}
}

// TestARetainedListingReplacedWhileItsPassRanIsNeitherCountedNorDropped: an owed pass takes LEGION-215's retained
// listing at seq 2, which has failed in five passes in a row, and fails it again. Before that pass commits, a listing of
// the issue at seq 3 replaces it. The failure was the old listing's: the newer listing stays retained with no failure
// counted, no warning or drop line is written, and the daemon is told of no drop (INFRA-9179).
func TestARetainedListingReplacedWhileItsPassRanIsNeitherCountedNorDropped(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.list(2)
	for range 5 {
		r.fail(r.take())
	}
	taken := r.take()
	r.list(3)
	r.fail(taken)
	if n := len(loggedAs(t, r.logs, countedListingFailedMsg)); n != 5 {
		t.Fatalf("the pass that failed the replaced listing wrote a warning too (%d in all), want only the first five: %s", n, r.logs.String())
	}
	if dropped := loggedAs(t, r.logs, countedListingDroppedMsg); len(dropped) != 0 || r.told() != 0 {
		t.Fatalf("the pass that failed the replaced listing dropped it (%d lines, %d drops told), want no drop: %s", len(dropped), r.told(), r.logs.String())
	}
	if count, seq, found := r.counted(); count != 0 || seq != 3 || !found {
		t.Fatalf("after the pass the retained listing is at seq %d (retained %t) with %d failures in a row, want the listing at seq 3, retained, with none",
			seq, found, count)
	}
	if !strings.Contains(r.logs.String(), `"seq":2`) {
		t.Fatalf("UNKNOWN: the five failures of the listing at seq 2 wrote no line naming seq 2: %s", r.logs.String())
	}
}
