package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAHandOverAnEarlierReleaseRecordedKeepsTheChildsArchitectsSession(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)

	rig.personMoves("child-todo", childAt("todo", 2))
	rig.drain()
	first := launchesSince(rig.rt, token, 0)
	if len(first) != 1 || first[0].Method != "Spawn" {
		t.Fatalf("the child's first phase start launched its architect %+v, want one spawn", first)
	}
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	before, started := machine.Claim(), readIssue(t, rig.pool, doorChild)
	if before.Tree != doorRoot || before.Session != "ses-child-architect" {
		t.Fatalf("the child's architect before the hand-over = %+v, want it in the tree of %s on its session", before, doorRoot)
	}

	rig.apply("root-done", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done",
		Title: "root", Rank: "U", HandedOver: true})
	rig.drain()
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Session != before.Session {
		t.Fatalf("the child's architect after its tree closed = %+v, want it queued with its session", got)
	}
	if len(rig.dispatch.handOvers) != 0 {
		t.Fatalf("the root's close wrote the hand-overs %v, want none: a close hands no child over", rig.dispatch.handOvers)
	}

	called := len(rig.rt.Calls())
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutHandover(ctx, tx, record.Handover{Issue: doorChild, Tree: doorRoot, Generation: 1})
	}); err != nil {
		t.Fatalf("record the hand-over of %s: %v", doorChild, err)
	}
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, doorChild, record.HandOverStatusWrite("todo", started.Status, doorRoot, 1), time.Now()))
	rig.drain()
	if !slices.ContainsFunc(rig.dispatch.handOvers, func(written string) bool { return strings.HasPrefix(written, doorChild+" todo") }) {
		t.Fatalf("the recorded hand-over wrote %v, want %s handed to Legion as todo", rig.dispatch.handOvers, doorChild)
	}
	handed := readIssue(t, rig.pool, doorChild)
	if handed.Tree != doorChild || handed.Generation <= started.Generation || handed.HandedOverFrom != "" {
		t.Fatalf("the handed-over child = %#v, want it admitted as a root of its own at a generation past %d", handed, started.Generation)
	}
	rig.apply("handover-event", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo",
		Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, DaemonActor: true})
	rig.drain()
	after := rig.machine(doorChild, claim.RoleArchitect).Claim()
	if after.Tree != doorChild || after.Issue != doorChild || after.Session != before.Session || after.SessionFile != before.SessionFile {
		t.Fatalf("the child's architect after the hand-over = %+v, want it re-pointed at the tree of %s with its session %s kept", after, doorChild, before.Session)
	}
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != before.SessionFile {
		t.Fatalf("the hand-over launched the child's architect %+v, want one resume of the session file %s", launches, before.SessionFile)
	}
}
