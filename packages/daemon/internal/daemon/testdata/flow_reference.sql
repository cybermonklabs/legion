-- $1: project, $2: as-of time, $3: repository, $4: target hours or null.
with in_flight as (
    select coalesce(array_agg(r.id order by r.id), '{}'::bigint[]) as ids
    from flow_runs r join issues i on i.key = r.issue and i.project = r.project
    where r.project = $1 and i.repo = $3 and r.began_at <= $2
      and (r.ended_at is null or r.ended_at > $2)
), delivered as (
    select coalesce(array_agg(r.id order by r.id), '{}'::bigint[]) as ids
    from flow_runs r
    where r.project = $1 and r.delivery_repo = $3
      and r.delivered_at > $2::timestamptz - interval '24 hours'
      and r.delivered_at <= $2
)
select in_flight.ids, delivered.ids,
       case when $4::text is not null then greatest(1, floor(cardinality(delivered.ids) * $4::text::numeric / 24))::integer end
from in_flight cross join delivered;
