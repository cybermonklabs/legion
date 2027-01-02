-- Operator release reads the row it changes with RETURNING old, which PostgreSQL 18 added.
do $$
begin
    if current_setting('server_version_num')::int < 180000 then
        raise exception 'the agent session log needs PostgreSQL 18 or later';
    end if;
end;
$$;

-- A lease counts against its session only if it ended before its holder marked the session
-- resumed. Leases held while this runs count as marked. fault_charged_* name the last expired
-- lease charged as a death, so the live driver that only lost it can take the charge back.
alter table sessions add column lease_resumed boolean not null default true,
    add column fault_charged_epoch bigint,
    add column fault_charged_count integer;
