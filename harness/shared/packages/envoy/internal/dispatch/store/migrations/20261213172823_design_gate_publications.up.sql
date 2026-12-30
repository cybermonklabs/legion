create table design_gate_publications (
    issue text primary key references issues(key) on delete cascade,
    published_at timestamptz not null,
    open boolean,
    open_present boolean not null default false
);
