"""Step 1 at a cut 15 days before the one that each search asks for, so that many texts changed after it.

Its answer differs from the search's own on purpose. Hold it to the other file of the same number of days."""
import re
from datetime import datetime, timedelta

ROWS = [85, 31, 61, 24, 96, 104]

OF_PROJECT = """
             and (case when $2 = '' then true
                       when v.kind = 'issue' then exists (select from public.issues named_issue where named_issue.key = v.id and named_issue.project_key = $2)
                       else v.issue_key is null or v.project_key = $2 end)"""
MATCH = [
    "v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery",
    "where (select querytree(q.tsq) from q) = 'T'",
]


DAYS = 15
CUT = re.compile(r"'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6})Z'::timestamptz")


def earlier(sql):
    if not CUT.search(sql):
        raise ValueError('the statement holds no cut')
    return CUT.sub(lambda at: "'" + (datetime.fromisoformat(at[1]) - timedelta(days=DAYS)).isoformat(timespec='microseconds') + "Z'::timestamptz", sql)


def change(which, sql, row):
    if which != 'words':
        return sql
    for part in MATCH:
        at = sql.find(part)
        if at < 0 or sql.count(part) != 1:
            raise ValueError(f'the statement holds {sql.count(part)} of {part!r}, want 1')
        head, tail = sql[:at + len(part)], sql[at + len(part):]
        left = re.match(r" and not \(v\.kind in \(([^)]*)\)\)", tail)
        out = {k.strip().strip("'") for k in left[1].split(',')} if left else set()
        if left:
            tail = tail[left.end():]
        kinds = [k for k in ('issue', 'comment', 'ask', 'message') if k not in out]
        sql = head + ' and v.kind in (' + ', '.join(f"'{k}'" for k in kinds) + ')' + OF_PROJECT + tail
    return earlier(sql)
