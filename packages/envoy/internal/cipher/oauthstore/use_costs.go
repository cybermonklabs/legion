package oauthstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// UseCost is a claimed metric observation. The claim commits before emission, so two processes
// count no use twice. A crash between commit and emission can omit a metric, never use evidence.
type UseCost struct {
	Person, Service, Project bool
	Refused                  bool
	Count                    bool
	Latency                  *time.Duration
}

// RecordUseCost keeps when a new use was first asked for, and what it brings. A caller writes no cost in
// a transaction that issues a credential or stores an answer of Dispatch: a count that fails must not
// undo either.
func (s *Store) RecordUseCost(ctx context.Context, a UseAdmission, at time.Time) error {
	_, err := s.db(ctx).Exec(ctx, `insert into oauth_use_costs(number,first_at,sealed,person,service,project)
 select $1,$2,$3,$4,$5,$6 where not exists(select 1 from oauth_confirmed_uses where number=$1)
 on conflict(number) do nothing`, a.Number, at, a.Sealed, a.Person, a.Service, a.Project)
	return err
}

// RefuseUseCost retains actual refusal without turning it into confirmation or issued authority.
func (s *Store) RefuseUseCost(ctx context.Context, number int64) error {
	_, err := s.db(ctx).Exec(ctx, `update oauth_use_costs set refused=true,sealed=true where number=$1`, number)
	return err
}

// IssueUseCost begins the same-use latency clock only for an issuance that had no exact yes.
func (s *Store) IssueUseCost(ctx context.Context, number int64, at time.Time) error {
	_, err := s.db(ctx).Exec(ctx, `update oauth_use_costs set issued_at=coalesce(issued_at,$2)
 where number=$1 and not exists(select 1 from oauth_confirmed_uses where number=$1)`, number, at)
	return err
}

// ConfirmUseCosts keeps at as the time when Dispatch's answer confirmed the uses numbers. It passes
// over a cost that another transaction holds, which MeasureUseCosts then confirms.
func (s *Store) ConfirmUseCosts(ctx context.Context, numbers []int64, at time.Time) error {
	_, err := s.db(ctx).Exec(ctx, `update oauth_use_costs set confirmed_at=coalesce(confirmed_at,$2)
 where number in (select number from oauth_use_costs where number=any($1::bigint[]) for update skip locked)`, numbers, at)
	return err
}

// MeasureUseCosts claims bounded due counters and same-use latency. A new use of a sealed session
// counts once wait has passed without its confirmation. Completed state is deleted; an outstanding
// measurement has no age limit and survives a broker process restart. A confirmed use whose
// ConfirmUseCosts was lost counts as confirmed at at.
//
// The page of a write is materialized, so it is picked once and not again for each row of the table.
func (s *Store) MeasureUseCosts(ctx context.Context, at time.Time, wait time.Duration) ([]UseCost, error) {
	result := []UseCost{}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `with page as materialized (
 select c.number from oauth_use_costs c join oauth_confirmed_uses u on u.number=c.number
 where c.confirmed_at is null order by c.number limit $2 for update of c skip locked)
 update oauth_use_costs c set confirmed_at=$1 from page where c.number=page.number`, at, oauthwire.MaxNumberedUses); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select number,person,service,project,refused,
 sealed and not counted and (refused or first_at+$2::interval<=$1 and (confirmed_at is null or confirmed_at>first_at+$2::interval)),
 case when not measured and confirmed_at is not null and (issued_at is not null or refused)
 then extract(epoch from greatest(confirmed_at-coalesce(issued_at,first_at),interval '0'))::double precision end
 from oauth_use_costs where
 (sealed and not counted and (refused or first_at+$2::interval<=$1 and (confirmed_at is null or confirmed_at>first_at+$2::interval)))
 or (not measured and confirmed_at is not null and (issued_at is not null or refused))
 order by number limit $3 for update skip locked`, at, wait, oauthwire.MaxNumberedUses)
		if err != nil {
			return err
		}
		type observation struct {
			number  int64
			cost    UseCost
			seconds *float64
		}
		observations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (observation, error) {
			var o observation
			err := row.Scan(&o.number, &o.cost.Person, &o.cost.Service, &o.cost.Project, &o.cost.Refused, &o.cost.Count, &o.seconds)
			return o, err
		})
		if err != nil {
			return err
		}
		for _, o := range observations {
			if o.seconds != nil {
				span := time.Duration(*o.seconds * float64(time.Second))
				o.cost.Latency = &span
			}
			if _, err := tx.Exec(ctx, `update oauth_use_costs set counted=counted or $2,measured=measured or $3 where number=$1`, o.number, o.cost.Count, o.seconds != nil); err != nil {
				return err
			}
			result = append(result, o.cost)
		}
		_, err = tx.Exec(ctx, `with page as materialized (
 select number from oauth_use_costs where confirmed_at is not null
 and (not sealed or counted or confirmed_at<=first_at+$1::interval)
 and (measured or issued_at is null and not refused) order by number limit $2 for update skip locked)
 delete from oauth_use_costs c using page where c.number=page.number`, wait, oauthwire.MaxNumberedUses)
		return err
	})
	return result, err
}
