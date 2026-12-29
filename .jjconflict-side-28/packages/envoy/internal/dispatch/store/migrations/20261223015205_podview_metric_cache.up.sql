-- Record a refresh attempt before it calls BigQuery, so a failed or interrupted scan still counts against the deployment's cadence.
-- Neither table changes any read or write of an earlier Dispatch build.
create table podview_metric_refreshes (
    metric text primary key,
    attempted_at timestamptz not null default '-infinity',
    held_until timestamptz not null default '-infinity'
);

insert into podview_metric_refreshes (metric) values ('spend'), ('turns');

create table podview_metric_cache (
    metric text not null,
    session_id text not null,
    asked_at timestamptz not null,
    source text,
    read_at timestamptz,
    spend_usd double precision,
    last_turn_at timestamptz,
    primary key (metric, session_id)
);
