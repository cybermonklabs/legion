"""The changed issues built once, their last state events found in one pass over the changed issues."""
import re
SETTINGS = []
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
    changed = f"""changed_last as materialized (
		select r.key, max(sx.seq) as seq
		from public.issues r join public.events sx on sx.issue_key = r.key and sx.type in {STATE} and sx.created_at <= {at}
		where not (r.updated_at <= $18::timestamptz) and ($1 = '' or r.project_key = $1)
		group by r.key
	), changed as materialized (
		select {columns(at, "s.payload")}
		from changed_last l
		join public.events s on s.issue_key = l.key and s.seq = l.seq and s.type in {STATE}
		join public.issues r on r.key = l.key
	)"""
    return ARM.sub("from changed i", sql).replace("priority_candidates as (", changed + """, priority_candidates as (""", 1)
