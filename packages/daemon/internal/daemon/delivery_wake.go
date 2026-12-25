package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) wakeForDelivery(ctx context.Context, token claim.Token, detail string, mark int64) error {
	wake, err := r.claimWakeOf(ctx, token)
	if err != nil {
		return err
	}
	return r.deliveryWake(ctx, token, wake, detail, mark)
}

func (r *outbox) roleMessageWake(ctx context.Context, token claim.Token, what string) error {
	if r.engine == nil {
		return fmt.Errorf("%s: the outbox has no workflow engine to wake %s", what, token)
	}
	report := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: r.now().UTC(), Report: what}
	return store.TransactScoped(ctx, r.pool, "apply a notice role wake", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		result, err := r.engine.Apply(ctx, tx, report)
		if err != nil {
			return fmt.Errorf("%s: wake %s: %w", what, token, err)
		}
		if result.Refusal != nil {
			return fmt.Errorf("%s: the workflow refused the wake of %s: %v", what, token, result.Refusal)
		}
		return nil
	})
}

type claimWake struct {
	machine   *supervise.Machine
	view      supervise.ClaimView
	resume    bool
	issue     record.Issue
	parked    bool
	bootStart bool
	bootUntil time.Time
}

func (r *outbox) claimWakeOf(ctx context.Context, token claim.Token) (claimWake, error) {
	if r.supervisor == nil {
		return claimWake{}, nil
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		return claimWake{}, nil
	}
	wake := claimWake{machine: machine, view: machine.View()}
	var err error
	if wake.bootUntil, wake.bootStart, err = r.bootStartComing(ctx, wake.view); err != nil {
		return claimWake{}, err
	}
	if !wake.view.Released() && !wake.view.ExitSuspended() {
		_, wake.parked = parkedLaunch(wake.view)
		return wake, nil
	}
	issue, wakeable, err := r.wakeableIssue(ctx, wake.view.Issue, token)
	if err != nil {
		return claimWake{}, err
	}
	wake.resume, wake.issue = wakeable, issue
	return wake, nil
}

func (r *outbox) deliveryWake(ctx context.Context, token claim.Token, wake claimWake, detail string, mark int64) error {
	if wake.parked {
		return r.launchParked(wake.view, detail)
	}
	if wake.bootStart {
		return bootStartWait(detail, wake.view, wake.bootUntil)
	}
	if !wake.resume {
		return nil
	}
	if wake.view.ExitSuspended() {
		return r.exitWake(ctx, token, wake, detail)
	}
	machine, issue, held := wake.machine, wake.issue, wake.view
	var took store.DeliveryWake
	if err := store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if took, err = r.trees.TakeDeliveryWake(ctx, r.project, issue.Key, token, held.Role, issue.GenerationOf("start", held.Role), r.now().UTC(), mark); err != nil || !took.Taken {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("wake: a released pod is coming back for a delivery the daemon holds for one of its roles",
				"issue", held.Issue, "role", held.Role, "detail", detail)
		})
		return nil
	}); err != nil {
		return err
	}
	if took.InRelease {
		return wait.Routine(wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
			fmt.Sprintf("a wake for %s waits for the release of %s's pod to finish", detail, issue.Key)))
	}
	if took.StartQueued {
		return r.startQueuedWait(detail, issue.Key, held.Role)
	}
	if took.NotReleased {
		return releasedPodWait(detail, held)
	}
	taken := took.Taken
	reason := "a wake for " + detail
	if !taken {
		if !machine.View().Released() {
			return releasedPodWait(detail, held)
		}
		reason = "a wake for " + detail + ", whose resume the record already held open"
		r.logRefusedByOpenResume(issue.Key, held.Role, detail, took)
	}
	if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason}); err != nil {
		return fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	return releasedPodWait(detail, held)
}

func releasedPodWait(detail string, held supervise.ClaimView) error {
	return wait.Errorf("%s waits for the released pod of %s's %s to come back", detail, held.Issue, held.Role)
}

func (r *outbox) exitWake(ctx context.Context, token claim.Token, wake claimWake, detail string) error {
	if _, held := supervise.PauseHolding(r.supervisor.deps.Paused, false); held {
		return nil
	}
	var queued bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		queued, err = store.StartQueuedTx(ctx, tx, wake.issue.Key, token, wake.issue.GenerationOf("start", wake.view.Role))
		return err
	}); err != nil {
		return fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	if queued {
		return r.startQueuedWait(detail, wake.issue.Key, wake.view.Role)
	}
	reason := "a wake for " + detail + ", of a role its own exit stopped"
	if err := wake.machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason}); err != nil {
		return fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	if wake.machine.View().State == supervise.StateSuspended {
		return nil
	}
	r.log.Info("wake: a role its own exit stopped is starting again for a delivery the daemon holds for it",
		"issue", wake.issue.Key, "role", wake.view.Role, "detail", detail)
	return exitWakeWait(detail, wake.view)
}

func exitWakeWait(detail string, held supervise.ClaimView) error {
	return wait.Errorf("%s waits for %s's %s, which its own exit stopped, to start again", detail, held.Issue, held.Role)
}

func (r *outbox) startQueuedWait(detail, issue string, role claim.Role) error {
	return wait.Routine(wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
		fmt.Sprintf("a wake for %s waits for the start queued for %s's %s to run", detail, issue, role)))
}

func (r *outbox) launchParked(held supervise.ClaimView, detail string) error {
	turn, parked := parkedLaunch(held)
	if !parked {
		return nil
	}
	return r.parkedWait(turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
		detail, held.Role, turn.UTC().Format(time.RFC3339)))
}

func (r *outbox) wakeableIssue(ctx context.Context, key string, token claim.Token) (record.Issue, bool, error) {
	issue, err := r.issue(ctx, key)
	if err != nil {
		return record.Issue{}, false, err
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return record.Issue{}, false, err
	}
	if root == nil {
		return issue, false, nil
	}
	live := pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow)
	if !live {
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			check, err := workflow.CheckWakeOf(ctx, r.records, tx, issue, token, time.Time{})
			live = check != nil
			return err
		}); err != nil {
			return record.Issue{}, false, err
		}
	}
	if !live {
		if live, err = r.retroHoldsClaim(ctx, issue, token); err != nil {
			return record.Issue{}, false, err
		}
	}
	return issue, live, nil
}

func (r *outbox) retroHoldsClaim(ctx context.Context, issue record.Issue, token claim.Token) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, architect, err := workflow.RetroWakeOf(ctx, r.records, tx, issue, token, r.now())
		holds = run != 0 || architect
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether a retro after a close holds the pod of %s for %s: %w", issue.Key, token, err)
	}
	return holds, nil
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

func (r *outbox) logRefusedByOpenResume(issue string, role claim.Role, detail string, wake store.DeliveryWake) {
	if wake.OpenResumePause != 0 {
		r.log.Info("wake: a released role's open resume is its pause's held wake; this wake resumes the role",
			"issue", issue, "role", role, "detail", detail, "pause", wake.OpenResumePause)
		return
	}
	if wake.WakeStartQueued {
		r.log.Debug("wake: a released role's open resume is a wake whose start is still queued; this wake resumes the role",
			"issue", issue, "role", role, "detail", detail)
		return
	}
	r.log.Warn("wake: a released pod's resume stands open with no process behind it; this wake resumes it",
		"issue", issue, "role", role, "detail", detail)
}
