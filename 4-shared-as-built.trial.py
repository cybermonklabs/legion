"""The shared build of 3 as the server's code writes it: from the issues view, whose lookups PostgreSQL inlines."""
import re
SETTINGS = []
ARM = re.compile(r"i\.closed_at is null, i\.closed_at\s+from issues i\s+where i\.key in \(select r\.key from public\.issues r where not \(r\.updated_at <= \$18::timestamptz\)\)")
CHANGED = """changed_issues as materialized (
		select i.key, i.project_key, i.status, i.rank, i.created_at,
		       case when $5::text[] <> '{}' then i.labels else '{}' end as labels,
		       case when (cardinality($7::smallint[]) > 0 or $8::boolean) then i.priority end as priority,
		       case when (cardinality($7::smallint[]) > 0 or $8::boolean) or $3 <> '' then i.parent_key end as parent_key,
		       case when $4::timestamptz is not null then i.updated_at end as updated_at,
		       case when $6::boolean then i.closed_at is null end as open,
		       case when $9::timestamptz is not null or $10::timestamptz is not null then i.closed_at end as closed_at
		from issues i
		where i.key in (select r.key from public.issues r where not (r.updated_at <= $18::timestamptz)) and ($1 = '' or i.project_key = $1)
	), """


def change(sql, cut):
    if len(ARM.findall(sql)) != 2 or sql.count("priority_candidates as (") != 1:
        return sql
    return ARM.sub("i.open, i.closed_at\n\t\t\tfrom changed_issues i", sql).replace("priority_candidates as (", CHANGED + "priority_candidates as (", 1)
