package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// OpenTreeLifecycle opens a tree in a transaction of its own and runs nothing beside the open; a
// test and a seed open a tree through it. Workflow admission opens a tree inside its fact
// transaction through record.Store.OpenTreeLifecycle instead, and the operator route through
// OpenOperatorTreeLifecycle, because its open runs the tree's draw.
func (s *Store) OpenTreeLifecycle(ctx context.Context, project, tree string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error) {
	return s.openTreeLifecycle(ctx, project, tree, authority, runNothing)
}

// OpenOperatorTreeLifecycle is the authenticated operator route's open of a root's tree, before
// its claim is persisted (internal/api's spawn). created runs in the same transaction as the open
// and only where this call created the tree's row (treelifecycle.Lifecycle.Created): the tree's
// experiments are drawn there (internal/experiment), so no crash between the two can leave a
// lifecycle whose tree was never drawn for. A failing created fails the open, and the row goes
// with the transaction.
func (s *Store) OpenOperatorTreeLifecycle(ctx context.Context, project, tree string,
	created func(ctx context.Context, tx pgx.Tx) error) (treelifecycle.Lifecycle, error) {
	return s.openTreeLifecycle(ctx, project, tree, treelifecycle.AuthorityOperator, created)
}

// openTreeLifecycle is the open both entry points share: one transaction holding the open and
// whatever created runs where the open created the tree's row.
func (s *Store) openTreeLifecycle(ctx context.Context, project, tree string, authority treelifecycle.Authority,
	created func(ctx context.Context, tx pgx.Tx) error) (treelifecycle.Lifecycle, error) {
	var lifecycle treelifecycle.Lifecycle
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		opened, err := treelifecycle.Open(ctx, tx, project, tree, authority)
		if err != nil {
			return err
		}
		if opened.Created {
			if err := created(ctx, tx); err != nil {
				return err
			}
		}
		lifecycle = opened
		return nil
	})
	if err != nil {
		return treelifecycle.Lifecycle{}, err
	}
	return lifecycle, nil
}

// runNothing is the created of every open but the operator's: nothing is drawn or written beside
// those opens, so there is nothing for the transaction to hold.
func runNothing(context.Context, pgx.Tx) error { return nil }

// ReopenTreeForRetro reopens the lifecycle of project's tree for the retro Legion runs after a
// close, where the tree's linger has ended and its cleanup has retired every claim: the retro's
// agent, and the root architect a finding of it wakes, launch only in a lifecycle the workflow
// runs (Store.AdmitClaim, Store.CheckLaunch), and nothing else opens a tree past its linger again
// but a re-admission, which no closed issue gets. The reopen is the next epoch under the
// workflow, as admission's re-admission opens one (treelifecycle.Open), and the workflow closes
// it again the hour after the last retro after a close of the tree ends (its
// closeTreeAfterRetros), whose tree_close reserves this epoch's cleanup.
//
// It answers the lifecycle and whether this call reopened it. A tree absent from the table
// reopens nothing, and neither does one open under the workflow: its linger has not ended, or it
// ended while a retro after a close of the tree was open, which reserves no cleanup
// (ReserveWorkflowTreeCleanup), so the start runs in the epoch the tree holds. A cleanup reserved
// and not yet confirmed is a wait (treelifecycle.ErrCleanupReserved): the release that confirms it
// retires the claims a reopen would launch into, so the reopen follows the confirmation, on the
// start row's backoff. A tree the operator holds is refused (treelifecycle.ErrAuthorityHeld): the
// workflow records nothing that acts on such a tree's claims.
//
// A tree whose cleanup has started reopens under the shared serializer (treelifecycle.Serialize),
// the lock every other writer of a lifecycle takes, so it orders against the cleanup's
// reservation and confirmation and against a re-admission's open: the lifecycle is read again
// under the lock, and treelifecycle.Open decides it, as it decides a re-admission's. The read
// before the lock answers the common start, whose tree is still open, without taking the lock
// every fact takes.
func (s *Store) ReopenTreeForRetro(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error) {
	var lifecycle treelifecycle.Lifecycle
	var reopened bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		lifecycle, reopened = treelifecycle.Lifecycle{}, false
		current, found, err := treelifecycle.Read(ctx, tx, project, tree)
		if err != nil || !found {
			return err
		}
		if !current.CleanupStarted {
			if current.Authority != treelifecycle.AuthorityWorkflow {
				return fmt.Errorf("reopen tree lifecycle %s for a retro after a close: %w", tree, treelifecycle.ErrAuthorityHeld)
			}
			lifecycle = current
			return nil
		}
		if err := treelifecycle.Serialize(ctx, tx); err != nil {
			return err
		}
		if current, found, err = treelifecycle.Read(ctx, tx, project, tree); err != nil || !found {
			return err
		}
		if lifecycle, err = treelifecycle.Open(ctx, tx, project, tree, treelifecycle.AuthorityWorkflow); err != nil {
			return fmt.Errorf("reopen tree lifecycle %s for a retro after a close: %w", tree, err)
		}
		reopened = current.CleanupStarted
		return nil
	})
	if err != nil {
		return treelifecycle.Lifecycle{}, false, err
	}
	return lifecycle, reopened, nil
}

// AdmitClaim binds a new or reactivated claim to an open lifecycle and writes both in one short
// globally serialized transaction. The caller receives the epoch it must carry through every later
// launch; runtime work happens after this transaction commits. The project controller's claim
// (`controller: daemon`) belongs to no tree, so it binds no lifecycle: it is written at epoch zero.
func (s *Store) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if claim.IsController(c.Role, c.Issue, c.Tree) {
			c.TreeEpoch = 0
			return s.putClaim(ctx, tx, c)
		}
		epoch, err := treelifecycle.BindWork(ctx, tx, c.Project, c.Tree)
		if err != nil {
			return err
		}
		c.TreeEpoch = epoch
		return s.putClaim(ctx, tx, c)
	})
	if err != nil {
		return supervise.Claim{}, fmt.Errorf("admit claim %s: %w", c.Token, err)
	}
	return c, nil
}

// CheckLaunch rejects a delayed claim before it can persist StateLaunching or call a runtime after
// the tree lifecycle reserved cleanup. The machine returns this named error directly, so outbox
// retry preserves its claim and launch budget. The project controller's claim, on no tree, has no
// cleanup to meet.
func (s *Store) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		return nil
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.CheckWork(ctx, tx, c.Project, c.Tree, c.TreeEpoch); err != nil {
			return fmt.Errorf("launch claim %s: %w", c.Token, err)
		}
		return nil
	})
}

// WorkHoldStands reads whether the work hold of tree stands over a claim of issue
// (supervise.Store.WorkHoldStands, supervise.WorkHoldReading): supervise.WorkHoldStands where
// tree's work_holds row exists and, where issue is not empty, issue's work still runs again;
// supervise.WorkHoldIssueLeft where issue's work does not run again, whatever the row: issue has
// left the workflow, or it waits in verifying, where its production check's looks run; and
// supervise.WorkHoldEnded where no row stands for tree. The workflow writes
// the row at the hold's close, and the opening takes it for update and deletes it in its own
// transaction (record.Store.PutWorkHold, LockWorkHold, OpenWorkHold). The opening keeps the hold
// as the record of the tree's last opening, in work_hold_openings, which this read does not read:
// a hold an opening ended does not stand. The read takes the row for share in a transaction of its
// own (Transact: PostgreSQL refuses a row lock in a read-only transaction), which writes no row.
// So a read asked while an opening holds the row waits for the opening's commit and then reads no
// row, and no decision of a claim holds the row across another store call or a call of the
// runtime. A read asked while the caller holds a connection is refused (ErrNestedAcquire): it does
// not join the caller's transaction, since its lock_timeout would then bound that transaction.
//
// The same transaction reads issue's status and phase, and the workflow's rule says whether the
// issue's work runs again (record.RunsAgain, which this package cannot import, restated here: the
// issue is in the workflow by pods.Standing.InWorkflow over the rule ReadOutOfWorkflowWith handed
// in, record.OutOfWorkflow, and it does not stand in phase.Verifying). The hold holds no work of an
// issue whose work does not run again, so it does not stand over its claim: a stop is not made
// over the checking role at work on a look in verifying. An issue the record does not hold, an
// empty issue and a store the daemon handed no rule are read as running, so the row alone
// decides, and the row's statement is the one statement sent. Otherwise the two statements
// go in one round trip (pgx.Batch). The server runs them in order, each on a snapshot of its own,
// so the issue is read once the row's lock is granted, after the commit of an opening that held
// the row.
//
// The wait for the row ends at ctx's deadline, laid twice as the state route lays its bound
// (internal/api's projectState): the context ends the Go side's wait, and the same bound is the
// transaction's lock_timeout, which ends a lock wait inside the server. Transact ends the
// transaction on a context apart from ctx (commitContext), so a read asked at the deadline still
// ends its transaction.
func (s *Store) WorkHoldStands(ctx context.Context, tree, issue string) (reading supervise.WorkHoldReading, err error) {
	if err := s.pool.guard(ctx); err != nil {
		return supervise.WorkHoldEnded, err
	}
	var bound time.Duration
	if deadline, ok := ctx.Deadline(); ok {
		if bound = time.Until(deadline); bound <= 0 {
			return supervise.WorkHoldEnded, fmt.Errorf("read the work hold of %s: %w", tree, context.DeadlineExceeded)
		}
	}
	outOfWorkflow := s.outOfWorkflowRule()
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		reading = supervise.WorkHoldEnded
		if bound > 0 {
			if _, err := tx.Exec(ctx, "set local lock_timeout = "+strconv.FormatInt(max(bound.Milliseconds(), 1), 10)); err != nil {
				return fmt.Errorf("bound the wait for the row: %w", err)
			}
		}
		if issue == "" || outOfWorkflow == nil {
			stands, err := workHoldRowStands(tx.QueryRow(ctx, workHoldRow, tree))
			if stands {
				reading = supervise.WorkHoldStands
			}
			return err
		}
		var (
			stands  bool
			notHeld bool
			read    pgx.Batch
		)
		read.Queue(workHoldRow, tree).QueryRow(func(row pgx.Row) (err error) {
			stands, err = workHoldRowStands(row)
			return err
		})
		read.Queue(`select status, phase from issues where key = $1`, issue).QueryRow(func(row pgx.Row) error {
			var status, at string
			switch err := row.Scan(&status, &at); {
			case errors.Is(err, pgx.ErrNoRows):
				return nil
			case err != nil:
				return fmt.Errorf("read the standing of %s: %w", issue, err)
			}
			standing := pods.Standing{Phase: phase.Phase(at), Status: status}
			notHeld = !standing.InWorkflow(outOfWorkflow) || standing.Phase == phase.Verifying
			return nil
		})
		if err := tx.SendBatch(ctx, &read).Close(); err != nil {
			return err
		}
		switch {
		case notHeld:
			reading = supervise.WorkHoldIssueLeft
		case stands:
			reading = supervise.WorkHoldStands
		default:
			reading = supervise.WorkHoldEnded
		}
		return nil
	})
	if err != nil {
		return supervise.WorkHoldEnded, fmt.Errorf("read the work hold of %s: %w", tree, err)
	}
	return reading, nil
}

// workHoldRow is the read of a tree's work_holds row, taken for share (WorkHoldStands).
const workHoldRow = `select 1 from work_holds where tree = $1 for share`

// workHoldRowStands is whether row, the answer of workHoldRow, holds the tree's row.
func workHoldRowStands(row pgx.Row) (bool, error) {
	var one int
	switch err := row.Scan(&one); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// ReadOutOfWorkflowWith hands the store the workflow's rule for a status that takes an issue out
// of it (record.OutOfWorkflow), which this package cannot import: record's own tests import it.
// From this call on, the read of a claim's work hold (WorkHoldStands) says whether the claim's
// issue's work runs again: an issue that has left the workflow, or that waits in verifying, holds
// no work the hold holds. The daemon calls it where it wires the workflow's switches on the store
// (internal/daemon's run). Until it is called that read takes every issue as running, as on a
// store a test builds by hand.
func (s *Store) ReadOutOfWorkflowWith(outOfWorkflow func(status string) bool) {
	s.outOfWorkflow.Store(&outOfWorkflow)
}

// outOfWorkflowRule is the rule ReadOutOfWorkflowWith handed the store, nil while none was.
func (s *Store) outOfWorkflowRule() func(status string) bool {
	if rule := s.outOfWorkflow.Load(); rule != nil {
		return *rule
	}
	return nil
}

// ReserveWorkflowTreeCleanup records the workflow close before any resource snapshot. A retry of an
// unconfirmed reservation resumes regardless of a subsequent re-admission; a retry after the
// cleanup confirmed reserves nothing; a fresh reservation first proves the root is still lingering
// at the close's generation, so a close naming a generation the root never had, or no generation,
// reserves nothing either, and the outbox's ordinary fences finish it. So does a close of a tree
// that never had a lifecycle: a root that left admission's waiting line before a slot opened its
// tree lingers like any root, but its tree holds nothing a cleanup releases (a carried child's
// own Sandbox is the orphan sweep's once that linger ends, IssueSandboxHome).
//
// Nor does a fresh reservation start while a retro Legion runs after the close of an issue of the
// tree is open (run_retros: opened, not ended; INFRA-5602's P8). The linger's end applies at its
// deadline with such a retro open and closes every other claim of the tree, whose tree_close
// retires its claim through the outbox's ordinary fences, but the retro keeps its agent and its
// pod: a reservation would refuse every launch into the tree (CheckLaunch) and wait for that agent
// to retire (pendingTreeClaims), so the agent an idle release took, and the root architect a
// finding of it wakes, could not come back while the retro runs. The workflow writes the close of
// what that end left once the tree's last open retro has ended, and its tree_close reserves the
// cleanup then.
func (s *Store) ReserveWorkflowTreeCleanup(ctx context.Context, project, tree string, rootGeneration uint64) (treelifecycle.Lifecycle, bool, error) {
	var lifecycle treelifecycle.Lifecycle
	var reserved bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.Serialize(ctx, tx); err != nil {
			return err
		}
		var started, confirmed bool
		err := tx.QueryRow(ctx, `select cleanup_started, cleanup_confirmed_at is not null from tree_lifecycles
			where project = $1 and tree = $2 for update`, project, tree).Scan(&started, &confirmed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if started && !confirmed {
			lifecycle, err = treelifecycle.ReserveCleanup(ctx, tx, project, tree, treelifecycle.AuthorityWorkflow)
			reserved = true
			return err
		}
		if started && confirmed {
			return nil
		}
		if rootGeneration == 0 || rootGeneration > math.MaxInt64 {
			return nil
		}
		var generation int64
		var lingering, retroOpen bool
		// Issue keys are unique across projects; the issue row carries the Dispatch project key while
		// project here is the normalized runtime project, so the key alone names the root.
		if err := tx.QueryRow(ctx, `select generation, linger_until is not null,
			exists (select 1 from run_retros where tree = $1 and opened_at is not null and ended_at is null)
			from issues where key = $1 for update`, tree).Scan(&generation, &lingering, &retroOpen); err != nil {
			return fmt.Errorf("read workflow tree %s: %w", tree, err)
		}
		if uint64(generation) != rootGeneration || !lingering || retroOpen {
			return nil
		}
		lifecycle, err = treelifecycle.ReserveCleanup(ctx, tx, project, tree, treelifecycle.AuthorityWorkflow)
		reserved = err == nil
		return err
	})
	if err != nil {
		return treelifecycle.Lifecycle{}, false, err
	}
	return lifecycle, reserved, nil
}

// ReserveOperatorTreeCleanup is called only after api.closeTree authenticated the root operator
// close. It is not selected through a zero workflow generation. A close asked again after its
// cleanup confirmed reserves nothing, so the operator's retry answers as the finished close it is.
func (s *Store) ReserveOperatorTreeCleanup(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error) {
	var lifecycle treelifecycle.Lifecycle
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		reserved, err := treelifecycle.ReserveCleanup(ctx, tx, project, tree, treelifecycle.AuthorityOperator)
		if err != nil {
			return err
		}
		lifecycle = reserved
		return nil
	})
	if errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		return treelifecycle.Lifecycle{}, false, nil
	}
	if err != nil {
		return treelifecycle.Lifecycle{}, false, err
	}
	return lifecycle, true, nil
}

// pendingTreeClaims names every stored claim of the tree that has not retired, as token:state.
// Read after the tree's cleanup reservation committed, it is the tree's complete runnable
// population: no later claim can bind to the reserved epoch, and a claim that won before the
// reservation is already stored, whether or not its process launched yet. A claim whose issue has
// since moved to another tree and runs nothing is not this tree's: its next start re-points it, and
// waiting on it would hold this tree's cleanup for as long as the new tree leaves it idle. "Runs
// nothing" is Retree's own set (supervise.RunsNothingStates), retired already excluded. One that
// still runs is waited on, since it still runs in this tree's resources.
func pendingTreeClaims(ctx context.Context, tx pgx.Tx, project, tree string) ([]string, error) {
	rows, err := tx.Query(ctx, `select c.token, c.state from claims c where c.project = $1 and c.tree = $2 and c.state <> 'retired'
		and not (c.state = any($3) and exists (select 1 from issues i where i.key = c.issue and i.tree <> $2))
		order by c.token`, project, tree, runsNothingStates())
	if err != nil {
		return nil, fmt.Errorf("census claims of tree %s: %w", tree, err)
	}
	defer rows.Close()
	var pending []string
	for rows.Next() {
		var token, state string
		if err := rows.Scan(&token, &state); err != nil {
			return nil, fmt.Errorf("census claims of tree %s: %w", tree, err)
		}
		pending = append(pending, token+":"+state)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("census claims of tree %s: %w", tree, err)
	}
	return pending, nil
}

// TreeReleaser is what a runtime holds for a whole tree beyond its claims' processes: the Sandbox
// runtime's issue Sandboxes, their Secrets and the tree volume. A runtime that holds nothing of
// the kind releases nothing.
type TreeReleaser interface {
	CleanupTree(ctx context.Context, tree string) error
}

// CleanupReservedTree finishes the cleanup of tree that its caller reserved at epoch, for the
// workflow (ReserveWorkflowTreeCleanup) or the operator (ReserveOperatorTreeCleanup). One short
// transaction proves epoch is still the tree's unconfirmed reservation and reads the tree's claims:
// any claim that has not retired makes it a wait (pendingTreeClaims). Then the runtime releases the
// tree's resources and the reservation is confirmed, after which only a fresh root admission opens
// the tree's next epoch. A caller whose reservation is no longer current releases nothing. A retry
// after a failed release runs it again: releasing what is already gone succeeds.
//
// The release deletes every pod of the tree, so the transaction that confirms it also ends the
// pause's hold of each of them (endTreePausePodHoldsTx, decision 13 of dispatch://INFRA-3759): a
// hold of a deleted pod would hold nothing, and a project release would name a pod that is gone.
// The confirmation goes first, since it takes treelifecycle.Serialize, which every writer of a
// pod hold takes before the issue's lock (LockIssueForPause).
func (s *Store) CleanupReservedTree(ctx context.Context, project, tree string, epoch uint64, releaser TreeReleaser) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.CheckReservation(ctx, tx, project, tree, epoch); err != nil {
			return err
		}
		pending, err := pendingTreeClaims(ctx, tx, project, tree)
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			return wait.Errorf("cleanup of tree %s waits for its claims %s to retire", tree, strings.Join(pending, ", "))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := releaser.CleanupTree(ctx, tree); err != nil {
		return fmt.Errorf("release the resources of tree %s: %w", tree, err)
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.ConfirmCleanup(ctx, tx, project, tree, epoch); err != nil {
			return err
		}
		return endTreePausePodHoldsTx(ctx, tx, project, tree, time.Now().UTC())
	})
}

// TreeLive is whether tree has a lifecycle whose cleanup is not confirmed: open, or reserved and
// releasing. Such a tree's resources are its cleanup's to delete, and no orphan sweep's.
func (s *Store) TreeLive(ctx context.Context, project, tree string) (bool, error) {
	var live bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from tree_lifecycles
			where project = $1 and tree = $2 and cleanup_confirmed_at is null)`, project, tree).Scan(&live)
	})
	if err != nil {
		return false, fmt.Errorf("read the lifecycle of tree %s: %w", tree, err)
	}
	return live, nil
}

// IssueSandboxHome is the tree an issue's Sandbox belongs to now, or "" when it belongs to none and
// is anybody's to delete. It belongs to a tree only while the issue is in that tree or can still be
// admitted into it:
//   - a live hand-over fence (not cancelled, naming the tree the issue's record still names, which
//     every consumer of a hand-over requires): the issue's own key, the tree the hand-over makes;
//   - otherwise the tree its record names, while that tree's lifecycle is open or releasing (its
//     cleanup not confirmed), or, for a tree that has never had a lifecycle, while the issue waits
//     in admission's line (todo, handed over, its own root: record.Waiting) or lingers after its own
//     close (linger_until ahead), the point at which a root's own close would release it.
//
// So a carried child that leaves the line before admission opens its tree — set to backlog,
// icebox or done, or its label taken off — keeps its Sandbox for its own linger at most, and a
// tree whose cleanup confirmed holds none. The orphan sweep keeps a Sandbox whose home is the
// tree it is labelled with; a tree's cleanup deletes every Sandbox of its own tree, carrying
// nothing over, since an issue pod's disk goes with its pod and its next launch makes both again.
//
// The record is the project's own (lower(project) = project, the token, as readIdleView reads
// it): the issues table holds every project's records, and the Sandbox of the operator's spawn
// of another project's issue is this project's, labelled with that issue. That project's record
// of the issue is no record of this one's, so it keeps no such Sandbox past its own tree, whatever
// it says of that project's line, linger or hand-over.
func (s *Store) IssueSandboxHome(ctx context.Context, project, issue string) (string, error) {
	var home string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce((select case
			when exists (select 1 from handovers h where h.issue = i.key and not h.cancelled and h.tree = i.tree) then i.key
			when exists (select 1 from tree_lifecycles l where l.project = $1 and l.tree = i.tree) then
				case when exists (select 1 from tree_lifecycles l where l.project = $1 and l.tree = i.tree and l.cleanup_confirmed_at is null)
					then i.tree else '' end
			when (i.status = 'todo' and i.handed_over and i.key = i.tree) or i.linger_until > now() then i.tree
			else '' end
		from issues i where i.key = $2 and lower(i.project) = $1), '')`, project, issue).Scan(&home)
	})
	if err != nil {
		return "", fmt.Errorf("read the tree issue %s's Sandbox belongs to: %w", issue, err)
	}
	return home, nil
}

// PlanAgents is each agent of the plan in force for issue, by its name, with the role of its first
// step. The plan in force is the plan_steps rows of the issue's generation. Each step's agent is
// named by the one rule of a stored step (plan.StoredAgentName): a step of the key owner names no
// agent, so it is passed over. Steps are read in the order of their task and place, so an agent's
// role is the role of its first one. The record is the project's own (lower(project) = project).
// An issue with no plan rows at its generation, or no record, has none.
func (s *Store) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	what := fmt.Sprintf("read the agents of the plan of %s", issue)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (map[claim.Agent]claim.Role, error) {
		rows, err := tx.Query(ctx, `select s.role, s.agent_key, s.agent
			from plan_steps s join issues i on i.key = s.issue and i.generation = s.generation
			where i.key = $2 and lower(i.project) = $1
			order by s.task, s.position`, project, issue)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		defer rows.Close()
		agents := map[claim.Agent]claim.Role{}
		for rows.Next() {
			var role, key, stored string
			if err := rows.Scan(&role, &key, &stored); err != nil {
				return nil, fmt.Errorf("%s: %w", what, err)
			}
			name := plan.StoredAgentName(key, claim.Agent(stored))
			if _, named := agents[name]; name != "" && !named {
				agents[name] = claim.Role(role)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return agents, nil
	})
}
