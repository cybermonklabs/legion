alter table oauth_actor_bindings
    drop constraint oauth_actor_bindings_credential_kind_check,
    add column role text not null default '',
    add column launcher_generation bigint not null default 0,
    add constraint oauth_actor_bindings_credential_kind_check check (credential_kind in ('', 'session', 'launcher', 'role')),
    add constraint oauth_actor_bindings_role_shape check (
        (credential_kind <> 'role' and role = '' and launcher_generation = 0) or
        (credential_kind = 'role' and role <> '' and launcher_generation > 0 and cardinality(credential_projects) = 1)
    );

create unique index oauth_actor_bindings_role_generation_idx
    on oauth_actor_bindings (owner, actor_uid, role, generation) where credential_kind = 'role';

create index oauth_actor_bindings_children_idx
    on oauth_actor_bindings (owner, actor_uid, launcher_generation) where credential_kind = 'role' and ended_at is null;
