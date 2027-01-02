package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/sandboxmove"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A boot of the actor runtime that names no old cluster is refused while a move record of the
// project is short of deleted, since the old Sandbox it names would stand with no daemon to move
// it. The same record lets a boot with move_from go on, and a deleted record refuses nothing. The
// control is the first read, over no record: it passes, so the refusal comes from the record.
func TestTheActorBootIsRefusedWhileAMoveIsUnfinishedAndItNamesNoOldCluster(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	none, moving := &config.Actors{}, &config.Actors{MoveFrom: &config.ActorMoveFrom{}}
	if err := refuseUnfinishedMove(ctx, st, testpg.Project, none); err != nil {
		t.Fatalf("the boot over no move record = %v, want it to go on", err)
	}
	row := store.SandboxMove{SandboxUID: "uid-1", Project: testpg.Project, Sandbox: "legion-test-1", Kind: "issue", Issue: "TEST-1",
		Phase: string(sandboxmove.PhaseFenced), Record: json.RawMessage(`{}`)}
	if err := st.WriteSandboxMove(ctx, row, ""); err != nil {
		t.Fatal(err)
	}
	if err := refuseUnfinishedMove(ctx, st, testpg.Project, none); err == nil || !strings.Contains(err.Error(), "is unfinished") {
		t.Fatalf("the boot with no move_from over a fenced record = %v, want the refusal", err)
	}
	if err := refuseUnfinishedMove(ctx, st, testpg.Project, moving); err != nil {
		t.Fatalf("the boot with move_from over a fenced record = %v, want it to go on", err)
	}
	row.Phase = string(sandboxmove.PhaseDeleted)
	if err := st.WriteSandboxMove(ctx, row, string(sandboxmove.PhaseFenced)); err != nil {
		t.Fatal(err)
	}
	if err := refuseUnfinishedMove(ctx, st, testpg.Project, none); err != nil {
		t.Fatalf("the boot with no move_from over a deleted record = %v, want it to go on", err)
	}
}

// A move keeps its key done only when the old Sandbox is deleted or never stood, so that the next
// start of that issue, or of the controller, reads neither the store nor the old cluster; any other
// answer holds the start and keeps the key open.
func TestAMoveKeepsItsKeyDoneOnlyWhenTheOldSandboxIsDeletedOrNeverStood(t *testing.T) {
	t.Parallel()
	a := &actorMove{done: map[string]bool{}}
	held := sandboxmove.Record{Sandbox: "legion-test-1", Phase: sandboxmove.PhaseSaved, Held: "saved reports with no answer from Dispatch: implementer/k1"}
	if err := a.settle("TEST-1", held, nil); err == nil || !strings.Contains(err.Error(), "implementer/k1") || a.finished("TEST-1") {
		t.Fatalf("a held move = %v, done %t; want the hold and the key open", err, a.finished("TEST-1"))
	}
	failed := fmt.Errorf("%w: the old execution wrote workspaces/late.txt after its fence", sandboxmove.ErrHeld)
	if err := a.settle("TEST-1", held, failed); !errors.Is(err, sandboxmove.ErrHeld) || a.finished("TEST-1") {
		t.Fatalf("a failed move = %v, done %t; want its error and the key open", err, a.finished("TEST-1"))
	}
	if err := a.settle("TEST-1", sandboxmove.Record{Sandbox: "legion-test-1", Phase: sandboxmove.PhaseDeleted}, nil); err != nil || !a.finished("TEST-1") {
		t.Fatalf("a deleted move = %v, done %t; want the key done", err, a.finished("TEST-1"))
	}
	if err := a.settle("", sandboxmove.Record{}, sandboxmove.ErrNoSandbox); err != nil || !a.finished("") {
		t.Fatalf("a controller with no old Sandbox = %v, done %t; want the key done", err, a.finished(""))
	}
	// A done key reads nothing again: this move has no mover, and a read would panic.
	if err := a.Issue(context.Background(), "TEST-1"); err != nil {
		t.Fatalf("the next start of a moved issue = %v", err)
	}
	if err := a.Controller(context.Background()); err != nil {
		t.Fatalf("the next start of a moved controller = %v", err)
	}
}

// A project with no runtime.actors.move_from reads no old cluster.
func TestTheActorsBlockWithNoMoveFromReadsNoOldCluster(t *testing.T) {
	t.Parallel()
	cluster, err := readActorMove(config.Config{Project: testpg.Project}, &config.Actors{})
	if err != nil || cluster != nil {
		t.Fatalf("readActorMove = %v, %v; want no cluster and no error", cluster, err)
	}
}

// The move read answers each record with its outcome and conversation, the Sandboxes the old
// cluster still lists, and the reading's faults and dependencies: here a controller deleted with no
// confirmed conversation, and a listed Sandbox that no record names. A daemon that runs no move
// answers ErrNoProjectMove.
func TestTheMoveReadAnswersEachRecordItsListedSandboxesAndItsFaults(t *testing.T) {
	t.Parallel()
	reading := sandboxmove.Reading{
		Records: []sandboxmove.Record{
			{Sandbox: "legion-test-1", SandboxUID: "uid-1", Kind: sandboxmove.KindIssue, Issue: "TEST-1", Phase: sandboxmove.PhaseDeleted,
				Work: &sandboxmove.Work{Outcome: sandboxmove.OutcomeRescued}},
			{Sandbox: "legion-test-controller", SandboxUID: "uid-c", Kind: sandboxmove.KindController, Phase: sandboxmove.PhaseDeleted},
		},
		Listed: []sandboxmove.Sandbox{{Name: "legion-test-2", UID: "uid-2", Kind: sandboxmove.KindIssue, Issue: "TEST-2"}},
	}
	view, err := projectMoveView(reading)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Records) != 2 || view.Records[0].Outcome != sandboxmove.OutcomeRescued || view.Records[0].Issue != "TEST-1" || len(view.Records[0].Record) == 0 {
		t.Fatalf("records %+v, want the issue's rescued record first", view.Records)
	}
	if len(view.Listed) != 1 || view.Listed[0].UID != "uid-2" {
		t.Fatalf("listed %+v, want legion-test-2", view.Listed)
	}
	joined := strings.Join(view.Faults, "\n")
	if !strings.Contains(joined, "legion-test-controller: deleted with no confirmed conversation") || !strings.Contains(joined, "legion-test-2: listed by the old cluster, with no move record") {
		t.Fatalf("faults %q, want the controller's delete and the unrecorded Sandbox", view.Faults)
	}
	if len(view.Depends) != 1 || !strings.Contains(view.Depends[0], "legion-test-2") {
		t.Fatalf("depends %q, want the listed Sandbox", view.Depends)
	}
	var none *releaseMove
	if _, err := none.ReadMove(context.Background()); !errors.Is(err, api.ErrNoProjectMove) {
		t.Fatalf("the read of a daemon with no move = %v, want ErrNoProjectMove", err)
	}
	if _, err := (&releaseMove{}).get(); !errors.Is(err, api.ErrProjectReleaseCannotMove) {
		t.Fatalf("a release move with no mover = %v, want ErrProjectReleaseCannotMove", err)
	}
	actorsMove, sandboxMove, mover := &releaseMove{}, &releaseMove{}, &sandboxmove.Mover{}
	actorsMove.set(mover, nil)
	if _, err := actorsMove.get(); !errors.Is(err, api.ErrProjectReleaseCannotMove) || !strings.Contains(err.Error(), "actor runtime") {
		t.Fatalf("a release on the actor runtime's move = %v, want ErrProjectReleaseCannotMove naming the actor runtime", err)
	}
	if got, err := actorsMove.current(); got != mover || err != nil {
		t.Fatalf("the actor runtime's move reads %p, %v; want its mover for the read", got, err)
	}
	sandboxMove.setRelease(mover, nil)
	if got, err := sandboxMove.get(); got != mover || err != nil {
		t.Fatalf("a release on the Sandbox runtime's move = %p, %v; want its mover", got, err)
	}
}
