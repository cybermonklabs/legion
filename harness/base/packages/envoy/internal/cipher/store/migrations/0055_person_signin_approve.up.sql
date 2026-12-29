-- packages/envoy/internal/cipher/store/migrations/0055_person_signin_approve.up.sql
-- A box sign-in starts without approve. This migration only adds schema, so the previous
-- release can still serve: it does not write approve, and its inserts leave it false. The
-- constant default also makes existing rows read false without rewriting the table.
--
-- A sign-in holds at most one request, bound to its person and box key. Deleting a legacy
-- sign-in that records no account also deletes its request, so no decision outlives that row.
-- The record ID and code use the same forms the broker reads on its device sign-in page.
-- The deadline does not move, and an overdue pending request reads as expired without a write.
--
-- A request starts pending with no decision. The guard fixes its identity, code, deadline and
-- creation transaction at insert, so a writer cannot move a request to another box, extend it,
-- or make it look like an earlier trade opened it. A later transaction may decide it once,
-- recording its own transaction ID and the time. A decision cannot be edited or reopened.
--
-- An approval can set approve only on its own live sign-in and only in its decision transaction.
-- The guard refuses an insert with approve true, a change back to false, and an approval on a
-- revoked row. Revocation does not rewrite the recorded decision. Ordinary last-use and revoke
-- updates do not fire the approve guard. All guard refusals use SQLSTATE 23514.
--
-- Both functions pin search_path as 0053 does, so the caller's temporary tables, functions or
-- operators cannot change the guards' reads or comparisons.
alter table person_signins add column approve boolean not null default false;

create table person_signin_approve_requests (
  id text primary key check (id ~ '^[0-9a-f]{64}$'),
  person text not null,
  thumbprint text not null,
  code text not null unique check (code ~ '^[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}$'),
  created_at timestamptz not null default now(),
  expires_at timestamptz not null,
  created_xact xid8 not null default pg_current_xact_id(),
  state text not null default 'pending' check (state in ('pending', 'approved', 'refused')),
  decided_at timestamptz,
  decided_by text,
  decided_xact xid8,
  unique (person, thumbprint),
  foreign key (person, thumbprint) references person_signins (person, thumbprint) on delete cascade
);

create function guard_person_signin_approve() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    raise exception 'a person sign-in is inserted without approve' using errcode = 'check_violation';
  end if;
  if old.approve is false and new.approve is true
      and old.revoked_at is null and new.revoked_at is null
      and (new.person, new.thumbprint) = (old.person, old.thumbprint)
      and exists (select 1 from person_signin_approve_requests
        where person = old.person and thumbprint = old.thumbprint and state = 'approved'
          and decided_xact = pg_current_xact_id()) then
    return new;
  end if;
  raise exception 'approve only changes to true in the transaction that approves this live sign-in''s request'
    using errcode = 'check_violation';
end
$$;

create trigger person_signins_approve_insert_guard before insert on person_signins for each row
  when (new.approve) execute function guard_person_signin_approve();

create trigger person_signins_approve_update_guard before update of approve on person_signins for each row
  when (old.approve is distinct from new.approve) execute function guard_person_signin_approve();

create function guard_person_signin_approve_request() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if new.state is distinct from 'pending' or new.decided_at is not null
        or new.decided_by is not null or new.decided_xact is not null
        or new.created_xact is distinct from pg_current_xact_id() then
      raise exception 'an approve request starts pending in its own creation transaction with no decision'
        using errcode = 'check_violation';
    end if;
    return new;
  end if;

  if (new.id, new.person, new.thumbprint, new.code, new.created_at, new.expires_at, new.created_xact)
      is distinct from (old.id, old.person, old.thumbprint, old.code, old.created_at, old.expires_at, old.created_xact) then
    raise exception 'an approve request keeps its identity, code, times and creation transaction'
      using errcode = 'check_violation';
  end if;
  if new is not distinct from old then
    return new;
  end if;
  if old.state = 'pending' and new.state in ('approved', 'refused')
      and new.decided_xact = pg_current_xact_id() and new.decided_at is not null
      and old.created_xact <> pg_current_xact_id() then
    return new;
  end if;
  raise exception 'an approve request is decided once, after its creation transaction, with the decision time and transaction ID'
    using errcode = 'check_violation';
end
$$;

create trigger person_signin_approve_requests_guard before insert or update on person_signin_approve_requests
  for each row execute function guard_person_signin_approve_request();

do $$
begin
  execute format('alter function %I.guard_person_signin_approve() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
  execute format('alter function %I.guard_person_signin_approve_request() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
end
$$;
