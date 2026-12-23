package admit

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A carried worker task is owed before the tree's promotion would have run. Its old permit
// ended when the tree parked, so it competes with ordinary starts, not continuations.
func TestReadmittedMemberNewRunsWaitInRankOrder(t *testing.T) {
	t.Parallel()
	const higher = "LEGION-760"
	pool := migratedPool(t)
	a := quiet(t, 1)
	seedSlottedInPhase(t, pool, testProject, rmRoot, "B", phase.Admitted, func(root *record.Issue) {
		root.Title, root.DispatchStatus, root.LastDispatchSeq = "root", "in_progress", 1
	})
	openRootGate(t, pool)
	seedWaiting(t, pool, rmActive, "A")
	midPhaseChild(t, pool, rmRoot, rmImplementing, phase.Implementing, "in_progress")
	putClaimRow(t, pool, rmRoot, rmImplementing, "", claim.RoleTester, 1, "suspended")
	if _, err := pool.Exec(t.Context(), `update issues set repo = 'acme/tools', github_repo = 'acme/tools',
		default_branch = 'release/v7.1' where key = $1`, rmImplementing); err != nil {
		t.Fatal(err)
	}
	seedMirrorChild(t, pool, rmImplementing, "in_progress", rmRoot)
	apply(t, pool, a, "park", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "backlog", Title: "root", Rank: "B", HandedOver: handed}, a.engine)
	apply(t, pool, a, "readmit", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3,
		Type: "issue.updated", Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, a.engine)
	if root := issue(t, pool, rmRoot); !root.MembersOwed || holdsSlot(t, pool, rmRoot) || !holdsSlot(t, pool, rmActive) {
		t.Fatalf("before the gate opens, root owes its members: %t; slots %v, want only %s holding one", root.MembersOwed, slots(t, pool), rmActive)
	}
	seedWaiting(t, pool, higher, "A1")
	registerApprovedSpec(t, pool, a, "root-gate")
	line := waitingLine(t, pool, testProject, nil)
	if member := issue(t, pool, rmImplementing); member.Repo != "acme/tools" || record.Continues(member) ||
		!slices.Contains(line, rmImplementing) || !slices.Contains(line, higher) {
		t.Fatalf("member repo %q, permit %+v, line %v; want the unpermitted member and %s both waiting", member.Repo, member.RunPermit, line, higher)
	}
	if got := issue(t, pool, higher); got.Repo != "acme/widgets" || record.Continues(got) {
		t.Fatalf("higher-ranked candidate repo %q, permit %+v; want a new run in acme/widgets", got.Repo, got.RunPermit)
	}
	runBranchRows(t, pool, rmImplementing)
	assertTesterResume := func(wantClaimable bool) {
		t.Helper()
		rows := slices.DeleteFunc(startsOf(t, pool, rmImplementing), func(start midPhaseStart) bool {
			return start.news || start.role != claim.RoleTester
		})
		if len(rows) != 1 || rows[0].task != "" || rows[0].needsSlot || rows[0].claimable != wantClaimable {
			t.Errorf("previous tester's resume = %+v, want one taskless resume with claimable=%t", rows, wantClaimable)
		}
	}
	assertTesterResume(false)
	apply(t, pool, a, "holder-done", intake.DispatchIssue{Key: rmActive, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.closed", Status: "done", Title: rmActive, Rank: "A"}, a.engine)
	if !holdsSlot(t, pool, higher) || !record.Continues(issue(t, pool, higher)) || record.Continues(issue(t, pool, rmImplementing)) {
		t.Fatalf("slots after the holder finished = %v; want %s admitted first and %s still unpermitted", slots(t, pool), higher, rmImplementing)
	}
	apply(t, pool, a, "higher-done", intake.DispatchIssue{Key: higher, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.closed", Status: "done", Title: higher, Rank: "A1"}, a.engine)
	if !holdsSlot(t, pool, rmImplementing) || !record.Continues(issue(t, pool, rmImplementing)) {
		t.Fatalf("slots after %s finished = %v; want the carried member to have its own permit and slot", higher, slots(t, pool))
	}
	assertTesterResume(true)
}
