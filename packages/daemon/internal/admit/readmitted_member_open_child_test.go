package admit

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rmOpenChild is a Dispatch child of a mid-phase member that Legion does not run: it stands in
// backlog, so Dispatch shows it open under that member (dispatch://INFRA-3320 R9).
const rmOpenChild = "LEGION-310"

// dispatch://INFRA-3320 R9 over dispatch://INFRA-5471's return: a re-admitted tree's first run
// brings its mid-phase members back (admit's startMidPhaseMembers, workflow's StartPromotedWorker),
// and a member whose phase worker the return starts, with an open Dispatch child under it, gets no
// role back. It moves to awaiting_children holding the start of the phase it stands in, whichever
// run brings it back — the pass that finds the tree running once its design gate opened first, or
// the root's promotion — with no start of any role of it, nothing that stops or wakes one, and no
// start of its step. The control row is the same tree with no open child: its implementing member
// gets its phase start back, waiting for a slot, and its member in accepting gets back each role of
// it that ran, with no task, and the start of its step. The other members come back as #5303
// brings them back either way.
func TestAReadmittedMemberWithAnOpenChildComesBackWaitingOnIt(t *testing.T) {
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
			name string
			// held is the member the open child is filed under, "" for the control, stands the
			// phase it stands in and role that phase's role.
			held   string
			stands phase.Phase
			role   claim.Role
		}{
			{name: "an open child holds the implementing member", held: rmImplementing, stands: phase.Implementing, role: claim.RoleImplementer},
			{name: "the control: no open child"},
		} {
			t.Run(run.name+"/"+row.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission, _ := readmittedAdmission(t, 1)
				readmittedTree(t, pool, admission, false)
				if row.held != "" {
					seedMirrorChild(t, pool, rmOpenChild, "backlog", row.held)
				}

				run.first(t, pool, admission)

				if got, want := memberStarts(t, pool, rmMerging), []memberStart{{role: claim.RoleMerger, withTask: true}}; !reflect.DeepEqual(got, want) {
					t.Fatalf("the starts of the merging %s = %+v, want %+v: the other members come back as before", rmMerging, got, want)
				}
				if row.held == "" {
					want := []memberStart{{role: claim.RoleImplementer, withTask: true, needsSlot: true}}
					if member, got := issue(t, pool, rmImplementing), memberStarts(t, pool, rmImplementing); member.Phase != phase.Implementing || !reflect.DeepEqual(got, want) {
						t.Fatalf("the implementing %s = phase %s with starts %+v, want implementing with %+v: its phase start, waiting for a slot",
							rmImplementing, member.Phase, got, want)
					}
					want = []memberStart{{role: claim.RoleArchitect}, {role: claim.RoleImplementer}}
					if member, got, steps := issue(t, pool, rmAccepting), memberStarts(t, pool, rmAccepting), stepStarts(t, pool, rmAccepting); member.Phase != phase.Accepting ||
						!reflect.DeepEqual(got, want) || len(steps) != 1 {
						t.Fatalf("the accepting %s = phase %s with starts %+v and step starts %+v, want accepting with %+v and one step start: each role of it that ran, with no task",
							rmAccepting, member.Phase, got, steps, want)
					}
					return
				}
				member := issue(t, pool, row.held)
				if member.Phase != phase.AwaitingChildren || member.ChildrenWait == nil || member.ChildrenWait.Start != row.stands {
					t.Fatalf("the member %s with an open child = phase %s, wait %+v; want awaiting_children holding the start of %s",
						row.held, member.Phase, member.ChildrenWait, row.stands)
				}
				if len(member.ChildrenWait.Children) != 1 || member.ChildrenWait.Children[0] != rmOpenChild {
					t.Fatalf("the wait of %s names the children %v, want %s alone", row.held, member.ChildrenWait.Children, rmOpenChild)
				}
				noWorkerLaunch(t, pool, row.held, row.role)
				if got := memberStarts(t, pool, row.held); len(got) != 0 {
					t.Fatalf("the starts of the waiting %s = %+v, want none: no role of it comes back while its child is open", row.held, got)
				}
				if steps := stepStarts(t, pool, row.held); len(steps) != 0 {
					t.Fatalf("the step starts of the waiting %s = %+v, want none: its step starts again only with the return", row.held, steps)
				}
			})
		}
	}
}

// The tree of the carried-root case: an orphan carried out of another tree as a root of its own,
// holding its slot in implementing (record.QueuedRoot), and a member under it in the middle of
// implementing.
const (
	crRoot      = "LEGION-400"
	crMember    = "LEGION-401"
	crOpenChild = "LEGION-402"
)

// noWorkerLaunch fails if a start of key's phase role, of work or of news alone, stands in the
// outbox (startsOf reads every one).
func noWorkerLaunch(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) {
	t.Helper()
	for _, start := range startsOf(t, pool, key) {
		if start.role == role {
			t.Fatalf("the waiting %s has a start of its %s queued (%+v), want none: no worker is launched while its child is open", key, role, start)
		}
	}
}

// stepStarts is each step record row of key's outbox that starts a run (stepWrites), in the order
// they were written.
func stepStarts(t *testing.T, pool *pgxpool.Pool, key string) []record.StepRecord {
	t.Helper()
	return slices.DeleteFunc(stepWrites(t, pool, key), func(w record.StepRecord) bool { return w.EndedAt != nil })
}

// dispatch://INFRA-3320 R9 at the promotion of an orphan's carried root holding its slot in
// implementing, both sides in one tree (Verification v13's k12, INFRA-3320 item 45):
//
//  1. the root's carried implementing starts at its promotion, with its worker's launch queued,
//     open child or not: k12 exempts that start alone among carried worker phases;
//  2. a member under it in the middle of its phase, with an open Dispatch child under it, goes
//     to awaiting_children at that same promotion holding the start of its phase, with no launch
//     of its worker queued (admit's startMidPhaseMembers, workflow's StartPromotedWorker).
//
// Each runs with the root's design gate opened before the promotion and with none open at it.
// The control row has no open Dispatch child anywhere: the member's worker is launched at the
// promotion beside the root's.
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

				// 1. The root's carried implementing starts, open child or not.
				root := issue(t, pool, crRoot)
				if root.Phase != phase.Implementing || root.ChildrenWait != nil || root.HandedOverFrom != "" || !treeOpen(t, pool, crRoot) {
					t.Fatalf("the promoted root = phase %s, held start %+v, arrived from %q, tree open %t; want implementing in a tree of its own, nothing held",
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
			})
		}
	}
}
