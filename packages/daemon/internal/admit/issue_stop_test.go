package admit

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const stopOutside = "LEGION-6"

func beneathClaims() []ownerClaim {
	return []ownerClaim{
		{tree: ownerRoot, issue: ownerGrandchild, role: claim.RoleImplementer, session: "ses-grandchild-implementer", state: supervise.StateWorking, turn: true},
		{tree: ownerRoot, issue: ownerNephew, role: claim.RoleImplementer, session: "ses-nephew-implementer", state: supervise.StateWorking, turn: true},
	}
}

func stopTreeClaims() []ownerClaim {
	return append(treeClaims(), beneathClaims()...)
}

func outsideClaims() []ownerClaim {
	return []ownerClaim{
		{tree: stopOutside, issue: stopOutside, role: claim.RoleArchitect, session: "ses-outside-architect", state: supervise.StateWorking},
		{tree: stopOutside, issue: stopOutside, role: claim.RoleImplementer, session: "ses-outside-implementer", state: supervise.StateWorking, turn: true},
	}
}

func seedStopTree(t *testing.T, shape func(map[string]*record.Issue)) *ownerRig {
	t.Helper()
	rig := seedOwnerTree(t, shape)
	parent := ownerChild
	outside := record.Issue{Key: stopOutside, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: stopOutside, Tree: stopOutside, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "F", HandedOver: true, LastDispatchSeq: 1}
	index := len(slots(t, rig.pool))
	inTx(t, rig.pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		if err := seedPut(ctx, tx, records, outside); err != nil {
			t.Fatalf("put %s: %v", stopOutside, err)
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: stopOutside, Index: index, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("put the slot of %s: %v", stopOutside, err)
		}
		seedLifecycleTx(t, tx, stopOutside)
	})
	seedSessionClaims(t, rig.pool, beneathClaims()...)
	seedSessionClaims(t, rig.pool, outsideClaims()...)
	return rig
}

func (r *ownerRig) personMove(key, status string, labelled bool) {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	seq := recorded.LastDispatchSeq + 1
	r.applyEvent(fmt.Sprintf("%s-%d-%s-labelled-%t", key, seq, status, labelled), intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo,
		Seq: seq, Type: "issue.updated", Status: status, Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent),
		HandedOver: labelled, PersonActor: "smoke"})
}

type stopEnd struct {
	issue string
	role  claim.Role
	cuts  bool
}

func stopEnds(rows []effect) []stopEnd {
	var ends []stopEnd
	for _, row := range rows {
		if request, ok := row.payload.(record.SuperviseRequest); ok && request.Op == "end_session" {
			ends = append(ends, stopEnd{issue: row.issue, role: request.Role, cuts: request.CutsTurn})
		}
	}
	slices.SortFunc(ends, func(a, b stopEnd) int { return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.role, b.role)) })
	return ends
}

func endsOf(ends []stopEnd, issue string) []stopEnd {
	return slices.DeleteFunc(slices.Clone(ends), func(end stopEnd) bool { return end.issue != issue })
}

func wantCutEnds(t *testing.T, ends []stopEnd, claims []ownerClaim, why string) {
	t.Helper()
	for _, c := range claims {
		if !slices.Contains(ends, stopEnd{issue: c.issue, role: c.role, cuts: true}) {
			t.Errorf("the ends %+v hold no end of the %s of %s that cuts its turn: %s", ends, c.role, c.issue, why)
		}
	}
}

func TestRemovingTheLegionLabelOfARunningRootStopsItsTreeAsTheBacklogDoes(t *testing.T) {
	t.Parallel()
	stop := func(status string, labelled bool) []stopEnd {
		rig := seedStopTree(t, nil)
		rig.personMove(ownerRoot, status, labelled)
		if root := issue(t, rig.pool, ownerRoot); !root.Lingers() || root.Phase != phase.Done {
			t.Fatalf("%s after the person's move to %s, labelled %t, stands at %s, linger %v; want its run left and its tree lingering",
				ownerRoot, status, labelled, root.Phase, root.LingerUntil)
		}
		return stopEnds(effects(t, rig.pool))
	}
	backlog := stop("backlog", true)
	wantCutEnds(t, backlog, stopTreeClaims(), "a move to the backlog ends every agent of the tree, or this comparison is of two moves that stop nothing")
	if unlabelled := stop("in_progress", false); !reflect.DeepEqual(unlabelled, backlog) {
		t.Fatalf("the removal of the legion label of %s ended %+v, want what its move to the backlog ended, %+v", ownerRoot, unlabelled, backlog)
	}
}

func TestAStillLabelledRunningIssueIsNotStopped(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	for _, key := range []string{ownerRoot, ownerChild} {
		recorded := issue(t, rig.pool, key)
		seq := recorded.LastDispatchSeq + 1
		rig.applyEvent(fmt.Sprintf("%s-%d-retitled", key, seq), intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: seq,
			Type: "issue.updated", Status: recorded.Status, Title: "retitled " + key, Rank: recorded.Rank, Parent: deref(recorded.Parent),
			HandedOver: recorded.HandedOver, PersonActor: "smoke"})
	}
	if ends := stopEnds(effects(t, rig.pool)); len(ends) != 0 {
		t.Fatalf("a person's edit of the labelled running root and of its child, which never carried the label, ended %+v; want nothing stopped", ends)
	}
	for _, key := range []string{ownerRoot, ownerChild} {
		if got := issue(t, rig.pool, key); got.Phase != phase.Implementing || got.Lingers() {
			t.Fatalf("%s after the edit stands at %s, linger %v; want it still implementing", key, got.Phase, got.LingerUntil)
		}
	}
}

func TestAStoppedChildStopsTheIssuesBeneathItAndLeavesTheRestRunning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   string
		labelled bool
	}{
		{name: "a person's backlog", status: "backlog"},
		{name: "a person's icebox", status: "icebox"},
		{name: "the removal of its legion label", status: "in_progress", labelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, func(issues map[string]*record.Issue) { issues[ownerChild].HandedOver = tc.labelled })
			rig.personMove(ownerChild, tc.status, false)
			if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != tc.status {
				t.Fatalf("%s after %s stands at %s with status %s, want its run left at status %s", ownerChild, tc.name, got.Phase, got.Status, tc.status)
			}
			ends := stopEnds(effects(t, rig.pool))
			var beneath []ownerClaim
			for _, c := range stopTreeClaims() {
				if c.issue == ownerChild || c.issue == ownerGrandchild {
					beneath = append(beneath, c)
				}
			}
			wantCutEnds(t, ends, beneath, "the stop of an issue ends its agents and the agents of each issue beneath it in its tree")
			if got := issue(t, rig.pool, ownerGrandchild); got.Phase != phase.Done || got.Status != "in_progress" {
				t.Fatalf("%s beneath the stopped child stands at %s with status %s, want its run left and its Dispatch status kept", ownerGrandchild, got.Phase, got.Status)
			}
			for _, key := range []string{ownerRoot, ownerSibling, ownerNephew} {
				if of := endsOf(ends, key); len(of) != 0 {
					t.Errorf("%s of %s ended %+v of %s, want nothing ended: it stands beside or above the child", tc.name, ownerChild, of, key)
				}
			}
		})
	}
}

func TestAStopReachesADescendantThatRunsAsATreeOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, key := range []string{ownerRoot, ownerChild} {
		t.Run("the backlog of "+key, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			rig.personMove(key, "backlog", issue(t, rig.pool, key).HandedOver)
			wantCutEnds(t, stopEnds(effects(t, rig.pool)), outsideClaims(), "an open descendant stops at every depth, also one that runs as a tree of its own")
		})
	}
}

func TestARootsResumeStartsNoDescendantAndAChildsOwnTodoResumesIt(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	rig.personMove(ownerRoot, "backlog", true)
	rig.personMove(ownerRoot, "todo", true)
	settleOwedPasses(t, rig.pool, rig.admission)
	if root := issue(t, rig.pool, ownerRoot); root.Lingers() || root.Generation != 2 {
		t.Fatalf("%s after the person's todo stands at %s, generation %d, linger %v; want it re-admitted at generation 2", ownerRoot, root.Phase, root.Generation, root.LingerUntil)
	}
	for _, key := range []string{ownerChild, ownerGrandchild, ownerSibling, ownerNephew} {
		if got := issue(t, rig.pool, key); got.Phase != phase.Done {
			t.Errorf("%s after its root's resume stands at %s, want it still stopped: a parent's resume resumes no descendant", key, got.Phase)
		}
		if starts := startsOf(t, rig.pool, key); len(starts) != 0 {
			t.Errorf("the starts of %s after its root's resume = %+v, want none", key, starts)
		}
	}
	before := issue(t, rig.pool, ownerChild)
	rig.personMove(ownerChild, "todo", false)
	if got := issue(t, rig.pool, ownerChild); got.Phase == phase.Done || got.Generation != before.Generation+1 || got.Tree != ownerRoot {
		t.Fatalf("%s after a person's todo stands at %s, generation %d, tree %s; want it re-entered in %s at generation %d",
			ownerChild, got.Phase, got.Generation, got.Tree, ownerRoot, before.Generation+1)
	}
	if got := issue(t, rig.pool, ownerGrandchild); got.Phase != phase.Done {
		t.Fatalf("%s after its parent's own todo stands at %s, want it still stopped until its own todo", ownerGrandchild, got.Phase)
	}
}
