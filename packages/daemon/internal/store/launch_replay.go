package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// UnappliedLaunch is a launch row of a claim (claim_launches) whose process-start fact, the event
// launch-started:<claim>:<generation>, no processed_events row of the replay's source records: a
// launch the daemon stopped after the row's insert and before its fact applied.
type UnappliedLaunch struct {
	Issue      string
	Claim      claim.Token
	Generation uint64
	Profile    string
}

// UnappliedLaunchesTx is each unapplied launch (UnappliedLaunch) of a claim of project, recorded
// under source, whose fact can still act, in claim and generation order: the boot's replay of the
// launches a stop left (internal/daemon's replayLaunches). A launch's fact keeps its row, which
// stands already, and splits the open run of its claim at a changed profile (workflow's
// splitAtProfile, which reads OpenRuns: run = 'open'); nothing else. So it reads a live claim's
// rows, through claims_live, and an over claim's (claims.over: queued, of an issue that left the
// workflow for good) only where an open run of one of project's issues names the claim, by its
// token: the mark ends no run, so the step its claim worked can still hold an open run. The open
// runs are read through step_starts_running_claim, each kept only where its issue key's project is
// project (claim.ProjectToken of a Dispatch key, as idle.go reads an outbox row's), so no claim
// another project's run names is read. An uncounted run is not read: the boot opens every uncounted
// place of a live issue before any fact applies (internal/daemon's openUncountedRuns, before this
// replay), and the boot never opens one of a closed tree, whose fact could split nothing. An over
// claim that no open run names has no run its fact could split, so its rows are not read, and the
// read is bounded by the live claims and the project's open runs, not by every claim that ever
// launched. Each claim's rows are probed by its token (claim_launches' key) and each row's fact by
// its event (processed_events' key). It plans as LiveClaims plans (storetext.LiveRead).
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
