-- A bundle child whose definition names no models keeps its parent's selectors. Only a child that
-- runs a pinned deployment definition can carry them. The branch slice's fork migration makes the
-- same column and check when it runs first, so each part is skipped when it exists.
alter table sessions add column if not exists agent_models text[];

do $$
begin
    if not exists (select 1 from pg_catalog.pg_constraint
        where conrelid = 'sessions'::regclass and conname = 'sessions_agent_models_follow_pinned_definition') then
        alter table sessions add constraint sessions_agent_models_follow_pinned_definition check (
            agent_models is null or (
                cardinality(agent_models) > 0
                and agent_digest <> ''
                and definition_digest = agent_digest
                and definition_origin like '/%'
            )
        );
    end if;
end
$$;
