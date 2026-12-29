"""The open asks and the primary document of each listed issue read by its key."""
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


def change(sql, cut):
    return keyed(sql)
