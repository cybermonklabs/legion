alter table sessions
    add column client_definition boolean not null default false,
    add column agent_definition_path text not null default '',
    add constraint sessions_client_definition_has_digest check (
        not client_definition or (agent_digest <> '' and agent_definition_path = '')
    );

-- Before provenance was recorded only a client request could give a root a pinned definition.
update sessions set client_definition = true where parent_id is null and agent_digest <> '';
