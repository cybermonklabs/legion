package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

type UnappliedLaunch struct {
	Issue      string
	Claim      claim.Token
	Generation uint64
	Profile    string
}

func UnappliedLaunchesTx(ctx context.Context, tx pgx.Tx, project, source string) ([]UnappliedLaunch, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return storetext.LiveRead(ctx, tx, func() ([]UnappliedLaunch, error) {
		rows, err := tx.Query(ctx, `with replayed as materialized (
				select token, issue from claims where project = $1 and not over and role <> 'controller'
				union all
				select c.token, c.issue from (
					select distinct claim from step_starts where run = 'open' and lower(split_part(issue, '-', 1)) = $1
				) r cross join lateral (
					select token, issue, project, role, over from claims where token = r.claim offset 0
				) c where c.project = $1 and c.over and c.role <> 'controller'
			)
			select r.issue, l.claim, l.generation, coalesce(l.role_profile, '')
			from replayed r cross join lateral (
				select claim, generation, role_profile from claim_launches where claim = r.token offset 0
			) l
			where not exists (select 1 from processed_events p where p.source = $2
				and p.event_id = 'launch-started:' || l.claim || ':' || l.generation::text offset 0)
			order by l.claim, l.generation`, project, source)
		if err != nil {
			return nil, fmt.Errorf("read unapplied actual launches: %w", err)
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (UnappliedLaunch, error) {
			var launch UnappliedLaunch
			var token string
			var generation int64
			err := row.Scan(&launch.Issue, &token, &generation, &launch.Profile)
			launch.Claim, launch.Generation = claim.Token(token), uint64(generation)
			return launch, err
		})
	})
}
