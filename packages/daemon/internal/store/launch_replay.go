package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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
// splitAtProfile); nothing else. So it reads a live claim's rows, through claims_live, and a
// retired claim's only where a run not ended names the claim (step_starts_running_agent), by its
// token: an operator's stop retires a worker without ending its step's run. A retired claim that no
// run names has no run its fact could split, since a run ends at the latest when its tree's linger
// closes, so its rows are not read, and the read is bounded by the live claims and the running
// steps, not by every claim that ever launched. Each claim's rows are probed by its token
// (claim_launches' key) and each row's fact by its event (processed_events' key). It plans as
// LiveClaims plans (storetext.LiveRead).
func UnappliedLaunchesTx(ctx context.Context, tx pgx.Tx, project, source string) ([]UnappliedLaunch, error) {
	return storetext.LiveRead(ctx, tx, func() ([]UnappliedLaunch, error) {
		rows, err := tx.Query(ctx, `with replayed as materialized (
				select token, issue from claims where project = $1 and not retired and role <> 'controller'
				union all
				select c.token, c.issue from (select distinct claim from step_starts where run <> 'ended') r
				cross join lateral (
					select token, issue, project, role, retired from claims where token = r.claim offset 0
				) c where c.project = $1 and c.retired and c.role <> 'controller'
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
