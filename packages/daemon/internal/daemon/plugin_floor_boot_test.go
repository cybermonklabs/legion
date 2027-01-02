package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const olderPluginEntry int64 = 2

func seedOwedPhase(t *testing.T, r *pauseDaemonRig, issue string, c supervise.Claim) {
	t.Helper()
	r.seed(r.root(issue, phase.Implementing), c)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue, Role: c.Role, Claim: c.Token}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, r.records, issue, c.Role,
			record.RunEntry{Entry: olderPluginEntry, Task: "Implement " + issue + " again: the review asked for a change."}, r.clock.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("record the run of %s's %s: %v", issue, c.Role, err)
	}
	tag, err := r.pool.Exec(r.ctx, `update claims set given_entry = $2, work_revision = 1, work_revision_op = 'fixture' where token = $1`,
		string(c.Token), olderPluginEntry)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record %s level with entry %d, which it has not finished: %v", c.Token, olderPluginEntry, err)
	}
}

func olderPluginStarts(t *testing.T, r *pauseDaemonRig, issue string, role claim.Role) []record.SuperviseRequest {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`, issue, string(role))
	if err != nil {
		t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a start of %s's %s: %v", issue, role, err)
		}
		var start record.SuperviseRequest
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode a start of %s's %s: %v", issue, role, err)
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	return starts
}

func TestTheBootLeavesAnIdleWorkerAtTheTaskFloorAlone(t *testing.T) {
	t.Parallel()
	r := floorRig(t)
	issue := r.issue(1)
	current := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	if current.PluginContract < api.TaskPluginFloor() {
		t.Fatalf("the rig's running claim registers contract %d, below the task floor %d", current.PluginContract, api.TaskPluginFloor())
	}
	seedOwedPhase(t, r, issue, current)
	r.boot()

	if starts := olderPluginStarts(t, r, issue, current.Role); len(starts) != 0 {
		t.Fatalf("the boot queued %+v for %s, registered at the floor; want nothing", starts, current.Token)
	}
	handled := make(chan struct{})
	r.supervisor().drained(current.Token, handled)
	testwait.Receive(t, "every event posted to "+string(current.Token)+" before the mark handled", handled)
	if c := r.claim(current.Token); c.Pending != nil || c.State != supervise.StateIdle || len(r.rt.launchesOf(current.Token)) != 0 {
		t.Fatalf("%s at the floor is %s holding %+v after %d launches; want it idle, holding nothing, never relaunched",
			current.Token, c.State, c.Pending, len(r.rt.launchesOf(current.Token)))
	}
}
