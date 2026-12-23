package record

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// treeLifecyclesToken is the project tree_lifecycles is keyed by in these tests: the normalized
// runtime token, where the issue records are under the Dispatch project key LEGION. The hand-over
// is handed the token, so a lifecycle row of another project's tree of the same key is not this
// project's.
const treeLifecyclesToken = "legion"

// assignedAs is an assignment as a reader sees it, so two rows are compared whole and a failure
// names what each holds.
func assignedAs(assignment Assignment) string {
	at := "no draw"
	if assignment.DrawnAt != nil {
		at = assignment.DrawnAt.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%s (%s) at variant %q drawn as %q at %s, carried %t",
		assignment.Experiment, assignment.Unit, assignment.Variant, assignment.Mode, at, assignment.Carried)
}

// assignmentsAs is every row of a unit in the order it is read back.
func assignmentsAs(assignments []Assignment) []string {
	read := make([]string, 0, len(assignments))
	for _, assignment := range assignments {
		read = append(read, assignedAs(assignment))
	}
	return read
}

// An assignment is written once and then kept. The first PutAssignments of a unit writes a row for
// each experiment it is given and reports how many; a second pass over the same experiments writes
// nothing and reports it, whatever the project's file says by then, so a unit keeps the arm its
// work has been running under; and a write for a key the daemon has no record of — an operator's
// spawn — writes nothing and is no error. AssignmentsOf reads one unit's rows in experiment order,
// and AssignmentsFor reads many units' in one statement, with no entry for a unit that holds none
// and nothing read at all for an empty list.
func TestAnExperimentAssignmentIsWrittenOnceAndReadBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	drawnAt := time.Date(2026, 11, 11, 4, 56, 36, 123456000, time.UTC)
	later := drawnAt.Add(time.Hour)

	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range []string{"LEGION-1", "LEGION-2"} {
			putRoot(t, ctx, records, tx, key)
		}
		read := func(key string) []string {
			t.Helper()
			assignments, err := records.AssignmentsOf(ctx, tx, key)
			must(t, err)
			return assignmentsAs(assignments)
		}
		if got := read("LEGION-1"); len(got) != 0 {
			t.Fatalf("a freshly recorded root holds %v, want no assignment: nothing has drawn for it", got)
		}

		// The draw writes a row for each experiment and says how many.
		drawn := []Assignment{
			{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt},
			{Experiment: "review-depth", Unit: "tree", Variant: "", Mode: "off"},
		}
		wrote, err := records.PutAssignments(ctx, tx, "LEGION-1", drawn)
		must(t, err)
		if wrote != 2 {
			t.Fatalf("the first PutAssignments wrote %d rows, want both of the unit's experiments", wrote)
		}
		want := []string{
			assignedAs(Assignment{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt}),
			assignedAs(Assignment{Experiment: "review-depth", Unit: "tree", Mode: "off"}),
		}
		if got := read("LEGION-1"); !reflect.DeepEqual(got, want) {
			t.Fatalf("after the draw the root holds %v, want %v in experiment order", got, want)
		}

		// A second pass changes nothing and reports that it wrote nothing, so a later pass under
		// another mode leaves the unit on the arm it has been running under.
		again, err := records.PutAssignments(ctx, tx, "LEGION-1", []Assignment{
			{Experiment: "memory", Unit: "tree", Variant: "none", Mode: "off", DrawnAt: &later},
			{Experiment: "review-depth", Unit: "tree", Variant: "deep", Mode: "on", DrawnAt: &later},
		})
		must(t, err)
		if again != 0 {
			t.Fatalf("a second PutAssignments of the same experiments wrote %d rows, want each row written once", again)
		}
		if got := read("LEGION-1"); !reflect.DeepEqual(got, want) {
			t.Fatalf("after a second pass the root holds %v, want the first draw's %v", got, want)
		}

		// A key the daemon holds no record of takes no row, and that is no error: the row's
		// foreign key would refuse the write, so the statement guards on the record itself.
		spawned, err := records.PutAssignments(ctx, tx, "LEGION-404", drawn)
		must(t, err)
		if spawned != 0 {
			t.Fatalf("PutAssignments on a key with no record wrote %d rows, want nothing written", spawned)
		}
		if got := read("LEGION-404"); len(got) != 0 {
			t.Fatalf("a key with no record holds %v, want no assignment", got)
		}

		// An experiment drawn for one issue of a tree rather than the whole tree is keyed by that
		// issue, which is what the unit on the row says.
		own, err := records.PutAssignments(ctx, tx, "LEGION-2", []Assignment{
			{Experiment: "plan-length", Unit: "issue", Variant: "short", Mode: "random", DrawnAt: &later},
		})
		must(t, err)
		if own != 1 {
			t.Fatalf("the draw of an issue-unit experiment wrote %d rows, want 1", own)
		}

		// The batched read gives every unit's rows, and nothing for a unit that holds none.
		many, err := records.AssignmentsFor(ctx, tx, []string{"LEGION-1", "LEGION-2", "LEGION-3"})
		must(t, err)
		batched := map[string][]string{}
		for key, assignments := range many {
			batched[key] = assignmentsAs(assignments)
		}
		wantMany := map[string][]string{
			"LEGION-1": want,
			"LEGION-2": {assignedAs(Assignment{Experiment: "plan-length", Unit: "issue", Variant: "short", Mode: "random", DrawnAt: &later})},
		}
		if !reflect.DeepEqual(batched, wantMany) {
			t.Fatalf("the batched read gives %v, want %v: an issue with no assignment has no entry", batched, wantMany)
		}
		empty, err := records.AssignmentsFor(ctx, tx, nil)
		must(t, err)
		if len(empty) != 0 {
			t.Fatalf("the batched read of no issue gives %v, want nothing read", empty)
		}
	})
}

// The hand-over settles the assignments of a child handed over as a tree of its own. Out of a tree
// the daemon had opened it copies every tree-unit row of the old tree's root verbatim — arm, mode
// and the original instant — under the carried mark, and settles at no variant, no mode and no
// instant each experiment declared at the hand-over that the old tree held no such row for, so
// that experiment is never drawn for the child later. An issue-unit row of the old root is that
// root's own answer and is not copied: the child held no row of its own for that experiment and
// ran in no arm of it, and the hand-over settles it at no variant like any other experiment the
// tree it left answered nothing for. Out of a tree nothing ever opened it writes nothing at all,
// and a row the child already holds is never written over.
func TestTheHandOverCarriesTheAssignmentsOfAnOpenedTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	drawnAt := time.Date(2026, 11, 11, 4, 56, 36, 0, time.UTC)
	later := drawnAt.Add(time.Hour)

	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range []string{"LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6"} {
			putRoot(t, ctx, records, tx, key)
		}
		read := func(key string) []string {
			t.Helper()
			assignments, err := records.AssignmentsOf(ctx, tx, key)
			must(t, err)
			return assignmentsAs(assignments)
		}
		// The trees the carries below read: LEGION-1 was opened, LEGION-6 never was.
		for _, tree := range []string{"LEGION-1"} {
			if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, treeLifecyclesToken, tree, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the tree %s: %v", tree, err)
			}
		}
		// The old tree's own draw: one tree experiment at an arm, one at none, and an issue
		// experiment drawn for the old root itself, which is that one issue's answer and no part
		// of what the tree hands over.
		if _, err := records.PutAssignments(ctx, tx, "LEGION-1", []Assignment{
			{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt},
			{Experiment: "review-depth", Unit: "tree", Variant: "", Mode: "off", DrawnAt: &drawnAt},
			{Experiment: "handoff-note", Unit: "issue", Variant: "long", Mode: "random", DrawnAt: &drawnAt},
		}); err != nil {
			t.Fatalf("draw the old tree's experiments: %v", err)
		}
		// The experiments declared at the hand-over: the two tree experiments the old tree drew,
		// one younger than that tree, which it holds no row for, and the issue experiment its
		// root was drawn for.
		declared := []DeclaredExperiment{
			{Experiment: "memory", Unit: "tree"},
			{Experiment: "review-depth", Unit: "tree"},
			{Experiment: "plan-length", Unit: "tree"},
			{Experiment: "handoff-note", Unit: "issue"},
		}

		// The copy is verbatim, the original instant included; the younger experiment is settled
		// at no variant, and so is the issue experiment, whose row of the old root is the old
		// root's own and is copied onto no one. Carried either way, so no draw writes over it.
		carried, err := records.CarryAssignments(ctx, tx, treeLifecyclesToken, "LEGION-2", "LEGION-1", declared)
		must(t, err)
		if carried != 4 {
			t.Fatalf("the hand-over wrote %d rows, want the old tree's two tree rows copied and the other two settled", carried)
		}
		want := []string{
			assignedAs(Assignment{Experiment: "handoff-note", Unit: "issue", Carried: true}),
			assignedAs(Assignment{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt, Carried: true}),
			assignedAs(Assignment{Experiment: "plan-length", Unit: "tree", Carried: true}),
			assignedAs(Assignment{Experiment: "review-depth", Unit: "tree", Variant: "", Mode: "off", DrawnAt: &drawnAt, Carried: true}),
		}
		if got := read("LEGION-2"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the handed-over root holds %v, want %v", got, want)
		}
		// What the hand-over settled, the child's own first draw writes nothing over.
		drew, err := records.PutAssignments(ctx, tx, "LEGION-2", []Assignment{
			{Experiment: "plan-length", Unit: "tree", Variant: "short", Mode: "random", DrawnAt: &later},
		})
		must(t, err)
		if drew != 0 {
			t.Fatalf("the first draw of a settled root wrote %d rows, want its hand-over's answer kept", drew)
		}
		if got := read("LEGION-2"); !reflect.DeepEqual(got, want) {
			t.Fatalf("after its own first draw the settled root holds %v, want %v", got, want)
		}

		// A child out of a tree nothing ever opened carries nothing, not even the settled rows:
		// its own first draw answers for it.
		empty, err := records.CarryAssignments(ctx, tx, treeLifecyclesToken, "LEGION-3", "LEGION-6", declared)
		must(t, err)
		if empty != 0 {
			t.Fatalf("a hand-over out of a tree nothing ever opened wrote %d rows, want nothing written", empty)
		}
		if got := read("LEGION-3"); len(got) != 0 {
			t.Fatalf("a child out of a tree nothing ever opened holds %v, want no assignment", got)
		}
		own, err := records.PutAssignments(ctx, tx, "LEGION-3", []Assignment{
			{Experiment: "memory", Unit: "tree", Variant: "none", Mode: "random", DrawnAt: &later},
		})
		must(t, err)
		if own != 1 {
			t.Fatalf("the first draw of a child out of an unopened tree wrote %d rows, want its own draw recorded", own)
		}

		// A lifecycle row of another project's tree of the same key is no tree of this project's.
		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "acmewidgets", "LEGION-6", treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open another project's tree LEGION-6: %v", err)
		}
		elsewhere, err := records.CarryAssignments(ctx, tx, treeLifecyclesToken, "LEGION-4", "LEGION-6", declared)
		must(t, err)
		if elsewhere != 0 {
			t.Fatalf("a hand-over reading another project's lifecycle row wrote %d rows, want nothing written", elsewhere)
		}

		// A row the child already holds is never written over, by the copy or by the settling.
		kept := assignedAs(Assignment{Experiment: "memory", Unit: "tree", Variant: "none", Mode: "off", DrawnAt: &later})
		if _, err := records.PutAssignments(ctx, tx, "LEGION-5", []Assignment{
			{Experiment: "memory", Unit: "tree", Variant: "none", Mode: "off", DrawnAt: &later},
		}); err != nil {
			t.Fatalf("draw the child's own memory arm: %v", err)
		}
		over, err := records.CarryAssignments(ctx, tx, treeLifecyclesToken, "LEGION-5", "LEGION-1", declared)
		must(t, err)
		if over != 3 {
			t.Fatalf("the hand-over onto a root that already holds a row wrote %d rows, want the three it holds none for", over)
		}
		wantKept := []string{
			assignedAs(Assignment{Experiment: "handoff-note", Unit: "issue", Carried: true}),
			kept,
			assignedAs(Assignment{Experiment: "plan-length", Unit: "tree", Carried: true}),
			assignedAs(Assignment{Experiment: "review-depth", Unit: "tree", Variant: "", Mode: "off", DrawnAt: &drawnAt, Carried: true}),
		}
		if got := read("LEGION-5"); !reflect.DeepEqual(got, wantKept) {
			t.Fatalf("after a carry onto a root that already drew it holds %v, want its own row kept: %v", got, wantKept)
		}
	})
}

// Assignments is the rows of one project's issues and of no other project's. The database is
// shared by every project's daemon and a row is keyed by an issue, so the project a row belongs
// to is the one on the issue it is keyed by, which the read joins the issues to find: two
// projects whose issues each hold a row are read apart, and the read of one project answers the
// other's rows for nobody.
func TestTheAssignmentsOfAProjectLeaveEveryOtherProjectsOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	drawnAt := time.Date(2026, 11, 11, 4, 56, 36, 123456000, time.UTC)

	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{
			{Key: "AAA-1", Project: "AAA"}, {Key: "AAA-2", Project: "AAA"}, {Key: "BBB-1", Project: "BBB"},
		} {
			issue.Repo, issue.GitHubRepo, issue.DefaultBranch = "sjawhar/legion", "sjawhar/legion", "main"
			issue.Tree, issue.Title, issue.Phase = issue.Key, issue.Key, phase.Admitted
			issue.Generation, issue.Status, issue.Rank = 1, "in_progress", "U"
			must(t, writeIssue(ctx, tx, records, issue))
		}
		for key, drawn := range map[string]Assignment{
			"AAA-1": {Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt},
			"AAA-2": {Experiment: "plan-length", Unit: "issue", Variant: "short", Mode: "random", DrawnAt: &drawnAt},
			"BBB-1": {Experiment: "memory", Unit: "tree", Variant: "none", Mode: "random", DrawnAt: &drawnAt},
		} {
			wrote, err := records.PutAssignments(ctx, tx, key, []Assignment{drawn})
			must(t, err)
			if wrote != 1 {
				t.Fatalf("the draw of %s wrote %d rows, want its one row", key, wrote)
			}
		}

		read, err := records.Assignments(ctx, tx, "AAA")
		must(t, err)
		got := map[string][]string{}
		for key, assignments := range read {
			got[key] = assignmentsAs(assignments)
		}
		want := map[string][]string{
			"AAA-1": {assignedAs(Assignment{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt})},
			"AAA-2": {assignedAs(Assignment{Experiment: "plan-length", Unit: "issue", Variant: "short", Mode: "random", DrawnAt: &drawnAt})},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the assignments of AAA are %v, want %v: another project's rows are no entry of this read", got, want)
		}
	})
}

// A row keeps how its issue is done (Plan) as it was drawn: a second write of the same issue and
// experiment under another plan writes nothing, and the row reads the first plan back. The fault
// caught is a write that updates a row it finds rather than leaving it.
func TestARowKeepsThePlanItWasDrawnWith(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	drawnAt := time.Date(2026, 11, 17, 19, 7, 25, 0, time.UTC)
	later := drawnAt.Add(time.Hour)

	inTx(t, st, func(tx pgx.Tx) {
		putRoot(t, ctx, records, tx, "LEGION-1")
		wrote, err := records.PutAssignments(ctx, tx, "LEGION-1", []Assignment{
			{Experiment: "planning", Unit: "issue", Variant: "b", Mode: "random", DrawnAt: &drawnAt, Plan: "default"},
		})
		must(t, err)
		if wrote != 1 {
			t.Fatalf("the draw wrote %d rows, want its one row", wrote)
		}
		again, err := records.PutAssignments(ctx, tx, "LEGION-1", []Assignment{
			{Experiment: "planning", Unit: "issue", Variant: "a", Mode: "random", DrawnAt: &later, Plan: "owner"},
		})
		must(t, err)
		if again != 0 {
			t.Fatalf("a second write of the same experiment wrote %d rows, want none", again)
		}
		read, err := records.AssignmentsOf(ctx, tx, "LEGION-1")
		must(t, err)
		first := Assignment{Experiment: "planning", Unit: "issue", Variant: "b", Mode: "random", DrawnAt: &drawnAt}
		if len(read) != 1 || assignedAs(read[0]) != assignedAs(first) || read[0].Plan != "default" {
			t.Fatalf("the issue holds %+v, want only %s with the plan default: a row keeps the plan it was drawn with", read, assignedAs(first))
		}
	})
}
