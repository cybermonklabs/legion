package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// ErrTakenOverEnvironment lets a tree close retire its own claims while transferred work
// still needs the tree's environment.
var ErrTakenOverEnvironment = wait.Errorf("taken-over work has not left the environment")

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
	err := TransactScoped(ctx, s.pool, "open tree lifecycle", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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
// A tree whose cleanup has started reopens under the project barrier held exclusive, as every
// other writer of a lifecycle runs (treelock.RequireTrees), so it orders against the cleanup's
// reservation and confirmation and against a re-admission's open: the lifecycle is read again
// under the barrier, and treelifecycle.Open decides it, as it decides a re-admission's. The read
// before, in a transaction of its own, answers the common start, whose tree is still open, without
// taking the barrier every fact takes.
func (s *Store) ReopenTreeForRetro(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error) {
	var current treelifecycle.Lifecycle
	var found bool
	err := Transact(pg.InClass(ctx, pg.ClassFacts), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, found, err = treelifecycle.Read(ctx, tx, project, tree)
		return err
	})
	if err != nil || !found {
		return treelifecycle.Lifecycle{}, false, err
	}
	if !current.CleanupStarted {
		if current.Authority != treelifecycle.AuthorityWorkflow {
			return treelifecycle.Lifecycle{}, false, fmt.Errorf("reopen tree lifecycle %s for a retro after a close: %w", tree, treelifecycle.ErrAuthorityHeld)
		}
		return current, false, nil
	}
	var lifecycle treelifecycle.Lifecycle
	var reopened bool
	err = TransactScoped(ctx, s.pool, "reopen tree lifecycle for a retro", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		lifecycle, reopened = treelifecycle.Lifecycle{}, false
		current, found, err := treelifecycle.Read(ctx, tx, project, tree)
		if err != nil || !found {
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
// transaction under the project barrier held exclusive. A retry reads its issue's current tree
// under the project barrier. An operator-held lifetime only keeps claims bound to its epoch. The caller receives the epoch it must carry through every later launch;
// runtime work happens after this transaction commits. The project controller's claim
// (`controller: daemon`) belongs to no tree, so it binds no lifecycle and takes no barrier: it is
// written at epoch zero.
func (s *Store) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	var err error
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			c.TreeEpoch = 0
			return s.putClaim(ctx, tx, c)
		})
	} else {
		err = TransactScoped(ctx, s.pool, "admit claim", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if supervise.FailedOrRetired(c.State) {
				var tree string
				err := tx.QueryRow(ctx, `select tree from issues where key = $1 and lower(project) = $2`, c.Issue, c.Project).Scan(&tree)
				switch {
				case err == nil && tree != c.Tree:
					previous, _, err := treelifecycle.Read(ctx, tx, c.Project, c.Tree)
					if err != nil {
						return err
					}
					if previous.Epoch != c.TreeEpoch || !previous.HeldByOperator() {
						c.Tree = tree
					}
				case err != nil && !errors.Is(err, pgx.ErrNoRows):
					return fmt.Errorf("read the current tree of %s: %w", c.Issue, err)
				}
			}
			epoch, err := treelifecycle.BindWork(ctx, tx, c.Project, c.Tree, c.Issue)
			if err != nil {
				return err
			}
			c.TreeEpoch = epoch
			return s.putClaim(ctx, tx, c)
		})
	}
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
	return TransactScoped(ctx, s.pool, "check launch", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.CheckWork(ctx, tx, c.Project, c.Tree, c.Issue, c.TreeEpoch); err != nil {
			return fmt.Errorf("launch claim %s: %w", c.Token, err)
		}
		return nil
	})
}

const memberHasOpenRetro = `exists (select 1 from run_retros r
	where r.issue = member.key and r.opened_at is not null and r.ended_at is null)`

// TakeoverRetroEnvironments returns the current physical trees of the selected members
// whose open retro still needs an environment, even before a worker starts.
func TakeoverRetroEnvironments(ctx context.Context, tx pgx.Tx, issues []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct member.tree from issues member
		where member.key = any($1) and `+memberHasOpenRetro, issues)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// movedMemberUsesEnvironment reads outstanding work of member (an issues row) in
// runtime project $2. A check or a retro can need its workspace before it has a claim.
const movedMemberUsesEnvironment = `(
	exists (select 1 from claims c where c.project = $2 and c.tree = member.tree and c.issue = member.key and not c.retired)
	or exists (select 1 from step_starts s where s.issue = member.key and s.run = 'open')
	or exists (select 1 from production_checks c where c.issue = member.key and c.closed_at is null)
	or exists (select 1 from pull_requests p where p.issue = member.key and p.stacked_check_base <> '')
	or ` + memberHasOpenRetro + `
)`

// TakenOverIssueUsesEnvironment is the work fence shared by tree cleanup and removal
// of a transferred issue's host workspace. The caller reads the issue in the same snapshot.
func TakenOverIssueUsesEnvironment(ctx context.Context, tx pgx.Tx, project, issue string) (bool, error) {
	var used bool
	err := tx.QueryRow(ctx, `select `+movedMemberUsesEnvironment+` from issues member where member.key = $1`, issue, project).Scan(&used)
	return used, err
}

// TakeoverMembersUseEnvironment is the same work fence for a set of members in one runtime project.
func TakeoverMembersUseEnvironment(ctx context.Context, tx pgx.Tx, project string, issues []string) (bool, error) {
	var used bool
	err := tx.QueryRow(ctx, `select exists (select 1 from issues member where member.key = any($1) and `+movedMemberUsesEnvironment+`)`,
		issues, project).Scan(&used)
	return used, err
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
//
// A transferred member's physical environment belongs to work governed by another root.
// Keep its old tree's close rows queued until the member joins or the receiving root's linger
// has expired and no old work remains. Neither reservation depends on the other: two trees
// can each still hold a member governed by the other tree.
func (s *Store) ReserveWorkflowTreeCleanup(ctx context.Context, project, tree string, rootGeneration uint64) (treelifecycle.Lifecycle, bool, error) {
	var lifecycle treelifecycle.Lifecycle
	var reserved bool
	err := TransactScoped(ctx, s.pool, "reserve workflow tree cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		lifecycle, reserved = treelifecycle.Lifecycle{}, false
		if pending, err := treelifecycle.TakingIn(ctx, tx, []string{tree}); err != nil {
			return err
		} else if pending != "" {
			return fmt.Errorf("cleanup of %s waits for its take-in by %s: %w", tree, pending, treelifecycle.ErrTakingIn)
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
		var lingering, retroOpen, takenOverWork bool
		// Issue keys are unique across projects; the issue row carries the Dispatch project key while
		// project here is the normalized runtime project, so the key alone names the root.
		if err := tx.QueryRow(ctx, `select generation, linger_until is not null,
			exists (select 1 from run_retros r where r.tree = $1 and r.opened_at is not null and r.ended_at is null
				and not exists (select 1 from issue_managers m join issues i on i.key = m.issue
					where m.issue = r.issue and i.tree = $1 and m.managed_away and m.tree <> $1)),
			exists (select 1 from issues member join issue_managers manager on manager.issue = member.key
				left join issues receiving on receiving.key = manager.tree
				where member.tree = $1 and manager.managed_away and manager.tree <> member.tree
				and (receiving.linger_until is null or now() < receiving.linger_until or `+movedMemberUsesEnvironment+`
					or exists (select 1 from claims c where c.project = $2 and c.issue = member.key
						and manager.ending_session <> '' and c.session = manager.ending_session)))
			from issues where key = $1 for update`, tree, project).Scan(&generation, &lingering, &retroOpen, &takenOverWork); err != nil {
			return fmt.Errorf("read workflow tree %s: %w", tree, err)
		}
		if uint64(generation) != rootGeneration || !lingering || retroOpen {
			return nil
		}
		if takenOverWork {
			return fmt.Errorf("cleanup of tree %s waits for taken-over work to leave its environment: %w", tree, ErrTakenOverEnvironment)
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
	err := TransactScoped(ctx, s.pool, "reserve operator tree cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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
	rows, err := tx.Query(ctx, `select c.token, c.state from claims c where c.project = $1 and c.tree = $2 and not c.retired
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

// releasingTree is a tree whose reserved cleanup a caller runs now (Store.releasing).
type releasingTree struct{ project, tree string }

// CleanupReservedTree finishes the cleanup of tree that its caller reserved at epoch, for the
// workflow (ReserveWorkflowTreeCleanup) or the operator (ReserveOperatorTreeCleanup). One short
// transaction proves epoch is still the tree's unconfirmed reservation and reads the tree's claims:
// any claim that has not retired makes it a wait (pendingTreeClaims). Then the runtime releases the
// tree's resources and the reservation is confirmed, after which only a fresh root admission opens
// the tree's next epoch. A caller whose reservation is no longer current releases nothing. A retry
// after a failed release runs it again: releasing what is already gone succeeds.
//
// One caller runs a tree's cleanup at a time. Every close row of a workflow tree drives its one
// reservation (the outbox's reservedTreeClose), and the rows come due together when the tree's
// linger ends, so a cleanup of a tree another caller is running is a wait and releases nothing.
// One whose reservation another caller has confirmed meanwhile releases nothing and answers
// treelifecycle.ErrLifecycleClosed, so the tree is released once.
//
// The release deletes every pod of the tree, so the transaction that confirms it also ends the
// pause's hold of each of them (endTreePausePodHoldsTx, decision 13 of dispatch://INFRA-3759): a
// hold of a deleted pod would hold nothing, and a project release would name a pod that is gone.
// The confirmation goes first, since it takes the project barrier, which every writer of a pod hold
// takes before the issue's lock (LockIssueForPause).
func (s *Store) CleanupReservedTree(ctx context.Context, project, tree string, epoch uint64, releaser TreeReleaser) error {
	running := releasingTree{project: project, tree: tree}
	if _, taken := s.releasing.LoadOrStore(running, struct{}{}); taken {
		return wait.Errorf("cleanup of tree %s waits for another caller's cleanup of it to end", tree)
	}
	defer s.releasing.Delete(running)
	err := TransactScoped(ctx, s.pool, "check tree cleanup reservation", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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
	return TransactScoped(ctx, s.pool, "confirm tree cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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

// PlanAgents is each usable named slot of the plan in force, with the own role used by its
// starts and App (pods.AgentRoleSQL). An existing claim keeps its recorded role after plan edits;
// before a claim exists, the first current planned step supplies the role. A retained name
// reserved for another configured role gets no named slot: its steps use canonical role slots.
// A plan-defined role's cross-role or unnamed step also needs its canonical slot, because the
// runtime's configured roles do not provide one. Owner steps, absent plans and other projects
// contribute none. Resolve each distinct named agent once before checking reserved identities.
func (s *Store) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	what := fmt.Sprintf("read the agents of the plan of %s", issue)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (map[claim.Agent]claim.Role, error) {
		rows, err := tx.Query(ctx, (`with role_steps as materialized (
			select s.issue, s.generation, s.role, s.agent, s.agent_key from plan_steps s
			join issues i on i.key = s.issue and i.generation = s.generation
			where i.key = $2 and lower(i.project) = $1), `+
			pods.AgentRolesCTE("role_steps"))+
			(` select role, agent from agent_roles
			union
			select s.role, s.role from role_steps s
			join plan_roles r on r.issue = s.issue and r.generation = s.generation and r.role = s.role `+
				pods.AgentRoleJoinSQL("s")+
				` where s.agent_key <> 'owner' and (s.agent = '' or `+pods.OfAnotherRoleSQL("s")+`)`),
			project, issue)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		defer rows.Close()
		agents := map[claim.Agent]claim.Role{}
		for rows.Next() {
			var role, stored string
			if err := rows.Scan(&role, &stored); err != nil {
				return nil, fmt.Errorf("%s: %w", what, err)
			}
			name := claim.Agent(stored)
			// Reserved names use their step's canonical slot instead (record.PlaceAgents).
			if pods.ClaimNameReserved(ctx, name, claim.Role(role)) {
				continue
			}
			agents[name] = claim.Role(role)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return agents, nil
	})
}
