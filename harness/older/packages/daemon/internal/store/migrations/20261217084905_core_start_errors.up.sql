-- Keep only an actual failed attempt of this exact owed start. Outbox's last_error may be
-- inherited when one pending start replaces another, so it is not provenance for this record.
-- A previous release cannot read these diagnostics. With daemons stopped, export any rows
-- operators need before rolling back; dropping the table loses them. The way back is:
--
-- begin;
-- drop table if exists core_start_errors;
-- delete from schema_version where version = 20261217084905;
-- commit;
create table core_start_errors (
    project text not null check (project <> ''),
    issue text not null check (issue <> ''),
    generation bigint not null check (generation > 0),
    owed_effect bigint not null check (owed_effect > 0),
    last_error text not null,
    updated_at timestamptz not null default now(),
    primary key (project, issue, generation, owed_effect)
);
