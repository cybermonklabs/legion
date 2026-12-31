package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func priorityMemberProjects(ctx context.Context, q core.Queryer, priorityID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select distinct i.project_key from priority_members m
		join issues i on i.key = m.issue_key
		join priority_nodes p on p.kind = 'priority' and p.id = m.priority_id and p.state = 'live'
		where m.priority_id = $1`, priorityID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
