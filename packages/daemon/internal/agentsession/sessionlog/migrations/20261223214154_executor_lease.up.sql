-- Old executors must register under this schema before drivers route calls to them.
alter table executors add column expires_at timestamptz not null default '-infinity';
create index executors_expiry on executors (expires_at);
grant select (expires_at), update (expires_at) on executors to agentsession_executor;
grant delete on executors to agentsession_driver;

create function public.agentsession_check_registered_tool_start() returns trigger
language plpgsql set search_path = pg_catalog as $$
declare
    expires timestamptz;
    claimed jsonb;
begin
    -- The append already holds the session row. Hold this executor row too,
    -- so replacement or expiry cleanup cannot overtake the start commit.
    select e.expires_at into expires from public.executors e
        where e.id = new.body ->> 'executor_id' and e.incarnation = (new.body ->> 'executor_incarnation')::uuid
        for share;
    if expires is null or expires <= clock_timestamp() then
        raise sqlstate 'P1001' using message = 'the executor registration for this tool start is no longer live';
    end if;
    select s.workspace into claimed from public.sessions s where s.id = new.session_id;
    if claimed is null or claimed ->> 'dir' is distinct from new.body ->> 'workspace_dir'
        or claimed ->> 'executor_id' is distinct from new.body ->> 'executor_id' then
        raise sqlstate 'P1001' using message = 'the workspace changed before the tool could start';
    end if;
    return new;
end
$$;

create trigger agentsession_check_registered_tool_start before insert on public.events
for each row when (new.kind = 'tool_started' and new.author = 'executor' and new.body ? 'executor_incarnation')
execute function public.agentsession_check_registered_tool_start();
