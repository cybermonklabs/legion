package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// INFRA-6532 (case 4's survey of the writes that put a root at done): every move of a task into done
// that closes its issue goes through the leave (engine_transition's written.Phase == done), which
// arms the tree's linger, but two writes put a task passed or done with no transition after them: the
// attestation wait of a passed task (waitAttestation) and the read that finishes it (finishAttested,
// moveTask and putScope). An issue's phase reads done once every task is passed, done or left
// (issuePhaseOfTasks). Here A is done and C, the root's last task, passes and is read: after each,
// the root that reads done must have left through the leave, its linger armed.
func TestARootsLastAttestedTaskReachesDoneOnlyThroughTheLeave(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	reads := func(when string) {
		t.Helper()
		root := storedIssue(t, f.pool, f.issue.Key)
		c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
		var lifecycle treelifecycle.Lifecycle
		var found bool
		if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
			var err error
			lifecycle, found, err = treelifecycle.Read(context.Background(), tx, project, f.issue.Key)
			return err
		}); err != nil {
			t.Fatalf("read the lifecycle of %s's tree: %v", f.issue.Key, err)
		}
		t.Logf("%s: %s phase %s, status %s, own state %s, lingers %t (until %v); C %s; lifecycle found %t: %+v", when,
			f.issue.Key, root.Phase, root.Status, root.OwnState, root.Lingers(), root.LingerUntil, c.State, found, lifecycle)
		if root.Phase == phase.Done && !root.Lingers() {
			t.Fatalf("%s: %s reads done with no linger: the write into done skipped the leave", when, f.issue.Key)
		}
	}
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleImplementer)
	mustTake(t, "C's implementation", f.complete("c", claim.RoleImplementer, "impl-c", "", "c-implemented"))
	reads("after C's pass")
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("C's pass queued no ancestry read of its head")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": "head-c"})
	reads("after C's read")
}
