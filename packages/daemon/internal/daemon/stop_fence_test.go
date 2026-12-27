package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *pauseDaemonRig) stopRow() int64 {
	r.t.Helper()
	var row int64
	if err := r.pool.QueryRow(r.ctx, `select nextval('outbox_id_seq')`).Scan(&row); err != nil {
		r.t.Fatalf("take the outbox row of the stop: %v", err)
	}
	return row
}

func (r *pauseDaemonRig) claimStartRows(token claim.Token) (last, stopped int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `select last_start_row, stopped_start_row from claims where token = $1`,
		string(token)).Scan(&last, &stopped); err != nil {
		r.t.Fatalf("read the start rows of %s: %v", token, err)
	}
	return last, stopped
}

func TestAStoppedClaimWithNoLaterStartLaunchesNothingAtTheBootsRelaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		stopped  bool
		launches int
	}{
		{name: "a stop released the claim", stopped: true},
		{name: "control: no stop", launches: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			c := r.unfinished(issue, claim.RoleImplementer)
			if tc.stopped {
				c.StoppedStartRow = r.stopRow()
			}
			r.seed(r.root(issue, phase.Implementing), c)

			r.boot()

			if tc.launches > 0 {
				r.awaitLaunch(c.Token, tc.launches)
			}
			r.settled(c.Token)
			r.twoSweeps()
			if got := len(r.rt.launchesOf(c.Token)); got != tc.launches {
				t.Fatalf("the boot launched the unfinished claim %d times, want %d", got, tc.launches)
			}
			if !tc.stopped {
				return
			}
			if got := r.awaitState(c.Token, supervise.StateQueued, "the boot's release of the unfinished launch"); got.Locator != nil {
				t.Fatalf("the stopped claim records the process %+v, want none", *got.Locator)
			}
			if last, stopped := r.claimStartRows(c.Token); last != 0 || stopped != c.StoppedStartRow {
				t.Fatalf("the stopped claim's rows are last start %d and stop %d, want 0 and %d", last, stopped, c.StoppedStartRow)
			}
		})
	}
}

func TestAStartRowQueuedBeforeTheStopNeverRunsAndOneQueuedAfterItRunsOnce(t *testing.T) {
	t.Parallel()
	const (
		startThenStop = "the start was queued before the stop"
		stopThenStart = "the start was queued after the stop"
		noStop        = "control: no stop"
	)
	for _, tc := range []struct {
		order    string
		launches int
	}{
		{order: startThenStop},
		{order: stopThenStart, launches: 1},
		{order: noStop, launches: 1},
	} {
		t.Run(tc.order, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			c := r.stopped(issue, claim.RoleImplementer)
			r.seed(r.root(issue, phase.Implementing), c)
			queue := func() int64 {
				return r.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: c.Tree, Role: c.Role, Generation: c.Generation,
					Task: "Carry the phase work on.", WakeKind: pods.WakeRoleMessage})
			}
			var start, stop int64
			switch tc.order {
			case startThenStop:
				start = queue()
				stop = r.stopRow()
			case stopThenStart:
				stop = r.stopRow()
				start = queue()
			case noStop:
				start = queue()
			}
			if _, err := r.pool.Exec(r.ctx, `update claims set stopped_start_row = $2 where token = $1`, string(c.Token), stop); err != nil {
				t.Fatalf("record the stop of %s: %v", c.Token, err)
			}

			r.boot()

			if tc.launches > 0 {
				r.awaitLaunch(c.Token, tc.launches)
			}
			r.settled(c.Token)
			r.twoSweeps()
			if got := len(r.rt.launchesOf(c.Token)); got != tc.launches {
				t.Fatalf("start row %d of the claim the stop at row %d released made %d launches, want %d", start, stop, got, tc.launches)
			}
			if pending := r.count(`select count(*) from outbox where id = $1`, start); pending != 0 {
				t.Fatalf("start row %d is still queued after two sweeps, want it finished", start)
			}
			wantLast := start
			if tc.order == startThenStop {
				wantLast = 0
			}
			if last, stopped := r.claimStartRows(c.Token); last != wantLast || stopped != stop {
				t.Fatalf("the claim's rows are last start %d and stop %d, want %d and %d", last, stopped, wantLast, stop)
			}
		})
	}
}
