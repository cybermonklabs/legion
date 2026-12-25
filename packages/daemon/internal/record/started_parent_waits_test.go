package record_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

func TestStartedParentsAreTheIssuesWhosePhasesStarted(t *testing.T) {
	t.Parallel()
	at := func(key string, p phase.Phase) Issue {
		return Issue{Key: key, Tree: key, Project: "LEGION", Phase: p, Status: "in_progress"}
	}
	held := func(key string, from phase.Phase) Issue {
		issue := at(key, phase.Held)
		issue.Hold = &Hold{From: from}
		return issue
	}
	onBacklog := at("LEGION-20", phase.Implementing)
	onBacklog.Status = "backlog"
	issues := []Issue{
		at("LEGION-1", phase.Planning), at("LEGION-2", phase.Implementing), at("LEGION-3", phase.Testing),
		at("LEGION-4", phase.Reviewing), at("LEGION-5", phase.Accepting), at("LEGION-6", phase.AwaitingChildren),
		held("LEGION-7", phase.Implementing), held("LEGION-8", phase.Accepting),
		at("LEGION-9", phase.Admitted), at("LEGION-10", phase.AwaitingPerson), at("LEGION-11", phase.Retro),
		at("LEGION-12", phase.Merging), held("LEGION-13", phase.Retro), at("LEGION-14", phase.Done), onBacklog,
		at("LEGION-15", phase.Admitted),
	}
	owed := map[string]OwedStart{"LEGION-15": {Issue: "LEGION-15", Phase: phase.Planning}}

	got := StartedParents(issues, owed)
	want := []string{"LEGION-1", "LEGION-15", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6", "LEGION-7", "LEGION-8"}
	if !slices.Equal(got, want) {
		t.Fatalf("StartedParents = %v, want %v", got, want)
	}
	open := TreeGate{Rows: map[DesignStep]DesignGate{DesignStepSpec: {LatestVersion: 1, ApprovedVersion: new(1)}}}
	gates := make(map[string]TreeGate, len(issues))
	for _, issue := range issues {
		gates[issue.Tree] = open
	}
	if candidates := ChildrenFirstCandidates(issues, gates); !slices.Equal(candidates, []string{"LEGION-15", "LEGION-9"}) {
		t.Fatalf("ChildrenFirstCandidates under open gates = %v, want LEGION-15 and LEGION-9, the issues at admitted", candidates)
	}
}

func TestStartedParentWaitsReadsTheOpenChildrenOfAStartedParent(t *testing.T) {
	t.Parallel()
	const (
		root       = "LEGION-700"
		parent     = "LEGION-701"
		readyChild = "LEGION-702"
		filed      = "LEGION-703"
		finished   = "LEGION-704"
		quiet      = "LEGION-710"
		quietChild = "LEGION-711"
	)
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	member := func(key, parentKey string, p phase.Phase, status string) Issue {
		issue := issueFixture(key)
		issue.Tree, issue.Parent, issue.Phase, issue.Status = root, ParentOf(parentKey), p, status
		return issue
	}
	rootIssue := issueFixture(root)
	rootIssue.Parent, rootIssue.Phase, rootIssue.Status = nil, phase.Merging, "retro"
	quietRoot := issueFixture(quiet)
	quietRoot.Parent = nil
	issues := []Issue{rootIssue, member(parent, root, phase.Accepting, "needs_review"),
		member(readyChild, parent, phase.Admitted, "todo"), quietRoot}

	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range issues {
			seedAt(t, tx, issue, issue.Phase)
		}
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root, Step: DesignStepSpec, ArtifactID: "artifact-700", LatestVersion: 1, ApprovedVersion: new(1)}))
		for _, reading := range []DispatchReading{
			{Key: readyChild, Project: "LEGION", Seq: 1, Status: Carry("todo"), Parent: Carry(parent), Blockers: Carry[[]string](nil)},
			{Key: filed, Project: "LEGION", Seq: 1, Status: Carry("backlog"), Parent: Carry(parent), Blockers: Carry[[]string](nil)},
			{Key: finished, Project: "LEGION", Seq: 1, Status: Carry("done"), Parent: Carry(parent), Blockers: Carry[[]string](nil)},
			{Key: quietChild, Project: "LEGION", Seq: 1, Status: Carry("done"), Parent: Carry(quiet), Blockers: Carry[[]string](nil)},
		} {
			must(t, records.PutDispatchIssue(ctx, tx, reading))
		}

		facts, err := ReadLineFacts(ctx, tx, records, "LEGION", issues, nil)
		must(t, err)
		want := map[string]ChildWait{parent: {Parent: parent, Open: []OpenChild{
			{Key: readyChild, Status: "todo", Released: true},
			{Key: filed, Status: "backlog"},
		}}}
		if !reflect.DeepEqual(facts.StartedParentWaits, want) {
			t.Fatalf("started parent waits = %+v, want %+v: %s can start while %s merges, and %s is done",
				facts.StartedParentWaits, want, readyChild, root, finished)
		}
		if !facts.Gates[root].Open() {
			t.Fatalf("the gate of %s reads closed in the line's facts, want it open", root)
		}
		if childWaits := ChildWaitsOf(facts); len(childWaits) != 0 {
			t.Fatalf("the children-first waits under the open gate = %+v, want none: %s's open child is the started parent's to read, and %s, at admitted, has none",
				childWaits, parent, readyChild)
		}
	})
}

func TestAChildAStopHoldsDoesNotHoldItsAdmittedParentChildrenFirst(t *testing.T) {
	t.Parallel()
	const (
		root    = "LEGION-720"
		stopped = "LEGION-721"
		running = "LEGION-722"
	)
	for _, tc := range []struct {
		name      string
		stoppedBy string
		waits     bool
	}{
		{name: "a child a stop above it holds", stoppedBy: "LEGION-799"},
		{name: "control: a child no stop holds", waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			parent := issueFixture(root)
			parent.Parent, parent.Phase, parent.Status = nil, phase.Admitted, "todo"
			child := issueFixture(stopped)
			child.Tree, child.Parent, child.Phase, child.Status, child.StoppedBy = root, ParentOf(root), phase.Done, "in_progress", tc.stoppedBy
			issues := []Issue{parent, child}
			inTx(t, st, func(tx pgx.Tx) {
				for _, issue := range issues {
					seedAt(t, tx, issue, issue.Phase)
				}
				if tc.stoppedBy != "" {
					must(t, records.MarkStopped(ctx, tx, []string{stopped}, tc.stoppedBy))
				}
				must(t, records.PutGate(ctx, tx, DesignGate{Issue: root, Step: DesignStepSpec, ArtifactID: "artifact-720", LatestVersion: 1, ApprovedVersion: new(1)}))
				must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: stopped, Project: "LEGION", Seq: 1, Status: Carry("in_progress"),
					Parent: Carry(root), Blockers: Carry[[]string](nil)}))
				must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: running, Project: "LEGION", Seq: 1, Status: Carry("done"),
					Parent: Carry(root), Blockers: Carry[[]string](nil)}))
				read, err := records.LiveIssues(ctx, tx, "LEGION")
				must(t, err)
				facts, err := ReadLineFacts(ctx, tx, records, "LEGION", read, nil)
				must(t, err)
				_, waits := ChildWaitsOf(facts)[root]
				if waits != tc.waits {
					t.Fatalf("%s at admitted waits children first = %t (%+v), want %t: a child a stop holds runs only on its own move, so its parent takes its own first phase as a fresh root does",
						root, waits, ChildWaitsOf(facts), tc.waits)
				}
			})
		})
	}
}

func TestTheAwaitingChildrenWordNamesTheStartedParentsOpenChildren(t *testing.T) {
	t.Parallel()
	waiting := Issue{Key: "LEGION-801", Tree: "LEGION-800", Project: "LEGION", Phase: phase.AwaitingChildren,
		Status: "in_progress", Parent: ParentOf("LEGION-800")}
	root := Issue{Key: "LEGION-800", Tree: "LEGION-800", Project: "LEGION", Phase: phase.Admitted, Status: "in_progress", HandedOver: true}
	byKey := map[string]Issue{root.Key: root, waiting.Key: waiting}
	open := map[string]ChildWait{waiting.Key: {Parent: waiting.Key, Open: []OpenChild{
		{Key: "LEGION-802", Status: "todo"}, {Key: "LEGION-803", Status: "backlog"}}}}

	word, by := HeldReasonOf(waiting, HeldFacts{ByKey: byKey, Facts: LineFacts{StartedParentWaits: open}})
	if word != HeldAwaitingChildren || !slices.Equal(by, []string{"LEGION-802", "LEGION-803"}) {
		t.Fatalf("the held word = %s held by %v, want awaiting_children held by both open children", word, by)
	}
	word, by = HeldReasonOf(waiting, HeldFacts{ByKey: byKey, Facts: LineFacts{ChildWaits: open}})
	if word != HeldAwaitingChildren || len(by) != 0 {
		t.Fatalf("the held word over the children-first waits alone = %s held by %v, want awaiting_children held by nobody", word, by)
	}
}
