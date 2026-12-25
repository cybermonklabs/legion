package daemon

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAChildsStartQueuedBeforeItsRootsParkDoesNothingAndOnlyTheChildsOwnTodoReentersIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before func(*childArchitectRig)
	}{
		{"a child set to todo before the park", func(rig *childArchitectRig) { rig.personMoves("child-todo", childAt("todo", 2)) }},
		{"a request's next change before the park", startTheRequestedChange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			token := mustClaimToken(t, doorChild, claim.RoleArchitect)
			tc.before(rig)
			parkTheRoot(rig)

			called := len(rig.rt.Calls())
			reopenTheRoot(rig)
			rig.drain()
			setTheChildToTodo(rig)
			rig.drain()
			if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
				t.Fatalf("the child's architect was launched %+v after the park, want the start queued before the park to do nothing", launches)
			}
		})
	}
}

func TestANewsOnlyStartOfAChildsArchitectWithNoClaimFinishesWhileItsTreeDoesNotRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		root       func(*record.Issue)
		readmitted bool
		says       string
	}{
		{"a lingering tree", func(root *record.Issue) {
			until := time.Now().Add(time.Hour)
			root.Phase, root.Status, root.LingerUntil = phase.Done, "backlog", &until
		}, false, "outbox start of a member of a lingering tree; finished without acting"},
		{"a re-admitted root waiting in the line", func(root *record.Issue) {
			root.Phase, root.Status = phase.Admitted, "todo"
		}, true, "outbox news-only start reaches no claim; finished without acting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			var logged testlog.Buffer
			rig.runner.log, rig.runner.gatedSteps = slog.New(slog.NewTextHandler(&logged, nil)), config.DesignGateRootIssues.Steps()
			root := readIssue(t, rig.pool, doorRoot)
			tc.root(root)
			rig.put(*root, rig.member(doorChild, doorRoot, phase.Accepting, "needs_review", "V"))
			if tc.readmitted {
				if _, err := rig.pool.Exec(rig.ctx, `delete from design_gates where issue = $1`, doorRoot); err != nil {
					t.Fatalf("clear the design gate of the re-admitted %s: %v", doorRoot, err)
				}
				if !record.QueuedRoot(*root, treelifecycle.Lifecycle{}, record.TreeGate{Steps: rig.runner.gatedSteps}) {
					t.Fatalf("the re-admitted root %+v with no gate does not wait in the line, want it waiting (record.QueuedRoot)", root)
				}
			}
			row, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
				Generation: 1, News: true}, time.Now())
			if err != nil {
				t.Fatalf("build the news-only start of %s's architect: %v", doorChild, err)
			}

			if err := rig.runner.execute(rig.ctx, row); err != nil {
				t.Fatalf("the news-only start of %s's architect, with no claim, under %s = %v, want it finished without acting", doorChild, tc.name, err)
			}
			if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
				t.Fatalf("the news-only start of %s's architect created its claim, want none created", doorChild)
			}
			if !strings.Contains(logged.String(), tc.says) {
				t.Fatalf("the outbox logged %q, want %q", logged.String(), tc.says)
			}
		})
	}
}

func parkTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog", HandedOver: true,
		Title: "root", Rank: "U"})
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(rig.t, doorChild, claim.RoleArchitect)); found {
		rig.t.Fatal("the lingering tree's child got an architect claim, want none created")
	}
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase != phase.Done {
		rig.t.Fatalf("the child after its root's park stands at %s, want its run left by the stop", got.Phase)
	}
	if starts := rig.architectStarts(doorChild); starts != 0 {
		rig.t.Fatalf("the parked tree's outbox left %d starts of the child's architect queued, want the start queued before the stop finished without acting", starts)
	}
}

func setTheChildToTodo(rig *childArchitectRig) {
	rig.t.Helper()
	child := readIssue(rig.t, rig.pool, doorChild)
	seq := child.LastDispatchSeq
	if child.DispatchStatus == "todo" {
		seq++
		rig.apply("child-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V", PersonActor: "smoke"})
	}
	rig.apply("child-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq + 1, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V", PersonActor: "smoke"})
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase == phase.Done || got.Tree != doorRoot || got.Generation != child.Generation+1 {
		rig.t.Fatalf("the child after a person's todo = %s in the tree of %s at generation %d, want it re-entered in the tree of %s at generation %d",
			got.Phase, got.Tree, got.Generation, doorRoot, child.Generation+1)
	}
}

func startTheRequestedChange(rig *childArchitectRig) {
	rig.t.Helper()
	rig.put(rig.member(doorChild, doorRoot, phase.Verifying, "testing", "V"))
	rig.apply("child-requested", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: doorChild, Parent: doorRoot, Rank: "V"})
	child := readIssue(rig.t, rig.pool, doorChild)
	if !record.OnNextChange(*child) || child.Phase != phase.Planning || child.Tree != doorRoot {
		rig.t.Fatalf("the requested child = %s in the tree of %s at generation %d with change %d open, want its next change open in planning in the tree of %s",
			child.Phase, child.Tree, child.Generation, child.NextChange, doorRoot)
	}
	var architect []record.SuperviseRequest
	for _, start := range startRequestsOf(rig.t, rig.pool, doorChild) {
		if start.Role == claim.RoleArchitect {
			architect = append(architect, start)
		}
	}
	if len(architect) != 1 {
		rig.t.Fatalf("the queued starts of %s's architect = %+v, want the one its first phase start queued", doorChild, architect)
	}
	start := architect[0]
	if !strings.Contains(start.Task, workflow.RequestInstructionLabel) {
		rig.t.Fatalf("the start of %s's architect carries the task %q, want the request's, which holds %q", doorChild, start.Task, workflow.RequestInstructionLabel)
	}
	if !childArchitectFirstStart(*child, start) {
		rig.t.Fatalf("the start of %s's architect %+v on its change %d is no first start of that architect, want the outbox to read it as one",
			doorChild, start, child.NextChange)
	}
}

func reopenTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-todo", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", HandedOver: true,
		Title: "root", Rank: "U"})
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase != phase.Done || got.Tree != doorRoot {
		rig.t.Fatalf("the child after the root's reopen = %s in the tree of %s, want it still stopped in the tree of %s", got.Phase, got.Tree, doorRoot)
	}
}
