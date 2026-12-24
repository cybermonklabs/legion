-- Way back, with every daemon sharing this database stopped. Dispatch retains
-- the facts needed to rebuild the projection after the next upgrade.
--
-- begin;
-- drop index if exists engine_issues_project;
-- alter table engine_issues drop column if exists mode_state,
--     drop column if exists eligible, drop column if exists eligibility_revision,
--     drop column if exists close_basis_holds, drop column if exists basis_revision,
--     drop column if exists created_at;
-- drop table if exists engine_rank;
-- delete from schema_version where version = 20261223113933;
-- commit;

create table engine_rank (
    project text primary key,
    rank_revision bigint not null,
    ordered_keys text[] not null
);

alter table engine_issues
    add column mode_state text not null default '',
    add column eligible boolean not null default false,
    add column eligibility_revision bigint not null default 0,
    add column close_basis_holds boolean not null default false,
    add column basis_revision bigint not null default 0,
    add column created_at timestamptz;

create index engine_issues_project on engine_issues (project);
