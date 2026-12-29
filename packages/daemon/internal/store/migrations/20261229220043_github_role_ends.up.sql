-- This table holds GitHub role steps that the daemon must retire in Cipher.
--
-- Run the way back with every daemon sharing this database stopped, in reverse recorded
-- application order (docs/kubernetes/the-ways-back-a-rollback-runs.md). It removes the stored
-- role steps and pending retirements. Before running it, list the steps in github_role_ends
-- and in claims.github_role (both step and pending.role.step, under agent_secrets_enrollment).
-- With the daemon's launcher proof for each enrollment, send PUT /v1/enrollments/{id}/github-role-step
-- with {"step":"<step>","active":false}. Check for HTTP 204 or HTTP 410 GITHUB_ROLE_ENROLLMENT_ENDED
-- for each step before dropping the tables.
--
-- begin;
-- drop trigger if exists claims_github_role_changed on claims;
-- drop trigger if exists claims_github_role_deleted on claims;
-- drop trigger if exists github_role_ends_tree_fence on github_role_ends;
-- drop trigger if exists github_role_ends_truncate_fence on github_role_ends;
-- drop function if exists legion_follow_github_role();
-- alter table claims drop column if exists github_role;
-- drop table if exists github_role_ends;
-- delete from schema_version where version = 20261229220043;
-- commit;
create table github_role_ends (
    project text not null,
    tree text not null,
    enrollment uuid not null,
    step text not null,
    primary key (project, enrollment, step)
);

create trigger github_role_ends_tree_fence after insert or update or delete on github_role_ends
  for each row execute function legion_tree_fence('tree', 'tree');
create trigger github_role_ends_truncate_fence before truncate on github_role_ends
  for each statement execute function legion_tree_fence();

alter table claims add column github_role jsonb;

create function legion_follow_github_role() returns trigger language plpgsql as $$
declare
    kept_step text;
    kept_pending_step text;
begin
    if tg_op <> 'DELETE' then
        if new.github_role is not null and (
            new.locator->>'incarnation' is distinct from new.github_role->>'incarnation' or
            new.session is distinct from new.github_role->>'session' or
            new.role is distinct from new.github_role->>'claimRole' or
            new.state not in ('registered', 'ready', 'working', 'idle') or
            new.process_ended_at is not null
        ) then
            new.github_role := null;
        end if;
        if old.agent_secrets_enrollment is not distinct from new.agent_secrets_enrollment then
            kept_step := new.github_role->>'step';
            kept_pending_step := new.github_role#>>'{pending,role,step}';
        end if;
    end if;

    if old.agent_secrets_enrollment is not null and old.github_role is not null then
        insert into github_role_ends (project, tree, enrollment, step)
            select old.project, old.tree, old.agent_secrets_enrollment::uuid, prior.step
            from (values (old.github_role->>'step'), (old.github_role#>>'{pending,role,step}')) as prior(step)
            where prior.step <> '' and prior.step is distinct from kept_step
                and prior.step is distinct from kept_pending_step
            on conflict do nothing;
    end if;
    if tg_op = 'DELETE' then
        return old;
    end if;
    return new;
end;
$$;

create trigger claims_github_role_changed before update of github_role, locator, session, role, state, process_ended_at, agent_secrets_enrollment on claims
  for each row when (old.github_role is not null or new.github_role is not null) execute function legion_follow_github_role();
create trigger claims_github_role_deleted before delete on claims
  for each row when (old.github_role is not null) execute function legion_follow_github_role();
