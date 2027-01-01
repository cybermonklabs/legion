-- A link's version survives its removal. A Dispatch read can then tell a link that was
-- absent all along from one that another issue took and removed while the read was in flight.
-- The trigger also records changes made by a previous release during a rollback.
--
-- Run the way back with the daemon stopped. It drops only these versions.
--
-- begin;
-- drop trigger if exists pull_request_link_version on pull_request_links;
-- drop function if exists legion_advance_pull_request_link_version();
-- drop table if exists pull_request_link_versions;
-- delete from schema_version where version = 20270101001601;
-- commit;
create table pull_request_link_versions (
    repo text not null,
    number integer not null,
    version bigint not null,
    primary key (repo, number)
);

-- A version can outlive its link and can move between trees, so no one tree owns its row.
create trigger pull_request_link_versions_tree_fence
    after insert or update or delete on pull_request_link_versions
    for each row execute function legion_tree_fence('exclusive');
create trigger pull_request_link_versions_truncate_fence
    before truncate on pull_request_link_versions
    for each statement execute function legion_tree_fence();

create function legion_advance_pull_request_link_version() returns trigger language plpgsql as $$
declare
    old_repo text;
    old_number integer;
    new_repo text;
    new_number integer;
begin
    if tg_op <> 'INSERT' then
        old_repo := lower(old.repo);
        old_number := old.number;
    end if;
    if tg_op <> 'DELETE' then
        new_repo := lower(new.repo);
        new_number := new.number;
    end if;
    if tg_op = 'UPDATE' then
        if old_repo = new_repo and old_number = new_number and old.issue = new.issue then
            return null;
        end if;
    end if;

    insert into pull_request_link_versions (repo, number, version)
    select distinct keys.repo, keys.number, 1
    from (values (old_repo, old_number), (new_repo, new_number)) as keys(repo, number)
    where keys.repo is not null
    order by keys.repo, keys.number
    on conflict (repo, number) do update set version = pull_request_link_versions.version + 1;
    return null;
end;
$$;

-- Install the trigger before the backfill so the migration holds the link table's lock
-- until existing links have versions and every subsequent write advances them.
create trigger pull_request_link_version
    after insert or update of issue, repo, number or delete on pull_request_links
    for each row execute function legion_advance_pull_request_link_version();

insert into pull_request_link_versions (repo, number, version)
select lower(repo), number, 1 from pull_request_links;
