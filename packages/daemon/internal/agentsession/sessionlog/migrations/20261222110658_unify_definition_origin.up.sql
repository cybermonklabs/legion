-- Preserve provenance on databases that have already run the extension migrations.
update sessions
set definition_origin = case when client_definition then 'embedded:' || agent else agent_definition_path end,
    definition_digest = agent_digest
where definition_origin = '' and agent_digest <> ''
  and (client_definition or agent_definition_path <> '');

alter table sessions
    drop constraint sessions_agent_models_follow_pinned_definition,
    drop constraint sessions_client_definition_has_digest,
    drop column client_definition,
    drop column agent_definition_path,
    add constraint sessions_agent_models_follow_pinned_definition check (
        agent_models is null or (
            cardinality(agent_models) > 0
            and agent_digest <> ''
            and definition_digest = agent_digest
            and definition_origin like '/%'
        )
    );
