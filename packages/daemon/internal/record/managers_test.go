package record

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestIssueManagersReadsRequestedRowsAndReplacesPriorHandover(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	const issue, other, absent = "LEGION-1", "LEGION-2", "LEGION-3"
	first := Manager{Tree: "LEGION-40", Operation: "3ae6dd72-0c24-4408-b826-fc10ba2f3d93"}
	second := Manager{Tree: "LEGION-41", Operation: "1557e517-2889-4ab3-bdc9-8fded06ec13a", ManagedAway: true}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssueManager(ctx, tx, issue, first))
		must(t, records.PutIssueManager(ctx, tx, other, first))
		got, err := records.IssueManagers(ctx, tx, []string{issue, absent})
		must(t, err)
		if want := map[string]Manager{issue: first}; !maps.Equal(got, want) {
			t.Fatalf("first handover: got %v, want %v", got, want)
		}
		must(t, records.PutIssueManager(ctx, tx, issue, second))
		got, err = records.IssueManagers(ctx, tx, []string{issue, other, absent})
		must(t, err)
		if want := map[string]Manager{issue: second, other: first}; !maps.Equal(got, want) {
			t.Fatalf("second handover: got %v, want %v", got, want)
		}
		if got, err = records.IssueManagers(ctx, tx, nil); err != nil || len(got) != 0 {
			t.Fatalf("empty request: got %v, %v", got, err)
		}
	})
}

func TestReadManagementReturnsPhysicalMembersFirstAndEachIssueOnce(t *testing.T) {
	t.Parallel()
	ctx, st, records := t.Context(), migratedStore(t), NewStore()
	const tree, other = "LEGION-20", "LEGION-30"
	inTx(t, st, func(tx pgx.Tx) {
		for _, row := range []struct {
			key, tree, managing string
			away                bool
		}{
			{"LEGION-22", tree, other, true},
			{"LEGION-12", other, tree, true},
			{"LEGION-21", tree, tree, false},
			{tree, tree, "", false},
			{"LEGION-11", other, tree, true},
			{other, other, "", false},
		} {
			issue := issueFixture(row.key)
			issue.Tree = row.tree
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase}))
			if row.managing != "" {
				must(t, records.PutIssueManager(ctx, tx, row.key, Manager{
					Tree: row.managing, Operation: "3ae6dd72-0c24-4408-b826-fc10ba2f3d93", ManagedAway: row.away,
				}))
			}
		}
		checkKeys := func(read string, issues []Issue, want []string) {
			t.Helper()
			keys := make([]string, 0, len(issues))
			for _, issue := range issues {
				keys = append(keys, issue.Key)
			}
			if !slices.Equal(keys, want) {
				t.Fatalf("%s returned %v, want %v", read, keys, want)
			}
		}
		members, err := records.ReadManagement(ctx, tx, tree)
		must(t, err)
		checkKeys("ReadManagement", members, []string{tree, "LEGION-21", "LEGION-22", "LEGION-11", "LEGION-12"})
		physical, err := records.TreeIssues(ctx, tx, tree)
		must(t, err)
		checkKeys("TreeIssues", physical, []string{tree, "LEGION-21", "LEGION-22"})
		lifecycle, err := records.LifecycleIssues(ctx, tx, tree)
		must(t, err)
		checkKeys("LifecycleIssues", lifecycle, []string{"LEGION-11", "LEGION-12", tree, "LEGION-21"})
		untaken, err := records.Issue(ctx, tx, other)
		must(t, err)
		untaken.Tree = tree
		if untaken.Managing != "" || untaken.ManagingTree() != tree {
			t.Fatalf("an issue without a takeover kept the old tree as its manager: %+v", untaken)
		}
	})
}

func TestOwnershipChangesWithoutMovingTheWorkflow(t *testing.T) {
	const (
		source      = "LEGION-10"
		above       = "LEGION-11"
		branch      = "LEGION-12"
		child       = "LEGION-13"
		leftBehind  = "LEGION-14"
		destination = "LEGION-20"
		parent      = "LEGION-21"
		sibling     = "LEGION-22"
	)
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	fixtures := map[string]Issue{}
	inTx(t, st, func(tx pgx.Tx) {
		for _, row := range []struct{ key, tree, parent string }{
			{source, source, ""}, {above, source, source}, {branch, source, above},
			{child, source, branch}, {leftBehind, source, branch},
			{destination, destination, ""}, {parent, destination, destination}, {sibling, destination, destination},
		} {
			issue := issueFixture(row.key)
			issue.Tree, issue.Parent = row.tree, ParentOf(row.parent)
			fixtures[row.key] = issue
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase}))
		}
	})
	for key, issue := range fixtures {
		state := supervise.StateWorking
		if key == leftBehind {
			state = supervise.StateRetired
		}
		must(t, st.PutClaim(ctx, supervise.Claim{Token: architectToken(t, key), Project: "legion", Tree: issue.Tree,
			Issue: key, Role: claim.RoleArchitect, Generation: issue.Generation, State: state}))
	}

	type rights struct{ ofTree, above, under bool }
	check := func(t *testing.T, tx pgx.Tx, key, tree, owner, acceptance string, away bool, want map[string]rights) {
		t.Helper()
		issue, err := records.Issue(ctx, tx, key)
		must(t, err)
		if issue == nil || issue.Tree != source || issue.Generation != fixtures[key].Generation {
			t.Fatalf("%s: environment or generation changed: %+v", key, issue)
		}
		wantManagerRow := tree
		if tree == issue.Tree && !away {
			wantManagerRow = "" // These cases did not record a separate manager.
		}
		if issue.Managing != wantManagerRow || issue.ManagingTree() != tree || issue.ManagedAway != away {
			t.Fatalf("%s: manager row %q, effective tree %s, moved away %t; want %q, %s, %t",
				key, issue.Managing, issue.ManagingTree(), issue.ManagedAway, wantManagerRow, tree, away)
		}
		members, err := records.ReadManagement(ctx, tx, tree)
		must(t, err)
		for _, architect := range []string{source, above, branch, child, destination, parent, sibling} {
			token := architectToken(t, architect)
			ofTree, err := ArchitectOfTree(ctx, records, tx, token, *issue)
			must(t, err)
			in, err := ArchitectOfTreeIn(token, *issue, members)
			must(t, err)
			if in != ofTree {
				t.Errorf("%s on %s: ArchitectOfTreeIn = %t, ArchitectOfTree = %t", architect, key, in, ofTree)
			}
			above, err := ArchitectAbove(ctx, records, tx, token, *issue)
			must(t, err)
			got := rights{ofTree, above, OwnsUnder(members, tree, architect, *issue)}
			if got != want[architect] {
				t.Errorf("%s on %s: (of tree, above, under) = %+v, want %+v", architect, key, got, want[architect])
			}
		}
		walk, err := ReadOwnerWalk(ctx, records, tx, "legion", *issue)
		must(t, err)
		if got := walk.Owner(*issue, false); got != owner {
			t.Errorf("%s: notice owner = %s, want %s", key, got, owner)
		}
		if got, err := walk.StepOwner(*issue); err != nil || got != architectToken(t, acceptance) {
			t.Errorf("%s: owner-step claim = %s, %v, want %s's architect", key, got, err, acceptance)
		}
		if got, err := ReadOwnerClaim(ctx, records, tx, *issue); err != nil || got != architectToken(t, acceptance) {
			t.Errorf("%s: acceptance start claim = %s, %v, want %s's architect", key, got, err, acceptance)
		}
	}

	t.Run("before handover", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			check(t, tx, child, source, child, child, false, map[string]rights{
				source: {true, true, true}, above: {true, true, true}, branch: {true, true, true}, child: {true, true, false},
			})
			check(t, tx, leftBehind, source, branch, leftBehind, false, map[string]rights{
				source: {true, true, true}, above: {true, true, true}, branch: {true, true, true}, child: {true, false, false},
			})
		})
	})

	t.Run("after handover under a new parent", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			m := Manager{Tree: destination, Operation: "3ae6dd72-0c24-4408-b826-fc10ba2f3d93", ManagedAway: true}
			must(t, records.PutIssueManager(ctx, tx, branch, m))
			must(t, records.PutIssueManager(ctx, tx, child, m))
			issue := fixtures[branch]
			issue.Parent = ParentOf(parent)
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase}))

			destinationRights := map[string]rights{destination: {true, true, true}, parent: {true, true, true}, sibling: {true, false, false}}
			check(t, tx, branch, destination, parent, parent, true, destinationRights)
			check(t, tx, child, destination, parent, parent, true, destinationRights)
			check(t, tx, leftBehind, source, source, leftBehind, false, map[string]rights{
				source: {true, true, true}, above: {true, false, false},
			})
		})
	})

	t.Run("after handover with the old parent kept", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.DeleteIssueManagers(ctx, tx, []string{branch, child}))
			m := Manager{Tree: destination, Operation: "0ab523c1-ae4d-473c-9928-fa85279a360d"}
			must(t, records.PutIssueManager(ctx, tx, branch, m))
			must(t, records.PutIssueManager(ctx, tx, child, m))
			issue := fixtures[branch]
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase}))
			check(t, tx, child, destination, destination, destination, false, map[string]rights{
				destination: {true, true, true}, parent: {true, false, false}, sibling: {true, false, false},
			})
		})
	})

	t.Run("a taken-over root's architect cannot manage the old tree", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			root, err := records.Issue(ctx, tx, source)
			must(t, err)
			old, next := architectToken(t, source), architectToken(t, destination)
			if owns, err := ArchitectOfManagingRoot(ctx, records, tx, old, *root); err != nil || !owns {
				t.Fatalf("unmanaged root: its own architect = %t, %v; want true", owns, err)
			}
			must(t, records.PutIssueManager(ctx, tx, source, Manager{
				Tree: destination, Operation: "0ab523c1-ae4d-473c-9928-fa85279a360d",
			}))
			root, err = records.Issue(ctx, tx, source)
			must(t, err)
			if owns, err := ArchitectOfManagingRoot(ctx, records, tx, old, *root); err != nil || owns {
				t.Errorf("managed root: its old architect = %t, %v; want false", owns, err)
			}
			if owns, err := ArchitectOfManagingRoot(ctx, records, tx, next, *root); err != nil || !owns {
				t.Errorf("managed root: the managing root's architect = %t, %v; want true", owns, err)
			}
			left, err := records.Issue(ctx, tx, leftBehind)
			must(t, err)
			if owns, err := ArchitectOfTree(ctx, records, tx, old, *left); err != nil || owns {
				t.Errorf("old architect on the work left behind = %t, %v; want false", owns, err)
			}
		})
	})
}
