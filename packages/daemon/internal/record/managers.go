package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type Manager struct {
	Tree      string
	Operation string
}

func ManagingTree(issue Issue, managers map[string]Manager) string {
	if manager, ok := managers[issue.Key]; ok {
		return manager.Tree
	}
	return issue.Tree
}

func (s *Postgres) IssueManagers(ctx context.Context, tx pgx.Tx, keys []string) (map[string]Manager, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select issue, tree, operation::text from issue_managers where issue = any($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("read issue managers: %w", err)
	}
	defer rows.Close()
	var managers map[string]Manager
	for rows.Next() {
		var key string
		var m Manager
		if err := rows.Scan(&key, &m.Tree, &m.Operation); err != nil {
			return nil, fmt.Errorf("read issue manager: %w", err)
		}
		if managers == nil {
			managers = make(map[string]Manager)
		}
		managers[key] = m
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read issue managers: %w", err)
	}
	return managers, nil
}

func (s *Postgres) PutIssueManager(ctx context.Context, tx pgx.Tx, issue string, m Manager) error {
	_, err := tx.Exec(ctx, `insert into issue_managers (issue, tree, operation) values ($1, $2, $3)
		on conflict (issue) do update set tree = excluded.tree, operation = excluded.operation`, issue, m.Tree, m.Operation)
	if err != nil {
		return fmt.Errorf("record issue manager for %s: %w", issue, err)
	}
	return nil
}

var managedIssuesSQL = "select " + issueColumns + ` from issues
	where tree <> $1 and key in (select issue from issue_managers where tree = $1) order by key`

func (s *Postgres) ManagedIssues(ctx context.Context, tx pgx.Tx, tree string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(managedIssuesSQL), tree)
	if err != nil {
		return nil, fmt.Errorf("read issues managed from %s: %w", tree, err)
	}
	return issues, nil
}

func ReadManagingTree(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (string, error) {
	managers, err := store.IssueManagers(ctx, tx, []string{issue.Key})
	return ManagingTree(issue, managers), err
}

// ReadManagement includes incoming issues so an owner walk can cross a taken-over parent
// without giving that parent's architect authority in the managing tree.
func ReadManagement(ctx context.Context, store Store, tx pgx.Tx, tree string) ([]Issue, map[string]Manager, error) {
	members, err := store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return nil, nil, err
	}
	incoming, err := store.ManagedIssues(ctx, tx, tree)
	if err != nil {
		return nil, nil, err
	}
	members = append(members, incoming...)
	keys := make([]string, 0, len(members))
	for _, member := range members {
		keys = append(keys, member.Key)
	}
	managers, err := store.IssueManagers(ctx, tx, keys)
	return members, managers, err
}

func isManagingArchitect(issue Issue, tree string, managers map[string]Manager) bool {
	return issue.Tree == tree && ManagingTree(issue, managers) == tree
}

func managesRoot(tree string, managers map[string]Manager) bool {
	return isManagingArchitect(Issue{Key: tree, Tree: tree}, tree, managers)
}

func OwnedBeneath(architect Issue, members []Issue, managers map[string]Manager) map[string]bool {
	if !isManagingArchitect(architect, architect.Tree, managers) {
		return nil
	}
	owned := map[string]bool{architect.Key: true}
	if architect.Key == architect.Tree {
		for _, member := range members {
			if ManagingTree(member, managers) == architect.Tree {
				owned[member.Key] = true
			}
		}
		return owned
	}
	tree := byKey(members)
	for _, member := range members {
		if ManagingTree(member, managers) == architect.Tree &&
			walkManagingParents(tree, managers, member, architect.Tree, func(parent Issue) bool { return parent.Key == architect.Key }) {
			owned[member.Key] = true
		}
	}
	return owned
}
