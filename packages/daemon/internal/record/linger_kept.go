package record

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// LingerRetroAgents answers, by issue, the agent of each open retro of a tree that lingers (the
// retros Store.OpenRetrosOfTree reads). A linger keeps these claims at their issues: workflow's
// beginLinger spares them from the end of each member's sessions, and the grant route mints for
// them when the work of their issue has ended.
func LingerRetroAgents(open []RunRetro) map[string][]claim.Token {
	agents := map[string][]claim.Token{}
	for _, retro := range open {
		if retro.Agent != "" && !slices.Contains(agents[retro.Issue], retro.Agent) {
			agents[retro.Issue] = append(agents[retro.Issue], retro.Agent)
		}
	}
	return agents
}

// LingerCheckWorkers answers the worker of each open production check of issue that can run in it
// (ProductionCheck.CanRunIn). A linger of issue's tree keeps these claims: workflow's beginLinger
// spares them, and the grant route mints for them when the work of issue has ended. An open check
// that cannot run in issue, as one of an earlier run, keeps no worker, and neither does one whose
// worker cannot be named, as a check a release before SAMI-1 stored with no role's: only such a
// release opened a check, so its worker is no reason to stop the linger or the grant route.
func LingerCheckWorkers(ctx context.Context, store Store, tx pgx.Tx, issue Issue, held bool) ([]claim.Token, error) {
	if held && issue.Phase != phase.Done {
		return nil, nil
	}
	checks, err := store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var workers []claim.Token
	for _, check := range checks {
		if !check.CanRunIn(issue) {
			continue
		}
		worker, err := CheckWorker(ctx, store, tx, issue.Key, issue.Project, check)
		if err != nil {
			continue
		}
		if worker != "" && !slices.Contains(workers, worker) {
			workers = append(workers, worker)
		}
	}
	return workers, nil
}

// OpenRetroWorkers reads the claim of each retro task of the issue whose launch has not ended.
func OpenRetroWorkers(ctx context.Context, tx pgx.Tx, issue string) ([]claim.Token, error) {
	rows, err := tx.Query(ctx, `select distinct l.claim_token from task_agent_launches l
		join task_issue_custody team on team.issue = l.issue and team.team_run = l.team_run
		where l.issue = $1 and starts_with(l.task_key, $2) and l.ended_at is null order by l.claim_token`, issue, claim.RetroTaskPrefix)
	if err != nil {
		return nil, fmt.Errorf("read the open retros of %s: %w", issue, err)
	}
	retros, err := pgx.CollectRows(rows, pgx.RowTo[claim.Token])
	if err != nil {
		return nil, fmt.Errorf("read the open retros of %s: %w", issue, err)
	}
	return retros, nil
}

// ServesTask answers whether worker's process runs an open launch of one of issue's own tasks.
func (s *Postgres) ServesTask(ctx context.Context, tx pgx.Tx, issue string, worker claim.Token) (bool, error) {
	return servesTask(ctx, tx, issue, worker, "")
}

// ServesRetroTask answers whether worker's process runs an open launch of issue's own retro task.
func (s *Postgres) ServesRetroTask(ctx context.Context, tx pgx.Tx, issue string, worker claim.Token) (bool, error) {
	return servesTask(ctx, tx, issue, worker, claim.RetroTaskPrefix)
}

func servesTask(ctx context.Context, tx pgx.Tx, issue string, worker claim.Token, keysFrom string) (bool, error) {
	var serves bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches l
		join task_issue_custody team on team.issue = l.issue and team.team_run = l.team_run
		join claims c on c.token = l.claim_token and c.generation = l.process_generation
		where l.claim_token = $1 and l.issue = $2 and starts_with(l.task_key, $3) and l.ended_at is null)`,
		worker, issue, keysFrom).Scan(&serves); err != nil {
		return false, fmt.Errorf("read whether %s serves a task of %s whose key starts with %q: %w", worker, issue, keysFrom, err)
	}
	return serves, nil
}

func LingerHolds(root Issue) bool {
	return root.Lingers() && root.StoppedBy != "" && root.Status != DoneStatus
}

// WorkEnd is what ended the work of an issue, and empty while the work goes on.
type WorkEnd string

const (
	WorkEndLeft        WorkEnd = "left"
	WorkEndRootDone    WorkEnd = "root-done"
	WorkEndRootStopped WorkEnd = "root-stopped"
)

// WorkEnded answers what ended the work of issue, a member of the tree of root: issue left the workflow, root closed as
// done, or a stop of root reached issue. The work of a root whose tree the operator holds goes on, since the daemon
// leaves such a tree alone. WorkEnded says nothing about an agent that the linger of root keeps for a retro or for a
// production check, which goes on after the work.
func WorkEnded(ctx context.Context, store Store, tx pgx.Tx, issue Issue, root *Issue) (WorkEnd, error) {
	rooted := root != nil && issue.Key == root.Key
	var end WorkEnd
	switch {
	case !InWorkflow(issue):
		end = WorkEndLeft
	case root != nil && root.Lingers() && (root.Status == DoneStatus || root.DispatchStatus == DoneStatus):
		end = WorkEndRootDone
	case root != nil && !rooted && LingerHolds(*root):
		spared, err := store.SparedThroughLinger(ctx, tx, *root)
		if err != nil || spared[issue.Key] && issue.StoppedBy == "" {
			return "", err
		}
		end = WorkEndRootStopped
	default:
		return "", nil
	}
	if rooted {
		if held, err := OperatorHoldsTree(ctx, store, tx, issue); err != nil || held {
			return "", err
		}
	}
	return end, nil
}

func SpareThroughLinger(ctx context.Context, tx pgx.Tx, root Issue, keys []string) error {
	for _, key := range keys {
		if _, err := tx.Exec(ctx, `insert into linger_spared (issue, root, generation) values ($1, $2, $3) on conflict do nothing`,
			key, root.Key, int64(root.Generation)); err != nil {
			return fmt.Errorf("keep %s running through the linger of %s at generation %d: %w", key, root.Key, root.Generation, err)
		}
	}
	return nil
}

func (s *Postgres) SparedThroughLinger(ctx context.Context, tx pgx.Tx, root Issue) (map[string]bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select issue from linger_spared where root = $1 and generation = $2`, root.Key, int64(root.Generation))
	if err != nil {
		return nil, fmt.Errorf("read the members the linger of %s at generation %d leaves running: %w", root.Key, root.Generation, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the members the linger of %s at generation %d leaves running: %w", root.Key, root.Generation, err)
	}
	spared := make(map[string]bool, len(keys))
	for _, key := range keys {
		spared[key] = true
	}
	return spared, nil
}
