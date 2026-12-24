package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) projectPaused(ctx context.Context, tx pgx.Tx) (bool, error) {
	var paused bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from project_pauses where project = $1 and ended_at is null)`,
		r.dispatchProject).Scan(&paused); err != nil {
		return false, fmt.Errorf("read the project's pause for the notice core: %w", err)
	}
	return paused, nil
}

func (r *outbox) roleHolder(ctx context.Context, tx pgx.Tx, token claim.Token, paused bool) (notice.Holder, error) {
	key, ok := token.IssueKey()
	if !ok {
		return notice.Holder{}, nil
	}
	issue, err := r.records.Issue(ctx, tx, strings.ToUpper(key))
	if err != nil {
		return notice.Holder{}, fmt.Errorf("read the issue of %s: %w", token, err)
	}
	if issue == nil {
		return notice.Holder{}, nil
	}
	eligible := !paused && record.InWorkflow(*issue)
	if eligible {
		root := issue
		if issue.Tree != "" && issue.Tree != issue.Key {
			if root, err = r.records.Issue(ctx, tx, issue.Tree); err != nil {
				return notice.Holder{}, fmt.Errorf("read the tree of %s: %w", token, err)
			}
		}
		eligible = root != nil && !root.Lingers()
	}
	var state notice.HolderState
	held, err := r.heldClaim(ctx, tx, token)
	if err != nil {
		return notice.Holder{}, err
	}
	var booted bool
	if held.ProjectReleased() {
		if booted, err = r.bootStartsIn(ctx, tx, held); err != nil {
			return notice.Holder{}, err
		}
		if booted {
			eligible = !paused
		}
	}
	var coming bool
	if held.State == "" || supervise.FailedOrRetired(held.State) {
		var recorded *record.RoleClaim
		coming, recorded, err = r.startQueued(ctx, tx, token, *issue)
		if err != nil {
			return notice.Holder{}, err
		}
		held, err = r.heldClaim(ctx, tx, token)
		if err != nil {
			return notice.Holder{}, err
		}
		if recorded != nil && (held.State == "" || recorded.Launch > held.Generation) {
			switch recorded.State {
			case supervise.StateQueued, supervise.StateLaunching, supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
				coming = true
			}
		}
	}
	if !eligible && !paused && held.State != "" && !supervise.FailedOrRetired(held.State) {
		check, err := workflow.CheckWakeOf(ctx, r.records, tx, *issue, token, time.Time{})
		if err != nil {
			return notice.Holder{}, err
		}
		eligible = check != nil
		if !eligible {
			run, architect, err := workflow.RetroWakeOf(ctx, r.records, tx, *issue, token, r.now())
			if err != nil {
				return notice.Holder{}, err
			}
			eligible = run != 0 || architect
		}
	}
	switch {
	case held.State == "" || supervise.FailedOrRetired(held.State):
		switch {
		case coming:
			state = notice.Startable
		case held.State == "":
			state = notice.HolderNone
		default:
			state = notice.NotStartable
		}
	case held.Released(), held.ExitSuspended() && claim.IsTreeArchitect(held.Role, held.Issue, held.Tree), booted:
		state = notice.Startable
	case held.Stopping, held.State == supervise.StateSuspended:
		state = notice.Suspended
	case runsNoticeSession(held):
		state = notice.Running
	default:
		state = notice.Startable
	}
	return notice.Holder{State: state, Eligible: eligible, LiveEligible: !paused && state == notice.Running}, nil
}

func runsNoticeSession(claim supervise.ClaimView) bool {
	return !claim.Stopping && supervise.SaidReady(claim.State)
}

func (r *outbox) startQueued(ctx context.Context, tx pgx.Tx, token claim.Token, issue record.Issue) (bool, *record.RoleClaim, error) {
	_, agent, ok := token.Cut()
	if !ok {
		return false, nil, nil
	}
	run, err := r.records.NoticeRoleRun(ctx, tx, token, issue, claim.Role(agent))
	if err != nil {
		return false, nil, fmt.Errorf("read the starts of %s: %w", token, err)
	}
	return run.HasQueuedWorkStart(), run.Claim, nil
}

func (r *outbox) controllerHolder(ctx context.Context, tx pgx.Tx, paused bool) (notice.Holder, error) {
	session, err := r.records.ControllerSession(ctx, tx, r.dispatchProject)
	if err != nil {
		return notice.Holder{}, fmt.Errorf("read the project's controller session: %w", err)
	}
	if session == "" {
		return notice.Holder{Eligible: !paused}, nil
	}
	return notice.Holder{State: notice.Running, Eligible: !paused}, nil
}
