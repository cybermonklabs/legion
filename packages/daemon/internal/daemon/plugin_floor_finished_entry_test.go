package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	planwords "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// An idle worker below the task floor that has finished its entry owes no work. The boot's
// plugin-floor pass queues it no task and puts no task with the floor on its claim, so nothing
// the floor pass does is a reason to move its process: an older plugin alone gives no agent work.
func TestTheBootGivesAnOlderPluginsWorkerThatFinishedItsEntryNoTask(t *testing.T) {
	t.Parallel()
	floor := api.TaskPluginFloor()
	r := floorRig(t)
	r.o.orphanSweep = time.Second
	issue := r.issue(1)
	old := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	old.PluginContract = floor - 1
	seedOwedPhase(t, r, issue, old)
	tag, err := r.pool.Exec(r.ctx, `update claims set completed_phase_session = session, completed_phase_generation = 1,
		completed_phase_name = $2, completed_phase_task = $3, completed_phase_entry = given_entry, completed_phase_revision = work_revision
		where token = $1`, string(old.Token), string(phase.Implementing), planwords.DefaultTask)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record %s's completion of entry %d: %v", old.Token, olderPluginEntry, err)
	}
	r.boot()
	r.awaitFullSweep()
	r.settled(old.Token)

	if starts := olderPluginStarts(t, r, issue, old.Role); len(starts) != 0 {
		t.Fatalf("the boot queued %+v for %s, which finished entry %d; want nothing", starts, old.Token, olderPluginEntry)
	}
	if c := r.claim(old.Token); c.Pending != nil {
		t.Fatalf("%s, which finished entry %d, holds %+v after the boot and a whole sweep; want no task", old.Token, olderPluginEntry, c.Pending)
	}
}
