package admit

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	crRoot      = "LEGION-400"
	crMember    = "LEGION-401"
	crOpenChild = "LEGION-402"
)

func noWorkerLaunch(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) {
	t.Helper()
	for _, start := range startsOf(t, pool, key) {
		if start.role == role {
			t.Fatalf("the waiting %s has a start of its %s queued (%+v), want none: no worker is launched while its child is open", key, role, start)
		}
	}
	if retired := spRetired(t, pool, key); len(retired) != 0 {
		t.Fatalf("the waiting %s has task retirements %+v, want none: no worker of this generation took the phase", key, retired)
	}
	if ended := pwPayloads[record.PhaseEnded](t, pool, key); len(ended) != 0 {
		t.Fatalf("the waiting %s has phase-ended messages %+v, want none: no worker of this generation took the phase", key, ended)
	}
}

func TestAPromotedCarriedRootStartsItsPhaseWhileAMemberUnderItWaitsOnItsChild(t *testing.T) {
	t.Parallel()
	for _, gate := range []struct {
		name string
		open bool
	}{
		{name: "the design gate opens first", open: true},
		{name: "the promotion finds no gate open", open: false},
	} {
		for _, row := range []struct {
			name  string
			child bool
		}{
			{name: "an open child holds the member", child: true},
			{name: "the control: no open child", child: false},
		} {
			t.Run(gate.name+"/"+row.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := pwAdmission(t, 2)
				carriedRoot(t, pool, crRoot, phase.Implementing, "A")
				takeSlot(t, pool, crRoot)
				midPhaseChild(t, pool, crRoot, crMember, phase.Implementing, "in_progress")
				if gate.open {
					seedGate(t, pool, record.DesignGate{Issue: crRoot, ArtifactID: "artifact-400", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
				}
				if row.child {
					seedMirrorChild(t, pool, crMember, "in_progress", crRoot)
					seedMirrorChild(t, pool, crOpenChild, "backlog", crMember)
				}

				spPassBeforeRank(t, pool, admission)
				ask := rankAsk(t, admission)
				answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
				applyTestRank(t, pool, admission, intake.RankDecisionRead{Ask: ask, Answer: &answer})

				root := issue(t, pool, crRoot)
				if root.Phase != phase.Implementing || root.ChildrenWait != nil || root.HandedOverFrom != "" || !treeOpen(t, pool, crRoot) {
					t.Fatalf("the promoted root = phase %s, held start %+v, handed over from %q, tree open %t; want implementing in a tree of its own, nothing held",
						root.Phase, root.ChildrenWait, root.HandedOverFrom, treeOpen(t, pool, crRoot))
				}
				if starts := pwWorkerStarts(t, pool, crRoot); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task == "" {
					t.Fatalf("the root's worker starts = %+v, want the implementer's start of the phase it carries", starts)
				}

				member := issue(t, pool, crMember)
				if !row.child {
					if starts := pwWorkerStarts(t, pool, crMember); member.Phase != phase.Implementing || len(starts) != 1 || starts[0].role != claim.RoleImplementer {
						t.Fatalf("the member %s = phase %s with worker starts %+v, want implementing with its implementer's start", crMember, member.Phase, starts)
					}
				} else {
					if member.Phase != phase.AwaitingChildren || member.ChildrenWait == nil || member.ChildrenWait.Start != phase.Implementing {
						t.Fatalf("the member %s with an open child = phase %s, wait %+v; want awaiting_children holding the start of implementing",
							crMember, member.Phase, member.ChildrenWait)
					}
					noWorkerLaunch(t, pool, crMember, claim.RoleImplementer)
				}
				if ended := pwPayloads[record.PhaseEnded](t, pool, crRoot); len(ended) != 0 {
					t.Fatalf("phase-ended messages to the root at its promotion = %+v, want none", ended)
				}

				token := putWorkerClaim(t, pool, crRoot, crRoot, claim.RoleImplementer, root.Generation, supervise.StateWorking)
				pwDeliver(t, pool, crRoot, token, pnWorkerStart(t, pool, crRoot, claim.RoleImplementer))
				spPass(t, pool, admission)

				root = issue(t, pool, crRoot)
				ended := pwPayloads[record.PhaseEnded](t, pool, crRoot)
				if !row.child {
					if root.Phase != phase.Implementing || len(ended) != 0 {
						t.Fatalf("the root after the next pass = phase %s with phase-ended messages %+v, want implementing with none", root.Phase, ended)
					}
					return
				}
				if root.Phase != phase.AwaitingChildren || root.ChildrenWait == nil || root.ChildrenWait.Start != phase.Implementing {
					t.Fatalf("the root after the next pass = phase %s, held start %+v; want awaiting_children holding its carried implementing",
						root.Phase, root.ChildrenWait)
				}
				if len(ended) != 1 || ended[0].Role != claim.RoleImplementer || ended[0].To != phase.AwaitingChildren {
					t.Fatalf("phase-ended messages to the root = %+v, want one to its implementer, into awaiting_children", ended)
				}
				if member := issue(t, pool, crMember); member.Phase != phase.AwaitingChildren {
					t.Fatalf("the member after the next pass = phase %s, want still awaiting_children", member.Phase)
				}
				noWorkerLaunch(t, pool, crMember, claim.RoleImplementer)
			})
		}
	}
}
