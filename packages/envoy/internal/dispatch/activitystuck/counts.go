package activitystuck

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var countsStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key)),
open_issues as (
	select i.key, i.claimed_by from asked join issues i on i.key = asked.key where i.closed_at is null
)
select
	(select count(*) from open_issues),
	(select count(distinct changes.issue_key) from (
		select e.issue_key, e.created_at, e.payload->>'status' as status,
			lag(e.payload->>'status') over (partition by e.issue_key order by e.created_at, e.id) as before
		from events e
		where e.issue_key = any($1::text[]) and ` + issueStatusEvent + `
	) changes
	where changes.status = 'done' and changes.before is distinct from 'done'
		and changes.created_at >= $2 and changes.created_at < $3 and changes.created_at <= $4),
	(select count(distinct o.claimed_by->>'id') from open_issues o
		where o.claimed_by->>'kind' = 'session' and exists (
			select 1 from events e
			join issues seen on seen.key = e.issue_key
			where e.actor->>'kind' = 'session' and e.actor->>'id' = o.claimed_by->>'id'
				and e.created_at > $5 and e.created_at <= $4 and ` + access.ProjectClause("seen.project_key", "$6") + `))`

var pullCountsStatement = `
with pulls as (
	select h.merged_at,
		case
			when h.state = 'open' then h.opened_at is null or h.opened_at <= $4
			when coalesce(h.merged_at, h.closed_at) is not null then coalesce(h.merged_at, h.closed_at) > $4
			else false
		end as open_then
	from pull_request_heads h
	where h.issue_key = any($1::text[]) and ` + delivery.HeadWinsItsSpellings + `
)
select
	(select count(*) from pulls where open_then),
	(select count(*) from pulls where merged_at >= $2 and merged_at < $3 and merged_at <= $4)`

func scanOne(rows pgx.Rows, into ...any) error {
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(into...); err != nil {
			return err
		}
	}
	return rows.Err()
}

// readCounts answers the exact figures of the scope at the cut that a reader shows above the list.
func readCounts(ctx context.Context, read activity.Read, cut time.Time) (activity.StuckCounts, error) {
	var counts activity.StuckCounts
	if len(read.Scope.Issues) == 0 {
		return counts, nil
	}
	window := read.Request.Window
	rows, err := queryAtCut(ctx, read, cut, countsStatement, read.Scope.Issues, window.From, window.To, cut,
		cut.Add(-activity.StuckInactivity), access.VisibilityArgument(read.Scope.Viewer))
	if err != nil {
		return counts, fmt.Errorf("read the issue counts of the stuck list: %w", err)
	}
	if err := scanOne(rows, &counts.Issues, &counts.Finished, &counts.AgentsAtWork); err != nil {
		return counts, fmt.Errorf("read the issue counts of the stuck list: %w", err)
	}
	rows, err = read.DB.Query(ctx, pullCountsStatement, read.Scope.Issues, window.From, window.To, cut)
	if err != nil {
		return counts, fmt.Errorf("read the pull request counts of the stuck list: %w", err)
	}
	if err := scanOne(rows, &counts.Pulls, &counts.Merged); err != nil {
		return counts, fmt.Errorf("read the pull request counts of the stuck list: %w", err)
	}
	return counts, nil
}
