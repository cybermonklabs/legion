-- Add hook_ran to whatever kinds the constraint allows now, so this migration and any other that
-- extends the list apply in either order. The constraint is rewritten as `kind in ('a', ...)`,
-- which PostgreSQL shows as ARRAY['a'::text, ...], the form the core migration made. Kinds are read
-- from both forms together: 'a'::text literals, and lists written as kind = any ('{a,b}'::text[]),
-- so a list that another migration wrapped in `or kind = 'c'` keeps every kind.
do $$
declare
    def text;
    kinds text[];
begin
    select pg_catalog.pg_get_constraintdef(c.oid) into def
    from pg_catalog.pg_constraint c
    where c.conrelid = 'events'::regclass and c.conname = 'events_kind_check';
    if def is null then
        raise exception 'events_kind_check not found';
    end if;
    select array_agg(distinct found.k order by found.k) into kinds
    from (
        select m[1] as k from regexp_matches(def, '''([a-z_]+)''::text', 'g') as m
        union
        select k from regexp_matches(def, '''\{([a-z_,]+)\}''::text\[\]', 'g') as m,
             unnest(string_to_array(m[1], ',')) as k
    ) as found;
    if kinds is null then
        raise exception 'cannot read the kinds of events_kind_check: %', def;
    end if;
    if not ('hook_ran' = any (kinds)) then
        alter table events drop constraint events_kind_check;
        execute format('alter table events add constraint events_kind_check check (kind in (%s))',
            (select string_agg(quote_literal(k), ', ') from unnest(kinds || 'hook_ran'::text) as k));
    end if;
end
$$;
