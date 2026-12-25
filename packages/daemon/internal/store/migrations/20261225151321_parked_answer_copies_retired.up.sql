-- 20261225151321_parked_answer_copies_retired.up.sql — the daemon keeps no copy of a person's
-- answer on a parked root; the next architect reads that answer in Dispatch.
--
-- parked_decisions is dropped, and each queued controller notice of kind parked-decision is
-- deleted. A queued architect start, a catch-up notice and a pending task delivery that name kept
-- decisions lose that list (kept.decisions, catch_up.kept.decisions, kept_decisions.decisions) and
-- the paragraph rendered from it at the head of their task, decided or news text. The same
-- paragraph is taken from the head of the entry texts of phases and step_starts, from which a
-- start can be composed again. A readmitted approval they name and every other field stay. A start
-- whose task was that paragraph alone still starts its architect, with no task; a delivery not yet
-- confirmed whose task was that paragraph alone, with no news, is deleted without changing the
-- claim's given entry. A catch-up keeps its row, with only the retired answer removed from
-- its queued payload and any saved first publish.
-- The same paragraph is removed from carried_news.task and from the task in the shim's
-- base64-encoded news. The design news items and the receipt that names them stay.
--
-- The way back recreates parked_decisions empty, with its index and tree fences, for the release
-- before, and forgets this version. It puts back no deleted row and no removed text. Run it with
-- every daemon of the database stopped.
--
-- begin;
-- create table if not exists parked_decisions (
--   issue text not null references issues (key) on delete cascade,
--   ref text not null,
--   decision text not null,
--   actor text not null,
--   at timestamptz not null,
--   claimed_by bigint references outbox (id) on delete set null,
--   held_by_claim text,
--   held_by_delivery text,
--   seq bigint,
--   artifact text not null default '',
--   version integer,
--   primary key (issue, ref));
-- create index if not exists parked_decisions_issue on parked_decisions (issue);
-- create or replace trigger parked_decisions_tree_fence after insert or update or delete on parked_decisions
--   for each row execute function legion_tree_fence('issue', 'issue');
-- create or replace trigger parked_decisions_truncate_fence before truncate on parked_decisions
--   for each statement execute function legion_tree_fence();
-- delete from schema_version where version = 20261225151321;
-- commit;
drop table parked_decisions;

delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'parked-decision';

create function pg_temp.without_parked_answer(said text) returns text language sql immutable as $fn$
  select regexp_replace(said,
    '^While nobody in [^ ]+?''s tree could hear it, a person decided on the tree: .*? Read each before you continue\.( |\n\n|$)', '')
$fn$;

create function pg_temp.without_parked_catch_up(notice jsonb) returns jsonb language sql immutable as $fn$
  select case
    when (notice #> '{catch_up,kept}') ? 'decisions'
      or clean.decided is distinct from (notice #>> '{catch_up,decided}')
    then jsonb_set(notice, '{catch_up}', ((notice->'catch_up') - array['decided', 'kept'])
      || jsonb_strip_nulls(jsonb_build_object('decided', nullif(clean.decided, '')))
      || case when clean.kept is null or clean.kept = '{}' then '{}'::jsonb else jsonb_build_object('kept', clean.kept) end)
    else notice
  end
  from (select pg_temp.without_parked_answer(notice #>> '{catch_up,decided}') as decided,
    case when (notice #> '{catch_up,kept}') ? 'decisions'
      then (notice #> '{catch_up,kept}') - 'decisions' else notice #> '{catch_up,kept}' end as kept) as clean
$fn$;

with snapshots as materialized (
  select id, payload, (first_publish->>'payload')::jsonb as frozen
  from outbox where kind = 'notice' and payload->>'kind' = 'catch-up'
), cleaned as materialized (
  select id, payload, frozen, pg_temp.without_parked_catch_up(payload) as queued_notice,
    pg_temp.without_parked_catch_up(frozen) as frozen_notice
  from snapshots
)
update outbox as row set payload = cleaned.queued_notice,
  first_publish = case when cleaned.frozen_notice is distinct from cleaned.frozen
    then jsonb_set(row.first_publish, '{payload}', to_jsonb(cleaned.frozen_notice::text)) else row.first_publish end
from cleaned where row.id = cleaned.id
  and (cleaned.queued_notice is distinct from cleaned.payload or cleaned.frozen_notice is distinct from cleaned.frozen);

drop function pg_temp.without_parked_catch_up(jsonb);

update outbox set payload = (payload - 'task' - 'kept') || jsonb_strip_nulls(jsonb_build_object(
    'task', nullif(pg_temp.without_parked_answer(payload->>'task'), ''),
    'kept', nullif((payload->'kept') - 'decisions', '{}')))
where kind = 'supervise' and (payload->'kept') ? 'decisions';

delete from pending_task_deliveries
where kept_decisions ? 'decisions' and confirmed_at is null and pg_temp.without_parked_answer(task) = ''
  and coalesce(jsonb_array_length(design_news->'items'), 0) + coalesce(jsonb_array_length(design_news->'openings'), 0) = 0;

update pending_task_deliveries set task = pg_temp.without_parked_answer(task),
  design_news = case when jsonb_typeof(design_news->'task') = 'string'
    then jsonb_set(design_news, '{task}', to_jsonb(pg_temp.without_parked_answer(design_news->>'task'))) else design_news end,
  kept_decisions = kept_decisions - 'decisions'
where kept_decisions ? 'decisions';

update pending_task_deliveries
set carried_news = jsonb_set(carried_news, '{task}', to_jsonb(pg_temp.without_parked_answer(carried_news->>'task')))
where (carried_news->>'task') <> pg_temp.without_parked_answer(carried_news->>'task');

with shim_news as materialized (
  select claim_token, convert_from(decode(shim_record->>'news', 'base64'), 'UTF8')::jsonb as news
  from pending_task_deliveries
  where (shim_record->>'news') <> ''
), cleaned as (
  select claim_token, news, pg_temp.without_parked_answer(news->>'task') as task
  from shim_news
)
update pending_task_deliveries as delivery
set shim_record = jsonb_set(delivery.shim_record, '{news}', to_jsonb(replace(encode(
  convert_to(jsonb_set(cleaned.news, '{task}', to_jsonb(cleaned.task))::text, 'UTF8'), 'base64'), E'\n', '')))
from cleaned
where delivery.claim_token = cleaned.claim_token and cleaned.task <> (cleaned.news->>'task');

update phases set entry_task = pg_temp.without_parked_answer(entry_task),
  entry_given_task = pg_temp.without_parked_answer(entry_given_task)
where entry_task like 'While nobody in %' or entry_given_task like 'While nobody in %';

update step_starts set entry_task = pg_temp.without_parked_answer(entry_task),
  given_task = pg_temp.without_parked_answer(given_task)
where entry_task like 'While nobody in %' or given_task like 'While nobody in %';

drop function pg_temp.without_parked_answer(text);
