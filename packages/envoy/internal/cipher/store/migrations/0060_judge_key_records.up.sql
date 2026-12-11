-- Per-key writers opt in. Old writes and the historical projections below keep
-- the whole-request record as their only authorization path. The request/page id
-- is never replaced by the aggregate id.
--
-- Each foreign key and named check added by this statement and the request_secrets
-- statement below is validated as it is added. ADD COLUMN already takes ACCESS EXCLUSIVE
-- on the table. Each existing row passes, since its new columns are null (decision_mode is
-- 'legacy'), and the backfill below is held to every one as it writes. The broker
-- applies its whole migration set in one transaction, under its lock bounds and
-- five-minute statement_timeout, so NOT VALID followed by VALIDATE would release no
-- lock before commit. The reviewed Squawk exception for that sits on each such clause.
alter table requests
  add column decision_mode text not null default 'legacy' check (decision_mode in ('legacy','per-key')),
  -- squawk-ignore adding-foreign-key-constraint
  add column aggregate_record_id text references credential_requests(id),
  -- squawk-ignore constraint-missing-not-valid
  add constraint requests_aggregate_mode check (aggregate_record_id is null or (decision_mode = 'per-key' and state = 'granted'));

-- Nullable approval-only fields leave every previous writer's insert valid.
-- decision remains deterministic policy: automatic, approval, or deny. A judge
-- verdict is a different fact, including 'none' for a call with no valid verdict.
-- Its foreign keys and named checks are validated as they are added (requests above).
alter table request_secrets
  add column key_approver text,
  add column key_lifetime_seconds bigint,
  add column key_controller text check (key_controller in ('judge','person')),
  add column key_result text check (key_result in ('pending','granted','denied')),
  add column model_attempt text check (model_attempt in ('claimed','unknown')),
  add column model_attempt_id uuid,
  add column model_attempted_at timestamptz,
  -- Shown model evidence and the final decision's fenced revision are distinct.
  -- Historical rows leave both bindings unknown rather than inventing a scope.
  add column model_scope_digest text check (model_scope_digest ~ '^[0-9a-f]{64}$'),
  -- squawk-ignore adding-foreign-key-constraint
  add column model_policy_revision bigint references policy_revisions(revision),
  add column key_scope_digest text check (key_scope_digest ~ '^[0-9a-f]{64}$'),
  -- squawk-ignore adding-foreign-key-constraint
  add column key_policy_revision bigint references policy_revisions(revision),
  add column key_actor text,
  add column key_decided_at timestamptz,
  add column judge_purpose text check (judge_purpose in ('ordinary','seed-approval','root-pr-approval')),
  add column judge_model text,
  add column judge_verdict text check (judge_verdict in ('grant','deny','none')),
  add column judge_reason text,
  add column judge_error text,
  -- squawk-ignore adding-foreign-key-constraint
  add column decision_record_id text references credential_requests(id),
  add column key_notify text,
  add column handed_over_at timestamptz,
  add column handover_reason text,
  add column key_revoked_at timestamptz,
  add column key_revoked_by text,
  -- An expired request's dismissal, key by key: who took the key off every list, and when.
  -- One owner's dismissal leaves a co-owner's keys of the same request listed.
  add column key_dismissed_at timestamptz,
  add column key_dismissed_by text,
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_key_applicable check (
    num_nonnulls(key_approver, key_lifetime_seconds, key_controller, key_result,
      model_attempt, model_attempt_id, model_attempted_at, model_scope_digest, model_policy_revision,
      key_scope_digest, key_policy_revision, key_actor, key_decided_at,
      judge_purpose, judge_model, judge_verdict, judge_reason, judge_error,
      decision_record_id, key_notify, handed_over_at, handover_reason,
      key_revoked_at, key_revoked_by, key_dismissed_at, key_dismissed_by) = 0
    or (decision = 'approval' and key_approver is not null and key_approver <> ''
      and key_approver <> 'broker:per-key' and key_approver not like 'judge:%'
      and key_lifetime_seconds is not null and key_lifetime_seconds > 0
      and key_controller is not null and key_result is not null)),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_key_attempt check (
    (model_attempt is null and model_attempt_id is null and model_attempted_at is null)
    or (model_attempt is not distinct from 'unknown' and model_attempt_id is null and model_attempted_at is null)
    or (model_attempt is not distinct from 'claimed' and model_attempt_id is not null and model_attempted_at is not null)),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_model_scope check (
    (model_scope_digest is null and model_policy_revision is null)
    or (model_attempt is not distinct from 'claimed' and model_scope_digest is not null)),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_decision_scope check (
    (key_scope_digest is null and key_policy_revision is null)
    or (key_scope_digest is not null and key_policy_revision is not null and key_result in ('granted','denied'))),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_key_terminal check (
    (key_actor is null and key_decided_at is null and decision_record_id is null and (key_result is null or key_result = 'pending'))
    or (key_result in ('granted','denied') and key_actor is not null and key_actor <> ''
      and key_decided_at is not null and decision_record_id is not null)),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_judge_output check (
    (judge_model is null and judge_verdict is null and judge_purpose is null and judge_reason is null and judge_error is null)
    or (judge_model is not null and judge_model <> '' and judge_verdict is not null and model_attempt is not null)),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_judge_grant check (
    key_result is distinct from 'granted' or key_actor not like 'judge:%'
    or coalesce(judge_verdict = 'grant' and ((model_attempt = 'unknown' and judge_purpose is null) or judge_purpose = 'ordinary'), false)),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_scoped_actor check (
    key_actor is null
    -- Preserve system denials as history, never as positive grant authority.
    or (key_result = 'denied' and key_actor in ('broker:policy','broker:signin-off'))
    or coalesce(key_controller = 'judge' and key_actor like 'judge:_%' and key_actor = 'judge:' || judge_model, false)
    or (key_controller = 'person' and key_actor like 'human:_%')),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_key_handover check (
    (handed_over_at is null and handover_reason is null)
    or (handed_over_at is not null and handover_reason is not null and handover_reason <> '' and key_controller = 'person')),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_key_notification check (key_notify is null or key_approver = 'anyone'),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_key_revocation check (
    (key_revoked_at is null and key_revoked_by is null)
    or (key_revoked_at is not null and key_revoked_by is not null and key_revoked_by <> '' and key_result = 'granted')),
  -- squawk-ignore constraint-missing-not-valid
  add constraint request_secrets_key_dismissal check (
    (key_dismissed_at is null and key_dismissed_by is null)
    or (key_dismissed_at is not null and key_dismissed_by is not null and key_dismissed_by <> ''));

-- Historical selection is proved by a stored hold or judged-origin audit fact,
-- not inferred from today's metadata. In particular, an ended handover has no
-- hold left. Unknown prior starts are spent attempts, never fresh model work.
-- No old column, credential record, event, grant, signature or digest is changed.
with selected as (
  select r.*, cr.approver, cr.notify,
    ev.event, ev.actor, ev.at as event_at,
    j.actor as judge_actor, j.detail as judged,
    h.at as handover_at,
    case
      when ev.actor like 'judge:%' then null
      when h.at is not null then h.at
      when r.judge_until <= coalesce(r.decided_at, now()) then r.judge_until
      when r.judge_until is null and j.at is not null then j.at
      else null
    end as moved_at
  from requests r
  join credential_requests cr on cr.id = r.record_id and cr.kind = 'agent_secret'
  left join credential_request_events ev on ev.record_id = r.record_id and ev.event in ('approved','denied','expired','cancelled')
  left join lateral (
    select a.actor, a.detail, a.at from audit a
    where a.request_id = r.id and a.kind = 'request.judged' and a.actor like 'judge:_%'
    order by a.id desc limit 1
  ) j on true
  left join lateral (
    select a.at from audit a where a.request_id = r.id and a.kind = 'request.judged'
      and a.actor like 'judge:_%' and a.detail->>'verdict' = 'handed to the person'
    order by a.id limit 1
  ) h on true
  where r.decision_mode = 'legacy' and r.lifetime_seconds > 0
    and (r.judge_until is not null or j.actor is not null or ev.actor like 'judge:_%')
), projected as (
  select r.*, s.name, call.detail as key_call,
    case when r.event in ('approved','denied') then r.record_id end as terminal_record,
    case when r.event_actor_model <> '' then r.event_actor_model else substring(r.judge_actor from 7) end as model
  from (
    select selected.*, case when actor like 'judge:_%' then substring(actor from 7) else '' end as event_actor_model
    from selected
  ) r
  join request_secrets s on s.request_id = r.id and s.decision = 'approval'
  left join lateral (
    select item as detail from jsonb_array_elements(case when jsonb_typeof(r.judged->'calls') = 'array' then r.judged->'calls' else '[]'::jsonb end) item
    where item->>'key' = s.name limit 1
  ) call on true
)
update request_secrets s set
  key_approver = p.approver,
  key_lifetime_seconds = p.lifetime_seconds,
  key_controller = case when p.moved_at is null then 'judge' else 'person' end,
  key_result = case p.state when 'granted' then 'granted' when 'denied' then 'denied' else 'pending' end,
  model_attempt = 'unknown',
  key_actor = case when p.terminal_record is not null then p.actor end,
  key_decided_at = case when p.terminal_record is not null then p.event_at end,
  decision_record_id = p.terminal_record,
  judge_model = p.model,
  judge_verdict = case when p.model is null then null
    when p.key_call->>'verdict' = 'granted' then 'grant'
    when p.key_call->>'verdict' = 'denied' then 'deny'
    when p.key_call->>'verdict' = 'failed' then 'none'
    when p.actor like 'judge:_%' and p.event = 'approved' then 'grant'
    else 'none' end,
  judge_reason = case when p.model is not null then coalesce(p.key_call->>'reason', p.judged->>'reason') end,
  judge_error = case when p.model is not null then coalesce(p.key_call->>'error', p.judged->>'error') end,
  key_notify = case when p.approver = 'anyone' then p.notify end,
  handed_over_at = p.moved_at,
  handover_reason = case when p.moved_at is null then null when p.handover_at is not null then 'legacy-runner' else 'hold-expired' end
from projected p where s.request_id = p.id and s.name = p.name;

-- Owner and group lookups share the approver key. Controller is indexed too so
-- due judge holds can be materialized without reading all historical requests.
-- All five are a plain create index, which holds off writes to its table while it
-- builds: the broker applies its whole migration set in one transaction, where
-- CONCURRENTLY is refused, and refuses a non-transactional migration, so each build
-- runs in that transaction under its lock bounds and five-minute statement_timeout.
-- The reviewed Squawk exception for that sits on each statement.
-- squawk-ignore require-concurrent-index-creation
create index request_secrets_pending_owner on request_secrets (key_approver, key_controller, request_id, name) where key_result = 'pending';
-- squawk-ignore require-concurrent-index-creation
create index request_secrets_pending_controller on request_secrets (key_controller, request_id, name) where key_result = 'pending';
-- squawk-ignore require-concurrent-index-creation
create index request_secrets_granted_owner on request_secrets (key_approver, request_id, name) where key_result = 'granted' and key_revoked_at is null;
-- squawk-ignore require-concurrent-index-creation
create index request_secrets_decision_record on request_secrets (decision_record_id) where decision_record_id is not null;
-- squawk-ignore require-concurrent-index-creation
create index credential_request_revocations on credential_request_events (record_id) where event = 'revoked';

-- These are one-way facts. In particular, clearing an unknown legacy attempt
-- must not make it eligible for a paid call, and a finalizer cannot rebind an
-- earlier key's profile/reach to the last actor's policy snapshot. Old writers
-- change none of the new fields; pending legacy projections remain projections.
create function refuse_key_fact_change() returns trigger language plpgsql as $$
begin
  raise exception 'settled key facts on % cannot be replaced', tg_table_name using errcode = 'check_violation';
end
$$;

create trigger requests_key_mode_unchanged before update of decision_mode, aggregate_record_id on requests for each row
  when (old.decision_mode is distinct from new.decision_mode
    or (old.aggregate_record_id is not null and old.aggregate_record_id is distinct from new.aggregate_record_id))
  execute function refuse_key_fact_change();

create trigger request_secrets_key_facts_unchanged before update of
  key_approver, key_lifetime_seconds, key_controller, key_result,
  model_attempt, model_attempt_id, model_attempted_at, key_actor, key_decided_at,
  model_scope_digest, model_policy_revision, key_scope_digest, key_policy_revision,
  decision_record_id, handed_over_at, handover_reason, key_revoked_at, key_revoked_by, key_dismissed_at, key_dismissed_by,
  judge_purpose, judge_model, judge_verdict, judge_reason, judge_error,
  airlock_digest, airlock_kind on request_secrets for each row
  when ((old.key_approver is distinct from new.key_approver)
    or old.key_lifetime_seconds is distinct from new.key_lifetime_seconds
    or (old.model_attempt is not null and (old.model_attempt is distinct from new.model_attempt
      or old.model_attempt_id is distinct from new.model_attempt_id or old.model_attempted_at is distinct from new.model_attempted_at
      or old.model_scope_digest is distinct from new.model_scope_digest or old.model_policy_revision is distinct from new.model_policy_revision))
    or (old.key_controller = 'person' and new.key_controller is distinct from 'person')
    or (old.key_result in ('granted','denied') and (old.key_result is distinct from new.key_result
      or old.key_controller is distinct from new.key_controller
      or old.key_actor is distinct from new.key_actor or old.key_decided_at is distinct from new.key_decided_at
      or old.decision_record_id is distinct from new.decision_record_id or old.airlock_digest is distinct from new.airlock_digest
      or old.airlock_kind is distinct from new.airlock_kind or old.key_scope_digest is distinct from new.key_scope_digest
      or old.key_policy_revision is distinct from new.key_policy_revision))
    or (old.judge_verdict is not null and (old.judge_purpose is distinct from new.judge_purpose
      or old.judge_model is distinct from new.judge_model or old.judge_verdict is distinct from new.judge_verdict
      or old.judge_reason is distinct from new.judge_reason or old.judge_error is distinct from new.judge_error))
    or (old.handed_over_at is not null and (old.handed_over_at is distinct from new.handed_over_at or old.handover_reason is distinct from new.handover_reason))
    or (old.key_revoked_at is not null and (old.key_revoked_at is distinct from new.key_revoked_at or old.key_revoked_by is distinct from new.key_revoked_by))
    or (old.key_dismissed_at is not null and (old.key_dismissed_at is distinct from new.key_dismissed_at or old.key_dismissed_by is distinct from new.key_dismissed_by)))
  execute function refuse_key_fact_change();

do $$
begin
  execute format('alter function %I.refuse_key_fact_change() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
end
$$;
