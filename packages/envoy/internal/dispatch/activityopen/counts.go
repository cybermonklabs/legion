package activityopen

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

var finishedStatement = `
select changes.issue_key, max(changes.created_at) from (
	select e.issue_key, e.created_at, e.payload->>'status' as status,
		lag(e.payload->>'status') over (partition by e.issue_key order by e.created_at, e.id) as before
	from events e
	where e.issue_key = any($1::text[]) and ` + issueStatusEvent + `
) changes
where changes.status = 'done' and changes.before is distinct from 'done'
	and changes.created_at >= $2 and changes.created_at < $3 and changes.created_at <= $4
group by changes.issue_key`

var agentsStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key)),
open_issues as (
	select i.key, i.claimed_by from asked join issues i on i.key = asked.key where i.status <> 'done'
)
select count(distinct o.claimed_by->>'id') from open_issues o
where o.claimed_by->>'kind' = 'session' and exists (
	select 1 from events e
	join issues seen on seen.key = e.issue_key
	where e.actor->>'kind' = 'session' and e.actor->>'id' = o.claimed_by->>'id'
		and e.created_at > $2 and e.created_at <= $3 and ` + access.ProjectClause("seen.project_key", "$4") + `)`

func readFinished(ctx context.Context, read activity.Read, cut time.Time) (map[string]time.Time, error) {
	window := read.Request.Window
	const roundUp = time.Microsecond - time.Nanosecond
	from := window.From.Add(roundUp).Truncate(time.Microsecond)
	to := window.To.Add(roundUp).Truncate(time.Microsecond)
	rows, err := queryAtCut(ctx, read, cut, finishedStatement, read.Scope.Issues, from, to, cut)
	if err != nil {
		return nil, fmt.Errorf("read the finished issues of the open-issues page: %w", err)
	}
	finished := map[string]time.Time{}
	defer rows.Close()
	for rows.Next() {
		var key string
		var at time.Time
		if err := rows.Scan(&key, &at); err != nil {
			return nil, fmt.Errorf("read a finished issue of the open-issues page: %w", err)
		}
		finished[key] = at.UTC()
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the finished issues of the open-issues page: %w", err)
	}
	return finished, nil
}

func readAgentsAtWork(ctx context.Context, read activity.Read, cut time.Time) (int, error) {
	rows, err := queryAtCut(ctx, read, cut, agentsStatement, read.Scope.Issues, cut.Add(-activity.MovingWithin), cut,
		access.VisibilityArgument(read.Scope.Viewer))
	if err != nil {
		return 0, fmt.Errorf("read the agents at work of the open-issues page: %w", err)
	}
	count, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
	if err != nil {
		return 0, fmt.Errorf("read the agents at work of the open-issues page: %w", err)
	}
	return count, nil
}
