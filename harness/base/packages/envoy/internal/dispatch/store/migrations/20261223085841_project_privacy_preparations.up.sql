-- Keep privacy preparations and each store's acknowledgement at the revision it observed.
create table project_privacy_preparations (
    project_key text not null references projects(key) on delete cascade,
    revision bigint not null check (revision > 0),
    state text not null check (state in ('preparing', 'cancelled', 'committed')),
    asked_by text not null,
    asked_at timestamptz not null,
    primary key (project_key, revision)
);

create table project_privacy_acks (
    project_key text not null,
    revision bigint not null,
    store text not null,
    held text not null check (held in ('held', 'none')),
    acked_at timestamptz not null,
    primary key (project_key, revision, store),
    foreign key (project_key, revision) references project_privacy_preparations(project_key, revision) on delete cascade
);
