-- 20261209093533_outbox_retry_after.up.sql — a durable send floor distinct from evaluation time.
--
-- retry_after_at is the absolute server wait of one logical role-message send. next_at remains
-- its next local evaluation: an obsolete or expired message can end before the floor permits
-- another HTTP request. The nine publishing kinds use their own row id, except Notice copies,
-- whose logical id is coalesce(resend_of, id). No scheduler member enters Notice JSON.
--
-- Pending attempted rows can come from a sender that retained a server wait only in next_at.
-- Without proof that such a writer was never deployed, retain every real future due time of
-- those rows as a conservative compatibility barrier, not as an inferred HTTP header. Notice
-- continuations share the maximum barrier. Preserve the exact never-attempted catch-up pacing
-- sentinel, leases, attempts, keys, creation times and payloads. Make an unleased continuation
-- eligible for local evaluation now; a leased row remains its current runner's until that
-- lease ends. The send gate still refuses HTTP before its retained barrier.
--
-- Stop all affected writers under the project/database hold before migrating and replace their
-- processes with the floor-aware release before releasing that hold. The hold alone does not
-- prove that an earlier HTTP effect ended. Previous named-column SQL can still read this additive
-- column's table, but a floor-unaware sender is not behaviorally compatible: ready can erase its
-- next_at wait. A downgrade therefore stops floor-aware writers first and uses the guard below
-- with all writers stopped. A future floor aborts the whole transaction, leaving the column,
-- migration version and pending messages intact. Once every floor elapsed, the same transaction
-- removes only this column and its version; logical-terminal processed-event markers remain.
-- Re-upgrade applies this migration again. Production rollback still needs its normal approval.
--
-- begin;
-- DO $$
-- BEGIN
--   IF EXISTS (SELECT 1 FROM outbox WHERE retry_after_at > now()) THEN
--     RAISE EXCEPTION 'outstanding send floors prohibit a floor-unaware downgrade';
--   END IF;
-- END;
-- $$;
-- alter table outbox drop column retry_after_at;
-- delete from schema_version where version = 20261209093533;
-- commit;
alter table outbox add column retry_after_at timestamptz;

with barriers as (
  select kind,
    case when kind = 'notice' then coalesce((payload->>'resend_of')::bigint, id) else id end as logical_id,
    max(next_at) as floor
  from outbox
  where kind in ('notice', 'role_message', 'phase_ended', 'hook_prompt', 'cap_prompt',
    'update_ask', 'controller_notice', 'merge_queue_removal', 'merge_forward')
    and attempts > 0 and next_at > now()
  group by kind, case when kind = 'notice' then coalesce((payload->>'resend_of')::bigint, id) else id end
)
update outbox o set retry_after_at = b.floor,
  next_at = case when o.lease_token = '' then least(o.next_at, now()) else o.next_at end
from barriers b
where o.kind = b.kind
  and case when o.kind = 'notice' then coalesce((o.payload->>'resend_of')::bigint, o.id) else o.id end = b.logical_id
  and not (o.kind = 'notice' and o.attempts = 0 and o.payload->>'kind' = 'catch-up'
    and o.next_at = '2100-01-01T00:00:00Z'::timestamptz);
