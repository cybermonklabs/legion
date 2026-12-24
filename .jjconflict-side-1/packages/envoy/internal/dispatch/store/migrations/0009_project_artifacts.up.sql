-- 0009_project_artifacts.up.sql
-- replaces: 0009_project_artifacts.up.sql sha256:d518e82f7a8e38dec26be79b4f7b3785f207cfd2225f6d704ab0f9a104a1ba25
-- Artifact references are derived from source text. Invalid targets are removed
-- during migration and re-derived when their source is next written.
--
-- The migration reports how many malformed `refs` rows it deletes if it deletes any. Its explicit
-- precheck raises before a migration record or schema change if an existing artifact has no owning
-- issue, which aborts server boot. On success it backfills each artifact's `project_key` and adds
-- its stored generated `ref_key`.
do $$
declare
  bad record;
  removed integer;
begin
  delete from refs
  where to_kind = 'artifact'
    and to_id !~ '^[A-Z][A-Z0-9]{1,9}(-[1-9][0-9]*)?/[a-z0-9]+(-[a-z0-9]+)*$';
  get diagnostics removed = row_count;
  if removed > 0 then
    raise notice '0009_project_artifacts removed % malformed artifact reference rows', removed;
  end if;
  select a.id into bad from artifacts a left join issues i on i.key = a.issue_key where i.key is null limit 1;
  if found then
    raise exception 'artifact % has no issue', bad.id;
  end if;
end $$;

alter table artifacts add column project_key text references projects(key);
update artifacts a set project_key = i.project_key from issues i where i.key = a.issue_key;
alter table artifacts alter column project_key set not null;
alter table artifacts alter column issue_key drop not null;
alter table artifacts drop constraint artifacts_issue_key_slug_key;
alter table artifacts add column ref_key text generated always as (coalesce(issue_key, project_key) || '/' || slug) stored;
alter table artifacts add constraint artifacts_ref_key_key unique (ref_key);
alter table artifacts add column last_seq integer not null default 0;
alter table artifacts add constraint artifacts_primary_has_issue check (not is_primary or issue_key is not null);

alter table asks alter column issue_key drop not null;
alter table asks add column artifact_id uuid references artifacts(id);
alter table asks add constraint asks_one_owner check ((issue_key is null) <> (artifact_id is null));
create index asks_open_artifact on asks (artifact_id) where state = 'open' and artifact_id is not null;

alter table comments alter column issue_key drop not null;
alter table comments add column artifact_id uuid references artifacts(id);
alter table comments add constraint comments_one_owner check ((issue_key is null) <> (artifact_id is null));

alter table events alter column issue_key drop not null;
alter table events add column artifact_id uuid references artifacts(id);
alter table events add constraint events_one_owner check ((issue_key is null) <> (artifact_id is null));
alter table events add constraint events_artifact_id_seq_key unique (artifact_id, seq);
