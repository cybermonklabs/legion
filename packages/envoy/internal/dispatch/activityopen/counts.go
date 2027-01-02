package activityopen

import (
	"context"
	"fmt"
	"time"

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
