-- 20261227053450_upgrade_repair.up.sql — the records that carry a store's stopped claims, pauses,
-- releases and uncertain effects across the v36 upgrade, and the fence that keeps an earlier
-- daemon from taking a writer epoch on the store they describe.
--
-- upgrade_cutover holds one row per conversion: its conversion ID, its state (`native` for a store
-- that reached this schema with no conversion, `converted`, or `reversed`), the versions
-- schema_version held when the row was written, the admission contract, the converting boot, and
-- per lossy version how its losses were kept (`captured`, or `unavailable_history` for a version
-- applied with no capture). At most one row is not `reversed`. Where no such row stands and no
-- lossy version is pending, this migration writes a `native` one.
--
-- claim_holds keeps a claim's deliberate stop (class operator or controller) with the identity it
-- was captured under; person_holds keeps a task's, or an issue's own phase's, wait for a person,
-- with captured_seq, the greater of its issue's dispatch_issues.applied_seq and
-- issues.last_dispatch_seq when the hold was captured: a release event of that sequence or an
-- earlier one releases nothing. A hold an earlier run of this file wrote with no captured_seq takes
-- its issue's sequence at this run. A hold stands until consumed_at is set, once.
-- project_pauses.holds_controller is each pause's controller scope; every insert names it. A pause
-- the daemon opens stores it when it begins: true for an operator's pause, false for the
-- controller's own. This file fills it once for each pause that began before it ran: true for a
-- pause with a stop row of the controller, or for an operator's pause that began after
-- 20261225235302 was applied, and false for every other pause.
-- release_obligations keeps an idle or project release's owed work by stage, effect_reconciliations
-- an external call that may have been sent, with its original lease and the evidence that settles
-- it, and writer_retirements a project's fenced epoch at the retirement of its writer. The upgrade_*_rows,
-- upgrade_captured_values and upgrade_join_wait_tasks tables keep what a conversion captured before
-- each lossy statement ran, the rows a migration inserted, and the rows it archived with the
-- reason; no daemon writes them. task_take_requests.start_row is the outbox sequence value a take
-- drew when the daemon reserved it, 0 for a take reserved before this file ran: a claim whose
-- stop mark (claims.stopped_start_row) the conversion kept from a stop made before the upgrade
-- runs a task taken above that mark, and none at or below it. A `claims stop` made on this release
-- writes no mark: it ends the running session, and the claim's owed start stands.
-- core_start_errors.start_row is the outbox sequence value a start refused for a lost model drew
-- when the daemon recorded the refusal outside a boot, 0 for a refusal a boot recorded, a launch
-- failure, or a row written before this file ran: the boot hands such a claim's worker back a
-- refused start above that mark, and none at or below it.
--
-- Every statement can run again, and runs on a store of any version, so a conversion can run this
-- file ahead of the pending range whose losses it captures and again at its sorted place. The
-- holds_controller statements wait for project_pauses (20261115194357), the fence triggers for
-- legion_tree_fence (20261222035058) and the admission trigger for the leader table
-- (20261222050643), start_row for task_take_requests (20261225032803) and for core_start_errors
-- (20261217084905): on a store without them, the run at the sorted place makes them.
--
-- leader_admission refuses each insert of a leader row and each update of its epoch or project
-- unless the transaction set legion.leader_admission to the standing cutover row's admission
-- contract and holds the migration lock (pg_advisory_xact_lock(1208001)): a daemon that does not
-- know these records takes no epoch, so it writes nothing. A boot's update of leader.boot alone
-- passes.
--
-- Before running the way back, stop every daemon of the database. The way back refuses on a
-- converted store, whose way back is the conversion's inverse (it keeps the capture), and while an
-- open pause's controller scope is not the one the release before reads from who opened the pause
-- (an operator's pause holds the controller, the controller's own does not), a claim or person hold
-- stands, an effect is unreconciled, or a start fenced to a pod round is owed: an earlier release
-- keeps none of them.
--
-- begin;
-- do $way_back$
-- begin
--     if exists (select 1 from upgrade_cutover where state = 'converted') then
--         raise exception 'the store was converted; its way back is the conversion''s inverse, which keeps the capture';
--     end if;
--     if exists (select 1 from project_pauses where ended_at is null and holds_controller is distinct from (by_kind = 'operator')) then
--         raise exception 'an open pause''s controller scope is not the one the release before reads from who opened it';
--     end if;
--     if exists (select 1 from claim_holds where consumed_at is null)
--         or exists (select 1 from person_holds where consumed_at is null) then
--         raise exception 'a hold stands, which an earlier release cannot keep';
--     end if;
--     if exists (select 1 from effect_reconciliations where state = 'pending') then
--         raise exception 'an effect that may have been sent is not reconciled';
--     end if;
--     if exists (select 1 from outbox where kind = 'supervise' and payload->>'op' = 'start' and payload ? 'roundFence') then
--         raise exception 'a fenced start is still owed, which an earlier release cannot read';
--     end if;
-- end $way_back$;
-- drop trigger if exists leader_admission on leader;
-- drop function if exists legion_leader_admission();
-- alter table project_pauses drop column if exists holds_controller;
-- alter table task_take_requests drop column if exists start_row;
-- alter table core_start_errors drop column if exists start_row;
-- drop table if exists claim_holds, person_holds, release_obligations, effect_reconciliations, writer_retirements,
--     upgrade_captured_rows, upgrade_inserted_rows, upgrade_captured_values, upgrade_archived_rows,
--     upgrade_join_wait_tasks, upgrade_cutover;
-- delete from schema_version where version = 20261227053450;
-- commit;
create table if not exists upgrade_cutover (
    conversion_id uuid primary key default gen_random_uuid(),
    state text not null check (state in ('native', 'converted', 'reversed')),
    recorded_versions bigint[] not null,
    admission_contract text not null check (admission_contract <> ''),
    boot bigint,
    capture jsonb not null default '{}'::jsonb check (jsonb_typeof(capture) = 'object'),
    written_at timestamptz not null default now(),
    state_at timestamptz not null default now()
);
create unique index if not exists upgrade_cutover_one_standing on upgrade_cutover ((true)) where state <> 'reversed';

create table if not exists claim_holds (
    id bigserial primary key,
    conversion_id uuid not null references upgrade_cutover (conversion_id),
    token text not null check (token <> ''),
    class text not null check (class in ('operator', 'controller')),
    project text not null,
    tree text not null default '',
    issue text not null default '',
    role text not null check (role <> ''),
    tree_epoch bigint not null,
    claim_generation bigint not null,
    issue_generation bigint,
    session text not null default '',
    incarnation text not null default '',
    run_key jsonb,
    entry bigint,
    delivery_id text,
    owed_start_row bigint,
    reason text not null default '',
    held_at timestamptz not null,
    consumed_at timestamptz,
    consumed_by text check (consumed_by in ('operator', 'controller')),
    consumed_by_session text,
    consumption_id text,
    constraint claim_holds_consumed check (
        (consumed_at is null) = (consumed_by is null) and (consumed_by is null) = (consumed_by_session is null)
        and (consumed_by is null) = (consumption_id is null))
);
create unique index if not exists claim_holds_one_standing on claim_holds (token) where consumed_at is null;

create table if not exists person_holds (
    id bigserial primary key,
    conversion_id uuid not null references upgrade_cutover (conversion_id),
    issue text not null check (issue ~ '^[A-Z][A-Z0-9]*-[0-9]+$'),
    generation bigint not null,
    plan_version bigint not null,
    task text not null default '',
    hold_reason text not null default '' check (hold_reason in ('', 'escalated')),
    waits_for text not null default '',
    held_at timestamptz not null,
    captured_seq bigint not null,
    consumed_at timestamptz,
    consumed_by text,
    consumption_id text,
    constraint person_holds_consumed check (
        (consumed_at is null) = (consumed_by is null) and (consumed_by is null) = (consumption_id is null))
);
create unique index if not exists person_holds_one_standing on person_holds (issue, generation, task) where consumed_at is null;

do $person_holds$
begin
    alter table person_holds add column if not exists captured_seq bigint;
    if exists (select 1 from person_holds where captured_seq is null) then
        update person_holds h set captured_seq = greatest(
                coalesce((select d.applied_seq from dispatch_issues d where d.key = h.issue), 0),
                coalesce((select i.last_dispatch_seq from issues i where i.key = h.issue), 0))
            where h.captured_seq is null;
    end if;
    alter table person_holds alter column captured_seq set not null;
end $person_holds$;

do $pauses$
begin
    if to_regclass('project_pauses') is null then
        return;
    end if;
    alter table project_pauses add column if not exists holds_controller boolean;
    update project_pauses p set holds_controller =
        exists (select 1 from project_pause_stops s where s.pause_id = p.id and s.issue = '' and s.role = 'controller')
        or coalesce(p.by_kind = 'operator'
            and p.began_at > (select v.applied_at from schema_version v where v.version = 20261225235302), false)
      where holds_controller is null;
    alter table project_pauses alter column holds_controller set not null;
end $pauses$;

do $takes$
begin
    if to_regclass('task_take_requests') is null then
        return;
    end if;
    alter table task_take_requests add column if not exists start_row bigint not null default 0;
end $takes$;

do $start_errors$
begin
    if to_regclass('core_start_errors') is null then
        return;
    end if;
    alter table core_start_errors add column if not exists start_row bigint not null default 0;
end $start_errors$;

create table if not exists release_obligations (
    id bigserial primary key,
    conversion_id uuid not null references upgrade_cutover (conversion_id),
    release_id bigint not null,
    kind text not null check (kind in ('idle', 'project')),
    stage text not null check (stage in ('uncommitted', 'committed', 'recorded')),
    project text not null,
    issue text not null default '',
    pod_uid text not null default '',
    claim_token text not null default '',
    owed_start_row bigint,
    receipt jsonb,
    written_at timestamptz not null default now(),
    settled_at timestamptz,
    settled_as text,
    constraint release_obligations_settled check ((settled_at is null) = (settled_as is null))
);

create table if not exists effect_reconciliations (
    id bigserial primary key,
    conversion_id uuid not null references upgrade_cutover (conversion_id),
    operation text not null check (operation in (
        'supervise_start', 'suspend', 'launch_uncertain', 'release_teardown', 'workspace_removal', 'notice')),
    project text not null,
    issue text not null default '',
    claim_token text not null default '',
    incarnation text not null default '',
    locator jsonb,
    outbox_row bigint,
    lease_token text,
    lease_until timestamptz,
    attempts integer,
    next_at timestamptz,
    payload jsonb,
    release_id bigint,
    pod_uid text not null default '',
    state text not null default 'pending' check (state in ('pending', 'settled')),
    reason text not null check (reason <> ''),
    outcome text,
    evidence jsonb,
    written_at timestamptz not null default now(),
    settled_at timestamptz,
    constraint effect_reconciliations_settled check (
        (state = 'settled') = (settled_at is not null) and (settled_at is null) = (outcome is null))
);
alter table effect_reconciliations add column if not exists locator jsonb;
create index if not exists effect_reconciliations_pending on effect_reconciliations (project, id) where state = 'pending';
create index if not exists effect_reconciliations_pending_claim on effect_reconciliations (claim_token) where state = 'pending';

create table if not exists writer_retirements (
    project text not null,
    fenced_epoch bigint not null,
    retired_at timestamptz not null,
    primary key (project, fenced_epoch)
);

create table if not exists upgrade_captured_rows (
    conversion_id uuid not null,
    version bigint not null,
    statement text not null,
    relation text not null,
    row_key text not null,
    row_image jsonb not null,
    primary key (conversion_id, version, statement, relation, row_key)
);
create table if not exists upgrade_inserted_rows (
    conversion_id uuid not null,
    version bigint not null,
    relation text not null,
    row_key text not null,
    primary key (conversion_id, version, relation, row_key)
);
create table if not exists upgrade_captured_values (
    conversion_id uuid not null,
    version bigint not null,
    name text not null,
    value jsonb not null,
    primary key (conversion_id, version, name)
);
create table if not exists upgrade_archived_rows (
    conversion_id uuid not null,
    relation text not null,
    row_key text not null,
    reason text not null check (reason in ('superseded', 'cancelled', 'not_delivered', 'spent', 'no_authority')),
    row_image jsonb not null,
    primary key (conversion_id, relation, row_key)
);
create table if not exists upgrade_join_wait_tasks (
    conversion_id uuid not null,
    issue text not null,
    generation bigint not null,
    task text not null,
    archived_row bigint not null,
    primary key (conversion_id, issue, generation, task)
);

do $fences$
begin
    if to_regprocedure('legion_tree_fence()') is null then
        return;
    end if;
    drop trigger if exists claim_holds_tree_fence on claim_holds;
    create trigger claim_holds_tree_fence after insert or update or delete on claim_holds
        for each row execute function legion_tree_fence('claim', 'token');
    drop trigger if exists claim_holds_truncate_fence on claim_holds;
    create trigger claim_holds_truncate_fence before truncate on claim_holds
        for each statement execute function legion_tree_fence();
    drop trigger if exists person_holds_tree_fence on person_holds;
    create trigger person_holds_tree_fence after insert or update or delete on person_holds
        for each row execute function legion_tree_fence('issue', 'issue');
    drop trigger if exists person_holds_truncate_fence on person_holds;
    create trigger person_holds_truncate_fence before truncate on person_holds
        for each statement execute function legion_tree_fence();
    drop trigger if exists release_obligations_tree_fence on release_obligations;
    create trigger release_obligations_tree_fence after insert or update or delete on release_obligations
        for each row execute function legion_tree_fence('exclusive');
    drop trigger if exists release_obligations_truncate_fence on release_obligations;
    create trigger release_obligations_truncate_fence before truncate on release_obligations
        for each statement execute function legion_tree_fence();
    drop trigger if exists effect_reconciliations_tree_fence on effect_reconciliations;
    create trigger effect_reconciliations_tree_fence after insert or update or delete on effect_reconciliations
        for each row execute function legion_tree_fence('exclusive');
    drop trigger if exists effect_reconciliations_truncate_fence on effect_reconciliations;
    create trigger effect_reconciliations_truncate_fence before truncate on effect_reconciliations
        for each statement execute function legion_tree_fence();
end $fences$;

with lossy (version) as (
    select unnest(array[20261223231252, 20261224031636, 20261224031758, 20261225235258, 20261225235259,
        20261225235300, 20261225235301, 20261225235302, 20261225235303, 20261225235304, 20261225235305,
        20261225235306, 20261225235355, 20261225235356]::bigint[])
)
insert into upgrade_cutover (state, recorded_versions, admission_contract, capture)
select 'native',
    (select array_agg(v.version order by v.version) from schema_version v),
    'legion-upgrade-repair-1',
    (select jsonb_object_agg(lossy.version::text, 'unavailable_history') from lossy)
where not exists (select 1 from upgrade_cutover where state <> 'reversed')
  and not exists (select 1 from lossy where not exists (select 1 from schema_version v where v.version = lossy.version));

create or replace function legion_leader_admission() returns trigger language plpgsql as $admission$
declare
    contract text;
begin
    select admission_contract into contract from upgrade_cutover where state <> 'reversed';
    if contract is null
        or current_setting('legion.leader_admission', true) is distinct from contract
        or not exists (select 1 from pg_locks l
            where l.locktype = 'advisory' and l.pid = pg_backend_pid() and l.granted
              and l.database = (select d.oid from pg_database d where d.datname = current_database())
              and l.classid = 0 and l.objid = 1208001 and l.objsubid = 1) then
        raise exception using errcode = 'LGA01',
            message = format('leader_admission: project %s takes no epoch: this daemon does not keep the upgrade repair''s records', new.project);
    end if;
    return new;
end $admission$;
do $leader$
begin
    if to_regclass('leader') is null then
        return;
    end if;
    drop trigger if exists leader_admission on leader;
    create trigger leader_admission before insert or update of epoch, project on leader
        for each row execute function legion_leader_admission();
end $leader$;
