package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// unrelatedRoot is a tree of another team: it hangs under no issue of the stopped tree, so the
// stop of ownerRoot must not reach it. It is the acceptance counterpart of every refusal below:
// a rig that stopped every issue it could find would fail here rather than score.
const unrelatedRoot = "LEGION-8"

// ancestorsOf walks the recorded parent edges upwards from key and returns the chain, nearest
// first. The walk reads records rather than the tree column, so a member and a root of its own
// read the same way, and the depth it reports is the depth of the parent edges themselves.
func ancestorsOf(t *testing.T, rig *ownerRig, key string) []string {
	t.Helper()
	var chain []string
	for at := issue(t, rig.pool, key); at.Parent != nil; {
		parent := *at.Parent
		chain = append(chain, parent)
		if len(chain) > 8 {
			t.Fatalf("the parent edges above %s do not end: %v", key, chain)
		}
		at = issue(t, rig.pool, parent)
	}
	return chain
}

func seedUnrelatedRoot(t *testing.T, rig *ownerRig) {
	t.Helper()
	other := record.Issue{Key: unrelatedRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: unrelatedRoot, Tree: unrelatedRoot, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "H", HandedOver: true, LastDispatchSeq: 1}
	index := len(slots(t, rig.pool))
	inTx(t, rig.pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		if err := seedPut(ctx, tx, records, other); err != nil {
			t.Fatalf("put %s: %v", unrelatedRoot, err)
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: unrelatedRoot, Index: index, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("put the slot of %s: %v", unrelatedRoot, err)
		}
		seedLifecycleTx(t, tx, unrelatedRoot)
	})
}

// TestABacklogStopOfARootReachesEachIssueAtDepthTwo measures one observation only, the **stop**: how
// far a person's backlog move on a root reaches down the open tree. It is not a cancellation case
// (no close or fold is applied, and the issues stay open), and not an authority case (every move
// here is a person's, so no caller's right is in question).
//
// The depth-two reading is kept as its own case, apart from the depth-one child, because a child
// that is stopped says nothing about its own child being stopped: the two are separate claims and
// a rig that reached only depth one would otherwise score as reaching depth two.
func TestABacklogStopOfARootReachesEachIssueAtDepthTwo(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	seedUnrelatedRoot(t, rig)

	// The chain is enumerated as a positive reading first. A refusal read off a chain that was
	// never built looks exactly like the rule working.
	root := issue(t, rig.pool, ownerRoot)
	child := issue(t, rig.pool, ownerChild)
	member := issue(t, rig.pool, ownerGrandchild)
	ownTree := issue(t, rig.pool, stopOutside)
	other := issue(t, rig.pool, unrelatedRoot)
	for _, at := range []struct {
		key   string
		chain []string
		tree  string
	}{
		{ownerChild, []string{ownerRoot}, root.Tree},
		{ownerGrandchild, []string{ownerChild, ownerRoot}, root.Tree},
		{stopOutside, []string{ownerChild, ownerRoot}, stopOutside},
		{unrelatedRoot, nil, unrelatedRoot},
	} {
		got := issue(t, rig.pool, at.key)
		chain := ancestorsOf(t, rig, at.key)
		if len(chain) != len(at.chain) {
			t.Fatalf("premise: the parent chain above %s = %v, want %v (depth %d)", at.key, chain, at.chain, len(at.chain))
		}
		for i := range chain {
			if chain[i] != at.chain[i] {
				t.Fatalf("premise: the parent chain above %s = %v, want %v", at.key, chain, at.chain)
			}
		}
		if got.Tree != at.tree || !record.InWorkflow(got) || got.StoppedBy != "" {
			t.Fatalf("premise: %s stands in tree %s at %s/%s stopped by %q; want it open in %s with no stop",
				at.key, got.Tree, got.Phase, got.Status, got.StoppedBy, at.tree)
		}
	}
	t.Logf("premise: %s -> %s -> {%s in the root's own tree %s, %s a tree of its own} enumerated open at depth 2; "+
		"%s is another team's root beneath nothing of this tree", ownerRoot, ownerChild, ownerGrandchild, root.Tree, stopOutside, unrelatedRoot)

	rig.personMove(ownerRoot, "backlog", true)

	for _, at := range []string{ownerRoot, ownerChild, ownerGrandchild, stopOutside, unrelatedRoot} {
		got := issue(t, rig.pool, at)
		t.Logf("after the stop: %s stands at %s/%s, generation %d, stopped by %q, lingers %t",
			at, got.Phase, got.Status, got.Generation, got.StoppedBy, got.Lingers())
	}
	// stop, depth 2, the agents. Whether a stop ends the work being done at depth 2 is a separate
	// reading from whether it ends the issue's run: the two can part, and naming one for the other
	// is the substitution this case exists to prevent.
	ends := stopEnds(effects(t, rig.pool))
	t.Logf("after the stop: the ends queued = %+v", ends)
	for _, c := range beneathClaims() {
		if !slices.Contains(ends, stopEnd{issue: c.issue, role: c.role, cuts: true}) {
			t.Errorf("stop at depth 2, the agents: the ends %+v hold no end of the %s of %s that cuts its turn; want the stop of %s to end it",
				ends, c.role, c.issue, ownerRoot)
		}
	}
	if len(endsOf(ends, unrelatedRoot)) != 0 {
		t.Errorf("stop reached past its tree, the agents: the stop of %s ended %+v on %s, which is beneath nothing of its tree",
			ownerRoot, endsOf(ends, unrelatedRoot), unrelatedRoot)
	}

	// stop, depth 1. The child of the stopped root.
	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.StoppedBy != ownerRoot {
		t.Errorf("stop at depth 1: %s after its root's backlog stands at %s, stopped by %q; want its run ended, stopped by %s "+
			"(before the stop it stood at %s)", ownerChild, got.Phase, got.StoppedBy, ownerRoot, child.Phase)
	}

	// stop, depth 2, inside the stopped root's own tree. Its own case: depth 1 above does not imply it.
	if got := issue(t, rig.pool, ownerGrandchild); got.Phase != phase.Done || got.StoppedBy != ownerRoot {
		t.Errorf("stop at depth 2 in the root's own tree: %s after the backlog of %s stands at %s, stopped by %q; "+
			"want its run ended, stopped by %s (before the stop it stood at %s)",
			ownerGrandchild, ownerRoot, got.Phase, got.StoppedBy, ownerRoot, member.Phase)
	}

	// stop, depth 2, an issue that runs as a tree of its own beneath the stopped root.
	if got := issue(t, rig.pool, stopOutside); got.StoppedBy != ownerRoot || record.InWorkflow(got) {
		t.Errorf("stop at depth 2 in a tree of its own: %s after the backlog of %s stands at %s/%s, stopped by %q; "+
			"want it out of the workflow, stopped by %s (before the stop it stood at %s)",
			stopOutside, ownerRoot, got.Phase, got.Status, got.StoppedBy, ownerRoot, ownTree.Phase)
	}

	// stop, the reach boundary. The acceptance counterpart: another team's tree keeps running.
	if got := issue(t, rig.pool, unrelatedRoot); got.StoppedBy != "" || !record.InWorkflow(got) ||
		got.Phase != other.Phase || got.Generation != other.Generation {
		t.Errorf("stop reached past its tree: %s, beneath nothing of the stopped tree, stands at %s/%s, generation %d, stopped by %q; "+
			"want it untouched at %s/%s, generation %d, with no stop",
			unrelatedRoot, got.Phase, got.Status, got.Generation, got.StoppedBy, other.Phase, other.Status, other.Generation)
	}
}
