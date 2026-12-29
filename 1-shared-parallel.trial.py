"""The changed issues built once, by up to two workers beside the leader."""
import re
SETTINGS = ['set local max_parallel_workers_per_gather = 2', 'set local min_parallel_table_scan_size = 0']
STATE = "('issue.created', 'issue.updated', 'issue.closed')"
ARM = re.compile(r"from issues i\s+where i\.key in \(select r\.key from public\.issues r where not \(r\.updated_at <= \$18::timestamptz\)\)")


def columns(cut, state):
    """The columns a list filters and orders by. The two that cost more reads are built only where a filter asks for them."""
    return f"""r.key, r.project_key, coalesce({state}->>'status', 'triage') as status,
			(coalesce({state}->>'rank', '') collate "C") as rank,
			case when $5::text[] <> '{{}}' then array(select jsonb_array_elements_text((case jsonb_typeof({state}->'labels') when 'array' then {state}->'labels' else '[]'::jsonb end))) else '{{}}'::text[] end as labels,
			({state}->>'priority')::smallint as priority, {state}->>'parent' as parent_key, r.created_at,
			case when $4::timestamptz is not null then greatest(
				(select max(e.created_at) from public.events e where e.issue_key = r.key and e.type not in {STATE} and e.created_at <= {cut}),
				(select max(e.created_at) from public.events e where e.issue_key = r.key and e.type in {STATE} and e.created_at <= {cut}),
				({state}->>'updated_at')::timestamptz) end as updated_at,
			({state}->>'closed_at')::timestamptz as closed_at"""


def change(sql, cut):
    at = "'" + cut.strip("'") + "'::timestamptz" if '::' not in cut else cut
    if len(ARM.findall(sql)) != 2 or sql.count("priority_candidates as (") != 1:
        return sql
    changed = f"""changed as materialized (
		select {columns(at, "s.payload")}
		from public.issues r
		cross join lateral (select e.payload from public.events e
			where e.issue_key = r.key and e.type in {STATE}
				and e.seq = (select sx.seq from public.events sx
					where sx.issue_key = r.key and sx.type in {STATE} and sx.created_at <= {at}
					order by sx.seq desc limit 1)
			limit 1) s
		where not (r.updated_at <= $18::timestamptz) and ($1 = '' or r.project_key = $1)
	)"""
    return ARM.sub("from changed i", sql).replace("priority_candidates as (", changed + """, priority_candidates as (""", 1)
