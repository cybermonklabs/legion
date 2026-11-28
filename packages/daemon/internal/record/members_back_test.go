package record

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The selection of the members the first boot brings back (membersBack) names how each member's
// tree left from its root's records, in its order: a close at the merge, the operator's hold of the
// tree or suspension of a claim of the root, a failed claim of the root, the root's own status, and
// the return of a root that still owes its members. It takes a member held from a phase as standing
// in that phase, and one whose phase worker its tree's linger close retired, and it leaves out a
// member at admitted, one whose phase worker's own exit suspended it, one whose phase worker was
// retired while its tree's cleanup had not started, and one under a root that runs and owes
// nothing. Each case is one root, with one member in implementing whose implementer the daemon
// suspended unless the case says otherwise.
func TestEachMemberBackNamesHowItsTreeLeft(t *testing.T) {
	const root, member = "CAPTURE-1", "CAPTURE-2"
	for _, tc := range []struct {
		name string
		// edit changes the world of the case from the root at backlog, out of Legion's work.
		edit func(w *membersBackWorld)
		want []MemberBack
	}{
		{name: "a root set to backlog", want: []MemberBack{{Key: member, Phase: phase.Implementing, Root: root, Left: "backlog"}}},
		{name: "a root closed at its merge", edit: func(w *membersBackWorld) {
			w.issues[0].status = "done"
			w.merged[root] = true
		}, want: []MemberBack{{Key: member, Phase: phase.Implementing, Root: root, Left: TreeLeftMerge}}},
		{name: "a root whose tree the operator holds", edit: func(w *membersBackWorld) { w.operator[root] = true },
			want: []MemberBack{{Key: member, Phase: phase.Implementing, Root: root, Left: TreeLeftOperator}}},
		{name: "a root whose architect the operator suspended", edit: func(w *membersBackWorld) {
			w.claims[roleOf{issue: root, role: claim.RoleArchitect}] = backClaim{state: supervise.StateSuspended, by: supervise.SuspendedByOperator}
		}, want: []MemberBack{{Key: member, Phase: phase.Implementing, Root: root, Left: TreeLeftOperator}}},
		{name: "a root whose architect failed", edit: func(w *membersBackWorld) {
			w.claims[roleOf{issue: root, role: claim.RoleArchitect}] = backClaim{state: supervise.StateFailed}
		}, want: []MemberBack{{Key: member, Phase: phase.Implementing, Root: root, Left: TreeLeftFailure}}},
		{name: "a root back in work that owes its members", edit: func(w *membersBackWorld) {
			w.issues[0].phase, w.issues[0].status, w.issues[0].membersOwed = phase.Admitted, "todo", true
		}, want: []MemberBack{{Key: member, Phase: phase.Implementing, Root: root, Left: TreeLeftReturned}}},
		{name: "a member held from testing", edit: func(w *membersBackWorld) {
			w.issues[1].phase, w.issues[1].heldFrom = phase.Held, phase.Testing
			w.claims[roleOf{issue: member, role: claim.RoleTester}] = backClaim{state: supervise.StateSuspended, by: supervise.SuspendedByDaemon}
		}, want: []MemberBack{{Key: member, Phase: phase.Held, Root: root, Left: "backlog"}}},
		{name: "a root that runs and owes nothing", edit: func(w *membersBackWorld) {
			w.issues[0].phase, w.issues[0].status = phase.Implementing, "in_progress"
		}},
		{name: "a member at admitted", edit: func(w *membersBackWorld) { w.issues[1].phase = phase.Admitted }},
		{name: "a member its worker's own exit suspended", edit: func(w *membersBackWorld) {
			w.claims[roleOf{issue: member, role: claim.RoleImplementer}] = backClaim{state: supervise.StateSuspended, by: supervise.SuspendedByExit}
		}},
		{name: "a member whose implementer its tree's linger close retired", edit: func(w *membersBackWorld) {
			w.claims[roleOf{issue: member, role: claim.RoleImplementer}] = backClaim{state: supervise.StateRetired, lingerClosed: true}
		}, want: []MemberBack{{Key: member, Phase: phase.Implementing, Root: root, Left: "backlog"}}},
		{name: "a member whose implementer was retired with its tree's cleanup not started", edit: func(w *membersBackWorld) {
			w.claims[roleOf{issue: member, role: claim.RoleImplementer}] = backClaim{state: supervise.StateRetired}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			world := membersBackWorld{
				issues: []backIssue{
					{key: root, tree: root, status: "backlog", phase: phase.Done},
					{key: member, tree: root, status: "in_progress", phase: phase.Implementing},
				},
				claims: map[roleOf]backClaim{
					{issue: member, role: claim.RoleImplementer}: {state: supervise.StateSuspended, by: supervise.SuspendedByDaemon},
				},
				merged: map[string]bool{}, operator: map[string]bool{}, handedOver: map[string]bool{}, claimedBy: map[string]string{},
			}
			if tc.edit != nil {
				tc.edit(&world)
			}
			if got := membersBack(world); !slices.Equal(got, tc.want) {
				t.Fatalf("membersBack = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// ReadMembersBack reads from the store which retired claim of a member's phase the release
// before's linger close retired: one bound to the epoch of the member's stored tree whose cleanup
// that release reserved under the workflow's authority, confirmed or not. Four roots a person set
// to backlog each have one member in implementing whose implementer is retired: CAPTURE-10's tree
// cleanup confirmed and CAPTURE-20's still reserved, as that close leaves them; CAPTURE-30's tree
// lifecycle open, as a stop of the claim leaves it; and CAPTURE-40's confirmed under the
// operator's authority, as the operator's close of its tree leaves it. The first boot brings back
// CAPTURE-11 and CAPTURE-21 alone.
func TestReadMembersBackTakesAMemberItsTreesLingerCloseRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	for _, tree := range []struct {
		root, member, authority string
		started, confirmed      bool
	}{
		{root: "CAPTURE-10", member: "CAPTURE-11", authority: "workflow", started: true, confirmed: true},
		{root: "CAPTURE-20", member: "CAPTURE-21", authority: "workflow", started: true},
		{root: "CAPTURE-30", member: "CAPTURE-31", authority: "workflow"},
		{root: "CAPTURE-40", member: "CAPTURE-41", authority: "operator", started: true, confirmed: true},
	} {
		for _, issue := range []struct {
			key, status string
			at          phase.Phase
		}{{tree.root, "backlog", phase.Done}, {tree.member, "in_progress", phase.Implementing}} {
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank,
				last_dispatch_seq, repo, default_branch, github_repo) values ($1, $2, 'CAPTURE', $1, $3, 1, $4, $4, $1, 1, 'acme/widgets', 'main', 'acme/widgets')`,
				issue.key, tree.root, string(issue.at), issue.status); err != nil {
				t.Fatalf("record %s: %v", issue.key, err)
			}
		}
		if _, err := st.Pool().Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at)
			values ('capture', $1, 1, $2, $3, case when $4::boolean then now() end)`, tree.root, tree.authority, tree.started, tree.confirmed); err != nil {
			t.Fatalf("record the lifecycle of the tree %s: %v", tree.root, err)
		}
		conversionClaim(t, st, "capture", tree.member, claim.RoleImplementer, tree.root, 1, 0, "retired", "")
	}
	var members []MemberBack
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		members, err = ReadMembersBack(ctx, tx, "CAPTURE")
		must(t, err)
	})
	want := []MemberBack{
		{Key: "CAPTURE-11", Phase: phase.Implementing, Root: "CAPTURE-10", Left: "backlog"},
		{Key: "CAPTURE-21", Phase: phase.Implementing, Root: "CAPTURE-20", Left: "backlog"},
	}
	if !slices.Equal(members, want) {
		t.Fatalf("the members the first boot brings back are %+v, want %+v", members, want)
	}
}
