//go:build e2e

package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheStartupRecoveryOfThreeHundredFiftyThousandClosedIssuesLive(t *testing.T) {
	const closed = 350000
	began := time.Now()
	const heldBatch = 100
	r := newRecoveryRig(t, recoveryScenario{closed: closed, holdAt: heldBatch})
	first := r.eligible("Rotate the signing keys before the audit", "")
	seedClosedHistory(t, r.scratch.database, first, "", r.first, closed)
	r.boot()
	t.Logf("the daemon booted on %d closed issues and %s after %s", closed, first, time.Since(began).Round(time.Millisecond))
	held := testwait.Receive(t, "the recovery of 350000 closed issues to reach its hundredth batch", r.trace.held)
	var staged, visible int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from dispatch_recovery_rows where generation = $1),
		(select count(*) from published_dispatch_recovery_rows where generation = $1)`, held.generation).Scan(&staged, &visible); err != nil {
		t.Fatal(err)
	}
	close(r.trace.release)
	if staged != (heldBatch-1)*recoveryMirrorBatchSize {
		t.Fatalf("before its batch %d generation %d holds %d staged rows; want %d", heldBatch, held.generation, staged, (heldBatch-1)*recoveryMirrorBatchSize)
	}
	if visible != 0 {
		t.Fatalf("while generation %d of the 350000 closed issues was still staging, readers saw %d of its %d staged rows; want none before it is published", held.generation, visible, staged)
	}
	t.Logf("generation %d held %d staged rows before its batch %d and readers saw none of them, after %s", held.generation, staged, heldBatch, time.Since(began).Round(time.Millisecond))
	r.recoveredAndAdmitted(t, first)
	testwait.Eventually(t, "the recovery of 350000 closed issues to publish a generation or to run past its database deadline", func() bool {
		_, published, _, _, _ := r.trace.report()
		return len(published) != 0 || r.trace.overrunNow()
	})
	r.trace.deadlineKept(t, "while the recovery staged 350000 closed issues")
	order, published, _, _, longest := r.trace.report()
	t.Logf("generations staged %v, published %+v, longest recovery work %v under the %s deadline, after %s",
		order, published, longest, r.trace.bound, time.Since(began).Round(time.Millisecond))
	if len(published) == 0 {
		t.Fatal("the recovery of 350000 closed issues published no generation")
	}
	for _, p := range published {
		if p.staged < closed {
			t.Fatalf("the recovery published generation %d with %d staged rows; want each published generation to hold its whole listing of %d closed issues", p.generation, p.staged, closed)
		}
	}
	testwait.Eventually(t, "the copy to hold the 350000 closed issues as done", func() bool {
		done, _ := r.mirrored(t, closed)
		return done == closed
	})
	_, _, _, _, longest = r.trace.report()
	t.Logf("the copy holds the %d closed issues as done after %s; longest recovery work %v", closed, time.Since(began).Round(time.Millisecond), longest)
	if starts := r.architectStarts(first); starts != 1 {
		t.Fatalf("the architect of %s started %d times; want once", first, starts)
	}
	r.trace.deadlineKept(t, "once the copy of 350000 closed issues finished")
	t.Logf("the startup recovery of %d closed issues kept its deadlines and admitted %s once, in %s", closed, first, time.Since(began).Round(time.Millisecond))
}
