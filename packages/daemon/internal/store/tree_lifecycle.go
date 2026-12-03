package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// OpenTreeLifecycle opens a tree in a transaction of its own: the operator's spawn of a root opens
// its tree through it, under the operator's authority (internal/api's spawn), and a test and a
// seed open a tree through it too. Workflow admission opens a tree inside its fact transaction
// instead, through record.Store.OpenTreeLifecycle.
func (s *Store) OpenTreeLifecycle(ctx context.Context, project, tree string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error) {
	return s.openLifecycle(ctx, treelifecycle.Trees, project, tree, authority)
}

// openLifecycle is the open every entry point of either unit shares: one transaction holding the
// open of key's lifecycle and nothing else.
func (s *Store) openLifecycle(ctx context.Context, unit treelifecycle.Unit, project, key string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error) {
	var lifecycle treelifecycle.Lifecycle
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		lifecycle, err = unit.Open(ctx, tx, project, key, authority)
		return err
	})
	if err != nil {
		return treelifecycle.Lifecycle{}, err
	}
	return lifecycle, nil
}

// AdmitClaim binds a new or reactivated claim to its issue's open lifecycle and writes both in one
// short globally serialized transaction. The caller receives the epoch it must carry through every
// later launch (supervise.Claim.IssueEpoch); runtime work happens after this transaction commits.
// The project controller's claim (`controller: daemon`) belongs to no issue, so it binds no
// lifecycle: it is written at epoch zero.
//
// It writes the two facts the release before reads of the claim, which no decision of this one
// reads (R22 of dispatch://INFRA-3320): the claim's tree is the tree its issue's record stores
// (issues.tree, written when the daemon first recorded the issue), and an operator's claim on an
// issue this project records nothing of keeps the tree the operator named; and its tree epoch is
// the epoch that tree's lifecycle stands at, 0 where the tree has none, whatever state its row is
// in, since only the issue's lifecycle admits or refuses the claim. The record is the project's
// own (lower(project) = project, the token), as ReserveIssueCleanup and the issue's suspend read
// it: another project's record of the same key is no record of this one's.
func (s *Store) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if claim.IsController(c.Role, c.Issue, c.Tree) {
			c.TreeEpoch, c.IssueEpoch = 0, 0
			return s.putClaim(ctx, tx, c)
		}
		epoch, err := treelifecycle.Issues.BindWork(ctx, tx, c.Project, c.Issue)
		if err != nil {
			return err
		}
		c.IssueEpoch = epoch
		var stored string
		switch err := tx.QueryRow(ctx, `select tree from issues where key = $1 and lower(project) = $2`, c.Issue, c.Project).Scan(&stored); {
		case err == nil:
			c.Tree = stored
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("read the tree %s's record stores: %w", c.Issue, err)
		}
		tree, found, err := treelifecycle.Trees.Read(ctx, tx, c.Project, c.Tree)
		if err != nil {
			return err
		}
		c.TreeEpoch = 0
		if found {
			c.TreeEpoch = tree.Epoch
		}
		return s.putClaim(ctx, tx, c)
	})
	if err != nil {
		return supervise.Claim{}, fmt.Errorf("admit claim %s: %w", c.Token, err)
	}
	return c, nil
}

// CheckLaunch rejects a delayed claim before it can persist StateLaunching or call a runtime after
// its issue's lifecycle reserved cleanup, or opened another epoch than the one the claim bound.
// The machine returns this named error directly, so outbox retry preserves its claim and launch
// budget. The project controller's claim, on no issue, has no cleanup to meet.
func (s *Store) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		return nil
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.Issues.CheckWork(ctx, tx, c.Project, c.Issue, c.IssueEpoch); err != nil {
			return fmt.Errorf("launch claim %s: %w", c.Token, err)
		}
		return nil
	})
}

// PlanAgents reads the agents of the project's issue at its current generation. Each named
// agent takes the role of its first step in task and position order; the owner's step has no name.
func (s *Store) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	what := fmt.Sprintf("read the agents of the plan of %s", issue)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (map[claim.Agent]claim.Role, error) {
		rows, err := tx.Query(ctx, `select s.role, s.agent_key, s.agent
			from plan_steps s join issues i on i.key = s.issue and i.generation = s.generation
			where i.key = $2 and lower(i.project) = $1
			order by s.task, s.position`, project, issue)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		agents := map[claim.Agent]claim.Role{}
		for rows.Next() {
			var role, key, stored string
			if err := rows.Scan(&role, &key, &stored); err != nil {
				return nil, err
			}
			name := plan.StoredAgentName(key, claim.Agent(stored))
			if _, named := agents[name]; name != "" && !named {
				agents[name] = claim.Role(role)
			}
		}
		return agents, rows.Err()
	})
}
