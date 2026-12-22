-- The saved start owns the return from the wait. The stopped entry must not
-- survive to be replayed before that start can run.
--
-- The earlier daemon can return the saved start without the deleted effects.
--
-- begin;
-- delete from schema_version where version = 20261221075152;
-- commit;
with obsolete as (
  delete from outbox
  where kind = 'phase_ended' or (kind = 'supervise' and payload->>'op' = 'retire_task')
  returning kind, project, issue, payload
), retired as (
  delete from pending_task_deliveries d
  using obsolete o, issues i, claims c
  where o.kind = 'supervise' and o.issue = i.key
    and c.issue = i.key and c.tree = i.tree and c.project = lower(o.project)
    and (nullif(o.payload->>'tree', '') is null or o.payload->>'tree' = i.tree)
    and c.token = coalesce(nullif(o.payload->>'claim', ''),
      'legion-' || lower(o.project) || '-' || lower(o.issue) || '-' || (o.payload->>'role'))
    and d.claim_token = c.token and d.phase <> '' and d.phase = o.payload->>'phase'
    and coalesce(nullif(d.role, ''), c.role) = o.payload->>'role'
    and d.generation = i.generation and o.payload->>'generation' = i.generation::text
    and (coalesce((o.payload->>'entry')::bigint, 0) <= 0 or d.entry <= (o.payload->>'entry')::bigint)
  returning d.claim_token, d.delivery_id
), kept as (
  update parked_decisions p set held_by_claim = null, held_by_delivery = null
  from retired r where p.held_by_claim = r.claim_token and p.held_by_delivery = r.delivery_id
), approvals as (
  update readmitted_approvals a set held_by_claim = null, held_by_delivery = null
  from retired r where a.held_by_claim = r.claim_token and a.held_by_delivery = r.delivery_id
)
update claims c set ended_work = c.ended_work - 'sentAgain'
from retired r where c.token = r.claim_token and c.ended_work->>'sentAgain' = r.delivery_id;
