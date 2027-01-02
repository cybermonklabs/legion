-- An update that leaves each recorded fact of a token as it is writes no fact and takes no lock. The lock is one for the
-- whole database, held to the end of the transaction, and each token request that names its session's path writes its
-- token a second time.
-- The function keeps its owner, its privileges and its triggers. The broker's schema is not in its search path, because a
-- function there whose arguments fit better than a built-in one's would run in its place.
do $do$
begin
  execute format($create$
create or replace function %1$I.keep_oauth_token_facts() returns trigger
  language plpgsql security definer set search_path = pg_catalog, pg_temp as $body$
declare
  issued timestamptz := '-infinity';
  named text[];
begin
  if tg_op = 'TRUNCATE' then
    raise exception 'a row of %% is the only record of what its token was issued for, and a truncate keeps none of it', tg_table_name
      using errcode = 'check_violation';
  end if;
  if tg_op = 'UPDATE' then
    if (new.request ->> 'requestedAt') is not distinct from (old.request ->> 'requestedAt')
      and (new.request #>> '{session,extra,session}') is not distinct from (old.request #>> '{session,extra,session}')
      and (new.request #>> '{session,extra,person}') is not distinct from (old.request #>> '{session,extra,person}')
      and (new.request #>> '{session,extra,service}') is not distinct from (old.request #>> '{session,extra,service}')
      and (new.request #>> '{session,extra,held_for}') is not distinct from (old.request #>> '{session,extra,held_for}')
      and (new.request #>> '{session,extra,project_scope}') is not distinct from (old.request #>> '{session,extra,project_scope}')
      and (new.request #>> '{session,extra,projects}') is not distinct from (old.request #>> '{session,extra,projects}') then
      return null;
    end if;
  end if;
  begin
    issued := coalesce((old.request ->> 'requestedAt')::timestamptz, issued);
  exception when data_exception then
    null;
  end;
  if old.request #>> '{session,extra,projects}' is not null then
    named := array(select distinct project collate "C" from unnest(string_to_array(old.request #>> '{session,extra,projects}', ' ')) project
      where project <> '' order by 1);
  end if;
  perform pg_advisory_xact_lock(hashtextextended('oauth token facts', 0));
  insert into %1$I.oauth_token_facts as kept (facts_sha256, session, person, service, held_for, project_scope, projects, first_token_at)
  select sha256(convert_to(jsonb_build_array(session, person, service, held_for, project_scope, projects)::text, 'UTF8')), facts.*, issued
  from (values (
    old.request #>> '{session,extra,session}',
    old.request #>> '{session,extra,person}',
    old.request #>> '{session,extra,service}',
    old.request #>> '{session,extra,held_for}',
    old.request #>> '{session,extra,project_scope}',
    named)) facts (session, person, service, held_for, project_scope, projects)
  on conflict (facts_sha256) do update
    set first_token_at = excluded.first_token_at where excluded.first_token_at < kept.first_token_at;
  return null;
end
$body$
$create$, current_schema());
end
$do$;
