-- replaces: 0078_numbered_oauth_uses.up.sql sha256:03fb540c6917d00a0482f2f9bc50cc0ecf8d7dfa96ebd27f34c7a9ca3dba3dbf
--
-- Skip v65.8.0 and v65.9.0, which carry the first text. A database that ran it keeps its record and the insert triggers of
-- that text: they number a use in the transaction that issues its credential, so each credential of a session waits there
-- for the token-facts lock, and fails where the record cannot be written. It has no oauth_unnumbered_uses and no
-- number_oauth_uses(), so the broker's turns of numbering fail there and it sends Dispatch no use. The broker accepts such
-- a database and does not repair it.
lock table oauth_narrowed_access_tokens, oauth_access_tokens, result_grants, approve_grants, sessions_before_token_facts in share row exclusive mode;

create function oauth_token_requested_at(raw text) returns timestamptz
  language plpgsql stable set search_path = pg_catalog, pg_temp as $$
begin
  return coalesce(raw::timestamptz, '-infinity');
exception when data_exception then
  return '-infinity';
end
$$;

create temporary table oauth_use_backfill on commit drop as
select 'use'::text as kind, session, null::text as principal, person, service, held_for, project_scope, projects,
  first_token_at, '{}'::text[] as principals
from oauth_token_facts;

-- squawk-ignore ban-drop-constraint
alter table oauth_token_facts drop constraint oauth_token_facts_pkey;
truncate oauth_token_facts;
alter table oauth_token_facts add column number bigint;
alter table oauth_token_facts add column kind text not null default 'use';
alter table oauth_token_facts add column principal text;
alter table oauth_token_facts add column principals text[] not null default '{}';
alter table oauth_token_facts add column use_number bigint;
alter table oauth_token_facts add column own jsonb;
-- squawk-ignore adding-required-field
alter table oauth_token_facts add column payload jsonb not null;
-- squawk-ignore adding-serial-primary-key-field
alter table oauth_token_facts add primary key (number);
-- squawk-ignore require-concurrent-index-creation
create index oauth_token_facts_identity on oauth_token_facts (facts_sha256, number);
-- squawk-ignore require-concurrent-index-creation
create index oauth_token_facts_use_number on oauth_token_facts (use_number) where use_number is not null;
comment on table oauth_token_facts is 'Immutable broker evidence, numbered under the token-facts lock through commit. Nullable claims preserve unknown versus explicit empty. Only an issued_with_yes row establishes issuance on Dispatch confirmation.';
comment on column oauth_token_facts.facts_sha256 is 'Identity digest excluding scope and first-token time. An earlier time appends evidence; no evidence is rewritten.';

create table oauth_token_facts_delivery (
  singleton boolean primary key default true check (singleton),
  confirmed bigint not null default 0 check (confirmed >= 0),
  generation bigint not null default 0,
  effective_on boolean,
  row_rules_since text,
  own_newest bigint not null default 0,
  broker_head bigint not null default 0,
  replay_pending boolean not null default false,
  replay_through bigint not null default 0,
  seal_cursor text not null default '',
  peer_missing_own bigint[] not null default '{}',
  own_complete boolean not null default false,
  broker_complete boolean not null default false
);
insert into oauth_token_facts_delivery default values;

create table oauth_dispatch_own_uses (
  number bigint primary key,
  payload jsonb not null,
  broker_number bigint,
  receipt_pending boolean not null default true
);
create index oauth_dispatch_own_uses_unnumbered on oauth_dispatch_own_uses (number) where broker_number is null;
create index oauth_dispatch_own_uses_unreceipted on oauth_dispatch_own_uses (number) where receipt_pending;
create table oauth_historical_principals (
  number bigint generated always as identity primary key,
  principal_sha256 bytea not null unique,
  principal text not null
);
create table oauth_confirmed_uses (number bigint primary key);
create table oauth_pending_seals (
  session_sha256 bytea primary key,
  session text not null
);
create table oauth_restore_closures (
  session_sha256 bytea primary key,
  session text not null,
  projects text[] not null,
  broker_number bigint
);
create index oauth_restore_closures_unnumbered on oauth_restore_closures (session_sha256) where broker_number is null;
create table oauth_use_restores (
  name text primary key,
  database_said_on boolean not null
);
comment on table oauth_use_restores is 'What the restored database itself last said about the row rules, kept with the first page of a restore, since that page then turns them on.';
create table oauth_use_restore_steps (
  id text primary key,
  input jsonb not null,
  closed text[] not null
);

create table oauth_use_costs (
  number bigint primary key,
  first_at timestamptz not null,
  issued_at timestamptz,
  confirmed_at timestamptz,
  sealed boolean not null,
  person boolean not null,
  service boolean not null,
  project boolean not null,
  refused boolean not null default false,
  counted boolean not null default false,
  measured boolean not null default false
);
create index oauth_use_costs_uncounted on oauth_use_costs (number) where sealed and not counted;
create index oauth_use_costs_confirmed on oauth_use_costs (number) where confirmed_at is not null;

create table oauth_unnumbered_uses (
  place bigint generated always as identity primary key,
  kind text not null default 'use',
  session text not null,
  principal text,
  person text,
  service text,
  held_for text,
  project_scope text,
  projects text[],
  first_token_at timestamptz not null,
  principals text[] not null default '{}',
  keep_earlier boolean not null default false,
  problem text
);
comment on table oauth_unnumbered_uses is 'The uses that have no number in oauth_token_facts yet. The insert of a credential writes one row, and number_oauth_uses deletes it with the number.';
comment on column oauth_unnumbered_uses.place is 'The order in which the uses get their numbers. A row that got none takes a new place behind the others.';
comment on column oauth_unnumbered_uses.problem is 'Why the last attempt gave the use no number. Null: there was none.';

create function oauth_use_projects(extra jsonb) returns text[]
  language sql stable set search_path = pg_catalog, pg_temp as $$
  select case when extra -> 'projects' is null or extra -> 'projects' = 'null'::jsonb then null
    when jsonb_typeof(extra -> 'projects') = 'array' then
      array(select distinct value collate "C" from jsonb_array_elements_text(extra -> 'projects') value where value <> '' order by 1)
    else array(select distinct value collate "C" from unnest(string_to_array(extra ->> 'projects', ' ')) value where value <> '' order by 1)
  end
$$;

create function lock_oauth_token_facts() returns void
  language plpgsql security definer set search_path = pg_catalog, pg_temp as $$
begin
  if current_setting('lock_timeout')::interval not between '1 millisecond' and '7 seconds' then
    perform set_config('lock_timeout', '7s', true);
  end if;
  if current_setting('idle_in_transaction_session_timeout')::interval not between '1 millisecond' and '5 seconds' then
    perform set_config('idle_in_transaction_session_timeout', '5s', true);
  end if;
  perform pg_advisory_xact_lock(hashtextextended('oauth token facts', 0::bigint));
end
$$;
comment on function lock_oauth_token_facts() is 'Every credential of a session takes this one lock, so a holder that stops ends after 5 seconds, and a waiter gives its connection back after 7. A shorter limit of the connection itself stays, and a longer one does not.';

do $define$
begin
  execute format($create$
create function %1$I.oauth_use_digest(p jsonb) returns bytea
  language plpgsql stable set search_path = pg_catalog, pg_temp as $body$
begin
  return sha256(convert_to((p - 'number' - 'project_scope' - 'first_token_at')::text, 'UTF8'));
end
$body$
$create$, current_schema());
  execute format($create$
create function %1$I.oauth_use_row(p jsonb) returns %1$I.oauth_token_facts
  language plpgsql stable set search_path = pg_catalog, pg_temp as $body$
declare
  fact %1$I.oauth_token_facts;
begin
  fact := jsonb_populate_record(null::%1$I.oauth_token_facts, p - 'first_token_at');
  fact.first_token_at := %1$I.oauth_token_requested_at(p ->> 'first_token_at');
  fact.facts_sha256 := %1$I.oauth_use_digest(p);
  fact.payload := p;
  return fact;
end
$body$
$create$, current_schema());
  execute format($create$
create function %1$I.oauth_use_issued(recorded bigint) returns boolean
  language plpgsql stable security definer set search_path = pg_catalog, pg_temp set enable_seqscan = off as $body$
declare
  used %1$I.oauth_token_facts;
begin
  select * into strict used from %1$I.oauth_token_facts where number = recorded;
  return exists(select from %1$I.oauth_token_facts issued
      where issued.facts_sha256 = %1$I.oauth_use_digest(used.payload || '{"kind":"issued_without_yes"}'))
    or exists(select from %1$I.oauth_token_facts same join %1$I.oauth_token_facts issued on issued.use_number = same.number
      where same.facts_sha256 = used.facts_sha256 and issued.kind in ('issued_with_yes','issued_with_coverage'));
end
$body$
$create$, current_schema());
  execute format($create$
create function %1$I.append_oauth_use(p jsonb, keep_earlier boolean default true) returns bigint
  language plpgsql security definer set search_path = pg_catalog, pg_temp set enable_seqscan = off as $body$
declare
  fresh %1$I.oauth_token_facts;
  existing record;
  next_number bigint;
  named text[];
  accounts text[];
begin
  if coalesce(p ->> 'session', '') = '' and not (p ->> 'kind' = 'dispatch_own'
      and p #>> '{own,kind}' = 'restore_closed' and p #>> '{own,session_sha256}' ~ '^[0-9a-f]{64}$') then
    return 0;
  end if;
  perform %1$I.lock_oauth_token_facts();
  if p -> 'projects' <> 'null'::jsonb then
    named := array(select distinct value collate "C" from jsonb_array_elements_text(p -> 'projects') value where value <> '' order by 1);
  end if;
  accounts := array(select distinct value collate "C" from jsonb_array_elements_text(coalesce(p -> 'principals', '[]')) value where value is not null order by 1);
  p := p || jsonb_build_object('number',0,'projects',named,'principals',accounts,
    'covered_by',coalesce(p -> 'covered_by','[]'::jsonb));
  fresh := %1$I.oauth_use_row(p);
  select number, first_token_at into existing from %1$I.oauth_token_facts
    where facts_sha256 = fresh.facts_sha256 order by first_token_at, number desc limit 1;
  if found and (existing.first_token_at <= fresh.first_token_at or not keep_earlier) then
    return existing.number;
  end if;
  select greatest(coalesce(max(number),0) + 1, floor(extract(epoch from clock_timestamp()) * 1000000)::bigint,
      (select broker_head + 1 from %1$I.oauth_token_facts_delivery where singleton))
    into next_number from %1$I.oauth_token_facts;
  fresh.number := next_number;
  fresh.payload := p || jsonb_build_object('number',next_number);
  insert into %1$I.oauth_token_facts values (fresh.*);
  return next_number;
end
$body$
$create$, current_schema());
  execute format($create$
create function %1$I.record_oauth_use(p_session text,p_principal text,p_person text,p_service text,p_held_for text,
    p_scope text,p_projects text[],p_issued timestamptz,p_kind text default 'use',p_principals text[] default '{}',keep_earlier boolean default true)
  returns bigint language sql security definer set search_path = pg_catalog, pg_temp as $body$
  select %1$I.append_oauth_use(jsonb_build_object('number',0,'kind',p_kind,'session',p_session,'principal',p_principal,
    'person',p_person,'service',p_service,'held_for',p_held_for,'project_scope',p_scope,'projects',p_projects,
    'first_token_at',case when isfinite(p_issued) and extract(year from p_issued) between 1 and 9999 then
      (to_jsonb(p_issued at time zone 'UTC') #>> '{}') || 'Z' end,
    'principals',coalesce(p_principals,'{}'::text[]),'use_number',null,'own',null,'covered_by','[]'::jsonb),keep_earlier)
$body$
$create$, current_schema());
  execute format($create$
create function %1$I.retain_oauth_historical_principals() returns trigger
  language plpgsql security definer set search_path = pg_catalog, pg_temp as $body$
declare
  account text;
  retained text;
  digest bytea;
begin
  if new.kind <> 'before_records' then return new; end if;
  for account in select value from unnest(new.principals) value where value <> '' loop
    digest := sha256(convert_to(account,'UTF8'));
    insert into %1$I.oauth_historical_principals(principal_sha256,principal)
      values(digest,account) on conflict(principal_sha256) do nothing;
    select principal into retained from %1$I.oauth_historical_principals where principal_sha256=digest;
    if convert_to(retained,'UTF8') is distinct from convert_to(account,'UTF8') then
      raise exception 'historical principal digest has another identity' using errcode = 'check_violation';
    end if;
  end loop;
  return new;
end
$body$
$create$, current_schema());
  execute format($create$
create function %1$I.keep_issued_oauth_use(p_session text,p_principal text,p_person text,p_service text,p_held_for text,
    p_scope text,p_projects text[],p_issued timestamptz,keep_earlier boolean default true)
  returns bigint language plpgsql security definer set search_path = pg_catalog, pg_temp set enable_seqscan = off as $body$
declare
  recorded bigint;
begin
  recorded := %1$I.record_oauth_use(p_session,p_principal,p_person,p_service,p_held_for,p_scope,p_projects,p_issued,'use','{}',keep_earlier);
  if recorded = 0 or %1$I.oauth_use_issued(recorded) then
    return recorded;
  end if;
  if not keep_earlier then
    recorded := %1$I.record_oauth_use(p_session,p_principal,p_person,p_service,p_held_for,p_scope,p_projects,p_issued);
  end if;
  perform %1$I.append_oauth_use(payload || '{"kind":"issued_without_yes"}') from %1$I.oauth_token_facts where number = recorded;
  return recorded;
end
$body$
$create$, current_schema());
  execute format($create$
create or replace function %1$I.keep_oauth_token_facts() returns trigger
  language plpgsql security definer set search_path = pg_catalog, pg_temp as $body$
declare
  stored jsonb;
  extra jsonb;
begin
  if tg_op = 'TRUNCATE' then
    raise exception 'credential uses are never truncated' using errcode = 'check_violation';
  end if;
  if tg_op = 'UPDATE' then
    stored := new.request;
    extra := stored #> '{session,extra}';
    perform %1$I.keep_issued_oauth_use(extra ->> 'session',stored #>> '{session,username}',extra ->> 'person',extra ->> 'service',extra ->> 'held_for',
      extra ->> 'project_scope',%1$I.oauth_use_projects(extra),%1$I.oauth_token_requested_at(stored ->> 'requestedAt'));
  end if;
  stored := old.request;
  extra := stored #> '{session,extra}';
  perform %1$I.keep_issued_oauth_use(extra ->> 'session',stored #>> '{session,username}',extra ->> 'person',extra ->> 'service',extra ->> 'held_for',
    extra ->> 'project_scope',%1$I.oauth_use_projects(extra),%1$I.oauth_token_requested_at(stored ->> 'requestedAt'));
  return null;
end
$body$
$create$, current_schema());
  execute format($create$
create function %1$I.mark_oauth_use() returns trigger
  language plpgsql security definer set search_path = pg_catalog, pg_temp as $body$
declare
  extra jsonb;
begin
  if tg_table_name in ('result_grants','approve_grants') then
    insert into %1$I.oauth_unnumbered_uses (session,principal,person,service,held_for,project_scope,projects,first_token_at)
    values (new.session,new.principal,new.extra ->> 'person',new.extra ->> 'service',new.extra ->> 'held_for',
      new.extra ->> 'project_scope',%1$I.oauth_use_projects(new.extra),new.created_at);
    return null;
  end if;
  extra := new.request #> '{session,extra}';
  insert into %1$I.oauth_unnumbered_uses (session,principal,person,service,held_for,project_scope,projects,first_token_at)
  values (extra ->> 'session',new.request #>> '{session,username}',extra ->> 'person',extra ->> 'service',extra ->> 'held_for',
    extra ->> 'project_scope',%1$I.oauth_use_projects(extra),%1$I.oauth_token_requested_at(new.request ->> 'requestedAt'));
  return null;
end
$body$
$create$, current_schema());
  execute format($create$
create function %1$I.number_oauth_uses(at_most integer, out numbered_session text, out numbered bigint) returns setof record
  language plpgsql security definer set search_path = pg_catalog, pg_temp set enable_seqscan = off as $body$
declare
  marked %1$I.oauth_unnumbered_uses;
  newest bigint;
begin
  if not exists(select from %1$I.oauth_unnumbered_uses) then return; end if;
  perform %1$I.lock_oauth_token_facts();
  lock table %1$I.oauth_token_facts in row exclusive mode;
  select coalesce(max(number),0) into newest from %1$I.oauth_token_facts;
  for marked in select * from %1$I.oauth_unnumbered_uses order by place limit at_most loop
    begin
      if marked.kind = 'use' then
        numbered := %1$I.keep_issued_oauth_use(marked.session,marked.principal,marked.person,marked.service,marked.held_for,
          marked.project_scope,marked.projects,marked.first_token_at,marked.keep_earlier);
      else
        numbered := %1$I.record_oauth_use(marked.session,marked.principal,marked.person,marked.service,marked.held_for,
          marked.project_scope,marked.projects,marked.first_token_at,marked.kind,marked.principals);
      end if;
      delete from %1$I.oauth_unnumbered_uses where place = marked.place;
      if numbered > newest then
        newest := numbered;
        if not marked.keep_earlier then
          numbered_session := marked.session;
          return next;
        end if;
      end if;
    exception when others then
      update %1$I.oauth_unnumbered_uses set place = default, problem = sqlerrm where place = marked.place;
    end;
  end loop;
end
$body$
$create$, current_schema());
end
$define$;
revoke execute on function lock_oauth_token_facts() from public;
revoke execute on function oauth_use_digest(jsonb) from public;
revoke execute on function oauth_use_row(jsonb) from public;
revoke execute on function oauth_use_issued(bigint) from public;
revoke execute on function append_oauth_use(jsonb,boolean) from public;
revoke execute on function record_oauth_use(text,text,text,text,text,text,text[],timestamptz,text,text[],boolean) from public;
revoke execute on function keep_issued_oauth_use(text,text,text,text,text,text,text[],timestamptz,boolean) from public;
revoke execute on function mark_oauth_use() from public;
revoke execute on function number_oauth_uses(integer) from public;
comment on function oauth_use_issued(bigint) is 'Whether a credential was issued for the identity of the use, under any of its numbers.';
comment on function append_oauth_use(jsonb,boolean) is 'A connection keeps the plans that it made, so without sequential scans a plan from a short record stays right when the record has grown.';
comment on function keep_issued_oauth_use(text,text,text,text,text,text,text[],timestamptz,boolean) is 'It scans no table in sequence, for the reason that append_oauth_use gives. An insertion of a token whose use has an issuance adds no row, even where the token is the older one: its deletion adds the earlier time.';
comment on function number_oauth_uses(integer) is 'Numbers at most so many of oauth_unnumbered_uses, by their places, and returns each use of an insert that was new to the record. A use whose number fails keeps its row, with the problem. It scans no table in sequence, for the reason that append_oauth_use gives.';
revoke execute on function retain_oauth_historical_principals() from public;
create trigger oauth_token_facts_historical_principals before insert on oauth_token_facts
  for each row execute function retain_oauth_historical_principals();

insert into oauth_use_backfill
select 'use',request #>> '{session,extra,session}',request #>> '{session,username}',
  request #>> '{session,extra,person}',request #>> '{session,extra,service}',request #>> '{session,extra,held_for}',
  request #>> '{session,extra,project_scope}',oauth_use_projects(request #> '{session,extra}'),oauth_token_requested_at(request ->> 'requestedAt'),'{}'::text[]
from oauth_access_tokens
union all
select 'use',request #>> '{session,extra,session}',request #>> '{session,username}',
  request #>> '{session,extra,person}',request #>> '{session,extra,service}',request #>> '{session,extra,held_for}',
  request #>> '{session,extra,project_scope}',oauth_use_projects(request #> '{session,extra}'),oauth_token_requested_at(request ->> 'requestedAt'),'{}'
from oauth_narrowed_access_tokens
union all
select 'use',session,principal,extra ->> 'person',extra ->> 'service',extra ->> 'held_for',extra ->> 'project_scope',
  oauth_use_projects(extra),created_at,'{}' from result_grants where expires_at > now()
union all
select 'use',a.session,a.principal,a.extra ->> 'person',a.extra ->> 'service',a.extra ->> 'held_for',a.extra ->> 'project_scope',
  oauth_use_projects(a.extra),a.created_at,'{}' from approve_grants a join launcher_credentials c on c.id=a.credential_id
  where a.expires_at > now() and c.revoked_at is null and c.expires_at > now()
union all
select 'before_records',session,null,null,null,null,null,null,'-infinity',
  coalesce(array_agg(distinct principal order by principal) filter(where principal is not null),'{}')
from sessions_before_token_facts group by session;

insert into oauth_unnumbered_uses (kind,session,principal,person,service,held_for,project_scope,projects,first_token_at,principals,keep_earlier)
select kind,session,principal,person,service,held_for,project_scope,projects,first_token_at,principals,true from (
  select distinct on (kind,session,principal,person,service,held_for,projects,principals) *
  from oauth_use_backfill where session <> ''
  order by kind,session,principal,person,service,held_for,projects,principals,first_token_at,project_scope
) earliest order by first_token_at,session collate "C",project_scope;

create or replace trigger oauth_access_tokens_changed_facts after update of request on oauth_access_tokens for each row
  when (((old.request #>> '{session,extra,session}') <> '' or (new.request #>> '{session,extra,session}') <> '')
    and (old.request ->> 'requestedAt',old.request #>> '{session,username}',old.request #>> '{session,extra,session}',
      old.request #>> '{session,extra,person}',old.request #>> '{session,extra,service}',old.request #>> '{session,extra,held_for}',
      old.request #>> '{session,extra,project_scope}',old.request #>> '{session,extra,projects}') is distinct from
    (new.request ->> 'requestedAt',new.request #>> '{session,username}',new.request #>> '{session,extra,session}',
      new.request #>> '{session,extra,person}',new.request #>> '{session,extra,service}',new.request #>> '{session,extra,held_for}',
      new.request #>> '{session,extra,project_scope}',new.request #>> '{session,extra,projects}'))
  execute function keep_oauth_token_facts();
create or replace trigger oauth_narrowed_access_tokens_changed_facts after update of request on oauth_narrowed_access_tokens for each row
  when (((old.request #>> '{session,extra,session}') <> '' or (new.request #>> '{session,extra,session}') <> '')
    and (old.request ->> 'requestedAt',old.request #>> '{session,username}',old.request #>> '{session,extra,session}',
      old.request #>> '{session,extra,person}',old.request #>> '{session,extra,service}',old.request #>> '{session,extra,held_for}',
      old.request #>> '{session,extra,project_scope}',old.request #>> '{session,extra,projects}') is distinct from
    (new.request ->> 'requestedAt',new.request #>> '{session,username}',new.request #>> '{session,extra,session}',
      new.request #>> '{session,extra,person}',new.request #>> '{session,extra,service}',new.request #>> '{session,extra,held_for}',
      new.request #>> '{session,extra,project_scope}',new.request #>> '{session,extra,projects}'))
  execute function keep_oauth_token_facts();
create trigger oauth_access_tokens_unnumbered_use after insert on oauth_access_tokens
  for each row when ((new.request #>> '{session,extra,session}') <> '') execute function mark_oauth_use();
create trigger oauth_narrowed_access_tokens_unnumbered_use after insert on oauth_narrowed_access_tokens
  for each row when ((new.request #>> '{session,extra,session}') <> '') execute function mark_oauth_use();
create trigger result_grants_unnumbered_use after insert on result_grants
  for each row when (new.session <> '') execute function mark_oauth_use();
create trigger approve_grants_unnumbered_use after insert on approve_grants
  for each row when (new.session <> '') execute function mark_oauth_use();

create function refuse_oauth_use_change() returns trigger language plpgsql set search_path = pg_catalog, pg_temp as $$
begin
  raise exception 'numbered credential use records are immutable' using errcode = 'check_violation';
end
$$;
create trigger oauth_token_facts_append_only before update or delete or truncate on oauth_token_facts
  for each statement execute function refuse_oauth_use_change();
