-- replaces: 20261224024627_artifact_versions_file_text_trigger.up.sql sha256:3858fcfe5f8c70ac3e103e8c8695875768a7207f74b1ca31e5a08058767c37a7
set local lock_timeout = '500ms';

create function artifact_versions_file_text() returns trigger language plpgsql as $$
begin
  if exists (select from artifacts a where a.id = new.artifact_id and a.kind = 'file' and a.session_id is null) then
    insert into file_text as f (artifact_id, number, state, text, owed_at, claimed_at, failures)
    values (new.artifact_id, new.number, 'pending', null, now(), null, 0)
    on conflict (artifact_id) do update
      set number = excluded.number, state = 'pending', text = null, owed_at = excluded.owed_at, claimed_at = null, failures = 0
      where f.number <= excluded.number;
  end if;
  return null;
end $$;

create trigger artifact_versions_file_text after insert on artifact_versions
  for each row when (new.markdown is null) execute function artifact_versions_file_text();

insert into file_text (artifact_id, number, state, owed_at)
select a.id, latest.number, 'pending', latest.created_at
  from artifacts a
  cross join lateral (
    select v.number, v.created_at
      from artifact_versions v
     where v.artifact_id = a.id
     order by v.number desc
     limit 1) latest
 where a.kind = 'file' and a.session_id is null;
