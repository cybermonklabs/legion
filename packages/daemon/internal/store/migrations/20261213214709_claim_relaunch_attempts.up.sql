-- A relaunch stop retains its original target, frozen command and outcome through daemon loss.
-- The continuation owns each launch reservation until a claim write starts or cancels it.
-- Process backend provenance belongs to the process that actually launched, not current settings.
--
-- This migration carries no way back: its additive table, provenance columns and terminal
-- receipts remain readable by this release after a roll-forward. An older daemon cannot enforce
-- a pending stop or reserved continuation; follow docs/rollbacks/20261213214709_claim_relaunch_attempts.md
-- before starting it. Never delete or relabel an unresolved operation to permit a rollback.
alter table claims
  add column process_backend text,
  add column process_backend_generation bigint,
  add column process_backend_incarnation text;
alter table claims add constraint claims_process_backend_check check (
  (process_backend is null and process_backend_generation is null and process_backend_incarnation is null)
  or (process_backend is not null and process_backend_generation > 0 and process_backend_incarnation <> '')
) not valid;

create table claim_relaunch_attempts (
  claim_token text primary key references claims(token) on delete cascade,
  project text not null,
  payload jsonb not null,
  attempt_id text generated always as (payload->>'id') stored not null,
  phase text generated always as (payload->>'phase') stored not null,
  continuation text generated always as (payload->'continuation'->>'state') stored not null,
  dispatch_sequence bigint generated always as (coalesce((payload->>'dispatchSequence')::bigint, 0)) stored not null,
  constraint claim_relaunch_attempts_identity check (
    (attempt_id <> '' and payload->>'claim' = claim_token and payload->>'project' = project
     and (payload->>'generation')::bigint > 0 and payload->>'session' <> ''
     and payload->'plan'->>'attemptId' = attempt_id
     and payload->'target'->>'claim' = claim_token
     and payload->'target' = payload->'plan'->'target') is true
  ),
  constraint claim_relaunch_attempts_phase check (
    (phase in ('prepared', 'dispatching', 'ended', 'refused')
     and continuation in ('none', 'queued', 'reserved', 'started', 'canceled')
     and (phase = 'ended' or continuation = 'none')
     and (phase <> 'prepared' or dispatch_sequence = 0)
     and (phase <> 'dispatching' or dispatch_sequence > 0)
     and (phase in ('ended', 'refused')) = (payload ? 'appliedAt')
     and (phase = 'refused') = (payload ? 'refusal')
     and (phase <> 'ended' or payload->'evidence'->>'Kind' in ('gone', 'not_recorded_process'))
     and (continuation not in ('reserved', 'started') or (payload->'continuation'->>'generation')::bigint > (payload->>'generation')::bigint)
     and (continuation <> 'started' or payload->'continuation'->>'incarnation' <> '')
     and (dispatch_sequence = 0) = (not payload ? 'dispatchId')) is true
  )
);
create index claim_relaunch_attempts_pending on claim_relaunch_attempts(project, claim_token)
  where phase in ('prepared', 'dispatching') or continuation in ('queued', 'reserved');

create function refuse_pending_relaunch_claim_delete() returns trigger language plpgsql as $$
begin
  if exists (select 1 from claim_relaunch_attempts where claim_token = old.token
    and (phase in ('prepared', 'dispatching') or continuation in ('queued', 'reserved'))) then
    raise check_violation using message = 'the claim still owns an unresolved relaunch attempt',
      constraint = 'claim_relaunch_attempts_pending_delete';
  end if;
  return old;
end;
$$;
create trigger claims_keep_pending_relaunch before delete on claims
  for each row execute function refuse_pending_relaunch_claim_delete();
