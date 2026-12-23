-- A reservation or older writer can leave a binding without a proved start. Do not backfill it.
alter table oauth_session_bindings add column bound_at timestamptz;

-- Older replicas and configuration reservations do not set bound_at. When they replace a
-- binding, do not let the replacement inherit the preceding binding's proof.
create function clear_replaced_oauth_session_binding_start() returns trigger
language plpgsql set search_path = pg_catalog, pg_temp as $$
begin
  if new.principal <> old.principal or (old.expires_at <= now() and new.expires_at > now()) then
    new.bound_at := null;
  end if;
  return new;
end;
$$;

create trigger clear_replaced_oauth_session_binding_start
  before update of principal, expires_at on oauth_session_bindings for each row
  when (old.bound_at is not null and new.bound_at is not distinct from old.bound_at)
  execute function clear_replaced_oauth_session_binding_start();
