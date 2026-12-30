package oauthstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// UseCost is a claimed metric observation. The claim commits before emission, so two processes
// count no use twice. A crash between commit and emission can omit a metric, never use evidence.
type UseCost struct {
	Person, Service, Project bool
	Refused                  bool
	Count                    bool
	Latency                  *time.Duration
}

// RecordUseCost keeps first-attempt timing. Call it in the credential transaction on the public
// path; it adds no network call or separate transaction to that response.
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

// ConfirmUseCosts stamps the actual valid-answer observation, not a later measurement pass.
func (s *Store) ConfirmUseCosts(ctx context.Context, numbers []int64, at time.Time) error {
	_, err := s.db(ctx).Exec(ctx, `update oauth_use_costs set confirmed_at=coalesce(confirmed_at,$2)
 where number in (select number from oauth_use_costs where number=any($1::bigint[]) order by number for update)`, numbers, at)
	return err
}

// MeasureUseCosts claims bounded due counters and same-use latency. Completed state is deleted;
// an outstanding measurement has no age limit and survives a broker process restart.
func (s *Store) MeasureUseCosts(ctx context.Context, at time.Time) ([]UseCost, error) {
	result := []UseCost{}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select number,person,service,project,refused,
 sealed and not counted and (refused or first_at+interval '2 seconds'<=$1 and (confirmed_at is null or confirmed_at>first_at+interval '2 seconds')),
 case when not measured and confirmed_at is not null and (issued_at is not null or refused)
 then extract(epoch from greatest(confirmed_at-coalesce(issued_at,first_at),interval '0'))::double precision end
 from oauth_use_costs where
 (sealed and not counted and (refused or first_at+interval '2 seconds'<=$1 and (confirmed_at is null or confirmed_at>first_at+interval '2 seconds')))
 or (not measured and confirmed_at is not null and (issued_at is not null or refused))
 order by number limit 500 for update skip locked`, at)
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
		_, err = tx.Exec(ctx, `delete from oauth_use_costs where number in (
 select number from oauth_use_costs where confirmed_at is not null
 and (not sealed or counted or confirmed_at<=first_at+interval '2 seconds')
 and (measured or issued_at is null and not refused) order by number limit 500 for update skip locked)`)
		return err
	})
	return result, err
}
