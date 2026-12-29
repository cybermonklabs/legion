-- A revoke or a deletion of a token can lock the narrowed tokens first and the access tokens after them, so the migration
-- takes both here in that order.
lock table oauth_narrowed_access_tokens, oauth_access_tokens in share row exclusive mode;

create table oauth_token_facts (
  facts_sha256 bytea primary key,
  session text not null,
  person text,
  service text,
  held_for text,
  project_scope text,
  projects text[],
  first_token_at timestamptz not null
);
create index oauth_token_facts_session on oauth_token_facts using hash (session);
comment on table oauth_token_facts is 'What the deleted access tokens of each session were issued for, one row for each distinct set, kept for good. A null says that the token''s row did not hold the claim, so nothing is known of it. An empty text says that the token named none.';
comment on column oauth_token_facts.facts_sha256 is 'The SHA-256 of the JSON array of session, person, service, held_for, project_scope and projects. The set itself is no key: a btree entry holds about 2,700 bytes and nothing bounds a person or a service, so a wider set would fail each deletion of its token, and the sweep with it.';
comment on column oauth_token_facts.held_for is 'The person who held the session name when a machine''s token was issued under it.';
comment on column oauth_token_facts.project_scope is 'What projects means: one of the words of the token''s project_scope claim.';
comment on column oauth_token_facts.projects is 'The projects the token named, sorted, each once. Null: not known. Empty: it named none, and project_scope says whether that is no project or every project its person sees.';
comment on column oauth_token_facts.first_token_at is 'When the first of these tokens was requested. -infinity: a token''s row held no time that reads.';

create table sessions_before_token_facts (
  session text not null,
  principal text
);
create index sessions_before_token_facts_session on sessions_before_token_facts using hash (session);
comment on table sessions_before_token_facts is 'The sessions the broker knew when it began to keep oauth_token_facts, so tokens of theirs can be gone without a fact. One row for each principal that a source named for the session.';
comment on column sessions_before_token_facts.principal is 'The identity as oauth_session_bindings spells it. Null: no source named one for the session.';

-- The function runs with its owner's rights. The broker's schema is not in its search path, because a function there whose
-- arguments fit better than a built-in one's would run in its place.
do $do$
begin
  execute format($create$
create function %1$I.keep_oauth_token_facts() returns trigger
  language plpgsql security definer set search_path = pg_catalog, pg_temp as $body$
declare
  issued timestamptz := '-infinity';
  named text[];
begin
  if tg_op = 'TRUNCATE' then
    raise exception 'a row of %% is the only record of what its token was issued for, and a truncate keeps none of it', tg_table_name
      using errcode = 'check_violation';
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
revoke execute on function keep_oauth_token_facts() from public;

create constraint trigger oauth_access_tokens_facts after delete on oauth_access_tokens
  deferrable initially deferred for each row
  when ((old.request #>> '{session,extra,session}') <> '')
  execute function keep_oauth_token_facts();
create constraint trigger oauth_narrowed_access_tokens_facts after delete on oauth_narrowed_access_tokens
  deferrable initially deferred for each row
  when ((old.request #>> '{session,extra,session}') <> '')
  execute function keep_oauth_token_facts();
create trigger oauth_access_tokens_changed_facts after update of request on oauth_access_tokens for each row
  when ((old.request #>> '{session,extra,session}') <> '')
  execute function keep_oauth_token_facts();
create trigger oauth_narrowed_access_tokens_changed_facts after update of request on oauth_narrowed_access_tokens for each row
  when ((old.request #>> '{session,extra,session}') <> '')
  execute function keep_oauth_token_facts();
create trigger oauth_access_tokens_not_truncated before truncate on oauth_access_tokens
  for each statement execute function keep_oauth_token_facts();
create trigger oauth_narrowed_access_tokens_not_truncated before truncate on oauth_narrowed_access_tokens
  for each statement execute function keep_oauth_token_facts();

-- squawk-ignore require-concurrent-index-creation
create index oauth_access_tokens_session on oauth_access_tokens using hash ((request #>> '{session,extra,session}'));
-- squawk-ignore require-concurrent-index-creation
create index oauth_narrowed_access_tokens_session on oauth_narrowed_access_tokens using hash ((request #>> '{session,extra,session}'));

insert into sessions_before_token_facts (session, principal)
with enrolled (id, session, principal) as (
  select id, session_id, coalesce(
    case kind when 'pod' then split_part(carry_principal, ' ', 1) else carry_principal end,
    case kind when 'pod' then 'account:' || subject end,
    'person:' || operator,
    case when strpos(subject, '#') = 0 and starts_with(runtime_id, subject || '@') then 'google:' || subject end,
    case when subject ~ '^[^#]+#' then 'google:' || regexp_replace(split_part(subject, '#', 1), '(.)@[^@]*/[^@]*$', '\1') end)
  from enrollments
), known (session, principal) as (
  select session, principal from oauth_session_bindings
  union all
  select session, principal from approve_grants
  union all
  select session, principal from result_grants
  union all
  select session_name, 'account:' || verified_account from pod_session_registrars
  union all
  select session, null from oauth_pod_sessions
  union all
  select session_name, machine from pane_session_registrars
  union all
  select session, machine from oauth_pane_sessions
  union all
  select session, null from oauth_actor_bindings
  union all
  select session, principal from enrolled
  union all
  select asked.session_id, case when coalesce(enrolled.session, '') in ('', asked.session_id) then enrolled.principal end from requests asked left join enrolled on enrolled.id = asked.enrollment_id
  union all
  select request #>> '{session,extra,session}', nullif(request #>> '{session,username}', '') from oauth_access_tokens
  union all
  select request #>> '{session,extra,session}', nullif(request #>> '{session,username}', '') from oauth_narrowed_access_tokens
  union all
  select request #>> '{session,extra,session}', nullif(request #>> '{session,username}', '') from oauth_refresh_tokens
)
select session, principal from known where session <> '' and principal is not null
union
select session, null from known where session <> '' group by session having count(principal) = 0;
