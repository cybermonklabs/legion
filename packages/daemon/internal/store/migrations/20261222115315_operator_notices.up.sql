-- Keep this migration on rollback. The older daemon leaves unknown outbox kinds
-- queued, and the trigger also covers faults it records before the next upgrade.
-- The migration ledger marks the transfer and trigger installation together.
--
-- It carries no way back.

create function queue_operator_notice() returns trigger language plpgsql as $$
begin
    insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
    values ('operator_notice', new.issue, jsonb_build_object('faultId', new.id), 0,
        case when new.kind = 'intake-gave-up' then date_trunc('minute', new.opened_at) + interval '1 minute'
             else new.opened_at end, '', '');
    return new;
end;
$$;

-- Conflicts that update a minute's give-ups must not queue another copy.
create trigger operator_faults_queue_notice after insert on operator_faults
for each row execute function queue_operator_notice();

insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
select 'operator_notice', issue, jsonb_build_object('faultId', id), 0,
    case when kind = 'intake-gave-up' then date_trunc('minute', opened_at) + interval '1 minute'
         else opened_at end, '', ''
from operator_faults order by id;
