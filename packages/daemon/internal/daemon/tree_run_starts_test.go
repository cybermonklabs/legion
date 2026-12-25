package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const fenceDropLine = "outbox supervise row serves an earlier generation; finished without acting"

func (r *mainPathRig) nextChange() record.Issue {
	r.t.Helper()
	before := r.issue()
	raised := before
	raised.Generation++
	r.put(raised)
	after := r.issue()
	if after.Generation != before.Generation+1 || after.ArchitectGeneration() != before.ArchitectGeneration() {
		r.t.Fatalf("the root after its next change stands at generation %d with its architect on run %d, want generation %d on run %d",
			after.Generation, after.ArchitectGeneration(), before.Generation+1, before.ArchitectGeneration())
	}
	return after
}

func (r *mainPathRig) watchFence() *syncBuffer {
	logs, log := watchedLog()
	r.runner.log = log
	return logs
}

func (r *mainPathRig) newestArchitectStart() entryStartRow {
	r.t.Helper()
	starts := roleStartRows(r.t, r.pool, r.key, claim.RoleArchitect)
	if len(starts) == 0 {
		r.t.Fatalf("%s holds no start of its architect", r.key)
	}
	return starts[len(starts)-1]
}

func (r *mainPathRig) assertBackOnTheTreesRun(logs *syncBuffer, start entryStartRow, root record.Issue, what, task string) {
	r.t.Helper()
	held := r.machine().Claim()
	dropped := count(logs, fenceDropLine)
	if held.Released() || dropped != 0 || (task != "" && (held.Pending == nil || held.Pending.Task != task)) {
		r.t.Fatalf("%s serves generation %d. The root stands at generation %d, and its architect runs on the tree's run %d. "+
			"The fence finished %d starts without acting, and the architect is %s by %q holding %#v. Want it back on the tree's run",
			what, start.request.Generation, root.Generation, root.ArchitectGeneration(), dropped, held.State, held.SuspendedBy, held.Pending)
	}
}

func TestAWokenRootArchitectComesBackOnTheTreesRunAfterItsRootsNextChange(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	r.takeTheTask()
	root := r.nextChange()
	r.release()
	r.recordClaim()

	logs := r.watchFence()
	wake := r.wakeByRoleMessage("role-message-1")
	start := r.newestArchitectStart()
	r.runStarts()
	r.assertBackOnTheTreesRun(logs, start, root, "The wake's start", wake)
}

func TestTheResumeOfACancelledReleaseBringsARootArchitectBackOnTheTreesRunAfterItsRootsNextChange(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	r.takeTheTask()
	root := r.nextChange()
	r.release()
	r.recordClaim()
	if _, err := r.pool.Exec(r.ctx, `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', $1, $2, 1, 2, 3, 0, 'architect', $3, now())`,
		r.key, int64(root.Generation), []string{string(mustClaimToken(t, r.key, claim.RoleArchitect))}); err != nil {
		t.Fatalf("mark the release of the pod of %s: %v", r.key, err)
	}

	r.runner.trees = r.trees
	logs := r.watchFence()
	if err := r.runner.cancelRelease(r.ctx, r.key, r.key, workflow.IdleHoldOvertaken, "the pod was given work after its release was marked"); err != nil {
		t.Fatalf("cancel the release of the pod of %s: %v", r.key, err)
	}
	start := r.newestArchitectStart()
	r.runStarts()
	r.assertBackOnTheTreesRun(logs, start, root, "The resume of the cancelled release", "")
}
