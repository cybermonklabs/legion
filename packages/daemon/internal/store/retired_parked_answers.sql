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

create function pg_temp.retire_parked_answers(text) returns void language sql as $fn$
  delete from parked_decisions as decision using issues as issue
  where decision.issue = issue.key and issue.project = upper($1);

  delete from outbox where project = upper($1) and (
    (kind = 'controller_notice' and payload->>'kind' = 'parked-decision')
    or (kind = 'dispatch_status' and payload->>'kind' = 'person-handover' and payload->>'observedStatus' in ('backlog', 'icebox'))
  );

  with snapshots as materialized (
    select id, payload, (first_publish->>'payload')::jsonb as frozen
    from outbox where project = upper($1) and kind = 'notice' and payload->>'kind' = 'catch-up'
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

  update outbox set payload = (payload - 'task' - 'kept') || jsonb_strip_nulls(jsonb_build_object(
      'task', nullif(pg_temp.without_parked_answer(payload->>'task'), ''),
      'kept', nullif((payload->'kept') - 'decisions', '{}')))
  where project = upper($1) and kind = 'supervise' and (payload->'kept') ? 'decisions';

  delete from pending_task_deliveries as delivery using claims as claim
  where delivery.claim_token = claim.token and claim.project = lower($1)
    and kept_decisions ? 'decisions' and confirmed_at is null and pg_temp.without_parked_answer(delivery.task) = ''
    and coalesce(jsonb_array_length(design_news->'items'), 0) + coalesce(jsonb_array_length(design_news->'openings'), 0) = 0;

  update pending_task_deliveries as delivery set task = pg_temp.without_parked_answer(delivery.task),
    design_news = case when jsonb_typeof(design_news->'task') = 'string'
      then jsonb_set(design_news, '{task}', to_jsonb(pg_temp.without_parked_answer(design_news->>'task'))) else design_news end,
    kept_decisions = kept_decisions - 'decisions'
  from claims as claim where delivery.claim_token = claim.token and claim.project = lower($1) and kept_decisions ? 'decisions';

  update pending_task_deliveries as delivery
  set carried_news = jsonb_set(carried_news, '{task}', to_jsonb(pg_temp.without_parked_answer(carried_news->>'task')))
  from claims as claim where delivery.claim_token = claim.token and claim.project = lower($1)
    and (carried_news->>'task') <> pg_temp.without_parked_answer(carried_news->>'task');

  with shim_news as materialized (
    select delivery.claim_token, convert_from(decode(shim_record->>'news', 'base64'), 'UTF8')::jsonb as news
    from pending_task_deliveries as delivery join claims as claim on claim.token = delivery.claim_token
    where claim.project = lower($1) and (shim_record->>'news') <> ''
  ), cleaned as (
    select claim_token, news, pg_temp.without_parked_answer(news->>'task') as task from shim_news
  )
  update pending_task_deliveries as delivery
  set shim_record = jsonb_set(delivery.shim_record, '{news}', to_jsonb(replace(encode(
    convert_to(jsonb_set(cleaned.news, '{task}', to_jsonb(cleaned.task))::text, 'UTF8'), 'base64'), E'\n', '')))
  from cleaned where delivery.claim_token = cleaned.claim_token and cleaned.task <> (cleaned.news->>'task');

  update phases as phase set entry_task = pg_temp.without_parked_answer(phase.entry_task),
    entry_given_task = pg_temp.without_parked_answer(phase.entry_given_task)
  from issues as issue where phase.issue = issue.key and issue.project = upper($1)
    and (phase.entry_task like 'While nobody in %' or phase.entry_given_task like 'While nobody in %');

  update step_starts as start set entry_task = pg_temp.without_parked_answer(start.entry_task),
    given_task = pg_temp.without_parked_answer(start.given_task)
  from issues as issue where start.issue = issue.key and issue.project = upper($1)
    and (start.entry_task like 'While nobody in %' or start.given_task like 'While nobody in %');
$fn$;
