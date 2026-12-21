package admit

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// rmOpenChild is a Dispatch child of a mid-phase member that Legion does not run: it stands in
// backlog, so Dispatch shows it open under that member (dispatch://INFRA-3320 R9).
const rmOpenChild = "LEGION-310"

// Readmission may hold a default worker's new start, but a member already in acceptance
// regains its existing roles without reopening the acceptance boundary.
func TestAReadmittedMembersNewWorkerStartWaitsOnAnOpenChild(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		first func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "the design gate opens first", first: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			registerApprovedSpec(t, pool, admission, "root-gate")
		}},
		{name: "the promotion comes first", first: promoteRoot},
	} {
		for _, row := range []struct {
			name   string
			parent string
		}{
			{name: "an open child holds the implementing member's new start", parent: rmImplementing},
			{name: "an open child does not reopen accepting", parent: rmAccepting},
			{name: "the control: no open child"},
		} {
			t.Run(run.name+"/"+row.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission, _ := readmittedAdmission(t, 1)
				readmittedTree(t, pool, admission, false)
				if row.parent != "" {
					seedMirrorChild(t, pool, rmOpenChild, "backlog", row.parent)
				}

				run.first(t, pool, admission)

				if got, want := memberStarts(t, pool, rmMerging), []memberStart{{role: claim.RoleMerger, withTask: true}}; !reflect.DeepEqual(got, want) {
					t.Fatalf("the starts of the merging %s = %+v, want %+v: the other members come back as before", rmMerging, got, want)
				}
				accepting := issue(t, pool, rmAccepting)
				want := []memberStart{{role: claim.RoleArchitect}, {role: claim.RoleImplementer}}
				if got, steps := memberStarts(t, pool, rmAccepting), stepStarts(t, pool, rmAccepting); accepting.Phase != phase.Accepting ||
					accepting.ChildrenWait != nil || !reflect.DeepEqual(got, want) || len(steps) != 1 {
					t.Fatalf("the accepting %s = phase %s with starts %+v and step starts %+v, want accepting with %+v and one step start",
						rmAccepting, accepting.Phase, got, steps, want)
				}
				member := issue(t, pool, rmImplementing)
				if row.parent != rmImplementing {
					want := []memberStart{{role: claim.RoleImplementer, withTask: true, needsSlot: true}}
					if got := memberStarts(t, pool, rmImplementing); member.Phase != phase.Implementing || !reflect.DeepEqual(got, want) {
						t.Fatalf("the implementing %s = phase %s with starts %+v, want implementing with %+v",
							rmImplementing, member.Phase, got, want)
					}
					return
				}
				if member.Phase != phase.AwaitingChildren || member.ChildrenWait == nil || member.ChildrenWait.Start != phase.Implementing ||
					!slices.Equal(member.ChildrenWait.Children, []string{rmOpenChild}) {
					t.Fatalf("the member %s with an open child = phase %s, wait %+v; want implementing held on %s",
						rmImplementing, member.Phase, member.ChildrenWait, rmOpenChild)
				}
				noWorkerLaunch(t, pool, rmImplementing, claim.RoleImplementer)
				if got, steps := memberStarts(t, pool, rmImplementing), stepStarts(t, pool, rmImplementing); len(got) != 0 || len(steps) != 0 {
					t.Fatalf("the waiting member's starts = %+v, step starts = %+v; want neither while it waits", got, steps)
				}
			})
		}
	}
}

func TestAnOwedMemberStartSurvivesANewChildDuringReadmission(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		fileWhileHeld bool
	}{
		{name: "a new child opens while catch-up holds the root", fileWhileHeld: true},
		{name: "a new child is seen on the root's return"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const newChild = "LEGION-311"
			pool := migratedPool(t)
			admission, _ := readmittedAdmission(t, 1)
			readmittedTree(t, pool, admission, false)
			admission.HoldForCatchUp(rmRoot)
			// A mid-phase member that was already waiting stays there through re-admission.
			member := issue(t, pool, rmImplementing)
			member.Phase = phase.AwaitingChildren
			member.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: pwTask(rmImplementing, phase.Implementing),
				Reason: "an open child held implementing", Since: fixedNow, Children: []string{rmOpenChild}}
			member.ChildrenWaitedAt = &fixedNow
			putIssue(t, pool, member)
			seedMirrorChild(t, pool, rmOpenChild, "backlog", rmImplementing)
			registerApprovedSpec(t, pool, admission, "root-gate")

			moveChild(t, pool, admission, "child-done", rmOpenChild, rmImplementing, "done", 2)

			want := []memberStart{{role: claim.RoleImplementer, withTask: true, needsSlot: true}}
			if member, starts := issue(t, pool, rmImplementing), memberStarts(t, pool, rmImplementing); member.Phase != phase.Implementing || !reflect.DeepEqual(starts, want) || holdsSlot(t, pool, rmImplementing) {
				t.Fatalf("the member after its child closes = phase %s, starts %+v, slots %+v; want implementing with its start waiting for a slot",
					member.Phase, starts, slots(t, pool))
			}
			if !issue(t, pool, rmRoot).MembersOwed {
				t.Fatal("catch-up must still hold the root's member return")
			}
			if row.fileWhileHeld {
				moveChild(t, pool, admission, "new-child", newChild, rmImplementing, "backlog", 1)
				if member := issue(t, pool, rmImplementing); member.Phase != phase.Implementing || member.ChildrenWait != nil {
					t.Fatalf("the member with a new child while its root is held = phase %s, wait %+v; want its owed implementing start to stand",
						member.Phase, member.ChildrenWait)
				}
				if !issue(t, pool, rmRoot).MembersOwed {
					t.Fatal("opening the child must not run the root's deferred member return")
				}
			} else {
				// The release pass sees the open child and the owed start for the first time together.
				seedMirrorChild(t, pool, newChild, "backlog", rmImplementing)
			}

			admission.ReleaseCatchUp(rmRoot)
			spPass(t, pool, admission)

			member = issue(t, pool, rmImplementing)
			if member.Phase != phase.Implementing || member.ChildrenWait != nil {
				t.Fatalf("the member after releasing catch-up = phase %s, wait %+v; want implementing without a new child wait",
					member.Phase, member.ChildrenWait)
			}
			if starts := memberStarts(t, pool, rmImplementing); !reflect.DeepEqual(starts, want) {
				t.Fatalf("the member after releasing catch-up has starts %+v, want its one existing start %+v", starts, want)
			}
			spNoChildStop(t, pool, rmImplementing)
			if issue(t, pool, rmRoot).MembersOwed {
				t.Fatal("the root's return should have cleared its mark")
			}
		})
	}
}

// The tree of the carried-root case: a root another tree handed to Legion carrying its slot in
// implementing (record.QueuedRoot), and a member under it in the middle of implementing.
const (
	crRoot      = "LEGION-400"
	crMember    = "LEGION-401"
	crOpenChild = "LEGION-402"
)

// noWorkerLaunch fails if a start of key's phase role or a child-triggered stop is queued.
func noWorkerLaunch(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) {
	t.Helper()
	for _, start := range startsOf(t, pool, key) {
		if start.role == role {
			t.Fatalf("the waiting %s has a start of its %s queued (%+v), want none: no worker is launched while its child is open", key, role, start)
		}
	}
	spNoChildStop(t, pool, key)
}

// stepStarts is each step record row of key's outbox that starts a run (stepWrites), in the order
// they were written.
func stepStarts(t *testing.T, pool *pgxpool.Pool, key string) []record.StepRecord {
	t.Helper()
	return slices.DeleteFunc(stepWrites(t, pool, key), func(w record.StepRecord) bool { return w.EndedAt != nil })
}

// Promotion starts a root that carried its implementation slot, and may hold a default member's
// new start. The next pass must leave the root's delivered entry running.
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
				// Inspect the promotion before the next admission pass.

				// 1. The root's carried implementing starts, open child or not.
				root := issue(t, pool, crRoot)
				if root.Phase != phase.Implementing || root.ChildrenWait != nil || root.HandedOverFrom != "" || !treeOpen(t, pool, crRoot) {
					t.Fatalf("the promoted root = phase %s, held start %+v, handed over from %q, tree open %t; want implementing in a tree of its own, nothing held",
						root.Phase, root.ChildrenWait, root.HandedOverFrom, treeOpen(t, pool, crRoot))
				}
				if starts := pwWorkerStarts(t, pool, crRoot); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task == "" {
					t.Fatalf("the root's worker starts = %+v, want the implementer's start of the phase it carries", starts)
				}

				// 2. The member under it waits on its open child with no launch queued; in the control
				// row it has its implementer's start.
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
				spNoChildStop(t, pool, crRoot)

				// Delivery makes the root's entry active, even if its member is still open.
				token := putWorkerClaim(t, pool, crRoot, crRoot, claim.RoleImplementer, root.Generation, supervise.StateWorking, "")
				pwDeliver(t, pool, crRoot, token, pnWorkerStart(t, pool, crRoot, claim.RoleImplementer))
				spPass(t, pool, admission)

				root = issue(t, pool, crRoot)
				if root.Phase != phase.Implementing || root.ChildrenWait != nil || !holdsSlot(t, pool, crRoot) {
					t.Fatalf("the root after the next pass = phase %s, wait %+v, slots %+v; want the same implementation running",
						root.Phase, root.ChildrenWait, slots(t, pool))
				}
				spNoChildStop(t, pool, crRoot)
				if !row.child {
					return
				}
				if member := issue(t, pool, crMember); member.Phase != phase.AwaitingChildren {
					t.Fatalf("the member after the next pass = phase %s, want still awaiting_children", member.Phase)
				}
				noWorkerLaunch(t, pool, crMember, claim.RoleImplementer)
			})
		}
	}
}

// The first pass after an upgrade clears a stale member-return mark without restarting or
// stopping a member whose worker already received its start.
func TestAMemberAlreadyStartedByAnEarlierReleaseKeepsWorkingWithAnOpenChild(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		child bool
	}{
		{name: "with an open child", child: true},
		{name: "the control: no open child", child: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			readmittedTree(t, pool, admission, false)
			earlierReleasePromotes(t, pool, admission)
			// The member's worker took the start that promotion queued, so it is in the middle of
			// implementing when its child is filed: the outbox delivered that start to the
			// implementer's claim, which works it.
			token := pwRoleToken(t, rmImplementing, claim.RoleImplementer)
			pwDeliver(t, pool, rmImplementing, token, pnWorkerStart(t, pool, rmImplementing, claim.RoleImplementer))
			if _, err := pool.Exec(context.Background(), `update claims set state = $2, suspended_by = '' where token = $1`,
				string(token), string(supervise.StateWorking)); err != nil {
				t.Fatalf("set the implementer of %s working: %v", rmImplementing, err)
			}
			takeSlot(t, pool, rmImplementing)
			if row.child {
				seedMirrorChild(t, pool, rmOpenChild, "backlog", rmImplementing)
			}
			if root := issue(t, pool, rmRoot); !root.MembersOwed || !holdsSlot(t, pool, rmRoot) {
				t.Fatalf("the root the earlier release promoted = %#v, slots %+v; want it still marked and holding its slot: the case's premise", root, slots(t, pool))
			}
			if member, starts := issue(t, pool, rmImplementing), memberStarts(t, pool, rmImplementing); member.Phase != phase.Implementing || len(starts) != 0 {
				t.Fatalf("the member %s before the pass = phase %s with starts %+v; want implementing with its start delivered: the case's premise", rmImplementing, member.Phase, starts)
			}
			openRootGate(t, pool)

			spPass(t, pool, admission)

			if issue(t, pool, rmRoot).MembersOwed {
				t.Fatal("the root the earlier release promoted still owes its members' return after the pass, want its stale mark cleared")
			}
			if member, starts := issue(t, pool, rmImplementing), memberStarts(t, pool, rmImplementing); member.Phase != phase.Implementing ||
				member.ChildrenWait != nil || len(starts) != 0 || !holdsSlot(t, pool, rmImplementing) {
				t.Fatalf("the member after the first pass = phase %s, wait %+v, starts %+v; want its already delivered implementation to keep its slot",
					member.Phase, member.ChildrenWait, starts)
			}
			if state, by := pwClaimState(t, pool, token); state != supervise.StateWorking || by != "" {
				t.Fatalf("the implementer's claim = %s by %q, want it still working", state, by)
			}
			spNoChildStop(t, pool, rmImplementing)
		})
	}
}
