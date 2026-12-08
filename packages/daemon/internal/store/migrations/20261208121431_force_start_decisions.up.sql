-- 20261208121431_force_start_decisions.up.sql — immutable target-only Force start decisions.
-- Before rollback stop the selected project's daemon. Publish its pending results
-- with this release before returning to an earlier release. To abandon publication,
-- delete only that project's new outbox rows, keeping decisions for replay on roll forward:
-- begin;
-- delete from outbox where kind = 'force_start_publish' and split_part(issue, '-', 1) = '<PROJECT>';
-- commit;
-- Keep the table, kind and migration version. Never delete a committed start's
-- decision or permit to make the earlier release read it. No permit shape changes.
create table force_start_decisions (
 request_id uuid primary key,
 project text not null,
 issue text not null,
 decision jsonb not null,
 check (split_part(issue, '-', 1) = project),
 -- A CHECK passes when its expression is NULL. Each JSON check below treats an
 -- absent key or JSON null as a failure, not as a pass.
 check (coalesce(decision->'request'->>'request_id' = request_id::text, false)),
 check (coalesce(decision->'request'->>'project' = project, false)),
 check (coalesce(decision->'request'->>'issue' = issue, false)),
 check (coalesce(decision->'result'->>'request_id' = request_id::text, false)),
 check (coalesce(decision->'result'->>'issue' = issue, false)),
 check (coalesce(decision->>'action' = 'force-start', false)),
 check (coalesce(decision->'result'->>'state' in ('started', 'refused'), false))
);

create function keep_force_start_decision() returns trigger language plpgsql as $$
begin
 raise exception 'a force start decision is immutable';
end;
$$;
create trigger force_start_decision_immutable before update or delete on force_start_decisions
 for each row execute function keep_force_start_decision();

insert into outbox_kinds (kind) values ('force_start_publish') on conflict do nothing;
