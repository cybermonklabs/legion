"""The keyed reads of 5, and each changed issue built once as in 4: the text that the server's code writes."""
import re
SETTINGS = []
QUICK = ("page of 250", "in progress", "open, one label", "backlog with its moves")
SPEC = re.compile(r"left join \(\s+select a\.issue_key, a\.id::text as id\s+from artifacts a\s+where a\.is_primary\s+\) spec on spec\.issue_key = i\.key")
ASKS = re.compile(r"left join \(\s+select a\.issue_key, count\(\*\) as total\s+from asks a\s+where a\.state = 'open' and a\.issue_key in \(select key from subjects\)\s+group by a\.issue_key\s+\) open_asks on open_asks\.issue_key = i\.key")


def keyed(sql):
    """Each listed issue's primary document and open asks, read by the issue's key."""
    if len(SPEC.findall(sql)) != 1 or len(ASKS.findall(sql)) != 1:
        raise ValueError("the joins are not in the statement")
    sql = SPEC.sub("left join lateral (select a.id::text as id from artifacts a where a.issue_key = i.key and a.is_primary limit 1) spec on true", sql)
    return ASKS.sub("left join lateral (select count(*) as total from asks a where a.issue_key = i.key and a.state = 'open') open_asks on true", sql)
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


def shared(sql):
    if len(ARM.findall(sql)) != 2 or sql.count("priority_candidates as (") != 1:
        return sql
    return ARM.sub("i.open, i.closed_at\n\t\t\tfrom changed_issues i", sql).replace("priority_candidates as (", CHANGED + "priority_candidates as (", 1)


def change(sql, cut):
    return shared(keyed(sql))
