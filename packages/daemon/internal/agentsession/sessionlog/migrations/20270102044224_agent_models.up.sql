-- A bundle child whose definition names no models keeps its parent's selectors. Only a child that
-- runs a pinned deployment definition can carry them.
alter table sessions
    add column agent_models text[],
    add constraint sessions_agent_models_follow_pinned_definition check (
        agent_models is null or (
            cardinality(agent_models) > 0
            and agent_digest <> ''
            and definition_digest = agent_digest
            and definition_origin like '/%'
        )
    );
