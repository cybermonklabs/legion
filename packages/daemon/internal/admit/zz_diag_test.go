package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func diagDump(t *testing.T, r *ownerRig, when string, keys ...string) {
	t.Helper()
	for _, key := range keys {
		g := issue(t, r.pool, key)
		t.Logf("DIAG %s | %s phase=%s gen=%d status=%s dstatus=%s last=%d stoppedBy=%q stopSeq=%d readmGen=%d readmSeq=%d todoMove=%d own=%s handout=%d carries=%t starts=%d",
			when, key, g.Phase, g.Generation, g.Status, g.DispatchStatus, g.LastDispatchSeq, g.StoppedBy, g.StopSeq,
			g.ReadmittedGeneration, g.ReadmittedSeq, g.TodoMoveSeq, g.OwnState, g.HandoutSeq, g.CarriesRun(), len(startsOf(t, r.pool, key)))
	}
}

// TestZZDiagListedRoute sends the listing of a stopped root at todo the way the daemon's
// reconcileTaskAdmission does: a listing NeedsRetainedListing holds goes to QueueRetainedListings
// with the status-history read attached (task_admission.go:144, :205, :256), and the owed pass
// applies it; any other goes to Reconcile.
func TestZZDiagListedRoute(t *testing.T) {
	for _, tc := range []struct {
		name   string
		past   int64
		mover  bool
		second bool
		settle bool
	}{{name: "own"}, {name: "later", past: 1, mover: true}, {name: "second", past: 1, mover: true, second: true}, {name: "own-settled", settle: true}} {
		t.Run(tc.name, func(t *testing.T) {
			rig := seedStopTree(t, nil)
			rig.mirrored = true
			rig.personMove(ownerRoot, "backlog", true)
			diagDump(t, rig, "after backlog", ownerRoot)
			stopped := issue(t, rig.pool, ownerRoot)
			seq := stopped.LastDispatchSeq + 1
			listings := []bool{tc.mover}
			if tc.second {
				listings = append(listings, false)
			}
			for i, mover := range listings {
				listed := intake.ListedIssue(dispatch.IssueSummary{Key: ownerRoot, Title: stopped.Title, Status: "todo", Rank: stopped.Rank,
					HandedOver: true, LastSeq: seq + tc.past, ResolvedRepo: stopped.Repo})
				if mover {
					listed.StatusMoveSeq, listed.PersonActor = seq, "smoke"
				}
				recorded := issue(t, rig.pool, ownerRoot)
				retained := NeedsRetainedListing(&recorded, listed)
				history := recorded.TaskRootNeedsHistory(listed.Seq)
				t.Logf("DIAG %s listing %d: retained=%t needsHistory=%t", tc.name, i, retained, history)
				if history {
					listed.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: listed.Seq}
				}
				if retained {
					rig.admission.QueueRetainedListings(t.Context(), []intake.DispatchIssue{listed})
					t.Logf("DIAG owed passes settled: %d", settleOwedPasses(t, rig.pool, rig.admission))
				} else {
					reconcileListed(t, rig.pool, rig.admission, []intake.DispatchIssue{listed}, 1, 1, true)
				}
				diagDump(t, rig, "after listing", ownerRoot)
			}
			rig.applyEvent("the-persons-todo", intake.DispatchIssue{Key: ownerRoot, Seq: seq, Type: "issue.updated", Status: "todo",
				Title: stopped.Title, Rank: stopped.Rank, HandedOver: true, ResolvedRepo: stopped.Repo, PersonActor: "smoke", StatusChanged: true})
			diagDump(t, rig, "after todo", ownerRoot)
			if tc.settle {
				t.Logf("DIAG owed passes settled: %d", settleOwedPasses(t, rig.pool, rig.admission))
				diagDump(t, rig, "after todo and owed passes", ownerRoot)
			}
		})
	}
}
