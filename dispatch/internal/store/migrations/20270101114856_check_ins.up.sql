-- replaces: 20270101114856_check_ins.up.sql sha256:940e5c1e69734763c818803d622c780cd14e9a3dd95702b4d586f7e5ce2514cb
-- A database that ran the first text has the same table: only the wait for the locks differs.
--
-- 20270101114856_check_ins.up.sql: the check-in of each issue that has one.
--
-- A check-in names one comment thread of its issue, the agent session that gets its prompt there,
-- the prompt and the interval. Only a person's request makes a row. check_ins_one_per_issue holds
-- one check-in for each issue among the rows that are not removed. A removed check-in keeps its row
-- with state 'removed', so its reminders stay in its thread: a removal and a move to another thread
-- leave such a row, and a move inserts the row of the new thread in the same transaction. anchor_at
-- is the time from which the next due time counts: the start, the move, the end of the last pause,
-- the last reopen or the last reminder. session_since is the database's clock at the start of the
-- session's assignment: the start, the owner's change of the session or a takeover of the issue's
-- claim. Only a reminder inserted at or after it counts toward the session's silence, so a change of
-- the session ends the former session's silence, also when the check-in comes back to it.
--
-- The reminders stay in the event log. The check-in's row lock and anchor_at serialize reminders
-- for one due time. The database clock after the lock dates a reminder against posts and assignments.
-- The event log's high ID at creation lets a read skip the older events while the index is building.
--
-- Locks: the foreign keys take SHARE ROW EXCLUSIVE on issues and comments. A post writes comments and
-- then issues, so the file takes both at once or neither, and the runner tries it again. Creating and
-- protecting the new table takes ACCESS EXCLUSIVE on it, and recording its fill takes ROW EXCLUSIVE
-- on key_fills. A release before this one does not name check_ins.
set local lock_timeout = '500ms';
lock table "public"."comments", "public"."issues" in share row exclusive mode nowait;

create table public.check_ins (
  id uuid primary key default gen_random_uuid(),
  issue_key text not null references public.issues(key) on delete cascade,
  thread_id uuid not null references public.comments(id) on delete cascade,
  owner_login text not null,
  session_id text not null check (session_id <> ''),
  session_since timestamptz not null default clock_timestamp(),
  prompt text not null check (length(prompt) between 1 and 4000),
  -- The check allows five values of at most 24, so the column never nears the limit of int.
  -- squawk-ignore prefer-bigint-over-int
  interval_hours int not null check (interval_hours in (1, 2, 4, 12, 24)),
  state text not null check (state in ('active', 'paused', 'removed')),
  anchor_at timestamptz not null,
  event_id_before_creation bigint not null default 0,
  created_at timestamptz not null,
  updated_at timestamptz not null
);

create unique index check_ins_one_per_issue on public.check_ins (issue_key) where state <> 'removed';
create index check_ins_issue on public.check_ins (issue_key);
create index check_ins_session on public.check_ins (session_id) where state <> 'removed';

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, issue_key, thread_id, owner_login, session_id, session_since, prompt, interval_hours, state, anchor_at,
      event_id_before_creation, created_at, updated_at)
      on public.check_ins to dispatch_reader;
  end if;
end
$$;

-- The stored project of a check-in comes from its issue.
alter table "public"."check_ins" add column if not exists "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."check_ins" to dispatch_reader;
  end if;
end
$$;
create or replace function public.check_ins_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.check_ins%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.check_ins_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.check_ins for each row execute function public.check_ins_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.check_ins for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.check_ins_row_security_stamp();
alter table only "public"."check_ins" enable row level security;
create policy dispatch_row_security on "public"."check_ins" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."check_ins" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."check_ins" to dispatch_open using (true) with check (true);

-- Every row is stamped from the first insert, so there is no earlier row for the key fill.
insert into public.key_fills (table_name, started_at, done_at) values ('check_ins', now(), now());
