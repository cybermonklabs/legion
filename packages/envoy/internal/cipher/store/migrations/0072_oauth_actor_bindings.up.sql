create table oauth_actor_bindings (
    id uuid primary key,
    session text not null,
    actor_uid text not null,
    generation bigint not null check (generation > 0),
    registrar text not null,
    owner text not null,
    thumbprint text not null,
    bootstrapped boolean not null default false,
    ended_at timestamptz,
    unique (session, generation)
);

create unique index oauth_actor_bindings_live_session_idx on oauth_actor_bindings (session)
    where ended_at is null;

create table oauth_actor_access_tokens (
    binding_id uuid not null references oauth_actor_bindings (id),
    signature text primary key references oauth_access_tokens (signature) on delete cascade
);
create index oauth_actor_access_tokens_binding_idx on oauth_actor_access_tokens (binding_id);
