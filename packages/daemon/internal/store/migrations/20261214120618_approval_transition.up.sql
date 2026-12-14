-- 20261214120618_approval_transition.up.sql — approval is one transition before implementation, and
-- the design gate goes.
--
-- design_gates becomes design_approvals, a cache of Dispatch's approval of each design document of
-- a tree root (record.DesignApproval): the issue, the step, the document, and the newest version a
-- person approved with where Dispatch recorded that approval. A step open on an ancestor's basis
-- held in approved_version the version its root registered, with no mark, which no person
-- approved, and the person's own approval of the root's document in kept_person_*: its record
-- takes the person's approval, or none, as record.CloseBasis ended a basis. A row with a mark
-- holds a person's approval whatever basis columns an earlier release left on it (record's
-- basisAsWritten ended such a basis). The `decisions` step's rows and the
-- copies a hand-over carried to a child go, and so does every column of the gate's basis, its hash
-- verdict, its told standing and its told changes request. design_gate_verdict_boots,
-- readmitted_approvals, issues.awaiting_gate_version, issues.awaiting_artifact and issues.view_of,
-- handed_over_roots.gate_carried, the news openings (the three opening columns of
-- design_news_told, the two marks of pending_task_deliveries, their sequence and the functions that
-- settle or read an opening) and the outbox's design_gates_publish index go too. A root that waited
-- on its gate stands at admitted again, its wait cleared: its next step is its plan, which is what
-- completes its design now. design_news_standing and design_news_told_in are written again without
-- the openings. plan_tasks takes `serves` (record.PlanTask.Serves) and the step wait `approval`
-- (record.StepWaitApproval). Each queued row of a kind or a notice this release no longer writes
-- is deleted, outbox_project_kind_due names approval_seed in place of the three seeds, and the kept
-- approval, the gate wait and a catch-up's gate list are taken off the queued rows that carry them,
-- since the outbox decodes a payload strictly (record.DecodeOutboxPayload). A phase entry's wait
-- (phases.entry_awaiting) and a delivery's resume wait (pending_task_deliveries.resume) keep their
-- old keys: their readers decode without that refusal.
--
-- The way back, run with every daemon sharing the database stopped, restores the schema the release
-- before reads, as 20261207052831_step_runs's does: design_gates from design_approvals with each
-- dropped column, constraint and index, readmitted_approvals and design_gate_verdict_boots empty,
-- the issues columns and their check, handed_over_roots.gate_carried, the opening columns, marks,
-- sequence and functions as 20261201070351_design_news_agents and 20261204000400_tree_run wrote
-- them, the outbox's two indexes and the old step-wait check. It restores no gate state: it empties
-- design_gates, so the earlier release reads every tree root as having no registered gate, and each
-- architect registers its gate again. A step waiting for approval waits for nothing again, the
-- `serves` column goes, and the queued rows and keys the earlier release cannot decode go:
-- approval_seed rows, approval-unread notices and a catch-up's `approvals`. It deletes this
-- migration's version row, so the roll forward applies this file again.
--
-- begin;
-- delete from outbox where kind = 'approval_seed';
-- delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'approval-unread';
-- update outbox set payload = jsonb_set(payload, '{catch_up}', (payload->'catch_up') - 'approvals')
--   where kind in ('notice', 'controller_notice') and jsonb_typeof(payload->'catch_up') = 'object' and (payload->'catch_up') ? 'approvals';
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at) where kind in (
--   'supervise', 'issue_suspend', 'issue_bundle', 'issue_release', 'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
--   'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close', 'task_copy_remove', 'check_wake', 'check_look',
--   'check_bound', 'retro_bound', 'wait_due');
-- create unique index if not exists outbox_design_gates_publish_issue_unique on outbox (issue) where kind = 'design_gates_publish';
-- delete from design_approvals;
-- alter table design_approvals rename to design_gates;
-- alter table design_gates drop constraint design_approvals_step_check;
-- alter table design_gates add constraint design_gates_step_check check (step in ('decisions', 'criteria', 'spec'));
-- alter table design_gates rename constraint design_approvals_approved_seq_check to design_gates_approved_seq_check;
-- alter table design_gates rename constraint design_approvals_approved_version_check to design_gates_approved_version_check;
-- alter table design_gates rename constraint design_approvals_issue_fkey to design_gates_issue_fkey;
-- alter index design_approvals_pkey rename to design_gates_pkey;
-- alter index design_approvals_artifact_id rename to design_gates_artifact_id;
-- alter table design_gates add column latest_version integer not null check (latest_version > 0),
--   add column told_changes_version integer check (told_changes_version > 0), add column told_changes_reason text not null default '',
--   add column told_changes_seq bigint check (told_changes_seq > 0), add column told_changes_at timestamptz,
--   add column ever_opened boolean not null default false,
--   add column basis_issue text, add column basis_artifact_id text, add column basis_version integer check (basis_version > 0),
--   add column basis_approved_seq bigint check (basis_approved_seq > 0), add column basis_approved_at timestamptz,
--   add column basis_approver text, add column basis_serves text[], add column basis_reason text, add column basis_session text,
--   add column basis_registered_at timestamptz, add column basis_pending_ask text,
--   add column kept_person_version integer check (kept_person_version > 0), add column kept_person_seq bigint check (kept_person_seq > 0),
--   add column kept_person_at timestamptz, add column rests_on text[], add column basis_moves integer not null default 0,
--   add column latest_digest_version integer check (latest_digest_version > 0), add column approval_current boolean,
--   add column latest_digest text, add column latest_digest_seq bigint check (latest_digest_seq > 0), add column latest_digest_at timestamptz,
--   add column approved_digest text, add column told_open boolean, add column basis_root_version integer check (basis_root_version > 0),
--   add column carried boolean not null default false;
-- alter table design_gates add column digest_owed boolean generated always as (latest_digest_version < latest_version) stored,
--   add constraint design_gates_verdict_check check ((latest_digest_version is null) = (approval_current is null));
-- create index design_gates_basis_artifact_id on design_gates (basis_artifact_id) where basis_artifact_id is not null;
-- create index design_gates_basis_pending_ask on design_gates (basis_pending_ask) where basis_pending_ask is not null;
-- create index design_gates_basis_issue on design_gates (basis_issue) where basis_issue is not null;
-- create index design_gates_rests_on on design_gates using gin (rests_on) where rests_on is not null;
-- create table readmitted_approvals (issue text primary key references issues (key) on delete cascade,
--   approved_version integer not null check (approved_version > 0), latest_version integer not null,
--   claimed_by bigint references outbox (id) on delete set null, held_by_claim text, held_by_delivery text,
--   step text not null default 'spec' check (step in ('decisions', 'criteria', 'spec')), artifact text not null default '',
--   check (latest_version > approved_version));
-- create table design_gate_verdict_boots (boot bigint primary key references daemon_boot (id));
-- alter table handed_over_roots add column gate_carried boolean not null default false;
-- alter table handed_over_roots alter column gate_carried drop default;
-- alter table issues drop constraint issues_awaiting_shape;
-- alter table issues add column awaiting_gate_version integer check (awaiting_gate_version > 0),
--   add column awaiting_artifact text check (awaiting_artifact <> ''), add column view_of text;
-- alter table issues add constraint issues_awaiting_shape check (
--   case when phase = 'awaiting_person'
--     then (awaiting_ask is null) <> (awaiting_gate_version is null) and held_from is null
--       and (awaiting_gate_version is null or awaiting_artifact is not null)
--       and (awaiting_answered_by is null or awaiting_answered_at is not null)
--       and (awaiting_answered_detail is null or awaiting_answered_by is not null)
--     else awaiting_ask is null and awaiting_gate_version is null and awaiting_artifact is null
--       and awaiting_answered_at is null and awaiting_answered_by is null and awaiting_answered_detail is null
--       and awaiting_since_seq is null and awaiting_since is null
--   end);
-- update plan_tasks set step_wait = '', step_wait_since = null where step_wait = 'approval';
-- alter table plan_tasks drop constraint plan_tasks_step_wait_check;
-- alter table plan_tasks add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent', 'attestation'));
-- alter table plan_tasks drop column serves;
-- create sequence design_news_opening_marks;
-- alter table design_news_told add column opening_owed boolean not null default false,
--   add column opening_seq integer not null default 0, add column opening_mark bigint not null default 0;
-- alter table pending_task_deliveries add column news_mark bigint not null default 0,
--   add column carried_mark bigint not null default 0;
-- drop function design_news_told_in(text);
-- drop function design_news_standing();
-- create function design_news_opening_settled(told_issue text, told_audience text, told_agent text, owed boolean)
--   returns void language plpgsql as $$
-- declare
--   recipient text := design_news_recipient(told_issue, told_audience, told_agent);
-- begin
--   if owed then
--     insert into design_news_told as told (issue, audience, agent, opening_owed, opening_seq, opening_mark)
--       values (told_issue, told_audience, recipient, true, 1, nextval('design_news_opening_marks'))
--       on conflict (issue, audience, agent) do update set opening_owed = true, opening_seq = told.opening_seq + 1,
--         opening_mark = excluded.opening_mark;
--   else
--     update design_news_told set opening_owed = false, opening_seq = opening_seq + 1,
--       opening_mark = nextval('design_news_opening_marks')
--       where issue = told_issue and audience = told_audience and agent = recipient;
--   end if;
-- end
-- $$;
-- create function design_news_opening_told(told_issue text, told_audience text, told_agent text, told_seq integer,
--   told_mark bigint) returns void language sql as $$
--   update design_news_told set opening_owed = false, opening_mark = told_mark
--     where issue = told_issue and audience = told_audience and agent = design_news_recipient(told_issue, told_audience, told_agent)
--       and opening_seq = told_seq and opening_owed
-- $$;
-- create function design_news_openings(carried jsonb)
--   returns table (issue text, audience text, agent text, seq integer) language sql stable as $$
--   select opened.issue, opened.audience, coalesce(opened.agent, ''), opened.seq
--   from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
--     as opened (issue text, audience text, agent text, seq int, closed boolean, generation bigint, tree_generation bigint)
--   where not coalesce(opened.closed, false) and design_news_current(opened.issue, opened.audience, opened.generation, opened.tree_generation)
-- $$;
-- create function design_news_standing()
--   returns table (claim_token text, confirmed_at timestamptz, carried jsonb, mark bigint) language sql stable as $$
--   select delivery.claim_token, delivery.confirmed_at, delivery.carried_news, delivery.carried_mark from pending_task_deliveries delivery
--   where delivery.confirmed_at is not null and not delivery.carried_ran and delivery.carried_news is not null
--   union all
--   select inherited.claim_token, inherited.confirmed_at, inherited.carried, delivery.carried_mark from design_news_inherited inherited
--   join pending_task_deliveries delivery on delivery.claim_token = inherited.claim_token
--     and delivery.confirmed_at = inherited.confirmed_at
--   where not delivery.carried_ran
-- $$;
-- create function design_news_told_in(tree text)
--   returns table (issue text, audience text, agent text, session text, versions jsonb, opening_owed boolean, opening_seq integer,
--     opening_mark bigint, told_at timestamptz)
--   language sql stable as $$
--   with member as (select owner.key from issues owner where owner.tree = $1),
--   standing as (select carried, mark from design_news_standing()),
--   credit as (
--     select credited.issue, credited.audience, design_news_recipient(credited.issue, credited.audience, credited.agent) as agent,
--       credited.link
--     from standing cross join design_news_credits(standing.carried) credited
--     where credited.issue in (select member.key from member)),
--   cleared as (
--     select opened.issue, opened.audience, design_news_recipient(opened.issue, opened.audience, opened.agent) as agent, opened.seq,
--       standing.mark
--     from standing cross join design_news_openings(standing.carried) opened
--     where opened.issue in (select member.key from member)),
--   pair as (
--     select told.issue, told.audience, told.agent from design_news_told told where told.issue in (select member.key from member)
--     union
--     select credit.issue, credit.audience, credit.agent from credit)
--   select pair.issue, pair.audience, pair.agent, coalesce(told.session, ''),
--     design_news_known(coalesce(told.versions, '{}'::jsonb), coalesce(told.unreached, '[]'::jsonb)
--       || coalesce((select jsonb_agg(credit.link) from credit
--         where credit.issue = pair.issue and credit.audience = pair.audience and credit.agent = pair.agent), '[]'::jsonb)),
--     coalesce(told.opening_owed, false) and clear.mark is null,
--     coalesce(told.opening_seq, 0),
--     coalesce(clear.mark, told.opening_mark, 0),
--     told.told_at
--   from pair left join design_news_told told on told.issue = pair.issue and told.audience = pair.audience and told.agent = pair.agent
--   left join lateral (select max(cleared.mark) as mark from cleared
--     where cleared.issue = pair.issue and cleared.audience = pair.audience and cleared.agent = pair.agent
--       and cleared.seq = told.opening_seq and told.opening_owed) clear on true
--   order by pair.issue, pair.audience, pair.agent
-- $$;
-- delete from schema_version where version = 20261214120618;
-- commit;
delete from outbox where kind in ('gate_seed', 'pending_basis_seed', 'reparent_seed', 'design_gates_publish');
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('carried-gate-opened', 'basis-ended', 'basis-changes-requested', 'resting-root');
delete from outbox where kind = 'controller_notice' and payload->>'decision' = 'carried-gate-opened';
update outbox set payload = jsonb_set(payload, '{kept}', (payload->'kept') - 'step' - 'artifact' - 'approved' - 'latest')
  where kind = 'supervise' and jsonb_typeof(payload->'kept') = 'object'
    and (payload->'kept') ?| array['step', 'artifact', 'approved', 'latest'];
update outbox set payload = jsonb_set(payload, '{awaiting}', (payload->'awaiting') - 'GateVersion' - 'Artifact')
  where kind = 'supervise' and jsonb_typeof(payload->'awaiting') = 'object'
    and (payload->'awaiting') ?| array['GateVersion', 'Artifact'];
update outbox set payload = jsonb_set(payload, '{catch_up}', (payload->'catch_up') - 'gates' - 'carried')
  where kind in ('notice', 'controller_notice') and jsonb_typeof(payload->'catch_up') = 'object'
    and (payload->'catch_up') ?| array['gates', 'carried'];
update outbox set payload = jsonb_set(payload, '{catch_up,kept}',
    (payload->'catch_up'->'kept') - 'step' - 'artifact' - 'approved' - 'latest')
  where kind in ('notice', 'controller_notice') and jsonb_typeof(payload->'catch_up'->'kept') = 'object'
    and (payload->'catch_up'->'kept') ?| array['step', 'artifact', 'approved', 'latest'];
drop index if exists outbox_design_gates_publish_issue_unique;
drop index if exists outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in (
    'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'approval_seed',
    'issue_branch', 'task_branch', 'task_pull_requests_close',
    'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due'
  );

delete from parked_decisions where decision = 'carried-gate-opened';
delete from processed_events where source = 'kept-approval-withheld';
delete from architect_stalled_notices where arm = 'slow-before-gate';

drop table if exists design_gate_verdict_boots;
drop table if exists readmitted_approvals;

alter table design_gates rename to design_approvals;
delete from design_approvals where step = 'decisions' or carried;
update design_approvals set approved_version = kept_person_version, approved_seq = kept_person_seq,
    approved_at = kept_person_at
  where coalesce(basis_artifact_id, '') <> '' and coalesce(basis_pending_ask, '') = ''
    and approved_seq is null and approved_at is null;
alter table design_approvals
  drop column digest_owed,
  drop column latest_version,
  drop column told_changes_version, drop column told_changes_reason, drop column told_changes_seq, drop column told_changes_at,
  drop column ever_opened,
  drop column basis_issue, drop column basis_artifact_id, drop column basis_version, drop column basis_approved_seq,
  drop column basis_approved_at, drop column basis_approver, drop column basis_serves, drop column basis_reason,
  drop column basis_session, drop column basis_registered_at, drop column basis_pending_ask, drop column basis_root_version,
  drop column kept_person_version, drop column kept_person_seq, drop column kept_person_at,
  drop column rests_on, drop column basis_moves,
  drop column latest_digest_version, drop column approval_current, drop column latest_digest,
  drop column latest_digest_seq, drop column latest_digest_at, drop column approved_digest,
  drop column told_open, drop column carried;
alter table design_approvals drop constraint design_gates_step_check;
alter table design_approvals add constraint design_approvals_step_check check (step in ('criteria', 'spec'));
alter table design_approvals rename constraint design_gates_approved_seq_check to design_approvals_approved_seq_check;
alter table design_approvals rename constraint design_gates_approved_version_check to design_approvals_approved_version_check;
alter table design_approvals rename constraint design_gates_issue_fkey to design_approvals_issue_fkey;
alter index design_gates_pkey rename to design_approvals_pkey;
alter index design_gates_artifact_id rename to design_approvals_artifact_id;

alter table handed_over_roots drop column gate_carried;
update issues set phase = 'admitted', awaiting_gate_version = null, awaiting_artifact = null,
    awaiting_answered_at = null, awaiting_answered_by = null, awaiting_answered_detail = null,
    awaiting_since_seq = null, awaiting_since = null, awaiting_answered_version = null,
    awaiting_answered_document_at = null, awaiting_answered_artifact = null, awaiting_answered_step = null
  where awaiting_gate_version is not null;
alter table issues drop constraint issues_awaiting_shape;
alter table issues drop column awaiting_gate_version, drop column awaiting_artifact, drop column view_of;
alter table issues add constraint issues_awaiting_shape check (
  case when phase = 'awaiting_person'
    then awaiting_ask is not null and held_from is null
      and (awaiting_answered_by is null or awaiting_answered_at is not null)
      and (awaiting_answered_detail is null or awaiting_answered_by is not null)
    else awaiting_ask is null and awaiting_answered_at is null and awaiting_answered_by is null
      and awaiting_answered_detail is null and awaiting_since_seq is null and awaiting_since is null
  end);

alter table plan_tasks drop constraint plan_tasks_step_wait_check;
alter table plan_tasks add constraint plan_tasks_step_wait_check
  check (step_wait in ('', 'join', 'agent', 'attestation', 'approval'));
alter table plan_tasks add column serves text[] not null default '{}';

drop function design_news_opening_settled(text, text, text, boolean);
drop function design_news_opening_told(text, text, text, integer, bigint);
drop function design_news_openings(jsonb);
drop function design_news_told_in(text);
drop function design_news_standing();
alter table design_news_told drop column opening_owed, drop column opening_seq, drop column opening_mark;
alter table pending_task_deliveries drop column news_mark, drop column carried_mark;
drop sequence design_news_opening_marks;

-- design_news_standing is each credit that stands, as its copy (carried, in the shape of
-- carried_news) and the confirmation it is bound to (claim_token, confirmed_at): a confirmed
-- delivery's own while its turn has not run, and each copy a fresh agent's record inherited of one
-- while that confirmation stands and its turn has not run. design_news_told_in counts each on the
-- records its items name, and record.Postgres.BaselineAgentTold copies onto a fresh agent's record
-- each that counts on the record it starts from.
create function design_news_standing()
  returns table (claim_token text, confirmed_at timestamptz, carried jsonb) language sql stable as $$
  select delivery.claim_token, delivery.confirmed_at, delivery.carried_news from pending_task_deliveries delivery
  where delivery.confirmed_at is not null and not delivery.carried_ran and delivery.carried_news is not null
  union all
  select inherited.claim_token, inherited.confirmed_at, inherited.carried from design_news_inherited inherited
  join pending_task_deliveries delivery on delivery.claim_token = inherited.claim_token
    and delivery.confirmed_at = inherited.confirmed_at
  where not delivery.carried_ran
$$;

-- design_news_told_in is what each audience took, record by record: a standing credit
-- (design_news_standing) counts on the record its item names (design_news_recipient), so a
-- confirmed delivery to one agent raises that agent's record and no other. A record a standing
-- credit names while it has no row is read as a row that knows only what the credits give.
create function design_news_told_in(tree text)
  returns table (issue text, audience text, agent text, session text, versions jsonb, told_at timestamptz)
  language sql stable as $$
  with member as (select owner.key from issues owner where owner.tree = $1),
  credit as (
    select credited.issue, credited.audience, design_news_recipient(credited.issue, credited.audience, credited.agent) as agent,
      credited.link
    from design_news_standing() standing cross join design_news_credits(standing.carried) credited
    where credited.issue in (select member.key from member)),
  pair as (
    select told.issue, told.audience, told.agent from design_news_told told where told.issue in (select member.key from member)
    union
    select credit.issue, credit.audience, credit.agent from credit)
  select pair.issue, pair.audience, pair.agent, coalesce(told.session, ''),
    design_news_known(coalesce(told.versions, '{}'::jsonb), coalesce(told.unreached, '[]'::jsonb)
      || coalesce((select jsonb_agg(credit.link) from credit
        where credit.issue = pair.issue and credit.audience = pair.audience and credit.agent = pair.agent), '[]'::jsonb)),
    told.told_at
  from pair left join design_news_told told on told.issue = pair.issue and told.audience = pair.audience and told.agent = pair.agent
  order by pair.issue, pair.audience, pair.agent
$$;
