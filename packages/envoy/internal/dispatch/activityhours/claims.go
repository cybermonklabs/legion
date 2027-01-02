package activityhours

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const claimsStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key)),
changes as (
	select e.issue_key, e.type, e.payload->'claim'->'actor' as holder, e.created_at,
		lead(e.created_at) over (partition by e.issue_key order by e.seq) as ended_at
	from asked
	join events e on e.issue_key = asked.key
	where e.type in ('issue.claimed', 'issue.released')
)
select issue_key, holder->>'id', created_at, ended_at from changes
where type = 'issue.claimed' and holder->>'kind' = 'session' and coalesce(holder->>'id', '') <> ''
	and created_at < $3 and (ended_at is null or ended_at > $2)
order by issue_key, created_at, holder->>'id'`

func readClaims(ctx context.Context, read activity.Read, c chart) ([]activity.HoursClaim, error) {
	if c.count == 0 || len(read.Scope.Issues) == 0 {
		return nil, nil
	}
	rows, err := queryAtCut(ctx, read, c.cut, claimsStatement, read.Scope.Issues, c.first, c.cut)
	if err != nil {
		return nil, fmt.Errorf("read the claims of the chart: %w", err)
	}
	claims, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (activity.HoursClaim, error) {
		var claim activity.HoursClaim
		var ended *time.Time
		if err := row.Scan(&claim.IssueKey, &claim.SessionID, &claim.From, &ended); err != nil {
			return claim, err
		}
		claim.From, claim.To = claim.From.UTC(), c.cut.UTC()
		if ended != nil && ended.Before(c.cut) {
			claim.To = ended.UTC()
		}
		return claim, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the claims of the chart: %w", err)
	}
	return claims, nil
}

func claimsOf(claims []activity.HoursClaim, window activity.Window) []activity.HoursClaim {
	from := window.From.UTC().Truncate(hour)
	var overlap []activity.HoursClaim
	for _, claim := range claims {
		if claim.From.Before(window.To) && claim.To.After(from) {
			overlap = append(overlap, claim)
		}
	}
	return overlap
}
