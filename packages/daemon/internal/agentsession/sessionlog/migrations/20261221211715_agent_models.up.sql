alter table sessions
    add column agent_models text[],
    add constraint sessions_agent_models_follow_pinned_definition check (
        agent_models is null or (
            cardinality(agent_models) > 0
            and not client_definition
            and agent_digest <> ''
            and agent_definition_path <> ''
        )
    );
