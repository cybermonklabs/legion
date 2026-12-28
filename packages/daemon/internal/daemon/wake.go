package daemon

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

const (
	parkedWakeBound       = 5 * time.Minute
	markedMergerStartWait = 30 * time.Second
)

func (w *workflowRuntime) clockNow() time.Time {
	if w.now == nil {
		return time.Now()
	}
	return w.now()
}

type claimLaunch struct {
	machine   *supervise.Machine
	view      supervise.ClaimView
	parked    bool
	turn      time.Time
	bootStart bool
	bootUntil time.Time
}

func (r *outbox) claimLaunchOf(token claim.Token) claimLaunch {
	if r.supervisor == nil {
		return claimLaunch{}
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		return claimLaunch{}
	}
	launch := claimLaunch{machine: machine, view: machine.View()}
	launch.turn, launch.parked = parkedLaunch(launch.view)
	return launch
}

func (r *outbox) deliveryLaunchOf(ctx context.Context, token claim.Token) (claimLaunch, error) {
	launch := r.claimLaunchOf(token)
	if launch.machine == nil {
		return launch, nil
	}
	var err error
	if launch.bootUntil, launch.bootStart, err = r.bootStartComing(ctx, launch.view); err != nil {
		return claimLaunch{}, err
	}
	return launch, nil
}

func parkedLaunch(view supervise.ClaimView) (turn time.Time, parked bool) {
	if view.State == supervise.StateLaunching && view.Locator == nil &&
		view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind) {
		return view.WakeWaiting.At, true
	}
	return time.Time{}, false
}

func (r *outbox) parkedWait(turn time.Time, text string) error {
	at := r.now().UTC().Add(parkedWakeBound)
	if turn.Before(at) {
		at = turn
	}
	return wait.Routine(wait.Until(at, text))
}

func (r *outbox) forgetIssuePods(ctx context.Context, issue string) {
	if r.trees == nil {
		return
	}
	if err := r.trees.ForgetIdleDecline(ctx, r.project, issue); err != nil {
		r.log.Warn("outbox: could not forget the declined release of a finished issue's pod", "issue", issue, "error", err)
	}
	if err := r.trees.DeleteIssuePodDisks(ctx, issue); err != nil {
		r.log.Warn("outbox: could not delete the record of the disks of the pods of a finished issue", "issue", issue, "error", err)
	}
}
