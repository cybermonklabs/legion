alter table oauth_actor_bindings
    add column bootstrap_route text not null default '' check (bootstrap_route in ('', 'google', 'actor')),
    add column credential_kind text not null default '' check (credential_kind in ('', 'session', 'launcher')),
    add column credential_person text not null default '',
    add column credential_projects text[] not null default '{}',
    add column expires_at timestamptz;

update oauth_actor_bindings set bootstrap_route = 'google' where bootstrapped;

create unique index oauth_actor_bindings_live_actor_idx on oauth_actor_bindings (actor_uid, thumbprint)
    where ended_at is null;
