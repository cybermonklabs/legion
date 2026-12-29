\set ON_ERROR_STOP on
begin;
delete from public.dashboard_build_assets;
delete from public.dashboard_assets;
delete from public.dashboard_builds;
delete from public.schema_migrations where version = (select max(version) from public.schema_migrations);
commit;
do $$
declare
  migrations bigint;
  published bigint;
begin
  select count(*) into migrations from public.schema_migrations;
  if migrations = 0 then
    raise exception 'the two-builds archive records no migration, so its database is not migrated '
      'and its servers would answer on an empty schema';
  end if;
  select (select count(*) from public.dashboard_build_assets)
    + (select count(*) from public.dashboard_assets)
    + (select count(*) from public.dashboard_builds) into published;
  if published <> 0 then
    raise exception 'the two-builds archive holds % published dashboard row(s), so its servers '
      'would not publish their assets as they do from an empty database', published;
  end if;
end
$$;
