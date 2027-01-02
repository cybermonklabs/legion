-- The original event layout is version zero. This column is separate from the
-- body so a reader can refuse a new layout before interpreting any of it.
alter table events add column body_version integer not null default 0;

-- Quarantine gates scheduling only; it does not end the session or its turn.
-- The retry key is (head, reason), not the driver or its lease epoch.
alter table sessions
    add column fault_epoch bigint,
    add column fault_head bigint,
    add column fault_reason text,
    add column fault_count integer not null default 0,
    add column quarantined boolean not null default false;

drop index sessions_unfinished;
create index sessions_runnable_id on sessions (id) where unfinished and not quarantined;
create index sessions_unfinished on sessions (lease_expires_at) where unfinished and not quarantined;
alter table sessions add constraint sessions_quarantine_reason_check
    check (not quarantined or (fault_reason is not null and fault_count > 0)) not valid;
alter table events add constraint events_body_version_check check (body_version >= 0) not valid;

-- Do not let a still-running older binary take a quarantined session.
create function public.agentsession_quarantine_fence() returns trigger
language plpgsql set search_path = pg_catalog, public as $$
begin
    if old.quarantined and new.lease_epoch <> old.lease_epoch then
        return null;
    end if;
    return new;
end;
$$;
create trigger sessions_quarantine_fence before update of lease_epoch on sessions
    for each row execute function public.agentsession_quarantine_fence();
revoke execute on function public.agentsession_quarantine_fence() from public;
