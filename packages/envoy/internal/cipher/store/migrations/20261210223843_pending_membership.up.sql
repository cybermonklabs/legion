-- Payload-free membership: permanent serialization anchors, the active entries
-- that explicit pages select from, and the generation marker the page reader
-- checks. No trigger is installed here: the explicit runner waits until every
-- migration, including any later rights migration, has committed before it
-- installs the active, seed and source triggers.
create table pending_memberships (
  record_id text primary key,
  approver text not null,
  created_at timestamptz not null,
  stored_pending tstzrange,
  pending tstzrange,
  expired tstzrange,
  dismissed boolean not null default false,
  computed boolean not null default false,
  revision bigint not null default 0,
  -- These bounds support the retained anchor indexes checked before generation
  -- activation. Page selection uses the active-entry bounds below.
  stored_pending_from timestamptz generated always as (
    case when stored_pending is not null and not isempty(stored_pending)
         then coalesce(lower(stored_pending), '-infinity'::timestamptz) end
  ) stored,
  pending_from timestamptz generated always as (
    case when pending is not null and not isempty(pending)
         then coalesce(lower(pending), '-infinity'::timestamptz) end
  ) stored,
  pending_until timestamptz generated always as (
    case when pending is not null and not isempty(pending)
         then coalesce(upper(pending), 'infinity'::timestamptz) end
  ) stored
);

-- Exactly the anchors with at least one non-empty interval, written only by the
-- active maintenance trigger from computed anchor INSERT and UPDATE.
create table pending_membership_entries (
  record_id text primary key,
  approver text not null,
  created_at timestamptz not null,
  stored_pending tstzrange,
  pending tstzrange,
  expired tstzrange,
  -- The bounds of stored_pending and pending as timestamps, the keys the page's
  -- partial indexes hold after the creation order: a B-tree compares them with
  -- now() inside the index scan, before any heap visit. A range containment is
  -- no B-tree operator, so the scan would check it only after each row's
  -- visibility check, which reads the heap page of a row not yet all-visible.
  -- Every derived range is half-open, [lower, upper), so it contains now() when
  -- lower <= now() < upper, and an unbounded side reads as an infinity. An empty
  -- range contains nothing and reads null, which no comparison matches. A
  -- derived stored_pending is unbounded above, so its lower bound decides it.
  stored_pending_from timestamptz generated always as (
    case when stored_pending is not null and not isempty(stored_pending)
         then coalesce(lower(stored_pending), '-infinity'::timestamptz) end
  ) stored,
  pending_from timestamptz generated always as (
    case when pending is not null and not isempty(pending)
         then coalesce(lower(pending), '-infinity'::timestamptz) end
  ) stored,
  pending_until timestamptz generated always as (
    case when pending is not null and not isempty(pending)
         then coalesce(upper(pending), 'infinity'::timestamptz) end
  ) stored
);

create table pending_membership_generations (
  generation bigint primary key,
  seed_trigger_installed boolean not null default false,
  seed_cursor text not null default '',
  seeded_rows bigint not null default 0,
  seed_complete boolean not null default false,
  tracking_active boolean not null default false,
  backfilled_rows bigint not null default 0,
  reconciled boolean not null default false,
  reconciled_anchors bigint not null default 0,
  reconciled_records bigint not null default 0,
  ready boolean not null default false,
  completed_at timestamptz,
  failing_stage text not null default ''
);

-- The marker and pending_membership_version() name the same incomplete current
-- generation. Only the explicit runner's phase marks it ready.
insert into pending_membership_generations(generation) values (2);

-- A migration that changes the derivation increments this version. The explicit
-- runner then starts a new incomplete generation, re-seeds it and reconciles it
-- in full. The installed triggers stay in place across generations and keep
-- maintaining anchors with the current derivation, including before that run.
create function pending_membership_version() returns bigint
language sql immutable security invoker as $$ select 2::bigint $$;

-- One result per supplied id, including deleted sources. Multiplicity is not
-- collapsed into an invented source: a record with more than one request row gets
-- no request-derived family, a machine login with more than one terminal event
-- (possible only once credential_request_decision is dropped) gets no family, and
-- reconciliation refuses activation on either count until the source is repaired.
-- Multiplicity alone never refuses a source write. A secret record's membership follows its
-- request row alone, so its terminal events are not read.
create function pending_membership_derive(record_ids text[])
returns table(record_id text, stored_pending tstzrange, pending tstzrange,
              expired tstzrange, dismissed boolean, request_count bigint,
              terminal_event_count bigint)
language sql stable security invoker as $$
  select ids.id,
    case
      when cr.kind='agent_secret' and req.state='pending' then tstzrange(req.judge_until,null,'[)')
      when cr.kind='launcher_credential' and te.n=0 then tstzrange(null,null,'[)')
    end,
    case
      when cr.kind='agent_secret' and req.state='pending' then
        case when req.judge_until is not null and req.pending_expires_at is not null
                  and req.judge_until>=req.pending_expires_at then null
             else tstzrange(req.judge_until,req.pending_expires_at,'[)') end
      when cr.kind='launcher_credential' and te.n=0 then tstzrange(null,cr.expires_at,'[)')
    end,
    case
      when dm.dismissed then null
      when cr.kind='agent_secret' and req.state='pending' and req.pending_expires_at is not null then tstzrange(req.pending_expires_at,null,'[)')
      when cr.kind='agent_secret' and req.state='expired' then tstzrange(null,null,'[)')
      when cr.kind='agent_secret' and req.state='cancelled' and req.pending_expires_at<=req.decided_at then tstzrange(null,null,'[)')
      when cr.kind='launcher_credential' and te.n=0 and cr.expires_at is not null then tstzrange(cr.expires_at,null,'[)')
      when cr.kind='launcher_credential' and te.n=1 and te.event='expired' then tstzrange(null,null,'[)')
    end,
    dm.dismissed, req.n, te.n
  from unnest(record_ids) ids(id)
  left join credential_requests cr on cr.id=ids.id
  -- One read of the record's request rows counts them and, only when exactly one
  -- exists, returns its fields.
  cross join lateral (
    select count(*) n,
      case when count(*)=1 then min(r.state) end state,
      case when count(*)=1 then min(r.judge_until) end judge_until,
      case when count(*)=1 then min(r.pending_expires_at) end pending_expires_at,
      case when count(*)=1 then min(r.decided_at) end decided_at
    from (select q.state,q.judge_until,q.pending_expires_at,q.decided_at from requests q
      where q.record_id=ids.id limit 2) r
  ) req
  cross join lateral (select count(*) n, min(terminal.event) event from (select ev.event from credential_request_events ev
    where cr.kind='launcher_credential' and ev.record_id=ids.id and ev.event in ('approved','denied','expired','cancelled')
    limit 2) terminal) te
  cross join lateral (select exists(select 1 from credential_request_dismissals d where d.record_id=ids.id) dismissed) dm
$$;

-- A writer's snapshot must see that tracking was activated in some generation.
-- A snapshot older than the first cutover cannot rely on the seeded anchors.
-- Later derivation versions keep the same installed triggers, so a version bump
-- alone must not refuse source writes before the explicit runner starts it.
create function pending_membership_require_tracking() returns void
language plpgsql volatile security invoker as $$
begin
  if not exists(select 1 from pending_membership_generations where tracking_active) then
    raise exception 'pending membership tracking generation is not visible in this transaction'
      using errcode='serialization_failure';
  end if;
end
$$;

create function pending_membership_refresh(affected_id text) returns void
language plpgsql volatile security invoker as $$
declare
  projection record;
begin
  if affected_id is null then return; end if;
  -- Do not combine this wait with the source reads. At READ COMMITTED the later
  -- statement sees the previous anchor holder's commit. At REPEATABLE READ a
  -- stale row version (or an invisible anchor) refuses the source transaction.
  perform 1 from pending_memberships where record_id=affected_id for update;
  if not found then
    raise exception 'pending membership anchor is not visible in this transaction'
      using errcode='serialization_failure';
  end if;
  select * into strict projection from pending_membership_derive(array[affected_id]);
  update pending_memberships set stored_pending=projection.stored_pending,
    pending=projection.pending, expired=projection.expired,
    dismissed=projection.dismissed, computed=true, revision=revision+1
  where record_id=affected_id;
end
$$;

create function pending_membership_seed_record() returns trigger
language plpgsql volatile security invoker as $$
begin
  insert into pending_memberships(record_id,approver,created_at)
    values(new.id,new.approver,new.created_at) on conflict do nothing;
  return null;
end
$$;

create function pending_membership_track_record() returns trigger
language plpgsql volatile security invoker as $$
begin
  perform pending_membership_require_tracking();
  if tg_op='INSERT' then
    insert into pending_memberships(record_id,approver,created_at)
      values(new.id,new.approver,new.created_at) on conflict do nothing;
    perform pending_membership_refresh(new.id);
  else
    perform pending_membership_refresh(old.id);
  end if;
  return null;
end
$$;

create function pending_membership_track_reference() returns trigger
language plpgsql volatile security invoker as $$
declare
  old_id text;
  new_id text;
  affected text;
begin
  -- AFTER ROW means a terminal-event ON CONFLICT DO NOTHING never reaches here.
  if tg_op<>'INSERT' then old_id:=old.record_id; end if;
  if tg_op<>'DELETE' then new_id:=new.record_id; end if;
  if tg_table_name='credential_request_events' then
    if tg_op<>'INSERT' then
      if old.event not in ('approved','denied','expired','cancelled') then old_id:=null; end if;
    end if;
    if tg_op<>'DELETE' then
      if new.event not in ('approved','denied','expired','cancelled') then new_id:=null; end if;
    end if;
  end if;
  if old_id is null and new_id is null then return null; end if;
  perform pending_membership_require_tracking();
  for affected in select distinct id from unnest(array[old_id,new_id]) ids(id) where id is not null order by id loop
    perform pending_membership_refresh(affected);
  end loop;
  return null;
end
$$;

create function pending_membership_install_seed() returns void
language plpgsql volatile security invoker as $$
begin
  create trigger pending_membership_seed after insert on credential_requests
    for each row execute function pending_membership_seed_record();
end
$$;

create function pending_membership_install_tracking() returns void
language plpgsql volatile security invoker as $$
begin
  drop trigger if exists pending_membership_seed on credential_requests;
  create or replace trigger pending_membership_record after insert or delete on credential_requests
    for each row execute function pending_membership_track_record();
  create or replace trigger pending_membership_request after insert or update or delete on requests
    for each row execute function pending_membership_track_reference();
  create or replace trigger pending_membership_event after insert or update or delete on credential_request_events
    for each row execute function pending_membership_track_reference();
  create or replace trigger pending_membership_dismissal after insert or update or delete on credential_request_dismissals
    for each row execute function pending_membership_track_reference();
end
$$;

-- Inserts or updates the active entry from the computed anchor's own fields, and
-- deletes it only when all three intervals are empty. The anchor is never deleted.
create function pending_membership_sync_entry() returns trigger
language plpgsql volatile security invoker as $$
begin
  if coalesce(not isempty(new.stored_pending),false)
      or coalesce(not isempty(new.pending),false)
      or coalesce(not isempty(new.expired),false) then
    insert into pending_membership_entries as entry(record_id,approver,created_at,stored_pending,pending,expired)
      values(new.record_id,new.approver,new.created_at,new.stored_pending,new.pending,new.expired)
      on conflict(record_id) do update set approver=excluded.approver,created_at=excluded.created_at,
        stored_pending=excluded.stored_pending,pending=excluded.pending,expired=excluded.expired
      where (entry.approver,entry.created_at,entry.stored_pending,entry.pending,entry.expired)
        is distinct from (excluded.approver,excluded.created_at,excluded.stored_pending,excluded.pending,excluded.expired);
  else
    delete from pending_membership_entries where record_id=new.record_id;
  end if;
  return null;
end
$$;

-- Source triggers can already write anchors when this runs, so the explicit
-- runner calls it only after every pending grant migration has committed.
create function pending_membership_install_entries() returns void
language plpgsql volatile security invoker as $$
begin
  create or replace trigger pending_membership_entry after insert or update on pending_memberships
    for each row when (new.computed) execute function pending_membership_sync_entry();
end
$$;

-- As with the account guards, pin names/operators without elevating privileges.
do $$
declare
  signature text;
  tables_schema text:=current_schema();
begin
  foreach signature in array array[
    'pending_membership_version()', 'pending_membership_derive(text[])',
    'pending_membership_require_tracking()', 'pending_membership_refresh(text)',
    'pending_membership_seed_record()', 'pending_membership_track_record()',
    'pending_membership_track_reference()', 'pending_membership_install_seed()',
    'pending_membership_install_tracking()', 'pending_membership_sync_entry()',
    'pending_membership_install_entries()'
  ] loop
    execute format('alter function %I.%s set search_path = pg_catalog, %I, pg_temp',tables_schema,signature,tables_schema);
    execute format('revoke all privileges on function %I.%s from public',tables_schema,signature);
  end loop;
end
$$;
