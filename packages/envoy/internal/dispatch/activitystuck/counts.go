package activitystuck

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const pullsUnread = "pull requests not read from GitHub"

const agentsUnread = "agent steps outside Dispatch not read"

var countsStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key)),
open_issues as (
	select i.key, i.claimed_by from asked join issues i on i.key = asked.key where i.closed_at is null
)
select
	(select count(*) from open_issues),
	(select count(distinct e.issue_key) from events e
		where e.issue_key = any($1::text[]) and ` + issueStatusEvent + ` and e.payload->>'status' = 'done'
			and e.created_at >= $2 and e.created_at < $3 and e.created_at <= $4),
	(select count(distinct o.claimed_by->>'id') from open_issues o
		where o.claimed_by->>'kind' = 'session' and exists (
			select 1 from events e
			where e.issue_key = any($1::text[]) and e.actor->>'kind' = 'session'
				and e.actor->>'id' = o.claimed_by->>'id' and e.created_at > $5 and e.created_at <= $4))`

var pullCountsStatement = `
with pulls as (
	select h.merged_at, h.checked_at is null as unread,
		case
			when h.state = 'open' then h.opened_at is null or h.opened_at <= $4
			when coalesce(h.merged_at, h.closed_at) is not null then coalesce(h.merged_at, h.closed_at) > $4
			else false
		end as open_then,
		h.state <> 'open' and coalesce(h.merged_at, h.closed_at) is null
			and (h.event_at is null or h.event_at > $4) as unknown_then
	from pull_request_heads h
	where h.issue_key = any($1::text[]) and ` + delivery.HeadWinsItsSpellings + `
)
select
	(select count(*) from pulls where open_then),
	(select count(*) > 0 from pulls where unknown_then or (open_then and unread)),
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

func complete(n int) activity.StuckCount {
	return activity.StuckCount{N: n, Complete: true}
}

func partial(n int, missing string) activity.StuckCount {
	return activity.StuckCount{N: n, Missing: new(missing)}
}

// readCounts answers the figures of the scope at the cut that a reader shows above the list.
func readCounts(ctx context.Context, read activity.Read, cut time.Time) (activity.StuckCounts, error) {
	if len(read.Scope.Issues) == 0 {
		return activity.StuckCounts{Issues: complete(0), Finished: complete(0), Pulls: complete(0),
			Merged: complete(0), AgentsAtWork: partial(0, agentsUnread)}, nil
	}
	window := read.Request.Window
	var issues, finished, agents, pulls, merged int
	var pullsPartial bool
	rows, err := queryAtCut(ctx, read, cut, countsStatement, read.Scope.Issues, window.From, window.To, cut,
		cut.Add(-activity.StuckInactivity))
	if err != nil {
		return activity.StuckCounts{}, fmt.Errorf("read the issue counts of the stuck list: %w", err)
	}
	if err := scanOne(rows, &issues, &finished, &agents); err != nil {
		return activity.StuckCounts{}, fmt.Errorf("read the issue counts of the stuck list: %w", err)
	}
	rows, err = read.DB.Query(ctx, pullCountsStatement, read.Scope.Issues, window.From, window.To, cut)
	if err != nil {
		return activity.StuckCounts{}, fmt.Errorf("read the pull request counts of the stuck list: %w", err)
	}
	if err := scanOne(rows, &pulls, &pullsPartial, &merged); err != nil {
		return activity.StuckCounts{}, fmt.Errorf("read the pull request counts of the stuck list: %w", err)
	}
	counts := activity.StuckCounts{Issues: complete(issues), Finished: complete(finished),
		Pulls: complete(pulls), Merged: complete(merged), AgentsAtWork: partial(agents, agentsUnread)}
	if pullsPartial {
		counts.Pulls = partial(pulls, pullsUnread)
	}
	return counts, nil
}
