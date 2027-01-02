alter table public.sessions add column budget_key text not null default '';

create table public.model_pace (
    host text not null,
    model text not null,
    tat timestamptz not null,
    primary key (host, model)
);

create table public.budget_spend (
    key text not null,
    day date not null,
    usd numeric not null check (usd >= 0 and usd < 'Infinity'::numeric),
    primary key (key, day)
);

grant select, insert, update on public.model_pace, public.budget_spend to agentsession_driver;
grant select on public.model_pace, public.budget_spend to agentsession_reader;

-- Every reply path already inserts an event inside the fence, including the fast
-- path that commits a reply and tool plan together. Charge that insert, not a
-- driver's observation, so neither replay nor a rolled-back append can bill it.
create function public.agentsession_charge_usage() returns trigger
language plpgsql set search_path = pg_catalog as $$
declare
    cost numeric := (new.body #>> '{usage,cost_usd}')::numeric;
begin
    if cost > 0 then
        insert into public.budget_spend (key, day, usd)
        select budget_key, (new.at at time zone 'UTC')::date, cost
        from public.sessions where id = new.session_id and budget_key <> ''
        on conflict (key, day) do update set usd = public.budget_spend.usd + excluded.usd;
    end if;
    return new;
end;
$$;

revoke execute on function public.agentsession_charge_usage() from public;
create trigger events_charge_usage after insert on public.events
for each row when (new.kind in ('model_reply', 'checkpoint', 'compaction_failed') and new.body ? 'usage')
execute function public.agentsession_charge_usage();
