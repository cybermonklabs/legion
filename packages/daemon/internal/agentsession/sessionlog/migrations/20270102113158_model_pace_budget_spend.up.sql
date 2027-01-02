-- The daily budget (harness.budgets) whose day's spend a session's model calls count against, or
-- none. A child carries its parent's.
alter table public.sessions add column budget_key text not null default '';

-- Each token quota's theoretical arrival time (harness.model_quotas, the generic cell rate
-- algorithm), which every driver on the log shares.
create table public.model_pace (
    host text not null,
    model text not null,
    tat timestamptz not null,
    primary key (host, model)
);

-- Each budget key's USD spend on a UTC day.
create table public.budget_spend (
    key text not null,
    day date not null,
    usd numeric not null check (usd >= 0),
    primary key (key, day)
);

grant select, insert, update on public.model_pace, public.budget_spend to agentsession_driver;
grant select on public.model_pace, public.budget_spend to agentsession_reader;

-- The driver's event that records a model call's usage charges its cost to the session's budget
-- key in the insert that commits it: every reply path (the reply alone, the reply with its tool
-- plan, a batch) inserts its event inside the lease fence, so a write the fence refuses charges
-- nothing, and a replay charges nothing because it inserts nothing.
create function public.agentsession_charge_budget() returns trigger
language plpgsql set search_path = pg_catalog as $$
declare
    cost numeric;
    charged text;
begin
    if new.kind = 'checkpoint' then
        select coalesce(sum((attempt #>> '{usage,cost_usd}')::numeric), 0) into cost
        from jsonb_array_elements(case when jsonb_typeof(new.body -> 'attempts') = 'array'
            then new.body -> 'attempts' else '[]'::jsonb end) as attempt;
    else
        cost := coalesce((new.body #>> '{usage,cost_usd}')::numeric, 0);
    end if;
    if cost <= 0 then
        return new;
    end if;
    select budget_key into charged from public.sessions where id = new.session_id;
    if coalesce(charged, '') = '' then
        return new;
    end if;
    insert into public.budget_spend (key, day, usd)
    values (charged, (new.at at time zone 'UTC')::date, cost)
    on conflict (key, day) do update set usd = public.budget_spend.usd + excluded.usd;
    return new;
end
$$;

create trigger events_charge_budget after insert on public.events for each row
    when (new.author = 'driver' and new.kind in ('model_reply', 'checkpoint', 'compaction_failed'))
    execute function public.agentsession_charge_budget();
revoke execute on function public.agentsession_charge_budget() from public;
