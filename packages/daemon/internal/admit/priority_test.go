package admit

import (
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func priorityEngine() *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
}

func TestTheRootAndTheChildRecordTheirOwnPriorityFromTheirFirstEvent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := priorityEngine()
	seedSlotted(t, pool, "LEGION-1", "A")

	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: "LEGION-5", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: "a P2 root", Rank: "B", Priority: record.P2, HandedOver: handed}, engine)
	if got := issue(t, pool, "LEGION-5"); got.Priority != record.P2 {
		t.Fatalf("the admitted root LEGION-5 carries %v, want P2, the priority its event showed", got.Priority)
	}
	apply(t, pool, admission, "child-todo", intake.DispatchIssue{Key: "LEGION-6", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: "a P0 child", Parent: "LEGION-1", Rank: "C", Priority: record.P0}, engine)
	child := issue(t, pool, "LEGION-6")
	if child.Tree != "LEGION-1" || child.Priority != record.P0 {
		t.Fatalf("the child LEGION-6 is recorded in tree %s at %v, want tree LEGION-1 at P0, the priority its event showed", child.Tree, child.Priority)
	}
}

func TestTheBootListingRecordsTheIssuesPriority(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedSlotted(t, pool, "LEGION-1", "A")
	seedWaiting(t, pool, "LEGION-3", "C")
	p1, p3 := 1, 3

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-3", Title: "LEGION-3", Status: "todo", Rank: "C", HandedOver: handed, LastSeq: 2, ResolvedRepo: "acme/widgets", Priority: &p1},
		{Key: "LEGION-4", Title: "a P3 root", Status: "todo", Rank: "D", HandedOver: handed, LastSeq: 2, ResolvedRepo: "acme/widgets", Priority: &p3},
	}, 2, 2, true)
	if got := issue(t, pool, "LEGION-3"); got.Priority != record.P1 || got.LastDispatchSeq != 2 {
		t.Fatalf("the recorded root LEGION-3 after the listing carries %v at sequence %d, want P1 at 2", got.Priority, got.LastDispatchSeq)
	}
	if got := issue(t, pool, "LEGION-4"); got.Priority != record.P3 {
		t.Fatalf("the root LEGION-4 the listing admitted carries %v, want P3", got.Priority)
	}
}

// TestAReadmittedRootTakesThePriorityItsTodoShows: a root re-admitted on a move to todo takes the priority that the
// todo shows, not the one its record holds. Dispatch refuses a priority change on a closed issue and in the write that
// reopens it, so the two differ only where the record missed events. Here the record last read the root's close at
// sequence 4 at P2, which started its linger. It missed a reopen at sequence 5, a person's change to P0 at sequence 6
// while the root was open, and a second close at sequence 7, and the reopen at sequence 8 shows P0.
func TestAReadmittedRootTakesThePriorityItsTodoShows(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := priorityEngine()
	const key = "LEGION-LINGER"
	until := fixedNow.Add(time.Hour)
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "lingering",
		Tree: key, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", Priority: record.P2, HandedOver: handed,
		LingerUntil: &until, LastDispatchSeq: 4})
	confirmNeverMerged(t, pool, key)

	apply(t, pool, admission, "readmit", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 8, Type: "issue.updated", Status: "todo",
		Title: "lingering", Rank: "A", Priority: record.P0, HandedOver: handed, StatusChanged: true}, engine)
	readmitted := issue(t, pool, key)
	if readmitted.Generation != 2 || readmitted.Priority != record.P0 {
		t.Fatalf("the re-admitted root is at generation %d carrying %v, want generation 2 at P0", readmitted.Generation, readmitted.Priority)
	}
}

func TestAPriorityChangeMovesTheIssueInTheWaitingLineAtTheNextRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := priorityEngine()
	seedSlotted(t, pool, "LEGION-1", "A")
	seedWaiting(t, pool, "LEGION-2", "B")
	seedWaiting(t, pool, "LEGION-3", "C")
	if got, want := waitingLine(t, pool, testProject, nil), []string{"LEGION-2", "LEGION-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the line before the priority event = %#v, want %#v", got, want)
	}

	apply(t, pool, admission, "set-p1", intake.DispatchIssue{Key: "LEGION-3", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: "LEGION-3", Rank: "C", Priority: record.P1, HandedOver: handed}, engine)
	assertWaiting(t, pool, []string{"LEGION-3", "LEGION-2"})

	apply(t, pool, admission, "take-off", intake.DispatchIssue{Key: "LEGION-3", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo",
		Title: "LEGION-3", Rank: "C", HandedOver: handed}, engine)
	assertWaiting(t, pool, []string{"LEGION-2", "LEGION-3"})
}
