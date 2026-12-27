package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *pauseDaemonRig) openOperatorPause() int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `insert into project_pauses (project, began_at, by_kind, reason, holds_controller)
		values ($1, $2, 'operator', $3, true) returning id`, r.cfg.Project, r.clock.Now().UTC(), pauseRigReason).Scan(&id); err != nil {
		r.t.Fatalf("open the operator's pause before the boot: %v", err)
	}
	return id
}

func (r *pauseDaemonRig) stoppedByThePause(pause int64, token claim.Token) bool {
	r.t.Helper()
	var owed bool
	r.eventually(fmt.Sprintf("pause %d's stop of %s to end as stopped", pause, token), func() bool {
		return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped'`,
			pause, string(token)) == 1
	})
	if err := r.pool.QueryRow(r.ctx, `select launch_owed from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped'`,
		pause, string(token)).Scan(&owed); err != nil {
		r.t.Fatalf("read pause %d's stop of %s: %v", pause, token, err)
	}
	return owed
}

func TestAPauseStopOwesItsWorkerALaunchOnlyForAHeldLaunchAChargedDeathOrAnUnconfirmedTask(t *testing.T) {
	t.Parallel()
	task := func(confirmed bool) *supervise.Delivery {
		d := &supervise.Delivery{ID: "outbox:30", Task: "Carry the work on.", Generation: 1, QueuedAt: time.Now().UTC()}
		if confirmed {
			d.DeliveredAt, d.ConfirmedAt = d.QueuedAt, d.QueuedAt
		}
		return d
	}
	idle := func(r *pauseDaemonRig, issue string) supervise.Claim {
		return r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	}
	for _, tc := range []struct {
		name         string
		seed         func(r *pauseDaemonRig, issue string) supervise.Claim
		pausedAtBoot bool
		owed         bool
	}{
		{name: "a launch under way", owed: true, seed: func(r *pauseDaemonRig, issue string) supervise.Claim {
			return r.unfinished(issue, claim.RoleImplementer)
		}},
		{name: "a charged death", owed: true, pausedAtBoot: true, seed: func(r *pauseDaemonRig, issue string) supervise.Claim {
			c := idle(r, issue)
			c.DeathCharged = true
			return c
		}},
		{name: "control: the same worker with no charged death", pausedAtBoot: true, seed: idle},
		{name: "an unconfirmed pending task", owed: true, seed: func(r *pauseDaemonRig, issue string) supervise.Claim {
			c := idle(r, issue)
			c.Pending = task(false)
			return c
		}},
		{name: "control: a task taken and confirmed", seed: func(r *pauseDaemonRig, issue string) supervise.Claim {
			c := idle(r, issue)
			c.Pending = task(true)
			return c
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			worker := tc.seed(r, issue)
			r.seed(r.root(issue, phase.Implementing), worker)
			var pause int64
			if tc.pausedAtBoot {
				pause = r.openOperatorPause()
			}
			r.boot()
			if !tc.pausedAtBoot {
				r.eventually(fmt.Sprintf("%s to record a process", worker.Token), func() bool { return r.claim(worker.Token).Locator != nil })
				c := r.claim(worker.Token)
				if c.Locator == nil || c.DeathCharged || (c.Pending != nil) != (worker.Pending != nil) ||
					c.Pending != nil && c.Pending.ConfirmedAt.IsZero() != worker.Pending.ConfirmedAt.IsZero() {
					t.Fatalf("before the pause %s is %s with process %v, death charged %t and task %+v; want it up as seeded, with task %+v: the case's own premise",
						worker.Token, c.State, c.Locator != nil, c.DeathCharged, c.Pending, worker.Pending)
				}
				pause = r.pauseProject().ID
			}
			before := len(r.rt.launchesOf(worker.Token))
			r.awaitState(worker.Token, supervise.StateQueued, "the pause ends the worker's session")
			if owed := r.stoppedByThePause(pause, worker.Token); owed != tc.owed {
				t.Fatalf("pause %d's stop of %s owes a launch: %t, want %t", pause, worker.Token, owed, tc.owed)
			}
			r.twoSweeps()
			r.launchedInItsKeptSession(worker.Token, "under the pause", before)

			r.resumeProject()
			want := before
			if tc.owed {
				want++
				r.awaitLaunch(worker.Token, want)
			}
			r.twoSweeps()
			r.launchedInItsKeptSession(worker.Token, "after the authorized resume", want)
			c := r.claim(worker.Token)
			if c.Session != worker.Session {
				t.Fatalf("after the resume %s holds session %q, want its kept session %q", worker.Token, c.Session, worker.Session)
			}
			if !tc.owed && c.State != supervise.StateQueued {
				t.Fatalf("after the resume %s is %s, want it queued: its stop owed no launch", worker.Token, c.State)
			}
			r.resumeAgainLaunchesNothing(worker.Token, want)
		})
	}
}
