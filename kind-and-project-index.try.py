import re

ROWS = [85, 31, 61, 24, 86, 104, 96, 60, 35, 109]
SETTINGS = ["set local enable_seqscan = off"]

OF_PROJECT = """
             and (case when $2 = '' then true
                       when v.kind = 'issue' then exists (select from public.issues named_issue where named_issue.key = v.id and named_issue.project_key = $2)
                       else v.issue_key is null or v.project_key = $2 end)"""
MATCH = [
    "v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery",
    "where (select querytree(q.tsq) from q) = 'T'",
]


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
    return sql
