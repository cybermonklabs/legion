package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type Manager struct {
	Tree          string
	ManagedAway   bool
	Operation     string
	EndingSession string
}

func (s *Postgres) IssueManagers(ctx context.Context, tx pgx.Tx, keys []string) (map[string]Manager, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select issue, tree, managed_away, operation::text, ending_session from issue_managers where issue = any($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("read issue managers: %w", err)
	}
	defer rows.Close()
	var managers map[string]Manager
	for rows.Next() {
		var key string
		var m Manager
		if err := rows.Scan(&key, &m.Tree, &m.ManagedAway, &m.Operation, &m.EndingSession); err != nil {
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

// PutIssueManager saves the old tree run's decimal digits for the handoff key before moving
// management. Keep ended attempts too: a report may have committed and its reply been lost
// before another open attempt blocked the move into the receiving environment.
func (s *Postgres) PutIssueManager(ctx context.Context, tx pgx.Tx, issue string, m Manager) error {
	_, err := tx.Exec(ctx, `with prior as (
		select case when manager.managed_away then manager.tree else owner.tree end as tree
		from issues owner left join issue_managers manager on manager.issue = owner.key
		where owner.key = $1
	), written as (
		insert into issue_managers (issue, tree, managed_away, operation, ending_session) values ($1, $2, $3, $4, $5)
		on conflict (issue) do update set tree = excluded.tree, operation = excluded.operation,
			managed_away = issue_managers.managed_away or excluded.managed_away,
			ending_session = coalesce(nullif(excluded.ending_session, ''), issue_managers.ending_session)
		returning tree, managed_away
	), frozen_handoffs as (
		update step_starts attempt
		set handoff_attempt = coalesce(nullif(root.tree_generation, 0), nullif(root.generation, 0))::text
		from issues member left join issues root on root.key = member.tree cross join written
		where member.key = $1 and written.tree <> member.tree
		  and attempt.issue = member.key and attempt.generation = member.generation
		  and attempt.handoff_attempt is null
	)
	update issues set design_news_moved = true from prior, written
	where issues.key = $1 and not issues.design_news_moved and written.managed_away and written.tree <> prior.tree`,
		issue, m.Tree, m.ManagedAway, m.Operation, m.EndingSession)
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

var readManagementSQL builtSQL = "select " + issueColumns + issueFrom + `
	where issues.key in (
		select key from issues where tree = $1
		union all
		select issue from issue_managers where tree = $1
	)
	order by (issues.tree <> $1), issues.key`

// ReadManagement returns physical members first, then incoming managed issues. Membership
// is decided by key before the projection, so a member that also has a manager row appears once.
func (s *Postgres) ReadManagement(ctx context.Context, tx pgx.Tx, tree string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(readManagementSQL), tree)
	if err != nil {
		return nil, fmt.Errorf("read management of %s: %w", tree, err)
	}
	return issues, nil
}

// lifecycleIssueKeysSQL is the membership of Issue.LifecycleTree in SQL, for tree $1.
// These disjoint sets let the database reach each tree through its membership index.
const lifecycleIssueKeysSQL = `
	select i.key from issues i where i.tree = $1 and not exists (
		select 1 from issue_managers m where m.issue = i.key and m.managed_away
	)
	union all
	select m.issue from issue_managers m where m.tree = $1 and m.managed_away`

var lifecycleIssuesSQL = "select " + issueColumns + issueFrom + " where issues.key in (" + lifecycleIssueKeysSQL + ") order by issues.key"

func (s *Postgres) LifecycleIssues(ctx context.Context, tx pgx.Tx, tree string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(lifecycleIssuesSQL), tree)
	if err != nil {
		return nil, fmt.Errorf("read lifecycle issues of %s: %w", tree, err)
	}
	return issues, nil
}
