package record

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

const treeLifecyclesToken = "legion"

func assignedAs(assignment Assignment) string {
	at := "no draw"
	if assignment.DrawnAt != nil {
		at = assignment.DrawnAt.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%s (%s) at variant %q drawn as %q at %s, carried %t",
		assignment.Experiment, assignment.Unit, assignment.Variant, assignment.Mode, at, assignment.Carried)
}

func assignmentsAs(assignments []Assignment) []string {
	read := make([]string, 0, len(assignments))
	for _, assignment := range assignments {
		read = append(read, assignedAs(assignment))
	}
	return read
}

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

		spawned, err := records.PutAssignments(ctx, tx, "LEGION-404", drawn)
		must(t, err)
		if spawned != 0 {
			t.Fatalf("PutAssignments on a key with no record wrote %d rows, want nothing written", spawned)
		}
		if got := read("LEGION-404"); len(got) != 0 {
			t.Fatalf("a key with no record holds %v, want no assignment", got)
		}

		own, err := records.PutAssignments(ctx, tx, "LEGION-2", []Assignment{
			{Experiment: "plan-length", Unit: "issue", Variant: "short", Mode: "random", DrawnAt: &later},
		})
		must(t, err)
		if own != 1 {
			t.Fatalf("the draw of an issue-unit experiment wrote %d rows, want 1", own)
		}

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
		for _, tree := range []string{"LEGION-1"} {
			if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, treeLifecyclesToken, tree, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the tree %s: %v", tree, err)
			}
		}
		if _, err := records.PutAssignments(ctx, tx, "LEGION-1", []Assignment{
			{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt},
			{Experiment: "review-depth", Unit: "tree", Variant: "", Mode: "off", DrawnAt: &drawnAt},
			{Experiment: "handoff-note", Unit: "issue", Variant: "long", Mode: "random", DrawnAt: &drawnAt},
		}); err != nil {
			t.Fatalf("draw the old tree's experiments: %v", err)
		}
		declared := []DeclaredExperiment{
			{Experiment: "memory", Unit: "tree"},
			{Experiment: "review-depth", Unit: "tree"},
			{Experiment: "plan-length", Unit: "tree"},
			{Experiment: "handoff-note", Unit: "issue"},
		}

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

		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "acmewidgets", "LEGION-6", treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open another project's tree LEGION-6: %v", err)
		}
		elsewhere, err := records.CarryAssignments(ctx, tx, treeLifecyclesToken, "LEGION-4", "LEGION-6", declared)
		must(t, err)
		if elsewhere != 0 {
			t.Fatalf("a hand-over reading another project's lifecycle row wrote %d rows, want nothing written", elsewhere)
		}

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

		named, err := records.AssignmentsOfIssues(ctx, tx, "AAA", []string{"AAA-1", "BBB-1"})
		must(t, err)
		if !reflect.DeepEqual(named, map[string][]Assignment{"AAA-1": read["AAA-1"]}) {
			t.Fatalf("the assignments of AAA-1 and BBB-1 in AAA are %v, want only those of AAA-1", named)
		}
	})
}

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
