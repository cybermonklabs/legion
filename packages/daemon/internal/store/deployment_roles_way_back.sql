-- The controller's notices one project still has queued of a pod a role of the deployment waits for.
delete from outbox
where kind = 'controller_notice' and payload->>'kind' = 'pod-wait-held'
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The role of the running step on each issue of the catch-ups one project still has queued.
update outbox set payload = jsonb_set(payload, '{catch_up,issues}', (
    select jsonb_agg(listed.entry - 'stepRole' order by listed.place)
    from jsonb_array_elements(payload->'catch_up'->'issues') with ordinality as listed(entry, place)))
where kind = 'notice' and jsonb_path_exists(payload, '$.catch_up.issues[*].stepRole')
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The work one project still has queued for a role of the deployment.
delete from outbox
where (kind in ('phase_ended', 'hook_prompt', 'update_ask')
    or (kind = 'supervise' and (payload->>'op' <> 'start' or coalesce(payload->>'phase', '') = ''))
    or (kind = 'merge_forward' and payload->>'step' in ('hold', 'landed')))
  and payload->>'role' not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The hook prompts one project still has queued of a move that leaves or reaches step.
delete from outbox
where kind = 'hook_prompt' and (payload->>'from' = 'step' or payload->>'to' = 'step')
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The state events one project still has queued that name the role of a running step or a claim
-- of a role of the deployment.
delete from outbox
where kind = 'state_change' and exists (
    select 1 from jsonb_array_elements(payload->'changes') as moved(change)
    where moved.change->>'field' = 'stepRole'
      or (moved.change->>'field' = 'claim'
        and moved.change->>'role' not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')))
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The conflict notices one project still has queued to the claim of a role of the deployment.
delete from outbox
where kind = 'role_message' and payload ? 'conflict'
  and substring(payload->>'role' from '^legion-[a-z0-9]+-[a-z0-9]+-[0-9]+-(.+)$')
    not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')
  and split_part(issue, '-', 1) = '<PROJECT>';
