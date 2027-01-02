package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (s *Store) OpenTreeLifecycle(ctx context.Context, project, tree string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error) {
	return s.openTreeLifecycle(ctx, project, tree, authority, runNothing)
}

func (s *Store) OpenOperatorTreeLifecycle(ctx context.Context, project, tree string,
	created func(ctx context.Context, tx pgx.Tx) error) (treelifecycle.Lifecycle, error) {
	return s.openTreeLifecycle(ctx, project, tree, treelifecycle.AuthorityOperator, created)
}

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

func runNothing(context.Context, pgx.Tx) error { return nil }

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

func (s *Store) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	var err error
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			c.OperatorTree = false
			var err error
			c.Over, err = s.putClaim(ctx, tx, c)
			return err
		})
	} else {
		checkMovedTree := supervise.IsGone(c.State) || (c.State == supervise.StateQueued && c.Launched())
		bind := func(ctx context.Context, tx pgx.Tx) error {
			if checkMovedTree {
				var tree string
				err := tx.QueryRow(ctx, `select tree from issues where key = $1 and lower(project) = $2`, c.Issue, c.Project).Scan(&tree)
				switch {
				case err == nil && tree != c.Tree:
					previous, _, err := treelifecycle.Read(ctx, tx, c.Project, c.Tree)
					if err != nil {
						return err
					}
					left, err := claimLeftItsTree(ctx, tx, c.Token)
					if err != nil {
						return err
					}
					if left || !c.OperatorTree || !previous.HeldByOperator() {
						c.Tree = tree
					}
				case err != nil && !errors.Is(err, pgx.ErrNoRows):
					return fmt.Errorf("read the current tree of %s: %w", c.Issue, err)
				}
			}
			lifecycle, err := treelifecycle.BindWork(ctx, tx, c.Project, c.Tree)
			if err != nil {
				return err
			}
			c.OperatorTree = lifecycle.Authority == treelifecycle.AuthorityOperator
			if c.Over, err = s.putClaim(ctx, tx, c); err != nil {
				return err
			}
			// No decision of this release reads tree_epoch; a daemon of the release before reads it after a rollback.
			if _, err := tx.Exec(ctx, `update claims set tree_epoch = $2, tree_left = false where token = $1`, string(c.Token), int64(lifecycle.Epoch)); err != nil {
				return fmt.Errorf("record the epoch claim %s joined for the release before: %w", c.Token, err)
			}
			return nil
		}
		if c.Role == claim.RoleArchitect && claim.IsTreeRoot(c.Issue, c.Tree) && !checkMovedTree {
			err = Transact(ctx, s.pool, bind)
		} else {
			err = TransactScoped(ctx, s.pool, "admit claim", treelock.Exclusive(), bind)
		}
	}
	if err != nil {
		return supervise.Claim{}, fmt.Errorf("admit claim %s: %w", c.Token, err)
	}
	return c, nil
}

func claimLeftItsTree(ctx context.Context, tx pgx.Tx, token claim.Token) (bool, error) {
	var left bool
	err := tx.QueryRow(ctx, `select coalesce(tree_left, false) from claims where token = $1`, string(token)).Scan(&left)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("read whether claim %s left its tree: %w", token, err)
	}
	return left, nil
}

func (s *Store) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		return nil
	}
	check := func(ctx context.Context, tx pgx.Tx) error {
		left, err := claimLeftItsTree(ctx, tx, c.Token)
		if err != nil {
			return err
		}
		if left {
			return fmt.Errorf("launch claim %s: tree %s was opened again since the claim joined it: %w", c.Token, c.Tree, treelifecycle.ErrLifecycleClosed)
		}
		if err := treelifecycle.CheckWork(ctx, tx, c.Project, c.Tree, c.OperatorTree); err != nil {
			return fmt.Errorf("launch claim %s: %w", c.Token, err)
		}
		stop, err := ClaimStartStop(ctx, tx, c.Token, c.LastStart())
		if err != nil {
			return err
		}
		if stop != 0 {
			return fmt.Errorf("launch claim %s: start row %d at or before stop row %d: %w",
				c.Token, c.LastStart(), stop, supervise.ErrStartStopped)
		}
		return nil
	}
	if c.Role == claim.RoleArchitect && claim.IsTreeRoot(c.Issue, c.Tree) {
		return Transact(ctx, s.pool, check)
	}
	return TransactScoped(ctx, s.pool, "check launch", treelock.Exclusive(), check)
}

func (s *Store) ReserveWorkflowTreeCleanup(ctx context.Context, project, tree string, rootGeneration uint64) (treelifecycle.Lifecycle, bool, error) {
	var lifecycle treelifecycle.Lifecycle
	var reserved bool
	err := TransactScoped(ctx, s.pool, "reserve workflow tree cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		lifecycle, reserved = treelifecycle.Lifecycle{}, false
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
		if err := tx.QueryRow(ctx, `select generation, linger_until is not null,
			exists (select 1 from retro_lifecycles where tree = $1 and opened_at is not null and ended_at is null)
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

func pendingTreeClaims(ctx context.Context, tx pgx.Tx, project, tree string) ([]string, error) {
	rows, err := tx.Query(ctx, `select c.token, c.state from claims c where c.project = $1 and c.tree = $2
		and not c.over and not c.state = any($3)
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

type TreeReleaser interface {
	CleanupTree(ctx context.Context, tree string) error
}

type releasingTree struct{ project, tree string }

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
			return wait.Errorf("cleanup of tree %s waits for its claims %s to stop running", tree, strings.Join(pending, ", "))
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
		return treelifecycle.ConfirmCleanup(ctx, tx, project, tree, epoch)
	})
}

const treeLive = `select exists (select 1 from tree_lifecycles
	where project = $1 and tree = $2 and cleanup_confirmed_at is null)`

func (s *Store) TreeLive(ctx context.Context, project, tree string) (bool, error) {
	var live bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, treeLive, project, tree).Scan(&live)
	})
	if err != nil {
		return false, fmt.Errorf("read the lifecycle of tree %s: %w", tree, err)
	}
	return live, nil
}

// PutTaskClaimsIntoTheirIssuesTree moves the claims that an earlier release stored under a child's own key as
// their tree when a task started them. The move leaves a turn in progress as it is. A
// claim of a tree that is still live under that key stays there, since that tree's own stops end it.
//
// This move, the issue's own key in GrantClaim and the correction of a Sandbox's label in ensureSandbox and
// sweep are for claims and Sandboxes of such a release. They can go once every daemon has started on a
// release that holds them.
func (s *Store) PutTaskClaimsIntoTheirIssuesTree(ctx context.Context, project string) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	err := TransactScoped(ctx, s.pool, "put task claims into their issue's tree", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, taskClaimsJoinTheirIssuesTree, project)
		return err
	})
	if err != nil {
		return fmt.Errorf("put %s's task claims into their issue's tree: %w", project, err)
	}
	return nil
}

const taskClaimsJoinTheirIssuesTree = `update claims c set tree = i.tree, tree_epoch = 0, tree_left = false, operator_tree = false
	from issues i
	where c.project = lower($1) and i.key = c.issue and c.tree = c.issue and i.tree <> c.issue
		and exists (select 1 from task_agent_launches l where l.claim_token = c.token)
		and not exists (select 1 from tree_lifecycles t
			where t.project = c.project and t.tree = c.tree and t.cleanup_confirmed_at is null)`

// IssueTree reads the key of the root whose tree holds the issue, which is the issue's own key for a root.
func (s *Store) IssueTree(ctx context.Context, issue string) (string, error) {
	tree, err := ReadOnly(ctx, s.pool, "read the issue's tree", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var tree string
		err := tx.QueryRow(ctx, `select tree from issues where key = $1`, issue).Scan(&tree)
		return tree, err
	})
	if err != nil {
		return "", fmt.Errorf("read the tree of %s: %w", issue, err)
	}
	return tree, nil
}

// TreeCleanupBegun reports whether the cleanup of the tree that holds the issue is reserved or confirmed.
func (s *Store) TreeCleanupBegun(ctx context.Context, project, issue string) (bool, error) {
	begun, err := ReadOnly(ctx, s.pool, "read the cleanup of the issue's tree", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var begun bool
		err := tx.QueryRow(ctx, `select exists (select 1 from issues i join tree_lifecycles l on l.tree = i.tree
			where i.key = $2 and lower(i.project) = $1 and l.project = $1 and l.cleanup_started)`, project, issue).Scan(&begun)
		return begun, err
	})
	if err != nil {
		return false, fmt.Errorf("read whether the tree of %s is cleaned up: %w", issue, err)
	}
	return begun, nil
}

// TaskStartPlace is where a start of a task of an issue stands: the tree that holds the issue, whether the cleanup of
// that tree has begun, and the number of the start in the order of the outbox's rows.
type TaskStartPlace struct {
	Tree         string
	CleanupBegun bool
	Row          int64
}

// PlaceTaskStart reads the place of a task start in one transaction that holds the tree of the issue and then the lock
// of admission. Each write of an outbox row that can end a worker holds one of the two when it gets its number
// (record.Postgres.EnqueueID), so a row with a later number was written after this read, and one with an earlier number
// before it. A start that does not get both locks within wait goes on with no number (Row 0): a start must not stand
// behind a pass of the whole project, and an end written before it then ends its worker, so no end is lost.
func (s *Store) PlaceTaskStart(ctx context.Context, project, issue string, wait time.Duration) (TaskStartPlace, error) {
	const where = `i.tree, exists (select 1 from tree_lifecycles l where l.tree = i.tree and l.project = $1 and l.cleanup_started)`
	const of = ` from issues i where i.key = $2 and lower(i.project) = $1`
	var place TaskStartPlace
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	err := TransactScoped(waiting, s.pool, "place a task start", treelock.IssueAndAdmission(issue), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select `+where+`, nextval(pg_get_serial_sequence('outbox', 'id')::regclass)`+of, project, issue).
			Scan(&place.Tree, &place.CleanupBegun, &place.Row)
	})
	if err != nil && waiting.Err() != nil && ctx.Err() == nil {
		place = TaskStartPlace{}
		err = s.pool.QueryRow(ctx, `select `+where+of, project, issue).Scan(&place.Tree, &place.CleanupBegun)
	}
	if err != nil {
		return TaskStartPlace{}, fmt.Errorf("read where a task start of %s stands: %w", issue, err)
	}
	return place, nil
}

// rootWaitsForSlot holds for issues row r when r is a root that waits for its slot: a person moved it to todo, and
// its tree opens again when it is admitted. A root in that wait keeps its tree's Sandboxes, also after the last
// cleanup of its tree is confirmed; a root that leaves the wait (backlog, a close) does not.
const rootWaitsForSlot = `r.status = 'todo' and r.handed_over and r.key = r.tree`

const issueSandboxHome = `select coalesce((select case
		when exists (select 1 from handovers h where h.issue = i.key and not h.cancelled and h.tree = i.tree) then i.key
		when exists (select 1 from issues r where r.key = i.tree and lower(r.project) = $1 and ` + rootWaitsForSlot + `) then i.tree
		when exists (select 1 from tree_lifecycles l where l.project = $1 and l.tree = i.tree) then
			case when exists (select 1 from tree_lifecycles l where l.project = $1 and l.tree = i.tree and l.cleanup_confirmed_at is null)
				then i.tree else '' end
		when i.linger_until > now() then i.tree
		else '' end
	from issues i where i.key = $2 and lower(i.project) = $1), '')`

const treeWaits = `select exists (select 1 from issues r where r.key = $2 and lower(r.project) = $1 and ` + rootWaitsForSlot + `)`

func (s *Store) IssueSandboxHome(ctx context.Context, project, issue string) (string, error) {
	var home string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, issueSandboxHome, project, issue).Scan(&home)
	})
	if err != nil {
		return "", fmt.Errorf("read the tree issue %s's Sandbox belongs to: %w", issue, err)
	}
	return home, nil
}

// ReadIssueHome answers what IssueSandboxHome, TreeLive of that home and of the issue's own key, whether that home's
// root waits for its slot, and IssueRunsElsewhere outside that home answer, read in one snapshot: a move of the issue
// and the end of a tree that commit between two of those reads cannot both show in one answer.
func (s *Store) ReadIssueHome(ctx context.Context, project, issue string) (runtime.IssueHome, error) {
	var home runtime.IssueHome
	err := TransactWith(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, issueSandboxHome, project, issue).Scan(&home.Tree); err != nil {
			return err
		}
		if after := s.afterIssueHomeRead.Load(); after != nil {
			(*after)()
		}
		if err := tx.QueryRow(ctx, treeLive, project, home.Tree).Scan(&home.TreeLive); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, treeWaits, project, home.Tree).Scan(&home.TreeWaits); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, treeLive, project, issue).Scan(&home.OwnTreeLive); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, issueRunsElsewhere, project, issue, home.Tree).Scan(&home.RunsElsewhere)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return runtime.IssueHome{}, fmt.Errorf("read the tree issue %s's Sandbox belongs to, and who runs outside it: %w", issue, err)
	}
	return home, nil
}

func (s *Store) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	what := fmt.Sprintf("read the agents of the plan of %s", issue)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (map[claim.Agent]claim.Role, error) {
		rows, err := tx.Query(ctx, (`with role_steps as materialized (
			select s.issue, s.generation, s.role, s.agent, s.agent_key from retained_roles s
			join issues i on i.key = s.issue and i.generation = s.generation
			where i.key = $2 and lower(i.project) = $1), `+
			pods.AgentRolesCTE("role_steps"))+
			(` select role, agent from agent_roles
			union
			select s.role, s.role from role_steps s
			join plan_roles r on r.issue = s.issue and r.generation = s.generation and r.role = s.role `+
				pods.AgentRoleJoinSQL("s")+
				` where s.agent_key <> 'owner' and (s.agent = '' or `+pods.OfAnotherRoleSQL("s")+`)
			union
			select c.role, substr(c.token, length('legion-' || c.project || '-' || lower(c.issue) || '-') + 1)
			from claims c where c.project = $1 and c.issue = $2 and not c.over
			and exists (select 1 from task_agent_launches l where l.claim_token = c.token and l.ended_at is null)`),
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
			if pods.ClaimNameReserved(name, claim.Role(role)) {
				continue
			}
			agents[name] = claim.Role(role)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if planned, ok := s.plannedAgents.Load(issue); ok {
			for name, role := range planned.(map[claim.Agent]claim.Role) {
				if _, held := agents[name]; !held && !pods.ClaimNameReserved(name, role) {
					agents[name] = role
				}
			}
		}
		return agents, nil
	})
}

// ExpectPlanAgents records the slots that the issue's own team runs the open tasks of its selected plan in, as
// the issue's Dispatch snapshot names them. PlanAgents adds them, so the issue's next pod carries the slot of
// every planned task, and a task of the plan does not need a pod replacement of its own when it starts. They are
// kept in memory only: each read of the issue's snapshot records them again, also after a restart.
func (s *Store) ExpectPlanAgents(issue string, agents map[claim.Agent]claim.Role) {
	if len(agents) == 0 {
		s.plannedAgents.Delete(issue)
		return
	}
	s.plannedAgents.Store(issue, maps.Clone(agents))
}

// PlannedRole is a role that a plan defines, for the agents of one issue.
type PlannedRole struct {
	Issue               string
	Role                claim.Role
	Type, Model, Prompt string
	TypeOnly            bool
}

// ExpectPlanRoles records the roles that the plan of an issue defines, as the issue's Dispatch snapshot names them,
// in place of the ones that an earlier snapshot of it named. Like the slots of ExpectPlanAgents, they are kept in
// memory only.
func (s *Store) ExpectPlanRoles(source string, roles []PlannedRole) {
	if len(roles) == 0 {
		s.plannedRoles.Delete(source)
		return
	}
	s.plannedRoles.Store(source, slices.Clone(roles))
}

// PlannedRoleOf is the role of an agent of the issue that the issue's own plan defines, or else the plan of another
// issue whose task the agent does. The type of a role decides its permissions, so it finds none where two of these
// definitions have different types. A definition that is TypeOnly is the type of an agent that runs and has its role
// from elsewhere: it is never the answer, and it counts as a type, also when that type is empty because nobody
// recorded it.
func (s *Store) PlannedRoleOf(issue string, role claim.Role) (PlannedRole, bool) {
	var chosen PlannedRole
	var from string
	types := map[string]bool{}
	s.plannedRoles.Range(func(key, roles any) bool {
		source := key.(string)
		for _, planned := range roles.([]PlannedRole) {
			if planned.Issue != issue || planned.Role != role {
				continue
			}
			types[planned.Type] = true
			if !planned.TypeOnly && (from == "" || from != issue && (source == issue || source < from)) {
				chosen, from = planned, source
			}
		}
		return true
	})
	return chosen, from != "" && len(types) == 1
}

// OpenRetroClaims reads the claim of each retro of the issue whose launch is reserved and has not ended. After the
// issue's close such a claim is over like every other one, and its retro still starts.
func (s *Store) OpenRetroClaims(ctx context.Context, issue string) ([]claim.Token, error) {
	what := fmt.Sprintf("read the open retros of %s", issue)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
		rows, err := tx.Query(ctx, `select distinct l.claim_token from task_agent_launches l
			join task_issue_custody team on team.issue = l.issue and team.team_run = l.team_run
			where l.issue = $1 and starts_with(l.task_key, $2) and l.ended_at is null order by l.claim_token`, issue, claim.RetroTaskPrefix)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		retros, err := pgx.CollectRows(rows, pgx.RowTo[claim.Token])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return retros, nil
	})
}

func (s *Store) RunningTaskBranches(ctx context.Context, project, issue string) ([]string, error) {
	what := fmt.Sprintf("read the branches of the running tasks of %s", issue)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select distinct t.branch from plan_tasks t
			join issues i on i.key = t.issue and i.generation = t.generation
			where lower(i.project) = $1 and i.key = $2 and t.state = 'running' and t.branch not in ('', $3)
			order by t.branch`, project, issue, claim.IssueBranch(issue))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		branches, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return branches, nil
	})
}
