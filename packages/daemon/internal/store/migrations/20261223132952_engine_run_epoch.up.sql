-- A legacy generation remains a historical key, not an authority epoch. Different old
-- generations can have identical task, step and error keys. Claim generation counts launches.
-- Stop every daemon and reconcile sessions and outstanding stop work with
-- Dispatch before this rollback; the old release has no run-epoch fence.
--
-- begin;
-- delete from outbox where kind = 'engine_run_stop';
-- drop index if exists outbox_issue_run_epoch;
-- drop trigger if exists bind_outbox_run_epoch on outbox;
-- drop trigger if exists bind_issue_run_epoch on issues;
-- drop trigger if exists bind_claim_run_epoch on claims;
-- do $$
-- declare
--     target text;
-- begin
--     foreach target in array array['issue_plans', 'plan_tasks', 'plan_steps', 'plan_roles',
--         'step_starts', 'task_attestations', 'run_retros', 'plan_branches', 'core_start_errors'] loop
--         execute format('drop trigger if exists bind_plan_run_epoch on %I', target);
--         execute format('alter table %I drop column if exists run_epoch', target);
--     end loop;
-- end
-- $$;
-- drop function if exists daemon_bind_outbox_run_epoch();
-- drop function if exists daemon_outbox_run_epoch(text, text, jsonb);
-- drop function if exists daemon_bind_plan_run_epoch();
-- drop function if exists daemon_bind_claim_run_epoch();
-- drop function if exists daemon_bind_issue_run_epoch();
-- drop function if exists daemon_legacy_run_epoch(text, bigint);
-- alter table outbox drop column if exists run_epoch;
-- alter table claims drop column if exists run_epoch, drop column if exists epoch_stop_generation;
-- alter table issues drop column if exists run_epoch;
-- delete from schema_version where version = 20261223132952;
-- commit;

alter table issues add column run_epoch bigint check (run_epoch >= 0);
alter table claims add column run_epoch bigint check (run_epoch >= 0),
    add column epoch_stop_generation bigint not null default 0;
alter table outbox add column run_epoch bigint check (run_epoch >= 0);

update issues i set run_epoch = e.run_epoch from engine_issues e
where i.key = e.issue_key and (e.mode = 'a2' or e.run_epoch = 1 or e.revision = i.last_dispatch_seq);

create function daemon_legacy_run_epoch(p_issue text, p_generation bigint) returns bigint
language sql stable as $$
    select case when i.generation = p_generation or coalesce(i.tree_generation, i.generation) = p_generation
                then i.run_epoch else 0 end
      from issues i where i.key = p_issue
$$;

create function daemon_bind_issue_run_epoch() returns trigger language plpgsql as $$
begin
    if tg_op = 'INSERT' or old.generation is distinct from new.generation then
        if tg_op = 'UPDATE' then
            new.run_epoch := null;
        end if;
        if new.run_epoch is null then
            select e.run_epoch into new.run_epoch from engine_issues e
             where e.issue_key = new.key and e.project = new.project
               and (e.revision = new.last_dispatch_seq or (e.run_epoch = 1 and e.revision >= new.last_dispatch_seq));
        end if;
    end if;
    return new;
end
$$;

create trigger bind_issue_run_epoch before insert or update of generation on issues
for each row execute function daemon_bind_issue_run_epoch();

create function daemon_bind_claim_run_epoch() returns trigger language plpgsql as $$
begin
    if tg_op = 'INSERT' or old.serving_generation is distinct from new.serving_generation then
        new.run_epoch := daemon_legacy_run_epoch(new.issue, new.serving_generation);
    end if;
    return new;
end
$$;

update claims c set run_epoch = daemon_legacy_run_epoch(c.issue, c.serving_generation)
where exists (select 1 from issues i where i.key = c.issue);

create trigger bind_claim_run_epoch before insert or update of serving_generation on claims
for each row execute function daemon_bind_claim_run_epoch();

create function daemon_bind_plan_run_epoch() returns trigger language plpgsql as $$
begin
    if tg_op = 'INSERT' or old.generation is distinct from new.generation then
        new.run_epoch := coalesce(daemon_legacy_run_epoch(new.issue, new.generation), 0);
        -- A carry writes the new cursor before it updates the issue's legacy key.
        if new.run_epoch = 0 then
            select coalesce(e.run_epoch, 0) into new.run_epoch
              from issues i join engine_issues e on e.issue_key = i.key
             where i.key = new.issue and new.generation = i.generation + 1;
            new.run_epoch := coalesce(new.run_epoch, 0);
        end if;
    end if;
    return new;
end
$$;

do $$
declare
    target text;
begin
    foreach target in array array['issue_plans', 'plan_tasks', 'plan_steps', 'plan_roles',
        'step_starts', 'task_attestations', 'run_retros', 'plan_branches', 'core_start_errors'] loop
        execute format('alter table %I add column run_epoch bigint not null default 0 check (run_epoch >= 0)', target);
        execute format('update %I r set run_epoch = i.run_epoch from issues i where r.issue = i.key and r.generation = i.generation and i.run_epoch is not null', target);
        execute format('create trigger bind_plan_run_epoch before insert or update of generation on %I for each row execute function daemon_bind_plan_run_epoch()', target);
    end loop;
end
$$;

create function daemon_outbox_run_epoch(p_issue text, p_kind text, p_payload jsonb) returns bigint
language sql stable as $$
    select case
        when p_kind in ('engine_run_stop', 'state_change', 'state_admission', 'state_boot') then null
        when p_kind = 'engine_request' then (select r.run_epoch from engine_requests r where r.request_id::text = p_payload->>'request_id')
        when jsonb_typeof(p_payload->'generation') = 'number'
            then daemon_legacy_run_epoch(p_issue, (p_payload->>'generation')::bigint)
        else (select run_epoch from issues where key = p_issue)
    end
$$;

update outbox set run_epoch = daemon_outbox_run_epoch(issue, kind, payload);

create function daemon_bind_outbox_run_epoch() returns trigger language plpgsql as $$
begin
    new.run_epoch := daemon_outbox_run_epoch(new.issue, new.kind, new.payload);
    return new;
end
$$;

create trigger bind_outbox_run_epoch before insert on outbox
for each row execute function daemon_bind_outbox_run_epoch();

create index outbox_issue_run_epoch on outbox (issue, run_epoch) where run_epoch is not null;
