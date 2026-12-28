-- 20261201070351_design_news_agents.up.sql — each agent that holds a step of an issue owns its own
-- record of what it took of the approved design.
--
-- Until this migration design_news_told held one `holder` row for each issue, which every session
-- that held the issue's phase read and credited: a delivery to the reviewer cleared what the
-- implementer never took. Now a holder row is the record of one agent: agent is the name of a
-- running step's agent in the issue's generation (record.RunningStep.Agent), and session is the
-- session of that agent's claim the record was written for, "" where none was known yet. The key is
-- (issue, audience, agent). The architect's row is one for each tree root, as before, under agent ""
-- and session "". A holder row under agent "" is the issue's own record: the record of a step of the
-- key owner, whose agent has no name on the issue, and the row this upgrade leaves where no agent
-- held the issue's phase. A holder agent that has no row of its own reads and writes that record
-- (design_news_recipient, below), so it is what a fresh agent starts from when its task names no
-- agent before it (record.Postgres.BaselineAgentTold).
--
-- record.DeliveryNewsItem and record.DeliveryOpening name the agent whose record they raise
-- (`agent` in each item and opening of pending_task_deliveries.design_news and carried_news), so a
-- confirmed credit, standing or final, raises that agent's record and no other. The functions of
-- 20261119203047_design_news that read or write a told row are replaced: design_news_credits and
-- design_news_openings name the agent of each item and opening; design_news_told_in reads every
-- record by issue, audience and agent; and design_news_folded, design_news_opening_settled and
-- design_news_opening_told take the agent. design_news_folded also binds a record written before its
-- agent's session was known to the session of the claim whose turn's result made the credit final.
-- Each replaces the function of 20261119203047 it is named for: the arguments of the three writes
-- change, so their versions of 20261119203047 are dropped, and the result of each of the three reads
-- changes, so each is dropped and created again. The way back below creates each as
-- 20261119203047 wrote it.
--
-- design_news_inherited holds what a fresh agent's record took of the credits that stood on the
-- record it started from (record.Postgres.BaselineAgentTold): for each confirmed delivery whose
-- turn had not run, a copy (carried, in the shape of carried_news) of the items and openings of it
-- that counted on that record, each naming the fresh agent, bound to that delivery's confirmation
-- (claim_token and confirmed_at). design_news_told_in counts the copy on the fresh agent's record
-- while that confirmation stands and its turn has not run, by the one rule of a standing credit that
-- BaselineAgentTold copies by too (design_news_standing); the claim store folds it into that record
-- with the delivery's own credit when the turn's result makes the credit final (settleDesignNews);
-- and a take-back, a second confirmation or the retirement of the delivery ends the copy with the
-- credit. So a fresh agent's record follows the record it started from, that record's credits that
-- are not final included, whichever way each ends. A clear of the record deletes its copies with it.
--
-- opening_mark is the mark of the last write of a row's opening, a number of the sequence
-- design_news_opening_marks, so marks are strictly ordered, within one transaction too, and 0 where
-- no write has set the opening. design_news_opening_settled, the settlement of an opening and of a
-- close, stamps the next number on the row it settles. A delivery draws the next number for each
-- rendering of its news when that rendering is first written (pending_task_deliveries.news_mark),
-- and the copy its prompt carried keeps the number of the rendering it copies (carried_mark): the
-- clear a standing credit makes of the opening it carried is read at that number
-- (design_news_told_in), and the row's own mark again once a take-back or a retirement ends the
-- credit, and the fold of the final credit (design_news_opening_told) stamps it. So a prompt first
-- written before another agent's record was settled ranks below that settlement, and one first
-- written after it ranks above it. The render runs in a transaction of its own before that write,
-- so a settlement can commit between the two, and the prompt then clears nothing: an opening is
-- settled on another record only where the gate's told standing flips open (workflow's
-- tellGateMoved), every flip to closed first settles the close on every record (CloseOpenings),
-- which moves each record's opening number, and so an opening a prompt rendered before that
-- settlement carried was settled at an earlier flip and no longer matches its record. A fresh
-- agent's record copies the mark of the record it starts from (record.Postgres.BaselineAgentTold),
-- each copy of a standing credit it inherits is read at that credit's delivery's number, and a
-- write that leaves the opening as it stands stamps nothing. Every row the release before wrote
-- holds 0, and the upgrade then draws a number for the news and for the copy of each pending
-- delivery, so the clear of a standing credit of the release before ranks above the rows of its
-- issue, which are copies of that issue's one row, and the issue reads as that row read. So no two
-- records tie unless they hold one opening: a fresh agent's record and the record it was copied
-- from, or the rows of the release before. An issue that runs no step owes the opening as the
-- record with the highest mark owes it, and records tied at it owe it if any of them owes it
-- (record.OwedNews).
--
-- The upgrade gives each holder row to the agent that holds the issue's phase at the release: the
-- role of the issue's running step at its phase (a phase of Legion's own workers, or a step of a
-- role the deployment defines), and the claim that role's phases row names while the row runs a
-- step of the plan, or the role's own token otherwise. The record takes the agent's name from that
-- token (claim.Token.Cut) and the session its claim records. An issue whose phase no agent holds
-- (accepting, held, waiting on a person or on its children, admitted, done) keeps its row under
-- agent "", the record its next fresh agent starts from. Each holder item and opening of a pending
-- delivery's design_news and carried_news takes the agent of that delivery's own claim_token, never
-- the phase holder's, so a credit standing at the release raises only the record of the agent that
-- received it; that agent gets a record equal to the issue's row, with its claim's session, where
-- it has none. No row is
-- copied to an agent that no delivery and no phase names. An architect's delivery carries the news
-- of each member it holds in accepting in the holder form, which this release reads on the record of
-- the member's accepting step's agent (workflow's acceptingStepAgent): none for the key owner's
-- acceptance, the one acceptance step a plan or a project's default steps may name (plan.Supported),
-- and for a member with no plan rows the architect's role name, which has no record and so reads the
-- issue's (design_news_recipient). So each holder item and opening of an architect's delivery names
-- agent "", the issue's own record, and the architect gets no holder record.
--
-- The release before names each column of design_news_told it writes and reads, and reads a
-- delivery's news by JSON names that leave `agent` out, so it ignores the key that this release
-- adds to each item and opening. It cannot write a told row under this key, so a rollback runs the
-- way back below before it starts.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon on that database stopped, since
-- design_news_told and pending_task_deliveries are one table each for all their projects, and
-- before the release before starts, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1. It drops design_news_inherited first: the release before keeps no copy of a
-- credit, and each credit copied there still stands on its delivery, which the release before
-- reads. It then folds the records of each issue and audience into one row, at the highest version
-- of each document any of them took, owing the opening where any of them owed it, at the highest
-- opening number, and with no credit waiting (unreached): the one row the release before reads for
-- every holder of the issue, as it read it before this release, so an agent whose record took less
-- than another's is read as having taken the other's version, and is never told what it did not
-- take: the roll-forward gives that row to the agent that holds the issue's phase, and every other
-- agent's record starts from it or from the approved versions, so the loss is permanent. The way
-- back then drops the key (issue, audience, agent) and the three columns agent, session and
-- opening_mark of design_news_told, drops each function this migration creates and creates each
-- function it replaced as 20261119203047 wrote it, drops pending_task_deliveries.news_mark and
-- carried_mark and the sequence design_news_opening_marks they are drawn from, and deletes this
-- migration's row, which the roll-forward needs to run this file again. A delivery's items and
-- openings keep their `agent`, which the release before does not read, and the roll-forward names
-- each item by its delivery's claim again, and an architect's by none.
--
-- begin;
-- drop table design_news_inherited;
-- create temporary table design_news_told_back on commit drop as
-- select told.issue, told.audience,
--   coalesce((select jsonb_object_agg(taken.step, taken.version) from (select each.key as step, max(each.value::int) as version
--     from design_news_told other cross join jsonb_each_text(other.versions) each
--     where other.issue = told.issue and other.audience = told.audience group by each.key) taken), '{}'::jsonb) as versions,
--   bool_or(told.opening_owed) as opening_owed, max(told.opening_seq) as opening_seq, max(told.told_at) as told_at
-- from design_news_told told group by told.issue, told.audience;
-- delete from design_news_told;
-- alter table design_news_told drop constraint design_news_told_pkey;
-- alter table design_news_told drop column agent, drop column session, drop column opening_mark;
-- alter table design_news_told add primary key (issue, audience);
-- insert into design_news_told (issue, audience, versions, opening_owed, opening_seq, told_at)
--   select issue, audience, versions, opening_owed, opening_seq, told_at from design_news_told_back;
-- drop function design_news_told_in(text);
-- drop function design_news_standing();
-- drop function design_news_credits(jsonb);
-- drop function design_news_openings(jsonb);
-- drop function design_news_folded(text, text, text, text, jsonb, timestamptz);
-- drop function design_news_opening_settled(text, text, text, boolean);
-- drop function design_news_opening_told(text, text, text, integer, bigint);
-- drop function design_news_recipient(text, text, text);
-- alter table pending_task_deliveries drop column news_mark, drop column carried_mark;
-- drop sequence design_news_opening_marks;
-- create function design_news_credits(carried jsonb)
--   returns table (issue text, audience text, link jsonb) language sql stable as $$
--   select item.issue, item.audience, jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to")
--   from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
--     as item (issue text, audience text, step text, "from" int, "to" int, generation bigint, tree_generation bigint)
--   where design_news_current(item.issue, item.generation, item.tree_generation)
-- $$;
-- create function design_news_openings(carried jsonb)
--   returns table (issue text, audience text, seq integer) language sql stable as $$
--   select opened.issue, opened.audience, opened.seq
--   from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
--     as opened (issue text, audience text, seq int, closed boolean, generation bigint, tree_generation bigint)
--   where not coalesce(opened.closed, false) and design_news_current(opened.issue, opened.generation, opened.tree_generation)
-- $$;
-- create function design_news_told_in(tree text)
--   returns table (issue text, audience text, versions jsonb, opening_owed boolean, opening_seq integer, told_at timestamptz)
--   language sql stable as $$
--   with member as (select owner.key from issues owner where owner.tree = $1),
--   standing as (
--     select delivery.carried_news from pending_task_deliveries delivery
--     where delivery.confirmed_at is not null and not delivery.carried_ran and delivery.carried_news is not null),
--   credit as (
--     select credited.issue, credited.audience, credited.link
--     from standing cross join design_news_credits(standing.carried_news) credited
--     where credited.issue in (select member.key from member)),
--   cleared as (
--     select opened.issue, opened.audience, opened.seq
--     from standing cross join design_news_openings(standing.carried_news) opened
--     where opened.issue in (select member.key from member)),
--   pair as (
--     select told.issue, told.audience from design_news_told told where told.issue in (select member.key from member)
--     union
--     select credit.issue, credit.audience from credit)
--   select pair.issue, pair.audience,
--     design_news_known(coalesce(told.versions, '{}'::jsonb), coalesce(told.unreached, '[]'::jsonb)
--       || coalesce((select jsonb_agg(credit.link) from credit
--         where credit.issue = pair.issue and credit.audience = pair.audience), '[]'::jsonb)),
--     coalesce(told.opening_owed, false) and not exists (select 1 from cleared
--       where cleared.issue = pair.issue and cleared.audience = pair.audience and cleared.seq = told.opening_seq),
--     coalesce(told.opening_seq, 0), told.told_at
--   from pair left join design_news_told told on told.issue = pair.issue and told.audience = pair.audience
--   order by pair.issue, pair.audience
-- $$;
-- create function design_news_folded(told_issue text, told_audience text, links jsonb, at timestamptz)
--   returns void language plpgsql as $$
-- declare
--   waiting jsonb;
--   known jsonb;
-- begin
--   insert into design_news_told (issue, audience, told_at) values (told_issue, told_audience, at)
--     on conflict (issue, audience) do nothing;
--   select told.unreached || coalesce(links, '[]'::jsonb), told.versions into waiting, known
--     from design_news_told told where told.issue = told_issue and told.audience = told_audience for update;
--   known := design_news_known(known, waiting);
--   update design_news_told set versions = known, told_at = at,
--     unreached = coalesce((select jsonb_agg(distinct credit) from jsonb_array_elements(waiting) credit
--       where coalesce((known ->> (credit ->> 'step'))::int < (credit ->> 'to')::int, true)), '[]'::jsonb)
--     where issue = told_issue and audience = told_audience;
-- end
-- $$;
-- create function design_news_opening_settled(told_issue text, told_audience text, owed boolean)
--   returns void language plpgsql as $$
-- begin
--   if owed then
--     insert into design_news_told as told (issue, audience, opening_owed, opening_seq)
--       values (told_issue, told_audience, true, 1)
--       on conflict (issue, audience) do update set opening_owed = true, opening_seq = told.opening_seq + 1;
--   else
--     update design_news_told set opening_owed = false, opening_seq = opening_seq + 1
--       where issue = told_issue and audience = told_audience;
--   end if;
-- end
-- $$;
-- create function design_news_opening_told(told_issue text, told_audience text, told_seq integer)
--   returns void language sql as $$
--   update design_news_told set opening_owed = false
--     where issue = told_issue and audience = told_audience and opening_seq = told_seq
-- $$;
-- delete from schema_version where version = 20261201070351;
-- commit;
create sequence design_news_opening_marks;
alter table design_news_told add column agent text not null default '', add column session text not null default '',
  add column opening_mark bigint not null default 0;
alter table pending_task_deliveries add column news_mark bigint not null default 0,
  add column carried_mark bigint not null default 0;
alter table design_news_told drop constraint design_news_told_pkey;
alter table design_news_told add primary key (issue, audience, agent);

-- design_news_inherited is each copy a fresh agent's record took of a credit that stood on the
-- record it started from, as the header says: the record that holds it (issue, audience, agent),
-- the confirmation it is bound to (claim_token, confirmed_at) and the copy (carried), which is read
-- at the mark of that delivery's copy (carried_mark). The delivery's retirement deletes the copy,
-- and so does a clear of the record.
create table design_news_inherited (
  issue text not null,
  audience text not null,
  agent text not null,
  claim_token text not null references pending_task_deliveries (claim_token) on delete cascade,
  confirmed_at timestamptz not null,
  carried jsonb not null,
  primary key (issue, audience, agent, claim_token, confirmed_at),
  foreign key (issue, audience, agent) references design_news_told (issue, audience, agent) on delete cascade);
create index design_news_inherited_confirmation on design_news_inherited (claim_token, confirmed_at);

-- design_news_recipient is the record a write or a credit for agent of issue's audience lands on:
-- the agent's own record, and, for a holder agent with no record of its own, the issue's record
-- (agent ""), which such an agent reads as its own until its entry writes it one
-- (record.Postgres.BaselineAgentTold). The architect's audience holds the one row of agent "".
create function design_news_recipient(told_issue text, told_audience text, told_agent text)
  returns text language sql stable as $$
  select case when told_audience = 'holder' and told_agent <> '' and not exists (select 1 from design_news_told told
      where told.issue = told_issue and told.audience = told_audience and told.agent = told_agent)
    then '' else told_agent end
$$;

-- design_news_folded is 20261119203047's one write of a final credit into a told row, on the record
-- of told_agent (design_news_recipient). A record its agent's session was unknown to when it was
-- written takes told_session, the session of the claim whose turn's result made the credit final,
-- so a later entry of that agent in another session starts it fresh (record.Postgres.BaselineAgentTold).
-- A raise (record.Postgres.RaiseTold) names no session, and the issue's record takes none.
create function design_news_folded(told_issue text, told_audience text, told_agent text, told_session text, links jsonb,
  at timestamptz) returns void language plpgsql as $$
declare
  recipient text := design_news_recipient(told_issue, told_audience, told_agent);
  own boolean := recipient <> '' and recipient = told_agent;
  waiting jsonb;
  known jsonb;
begin
  insert into design_news_told (issue, audience, agent, told_at) values (told_issue, told_audience, recipient, at)
    on conflict (issue, audience, agent) do nothing;
  select told.unreached || coalesce(links, '[]'::jsonb), told.versions into waiting, known
    from design_news_told told where told.issue = told_issue and told.audience = told_audience and told.agent = recipient
    for update;
  known := design_news_known(known, waiting);
  update design_news_told set versions = known, told_at = at,
    unreached = coalesce((select jsonb_agg(distinct credit) from jsonb_array_elements(waiting) credit
      where coalesce((known ->> (credit ->> 'step'))::int < (credit ->> 'to')::int, true)), '[]'::jsonb),
    session = case when own and session = '' then coalesce(told_session, '') else session end
    where issue = told_issue and audience = told_audience and agent = recipient;
end
$$;

-- design_news_opening_settled is 20261119203047's settlement of the gate's opening, on the record of
-- told_agent (design_news_recipient), stamped with the next mark.
create function design_news_opening_settled(told_issue text, told_audience text, told_agent text, owed boolean)
  returns void language plpgsql as $$
declare
  recipient text := design_news_recipient(told_issue, told_audience, told_agent);
begin
  if owed then
    insert into design_news_told as told (issue, audience, agent, opening_owed, opening_seq, opening_mark)
      values (told_issue, told_audience, recipient, true, 1, nextval('design_news_opening_marks'))
      on conflict (issue, audience, agent) do update set opening_owed = true, opening_seq = told.opening_seq + 1,
        opening_mark = excluded.opening_mark;
  else
    update design_news_told set opening_owed = false, opening_seq = opening_seq + 1,
      opening_mark = nextval('design_news_opening_marks')
      where issue = told_issue and audience = told_audience and agent = recipient;
  end if;
end
$$;

-- design_news_opening_told is 20261119203047's settlement of the opening a final credit carried, on
-- the record of told_agent (design_news_recipient), stamped with the mark of the rendering the
-- credit's prompt carried (told_mark). A record that no longer owes that opening is left as it
-- stands.
create function design_news_opening_told(told_issue text, told_audience text, told_agent text, told_seq integer,
  told_mark bigint) returns void language sql as $$
  update design_news_told set opening_owed = false, opening_mark = told_mark
    where issue = told_issue and audience = told_audience and agent = design_news_recipient(told_issue, told_audience, told_agent)
      and opening_seq = told_seq and opening_owed
$$;

-- The functions of 20261119203047 the ones above and below replace: the three writes under their
-- arguments of that migration, and the three reads, whose results change.
drop function design_news_folded(text, text, jsonb, timestamptz);
drop function design_news_opening_settled(text, text, boolean);
drop function design_news_opening_told(text, text, integer);
drop function design_news_told_in(text);
drop function design_news_credits(jsonb);
drop function design_news_openings(jsonb);

-- design_news_credits is 20261119203047's reading of a delivery's copy as the credits it holds, each
-- with the agent whose record it raises ("" for an item that names none: the architect's, and an
-- item a delivery of the release before carried that this upgrade named no agent for).
create function design_news_credits(carried jsonb)
  returns table (issue text, audience text, agent text, link jsonb) language sql stable as $$
  select item.issue, item.audience, coalesce(item.agent, ''), jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to")
  from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
    as item (issue text, audience text, agent text, step text, "from" int, "to" int, generation bigint, tree_generation bigint)
  where design_news_current(item.issue, item.generation, item.tree_generation)
$$;

-- design_news_openings is 20261119203047's reading of each opening a delivery's copy says opened,
-- with the agent whose record it settles.
create function design_news_openings(carried jsonb)
  returns table (issue text, audience text, agent text, seq integer) language sql stable as $$
  select opened.issue, opened.audience, coalesce(opened.agent, ''), opened.seq
  from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
    as opened (issue text, audience text, agent text, seq int, closed boolean, generation bigint, tree_generation bigint)
  where not coalesce(opened.closed, false) and design_news_current(opened.issue, opened.generation, opened.tree_generation)
$$;

-- design_news_standing is each credit that stands, as its copy (carried, in the shape of
-- carried_news), the confirmation it is bound to (claim_token, confirmed_at) and the mark of that
-- delivery's copy (mark, carried_mark): a confirmed delivery's own while its turn has not run, and
-- each copy a fresh agent's record inherited of one while that confirmation stands and its turn
-- has not run. It is the one rule of a standing credit: design_news_told_in counts each on the
-- records its items name, and record.Postgres.BaselineAgentTold copies onto a fresh agent's record
-- each that counts on the record it starts from.
create function design_news_standing()
  returns table (claim_token text, confirmed_at timestamptz, carried jsonb, mark bigint) language sql stable as $$
  select delivery.claim_token, delivery.confirmed_at, delivery.carried_news, delivery.carried_mark from pending_task_deliveries delivery
  where delivery.confirmed_at is not null and not delivery.carried_ran and delivery.carried_news is not null
  union all
  select inherited.claim_token, inherited.confirmed_at, inherited.carried, delivery.carried_mark from design_news_inherited inherited
  join pending_task_deliveries delivery on delivery.claim_token = inherited.claim_token
    and delivery.confirmed_at = inherited.confirmed_at
  where not delivery.carried_ran
$$;

-- design_news_told_in is 20261119203047's one read of what each audience took, record by record: a
-- standing credit (design_news_standing) counts on the record its item names
-- (design_news_recipient), so a confirmed delivery to one agent raises that agent's record and no
-- other, and the opening it carried clears that record's alone, at the mark of the rendering its
-- prompt carried, the highest where two clear it. A record a standing credit names while it has no
-- row is read as a row that knows only what the credits give and owes no opening.
create function design_news_told_in(tree text)
  returns table (issue text, audience text, agent text, session text, versions jsonb, opening_owed boolean, opening_seq integer,
    opening_mark bigint, told_at timestamptz)
  language sql stable as $$
  with member as (select owner.key from issues owner where owner.tree = $1),
  standing as (select carried, mark from design_news_standing()),
  credit as (
    select credited.issue, credited.audience, design_news_recipient(credited.issue, credited.audience, credited.agent) as agent,
      credited.link
    from standing cross join design_news_credits(standing.carried) credited
    where credited.issue in (select member.key from member)),
  cleared as (
    select opened.issue, opened.audience, design_news_recipient(opened.issue, opened.audience, opened.agent) as agent, opened.seq,
      standing.mark
    from standing cross join design_news_openings(standing.carried) opened
    where opened.issue in (select member.key from member)),
  pair as (
    select told.issue, told.audience, told.agent from design_news_told told where told.issue in (select member.key from member)
    union
    select credit.issue, credit.audience, credit.agent from credit)
  select pair.issue, pair.audience, pair.agent, coalesce(told.session, ''),
    design_news_known(coalesce(told.versions, '{}'::jsonb), coalesce(told.unreached, '[]'::jsonb)
      || coalesce((select jsonb_agg(credit.link) from credit
        where credit.issue = pair.issue and credit.audience = pair.audience and credit.agent = pair.agent), '[]'::jsonb)),
    coalesce(told.opening_owed, false) and clear.mark is null,
    coalesce(told.opening_seq, 0),
    coalesce(clear.mark, told.opening_mark, 0),
    told.told_at
  from pair left join design_news_told told on told.issue = pair.issue and told.audience = pair.audience and told.agent = pair.agent
  left join lateral (select max(cleared.mark) as mark from cleared
    where cleared.issue = pair.issue and cleared.audience = pair.audience and cleared.agent = pair.agent
      and cleared.seq = told.opening_seq and told.opening_owed) clear on true
  order by pair.issue, pair.audience, pair.agent
$$;

-- The phase holder of each issue that holds a holder row: the role of its running step at its
-- phase, and the claim that role's phases row names while the row runs a step of the plan, else the
-- role's own token.
-- planned is whether the issue's run has plan rows, whose running task must stand at a place of that
-- phase; a run with none stands at its phase on today's line. A key or a project no token can be
-- built of names no holder, and neither does a phase no worker holds.
create temporary table design_news_phase_holders on commit drop as
with stand as (
  select i.key, i.phase, i.generation,
    regexp_replace(lower(i.project), '[^a-z0-9]', '', 'g') as project,
    exists (select 1 from issue_plans plan where plan.issue = i.key and plan.generation = i.generation) as planned,
    case i.phase when 'planning' then 'planner' when 'implementing' then 'implementer' when 'testing' then 'tester'
      when 'reviewing' then 'reviewer' when 'retro' then 'implementer' when 'merging' then 'merger' end as role
  from issues i
  where i.key ~ '^[A-Z][A-Z0-9]*-[0-9]+$'
    and exists (select 1 from design_news_told told where told.issue = i.key and told.audience = 'holder')),
worker as (
  select stand.key, stand.project, case
      when stand.phase = 'step' then (select step.role from plan_tasks task join plan_steps step on step.issue = task.issue
          and step.generation = task.generation and step.task = task.task and step.position = task.position
        where task.issue = stand.key and task.generation = stand.generation and task.state = 'running' and task.running_kind = 'step'
          and step.role not in ('planner', 'implementer', 'tester', 'reviewer', 'acceptance')
          and step.role ~ '^[a-z][a-z0-9-]{0,31}$' and step.role <> 'controller'
        order by task.task limit 1)
      when stand.role is null then null
      when not stand.planned then stand.role
      when exists (select 1 from plan_tasks task left join plan_steps step on step.issue = task.issue
          and step.generation = task.generation and step.task = task.task and step.position = task.position
        where task.issue = stand.key and task.generation = stand.generation and task.state = 'running'
          and (task.running_kind = 'retro' and stand.phase = 'retro' or task.running_kind = 'merge' and stand.phase = 'merging'
            or task.running_kind = 'step' and stand.phase not in ('retro', 'merging') and step.role = stand.role)) then stand.role
    end as role
  from stand
  where stand.project <> ''),
token as (
  select worker.key, coalesce((select entry.claim from phases entry where entry.issue = worker.key and entry.role = worker.role
      and entry.step_task <> '' and entry.claim <> ''),
    'legion-' || worker.project || '-' || lower(split_part(worker.key, '-', 1)) || '-' || split_part(worker.key, '-', 2)
      || '-' || worker.role) as token
  from worker
  where worker.role is not null)
select token.key, cut.agent, coalesce((select claim.session from claims claim where claim.token = token.token), '') as session
from token,
  lateral (select substring(token.token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$') as agent) cut
where cut.agent is distinct from 'controller' and cut.agent <> '';

update design_news_told told set agent = holder.agent, session = holder.session
from design_news_phase_holders holder
where told.issue = holder.key and told.audience = 'holder';

-- The agent of each pending delivery's claim (claim.Token.Cut): its name after the issue's part of
-- the token, none for a token that names no agent of an issue, and "" for an architect's, as the
-- header says.
create temporary table design_news_delivery_agents on commit drop as
select delivery.claim_token, case cut.agent when 'architect' then '' else cut.agent end as agent
from pending_task_deliveries delivery,
  lateral (select substring(delivery.claim_token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$') as agent) cut
where (delivery.design_news is not null or delivery.carried_news is not null)
  and delivery.claim_token ~ '^legion-[^-]+-[^-]+-[^-]+-.+$'
  and cut.agent <> 'controller';

-- Each delivery's agent gets a record equal to the issue's row where it has none, with its claim's
-- session, for each holder item and opening its news or the copy its prompt carried names. An
-- architect's delivery, whose agent is "", gets none.
insert into design_news_told (issue, audience, agent, session, versions, opening_owed, opening_seq, told_at, unreached)
select distinct on (named.issue, named.agent) named.issue, 'holder', named.agent,
  coalesce((select claim.session from claims claim where claim.token = named.claim_token), ''),
  issue_row.versions, issue_row.opening_owed, issue_row.opening_seq, issue_row.told_at, issue_row.unreached
from (
  select said.value ->> 'issue' as issue, delivered.agent, delivered.claim_token
  from pending_task_deliveries delivery
  join design_news_delivery_agents delivered on delivered.claim_token = delivery.claim_token
  cross join lateral (
    select news.value from jsonb_array_elements(case when jsonb_typeof(delivery.design_news -> 'items') = 'array'
      then delivery.design_news -> 'items' else '[]'::jsonb end) news
    union all
    select news.value from jsonb_array_elements(case when jsonb_typeof(delivery.design_news -> 'openings') = 'array'
      then delivery.design_news -> 'openings' else '[]'::jsonb end) news
    union all
    select news.value from jsonb_array_elements(case when jsonb_typeof(delivery.carried_news -> 'items') = 'array'
      then delivery.carried_news -> 'items' else '[]'::jsonb end) news
    union all
    select news.value from jsonb_array_elements(case when jsonb_typeof(delivery.carried_news -> 'openings') = 'array'
      then delivery.carried_news -> 'openings' else '[]'::jsonb end) news) said
  where said.value ->> 'audience' = 'holder') named
join design_news_told issue_row on issue_row.issue = named.issue and issue_row.audience = 'holder'
where named.agent <> ''
order by named.issue, named.agent, issue_row.agent
on conflict (issue, audience, agent) do nothing;

-- Each holder item and opening of a pending delivery names that delivery's agent.
create function pg_temp.design_news_named(news jsonb, agent text) returns jsonb language sql immutable as $$
  select case when news is null or jsonb_typeof(news) <> 'object' then news else news
    || case when jsonb_typeof(news -> 'items') = 'array' then jsonb_build_object('items', (select coalesce(jsonb_agg(case
        when said.value ->> 'audience' = 'holder' then said.value || jsonb_build_object('agent', agent) else said.value end
        order by said.ordinality), '[]'::jsonb) from jsonb_array_elements(news -> 'items') with ordinality said)) else '{}'::jsonb end
    || case when jsonb_typeof(news -> 'openings') = 'array' then jsonb_build_object('openings', (select coalesce(jsonb_agg(case
        when said.value ->> 'audience' = 'holder' then said.value || jsonb_build_object('agent', agent) else said.value end
        order by said.ordinality), '[]'::jsonb) from jsonb_array_elements(news -> 'openings') with ordinality said)) else '{}'::jsonb end
  end
$$;

update pending_task_deliveries delivery
set design_news = pg_temp.design_news_named(delivery.design_news, delivered.agent),
  carried_news = pg_temp.design_news_named(delivery.carried_news, delivered.agent)
from design_news_delivery_agents delivered
where delivered.claim_token = delivery.claim_token;

drop function pg_temp.design_news_named(jsonb, text);

-- Each pending delivery's news and the copy its prompt carried draw a mark after every row above
-- is written at 0, so the clear of a credit that stands at the release ranks above the rows of its
-- issue, as the header says. A copy of the delivery's own news takes that news' mark, as a later
-- write of the delivery does (store.deliveryMarks).
update pending_task_deliveries set news_mark = nextval('design_news_opening_marks') where design_news is not null;
update pending_task_deliveries set carried_mark = case when carried_news = design_news then news_mark
    else nextval('design_news_opening_marks') end
  where carried_news is not null;
