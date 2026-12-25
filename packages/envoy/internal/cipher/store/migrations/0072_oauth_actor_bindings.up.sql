-- packages/envoy/internal/cipher/store/migrations/0072_oauth_actor_bindings.up.sql
-- Each actor binding is one grant row: its registrar, under that registrar's owner name, granted
-- the key thumbprint the session's person, project scope and projects for one generation.
-- Registration checks the grant against the registrar's authority once
-- (oauth.Provider.RegisterActorBinding); issuance and renewal read it from the row, never from the
-- settings, so a settings change leaves a live grant as registered until its generation ends.
-- A row that an end wrote before the generation's registration arrived names no key and grants
-- nothing: it only fences that generation. The check holds every row with a key to a whole grant.
create table oauth_actor_bindings (
    id uuid primary key,
    session text not null,
    actor_uid text not null,
    generation bigint not null check (generation > 0),
    registrar text not null,
    owner text not null,
    thumbprint text not null,
    person text not null,
    project_scope text not null,
    projects text[] not null,
    bootstrapped boolean not null default false,
    ended_at timestamptz,
    unique (session, generation),
    check (thumbprint = '' or (person <> '' and project_scope <> '' and cardinality(projects) > 0
        and array_position(projects, null) is null))
);

create unique index oauth_actor_bindings_live_session_idx on oauth_actor_bindings (session)
    where ended_at is null;

create table oauth_actor_access_tokens (
    binding_id uuid not null references oauth_actor_bindings (id),
    signature text primary key references oauth_access_tokens (signature) on delete cascade
);
create index oauth_actor_access_tokens_binding_idx on oauth_actor_access_tokens (binding_id);
