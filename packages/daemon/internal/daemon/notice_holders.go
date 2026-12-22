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

// projectPaused says whether an open pause names the daemon's project (store's project_pauses, the
// pause the outbox's own rules read): no holder of the project is eligible while it stands, the
// controller included.
func (r *outbox) projectPaused(ctx context.Context, tx pgx.Tx) (bool, error) {
	var paused bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from project_pauses where project = $1 and ended_at is null)`,
		r.dispatchProject).Scan(&paused); err != nil {
		return false, fmt.Errorf("read the project's pause for the notice core: %w", err)
	}
	return paused, nil
}

// roleHolder is what the core is told of token's holder: its state as this daemon supervises the
// claim, and whether its issue is eligible. A claim that runs a session is running; a released
// claim, a tree root's architect its own exit suspended (supervise.Claim.ExitSuspended, which a
// delivery resumes by rule, claimWakeOf), a claim whose launch is under way, and an ended or absent
// claim whose start that brings it work is queued are startable; any other suspended claim, or one
// a decision in flight is stopping, is suspended; a failed or retired claim with no such start
// queued cannot be started; and a token with no claim and no start queued has no holder. An issue
// is eligible while it is recorded and in the workflow, its tree does not linger, and its project
// is not paused.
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
	var coming bool
	if held.State == "" || supervise.FailedOrRetired(held.State) {
		var recorded *record.RoleClaim
		coming, recorded, err = r.startQueued(ctx, tx, token, *issue)
		if err != nil {
			return notice.Holder{}, err
		}
		// The start commits a claim before deleting its row. A first claim read, followed by a
		// start-row read, can otherwise miss both facts exactly when the role starts.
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
	case held.Released(), held.ExitSuspended() && claim.IsTreeArchitect(held.Role, held.Issue, held.Tree):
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

// startQueued reads queued starts of this claim before its durable state. A start of any role
// can give this exact notice recipient a session.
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

// controllerHolder is what the core is told of the project's controller: no holder while no
// controller is registered, and running while one is. No executor starts the controller, so the
// core is never told it is startable: a registered controller whose session does not hold its role
// live is published to again on the row's backoff (escalate answers failed), and the core's bound
// there bounds how long a notice waits for it before it is written on its issue. The controller is
// eligible while its project is not paused: a person stops the controller by pausing its project.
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
