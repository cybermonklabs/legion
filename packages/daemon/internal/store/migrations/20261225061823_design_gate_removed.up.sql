-- 20261225061823_design_gate_removed.up.sql — remove the daemon's design gate, its verdict copies, its basis and its design-change news.
--
-- The daemon no longer keeps a design gate or tells design news, so this drops the tables only they
-- used (design_gates, design_gate_verdict_boots, design_changes, design_history_unread,
-- design_news_told, design_news_inherited, readmitted_approvals, architect_stalled_notices), the
-- design_news_* functions and the sequence design_news_opening_marks, and the columns only they used:
-- issues.awaiting_gate_version, awaiting_artifact, awaiting_answered_version,
-- awaiting_answered_document_at, awaiting_answered_artifact, awaiting_answered_step and view_of;
-- parked_decisions.seq, artifact and version; pending_task_deliveries.design_news, carried_news,
-- news_only, news_mark, carried_mark and shim_record; and handed_over_roots.gate_carried.
-- pending_task_deliveries.carried_ran stays: it records the result of every task's turn.
-- issues_awaiting_shape is written again without the gate's columns, since dropping them drops it.
--
-- A root that waits on the gate (awaiting_person with no ask) goes back to admitted with no wait, as
-- admission writes an answered root: its phase and issue_state become admitted and every awaiting
-- column is cleared. Its first phase then starts on the admission line.
--
-- A pending task delivery queued for news alone (news_only) is deleted before the column is dropped:
-- this release keeps no such mark, so it would send that news as the claim's task.
--
-- The outbox keeps only rows this release decodes. Rows of the kinds gate_seed, gated_steps_publish,
-- design_gates_publish, design_changes, pending_basis_seed and reparent_seed are deleted, and so are
-- notices of the gate's kinds and controller notices that relay a gate decision. A supervise start of
-- news alone is deleted. A queued answered wait loses GateVersion, Artifact and AnsweredDocument, a
-- notice loses its review and artifact, a catch-up loses its gates and its carried mark, and a
-- kept-decisions record loses its approval and each decision's seq, artifact and version; one that
-- names no decision then is removed. A state change loses its designGate changes, and one left with
-- none is deleted. Parked decisions of the gate's kinds are deleted. The unique indexes of the two
-- gate publishes are dropped, and outbox_project_kind_due is built again without the three seed kinds
-- (record.projectKindDueKinds). The outbox has no kind check, so none changes.
--
-- Run the way back below with every daemon sharing the database stopped, before the earlier image is
-- pinned. It recreates each dropped table, column, function, sequence, index, constraint and tree
-- fence trigger empty, as the release before defines them, and deletes this migration's version row.
-- The rows this migration deleted or rewrote do not come back: the release before reads the outbox
-- without them, and a root this migration sent back to admitted is admitted again by that release.
--
-- begin;
-- alter table issues drop constraint issues_awaiting_shape;
-- alter table issues add column awaiting_gate_version integer check (awaiting_gate_version > 0);
-- alter table issues add column awaiting_artifact text check (awaiting_artifact <> '');
-- alter table issues add column awaiting_answered_version integer,
--   add column awaiting_answered_document_at timestamptz,
--   add column awaiting_answered_artifact text,
--   add column awaiting_answered_step text;
-- alter table issues add column view_of text;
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
-- alter table parked_decisions add column seq bigint,
--   add column artifact text not null default '',
--   add column version integer;
-- alter table pending_task_deliveries add column design_news jsonb, add column carried_news jsonb,
--   add column news_only boolean not null default false;
-- alter table pending_task_deliveries add column news_mark bigint not null default 0,
--   add column carried_mark bigint not null default 0;
-- alter table pending_task_deliveries add column shim_record jsonb;
-- alter table handed_over_roots add column gate_carried boolean not null default false;
-- alter table handed_over_roots alter column gate_carried drop default;
-- create table design_gates (
--   issue text primary key references issues (key) on delete cascade,
--   artifact_id text not null,
--   latest_version integer not null check (latest_version > 0),
--   approved_version integer check (approved_version > 0));
-- create index design_gates_artifact_id on design_gates (artifact_id);
-- alter table design_gates add column approved_seq bigint check (approved_seq > 0);
-- alter table design_gates add column approved_at timestamptz;
-- alter table design_gates add column told_changes_version integer check (told_changes_version > 0);
-- alter table design_gates add column told_changes_reason text not null default '';
-- alter table design_gates add column told_changes_seq bigint check (told_changes_seq > 0);
-- alter table design_gates add column told_changes_at timestamptz;
-- alter table design_gates add column ever_opened boolean not null default false;
-- alter table design_gates add column step text not null default 'spec'
--   check (step in ('decisions', 'criteria', 'spec'));
-- alter table design_gates drop constraint design_gates_pkey;
-- alter table design_gates add primary key (issue, step);
-- alter table design_gates add column basis_issue text;
-- alter table design_gates add column basis_artifact_id text;
-- alter table design_gates add column basis_version integer check (basis_version > 0);
-- alter table design_gates add column basis_approved_seq bigint check (basis_approved_seq > 0);
-- alter table design_gates add column basis_approved_at timestamptz;
-- alter table design_gates add column basis_approver text;
-- alter table design_gates add column basis_serves text[];
-- alter table design_gates add column basis_reason text;
-- alter table design_gates add column basis_session text;
-- alter table design_gates add column basis_registered_at timestamptz;
-- alter table design_gates add column basis_pending_ask text;
-- alter table design_gates add column kept_person_version integer check (kept_person_version > 0);
-- alter table design_gates add column kept_person_seq bigint check (kept_person_seq > 0);
-- alter table design_gates add column kept_person_at timestamptz;
-- alter table design_gates add column rests_on text[];
-- alter table design_gates add column basis_moves integer not null default 0;
-- create index design_gates_basis_artifact_id on design_gates (basis_artifact_id) where basis_artifact_id is not null;
-- create index design_gates_basis_pending_ask on design_gates (basis_pending_ask) where basis_pending_ask is not null;
-- create index design_gates_basis_issue on design_gates (basis_issue) where basis_issue is not null;
-- create index design_gates_rests_on on design_gates using gin (rests_on) where rests_on is not null;
-- alter table design_gates add column latest_digest_version integer check (latest_digest_version > 0);
-- alter table design_gates add column approval_current boolean;
-- alter table design_gates add constraint design_gates_verdict_check
--   check ((latest_digest_version is null) = (approval_current is null));
-- alter table design_gates add column latest_digest text;
-- alter table design_gates add column latest_digest_seq bigint check (latest_digest_seq > 0);
-- alter table design_gates add column latest_digest_at timestamptz;
-- alter table design_gates add column approved_digest text;
-- alter table design_gates add column digest_owed boolean generated always as (latest_digest_version < latest_version) stored;
-- alter table design_gates add column told_open boolean;
-- alter table design_gates add column basis_root_version integer check (basis_root_version > 0);
-- alter table design_gates add column carried boolean not null default false;
-- create table design_gate_verdict_boots (
--   boot bigint primary key references daemon_boot (id)
-- );
-- create table design_changes (
--   artifact_id text not null,
--   from_version integer not null check (from_version >= 0),
--   to_version integer not null,
--   state text not null check (state in ('read', 'unavailable')),
--   decision_only boolean not null default false,
--   unchanged boolean not null default false,
--   sections jsonb not null default '[]'::jsonb check (jsonb_typeof(sections) = 'array'),
--   blocks jsonb not null default '[]'::jsonb check (jsonb_typeof(blocks) = 'array'),
--   reason text not null default '',
--   read_at timestamptz not null,
--   primary key (artifact_id, from_version, to_version),
--   check (to_version > from_version),
--   check ((state = 'unavailable') = (reason <> '')),
--   check (not unchanged or (state = 'read' and not decision_only)));
-- create table design_history_unread (
--   artifact_id text not null,
--   to_version integer not null check (to_version > 0),
--   reason text not null check (reason <> ''),
--   read_at timestamptz not null,
--   primary key (artifact_id, to_version));
-- create table design_news_told (
--   issue text not null references issues (key) on delete cascade,
--   audience text not null check (audience in ('holder', 'architect')),
--   versions jsonb not null default '{}'::jsonb check (jsonb_typeof(versions) = 'object'),
--   opening_owed boolean not null default false,
--   opening_seq integer not null default 0,
--   told_at timestamptz,
--   unreached jsonb not null default '[]'::jsonb check (jsonb_typeof(unreached) = 'array'),
--   primary key (issue, audience));
-- alter table design_news_told add column agent text not null default '', add column session text not null default '',
--   add column opening_mark bigint not null default 0;
-- alter table design_news_told drop constraint design_news_told_pkey;
-- alter table design_news_told add primary key (issue, audience, agent);
-- create sequence design_news_opening_marks;
-- create table design_news_inherited (
--   issue text not null,
--   audience text not null,
--   agent text not null,
--   claim_token text not null references pending_task_deliveries (claim_token) on delete cascade,
--   confirmed_at timestamptz not null,
--   carried jsonb not null,
--   primary key (issue, audience, agent, claim_token, confirmed_at),
--   foreign key (issue, audience, agent) references design_news_told (issue, audience, agent) on delete cascade);
-- create index design_news_inherited_confirmation on design_news_inherited (claim_token, confirmed_at);
-- create table readmitted_approvals (
--   issue text primary key references issues (key) on delete cascade,
--   approved_version integer not null check (approved_version > 0),
--   latest_version integer not null,
--   claimed_by bigint references outbox (id) on delete set null,
--   held_by_claim text,
--   held_by_delivery text,
--   check (latest_version > approved_version));
-- alter table readmitted_approvals add column step text not null default 'spec'
--   check (step in ('decisions', 'criteria', 'spec'));
-- alter table readmitted_approvals add column artifact text not null default '';
-- create table architect_stalled_notices (
--     issue text not null references issues (key) on delete cascade,
--     tree text not null,
--     generation bigint not null check (generation >= 0),
--     arm text not null,
--     told_at timestamptz not null,
--     primary key (issue, tree, generation, arm)
-- );
-- create function design_news_known(held jsonb, links jsonb) returns jsonb language plpgsql immutable as $$
-- declare
--   known jsonb := coalesce(held, '{}'::jsonb);
--   link record;
--   reached boolean := true;
-- begin
--   while reached loop
--     reached := false;
--     for link in select credit.step, credit."from", credit."to"
--         from jsonb_to_recordset(coalesce(links, '[]'::jsonb)) as credit (step text, "from" int, "to" int) loop
--       if (link."from" is null or (known ->> link.step)::int >= link."from")
--           and coalesce((known ->> link.step)::int < link."to", true) then
--         known := known || jsonb_build_object(link.step, link."to");
--         reached := true;
--       end if;
--     end loop;
--   end loop;
--   return known;
-- end
-- $$;
-- create function design_news_current(told_issue text, told_audience text, told_generation bigint, told_tree_generation bigint)
--   returns boolean language sql stable as $$
--   select exists (select 1 from issues owner join issues root on root.key = owner.tree
--     where owner.key = told_issue and root.tree_generation = told_tree_generation
--       and case when told_audience = 'architect' and owner.key = owner.tree then owner.tree_generation else owner.generation end = told_generation)
-- $$;
-- create function design_news_recipient(told_issue text, told_audience text, told_agent text)
--   returns text language sql stable as $$
--   select case when told_audience = 'holder' and told_agent <> '' and not exists (select 1 from design_news_told told
--       where told.issue = told_issue and told.audience = told_audience and told.agent = told_agent)
--     then '' else told_agent end
-- $$;
-- create function design_news_folded(told_issue text, told_audience text, told_agent text, told_session text, links jsonb,
--   at timestamptz) returns void language plpgsql as $$
-- declare
--   recipient text := design_news_recipient(told_issue, told_audience, told_agent);
--   own boolean := recipient <> '' and recipient = told_agent;
--   waiting jsonb;
--   known jsonb;
-- begin
--   insert into design_news_told (issue, audience, agent, told_at) values (told_issue, told_audience, recipient, at)
--     on conflict (issue, audience, agent) do nothing;
--   select told.unreached || coalesce(links, '[]'::jsonb), told.versions into waiting, known
--     from design_news_told told where told.issue = told_issue and told.audience = told_audience and told.agent = recipient
--     for update;
--   known := design_news_known(known, waiting);
--   update design_news_told set versions = known, told_at = at,
--     unreached = coalesce((select jsonb_agg(distinct credit) from jsonb_array_elements(waiting) credit
--       where coalesce((known ->> (credit ->> 'step'))::int < (credit ->> 'to')::int, true)), '[]'::jsonb),
--     session = case when own and session = '' then coalesce(told_session, '') else session end
--     where issue = told_issue and audience = told_audience and agent = recipient;
-- end
-- $$;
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
-- create or replace function design_news_credits(carried jsonb)
--   returns table (issue text, audience text, agent text, link jsonb) language sql stable as $$
--   select item.issue, item.audience, coalesce(item.agent, ''), jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to")
--   from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
--     as item (issue text, audience text, agent text, step text, "from" int, "to" int, generation bigint, tree_generation bigint)
--   where design_news_current(item.issue, item.audience, item.generation, item.tree_generation)
-- $$;
-- create or replace function design_news_openings(carried jsonb)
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
-- create trigger design_gates_tree_fence after insert or update or delete on design_gates for each row execute function legion_tree_fence('issue', 'issue');
-- create trigger design_gates_truncate_fence before truncate on design_gates for each statement execute function legion_tree_fence();
-- create trigger design_news_told_tree_fence after insert or update or delete on design_news_told for each row execute function legion_tree_fence('issue', 'issue');
-- create trigger design_news_told_truncate_fence before truncate on design_news_told for each statement execute function legion_tree_fence();
-- create trigger design_news_inherited_tree_fence after insert or update or delete on design_news_inherited for each row execute function legion_tree_fence('issue', 'issue');
-- create trigger design_news_inherited_truncate_fence before truncate on design_news_inherited for each statement execute function legion_tree_fence();
-- create trigger readmitted_approvals_tree_fence after insert or update or delete on readmitted_approvals for each row execute function legion_tree_fence('issue', 'issue');
-- create trigger readmitted_approvals_truncate_fence before truncate on readmitted_approvals for each statement execute function legion_tree_fence();
-- create trigger architect_stalled_notices_tree_fence after insert or update or delete on architect_stalled_notices for each row execute function legion_tree_fence('tree', 'tree');
-- create trigger architect_stalled_notices_truncate_fence before truncate on architect_stalled_notices for each statement execute function legion_tree_fence();
-- create trigger design_changes_tree_fence after insert or update or delete on design_changes for each row execute function legion_tree_fence('exclusive');
-- create trigger design_changes_truncate_fence before truncate on design_changes for each statement execute function legion_tree_fence();
-- create trigger design_history_unread_tree_fence after insert or update or delete on design_history_unread for each row execute function legion_tree_fence('exclusive');
-- create trigger design_history_unread_truncate_fence before truncate on design_history_unread for each statement execute function legion_tree_fence();
-- create trigger design_gate_verdict_boots_tree_fence after insert or update or delete on design_gate_verdict_boots for each row execute function legion_tree_fence('exclusive');
-- create trigger design_gate_verdict_boots_truncate_fence before truncate on design_gate_verdict_boots for each statement execute function legion_tree_fence();
-- create unique index outbox_gated_steps_publish_project_unique
--   on outbox (issue)
--   where kind = 'gated_steps_publish';
-- create unique index outbox_design_gates_publish_issue_unique
--   on outbox (issue)
--   where kind = 'design_gates_publish';
-- drop index outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version = 20261225061823;
-- commit;

update issues set phase = 'admitted', issue_state = 'admitted', awaiting_gate_version = null, awaiting_artifact = null,
  awaiting_answered_at = null, awaiting_answered_by = null, awaiting_answered_detail = null,
  awaiting_answered_version = null, awaiting_answered_document_at = null, awaiting_answered_artifact = null,
  awaiting_answered_step = null, awaiting_since_seq = null, awaiting_since = null
  where phase = 'awaiting_person' and awaiting_ask is null and awaiting_gate_version is not null;

delete from outbox where kind in ('gate_seed', 'gated_steps_publish', 'design_gates_publish', 'design_changes',
  'pending_basis_seed', 'reparent_seed');

delete from outbox where kind in ('notice', 'controller_notice')
  and (payload->>'kind' in ('design-approved', 'design-changes-requested', 'carried-gate-opened', 'design-gate-overdue',
      'basis-ended', 'basis-changes-requested', 'checks-unapproved')
    or payload->>'decision' in ('design-approved', 'design-changes-requested', 'carried-gate-opened'));

update outbox set payload = payload - 'review' - 'artifact'
  where kind in ('notice', 'controller_notice') and (payload ? 'review' or payload ? 'artifact');

update outbox set payload = jsonb_set(payload, '{catch_up}', (payload->'catch_up') - 'gates' - 'carried')
  where kind in ('notice', 'controller_notice') and jsonb_typeof(payload->'catch_up') = 'object'
    and payload->'catch_up' ?| array['gates', 'carried'];

update outbox set payload = case
    when jsonb_typeof(payload->'catch_up'->'kept'->'decisions') = 'array'
      and jsonb_array_length(payload->'catch_up'->'kept'->'decisions') > 0
    then jsonb_set(payload, '{catch_up,kept}', jsonb_build_object('decisions',
      (select jsonb_agg(decision - 'seq' - 'artifact' - 'version' order by place)
        from jsonb_array_elements(payload->'catch_up'->'kept'->'decisions') with ordinality as named(decision, place))))
    else jsonb_set(payload, '{catch_up}', (payload->'catch_up') - 'kept') end
  where kind in ('notice', 'controller_notice') and jsonb_typeof(payload->'catch_up') = 'object'
    and jsonb_typeof(payload->'catch_up'->'kept') = 'object';

delete from outbox where kind = 'supervise' and payload ? 'news';

update outbox set payload = case
    when jsonb_typeof(payload->'kept'->'decisions') = 'array' and jsonb_array_length(payload->'kept'->'decisions') > 0
    then jsonb_set(payload, '{kept}', jsonb_build_object('decisions',
      (select jsonb_agg(decision - 'seq' - 'artifact' - 'version' order by place)
        from jsonb_array_elements(payload->'kept'->'decisions') with ordinality as named(decision, place))))
    else payload - 'kept' end
  where kind = 'supervise' and jsonb_typeof(payload->'kept') = 'object';

update outbox set payload = jsonb_set(payload, '{awaiting}', (payload->'awaiting') - 'GateVersion' - 'Artifact' - 'AnsweredDocument')
  where kind = 'supervise' and jsonb_typeof(payload->'awaiting') = 'object'
    and (payload->'awaiting' ? 'GateVersion' or payload->'awaiting' ? 'Artifact' or payload->'awaiting' ? 'AnsweredDocument');

delete from outbox where kind = 'state_change' and jsonb_typeof(payload->'changes') = 'array'
  and exists (select 1 from jsonb_array_elements(payload->'changes') as moved(change) where moved.change->>'field' = 'designGate')
  and not exists (select 1 from jsonb_array_elements(payload->'changes') as moved(change) where moved.change->>'field' <> 'designGate');

update outbox set payload = jsonb_set(payload, '{changes}',
    (select jsonb_agg(moved.change order by moved.place) from jsonb_array_elements(payload->'changes') with ordinality as moved(change, place)
      where moved.change->>'field' <> 'designGate'))
  where kind = 'state_change' and jsonb_typeof(payload->'changes') = 'array'
    and exists (select 1 from jsonb_array_elements(payload->'changes') as moved(change) where moved.change->>'field' = 'designGate');

delete from parked_decisions where decision in ('design-approved', 'design-changes-requested', 'carried-gate-opened');

drop function design_news_told_in(text);
drop function design_news_standing();
drop function design_news_openings(jsonb);
drop function design_news_credits(jsonb);
drop function design_news_opening_told(text, text, text, integer, bigint);
drop function design_news_opening_settled(text, text, text, boolean);
drop function design_news_folded(text, text, text, text, jsonb, timestamptz);
drop function design_news_recipient(text, text, text);
drop function design_news_current(text, text, bigint, bigint);
drop function design_news_known(jsonb, jsonb);

drop table design_news_inherited;
drop table design_news_told;
drop table design_changes;
drop table design_history_unread;
drop table design_gates;
drop table design_gate_verdict_boots;
drop table readmitted_approvals;
drop table architect_stalled_notices;
drop sequence design_news_opening_marks;

alter table issues drop constraint issues_awaiting_shape;
alter table issues drop column awaiting_gate_version, drop column awaiting_artifact,
  drop column awaiting_answered_version, drop column awaiting_answered_document_at,
  drop column awaiting_answered_artifact, drop column awaiting_answered_step, drop column view_of;
alter table issues add constraint issues_awaiting_shape check (
  case when phase = 'awaiting_person'
    then awaiting_ask is not null and held_from is null
      and (awaiting_answered_by is null or awaiting_answered_at is not null)
      and (awaiting_answered_detail is null or awaiting_answered_by is not null)
    else awaiting_ask is null
      and awaiting_answered_at is null and awaiting_answered_by is null and awaiting_answered_detail is null
      and awaiting_since_seq is null and awaiting_since is null
  end);

alter table parked_decisions drop column seq, drop column artifact, drop column version;

delete from pending_task_deliveries where news_only;

alter table pending_task_deliveries drop column design_news, drop column carried_news, drop column news_only,
  drop column news_mark, drop column carried_mark, drop column shim_record;

alter table handed_over_roots drop column gate_carried;

drop index outbox_gated_steps_publish_project_unique;
drop index outbox_design_gates_publish_issue_unique;
drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');
