-- Each build can try an unchanged history once per lease, up to the
-- driver's fault limit. Keep earlier exhausted builds when a new one tries.
alter table sessions add column fault_builds jsonb not null default '{}',
    add column lease_build text,
    add column lease_driver_head bigint not null default 0,
    add column unreadable_at bigint,
    add column quarantined_at timestamptz;
update sessions set fault_builds = jsonb_build_object('unversioned',
    jsonb_build_object('count', fault_count, 'reason', fault_reason)),
    fault_head = coalesce((select max(e.seq) from events e where e.session_id = sessions.id and e.author = 'driver'
        and e.kind not in ('input','close_requested','cancel_requested','compact_requested','workspace_set')), 0),
    quarantined_at = case when quarantined then lease_expires_at end
    where fault_count > 0;

-- Every scheduler now applies its own build filter to unfinished sessions.
drop index sessions_runnable_id;
drop index sessions_unfinished;
create index sessions_runnable_id on sessions (id) where unfinished;
create index sessions_unfinished on sessions (lease_expires_at) where unfinished;

-- A version-aware acquire clears the visible status, but an older acquire
-- that leaves it set must still be fenced.
create or replace function public.agentsession_quarantine_fence() returns trigger
language plpgsql set search_path = pg_catalog, public as $$
begin
    if old.quarantined and new.quarantined and new.lease_epoch <> old.lease_epoch then
        return null;
    end if;
    return new;
end;
$$;

create table session_quarantine_releases (
    id bigint generated always as identity primary key,
    session_id uuid not null references sessions(id),
    actor text not null,
    note text not null,
    fault_reason text not null,
    released_at timestamptz not null default clock_timestamp()
);
grant insert, select on session_quarantine_releases to agentsession_driver;
create index session_quarantine_release_last on session_quarantine_releases (session_id, id desc);
grant select on session_quarantine_releases to agentsession_reader, agentsession_gateway;
