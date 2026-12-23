-- The ID alone is not proof. A mint sets binding_proved on its own locked generation.
-- Existing proved personal starts are recognized at closure; no other proof is backfilled.
alter table oauth_session_bindings
  add column binding_id uuid not null default gen_random_uuid(),
  add column binding_proved boolean not null default false;

-- Existing grants carry no proof. New grants keep it even after the binding is replaced.
alter table approve_grants add column session_binding_id uuid;
alter table result_grants add column session_binding_id uuid;

-- No reference to the live binding: expiry and operator deletion must leave the evidence intact.
create table oauth_session_binding_history (
  binding_id uuid primary key,
  session text not null,
  person text,
  started_at timestamptz,
  ended_at timestamptz not null
);

create function track_oauth_session_binding_generation() returns trigger language plpgsql as $$
declare
  old_person text;
begin
  if tg_op = 'UPDATE' then
    -- Use the binding writers' definition of lapse. Renewing a live hold, or converting it to or
    -- from a reservation without changing the holder, leaves the same generation in place.
    if new.session = old.session and new.principal = old.principal
       and new.bound_at is not distinct from old.bound_at
       and not (old.expires_at <= now() and new.expires_at > now()) then
      new.binding_id := old.binding_id;
      return new;
    end if;
    new.binding_id := gen_random_uuid();
    new.binding_proved := false;
    if new.session <> old.session then
      new.bound_at := null;
    end if;
  end if;

  -- These are exchange.PersonPrincipal and oauthwire.ConsentedPrincipal's spellings. In the
  -- latter, the last colon separates the person from the sign-in ID.
  old_person := case
    when starts_with(old.principal, 'person:') then nullif(substr(old.principal, 8), '')
    when starts_with(old.principal, 'consented:') then substring(old.principal from '^consented:(.+):[^:]*$')
  end;
  if old.binding_proved or (old_person is not null and old.bound_at is not null) then
    -- Wall time when the old row is replaced or deleted under its lock, not commit time.
    insert into oauth_session_binding_history (binding_id, session, person, started_at, ended_at)
      values (old.binding_id, old.session, old_person, old.bound_at, clock_timestamp());
  end if;

  if tg_op = 'DELETE' then
    return old;
  end if;
  return new;
end
$$;

-- On UPDATE this runs after clear_replaced_oauth_session_binding_start, so an older writer's
-- replacement cannot retain the old start. DELETE includes the expiry sweep and operator frees.
create trigger track_oauth_session_binding_generation
  before update or delete on oauth_session_bindings for each row
  execute function track_oauth_session_binding_generation();

do $$
begin
  execute format('alter function %I.track_oauth_session_binding_generation() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
end
$$;
