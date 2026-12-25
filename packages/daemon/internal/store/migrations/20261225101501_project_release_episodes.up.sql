-- begin;
-- delete from outbox where kind = 'release_disposition';
-- drop index if exists project_releases_current;
-- alter table project_releases drop column if exists owner, drop column if exists state;
-- delete from schema_version where version = 20261225101501;
-- commit;
alter table project_releases
  add column owner text not null default 'operator',
  add column state text not null default 'active';

update project_releases set state = case
  when finished_at is null then 'suspended'
  when coalesce(result->>'failure', '') <> '' then 'failed'
  when jsonb_path_exists(result, '$.sandboxes[*] ? (@.outcome == "left" || @.outcome == "waiting")') then 'needs_operator'
  else 'completed'
end
where finished_at is not null or ended_at is not null;

create index project_releases_current on project_releases (project, id desc);
