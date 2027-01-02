-- begin;
-- lock table task_agent_launches in access exclusive mode;
-- do $way_back$
-- begin
--   if exists (select from execution_scopes s join task_agent_launches l
--       on l.claim_token = s.claim_token and l.process_generation = s.generation
--       where s.ended_at is null and s.start_binding = '' and s.issued_at is null and s.locator is null
--         and l.process_locator is null and l.prepared_pod is null and l.ended_at is null) then
--     raise exception using errcode = 'LGW05', message = 'resolve the open historical task scopes with the current daemon before rollback';
--   end if;
-- end $way_back$;
-- drop trigger historical_task_scope_holds_generation on task_agent_launches;
-- drop function legion_hold_historical_task_generation();
-- delete from schema_version where version = 20270102055553;
-- commit;
create function legion_hold_historical_task_generation() returns trigger language plpgsql as $body$
begin
  if exists (select from execution_scopes s
      where s.claim_token = old.claim_token and s.generation = old.process_generation
        and s.start_binding = '' and s.issued_at is null and s.locator is null and s.ended_at is null)
    and not coalesce(old.scope_end->>'generation' = old.process_generation::text, false)
    and not exists (select from processed_events e where e.source = 'task-start-refusal'
      and e.event_id = old.binding_id::text || ':' || old.process_generation::text) then
    raise exception using errcode = 'LGW05', message = format(
      'cannot clear unresolved historical task launch of claim %s generation %s', old.claim_token, old.process_generation);
  end if;
  return new;
end $body$;

create trigger historical_task_scope_holds_generation
before update of checkout_refusal_generation on task_agent_launches
for each row when (old.process_generation > 0 and new.process_generation = 0
  and old.process_locator is null and old.prepared_pod is null and old.ended_at is null)
execute function legion_hold_historical_task_generation();
