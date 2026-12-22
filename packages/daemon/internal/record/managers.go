package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type Manager struct {
	Tree          string
	Parent        string
	Operation     string
	EndingSession string
}

func (s *Postgres) IssueManagers(ctx context.Context, tx pgx.Tx, keys []string) (map[string]Manager, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select issue, tree, parent, operation::text, ending_session from issue_managers where issue = any($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("read issue managers: %w", err)
	}
	defer rows.Close()
	var managers map[string]Manager
	for rows.Next() {
		var key string
		var m Manager
		if err := rows.Scan(&key, &m.Tree, &m.Parent, &m.Operation, &m.EndingSession); err != nil {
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
	_, err := tx.Exec(ctx, `insert into issue_managers (issue, tree, parent, operation, ending_session) values ($1, $2, $3, $4, $5)
		on conflict (issue) do update set tree = excluded.tree, operation = excluded.operation,
		parent = coalesce(nullif(excluded.parent, ''), issue_managers.parent),
		ending_session = coalesce(nullif(excluded.ending_session, ''), issue_managers.ending_session)`,
		issue, m.Tree, m.Parent, m.Operation, m.EndingSession)
	if err != nil {
		return fmt.Errorf("record issue manager for %s: %w", issue, err)
	}
	return nil
}

func TakeoverSessionEnding(ctx context.Context, tx pgx.Tx, issue, session string) (bool, error) {
	var ending bool
	err := tx.QueryRow(ctx, `select exists (select from issue_managers where issue = $1 and ending_session = $2)`, issue, session).Scan(&ending)
	return ending, err
}

var managedIssuesSQL = "select " + issueColumns + issueFrom + ` where manager_tree = $1 and tree <> $1 order by key`

func (s *Postgres) ManagedIssues(ctx context.Context, tx pgx.Tx, tree string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(managedIssuesSQL), tree)
	if err != nil {
		return nil, fmt.Errorf("read issues managed from %s: %w", tree, err)
	}
	return issues, nil
}
