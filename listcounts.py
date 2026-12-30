"""listcounts.py <name=time> ...: the SQL that counts, for each past time, the work of an issue list with a priority filter: the issues that changed since, and the walk from every issue without a priority of its own up its parents. Parents and priorities are today's; changed means that updated_at is later than the past time, which is the server's own test, or that a state event is."""
import sys
STATE = "('issue.created', 'issue.updated', 'issue.closed')"
for arg in sys.argv[1:]:
    name, cut = arg.split('=', 1)
    print(f"""with recursive stood as materialized (select i.key, i.parent_key, i.priority, i.updated_at > {cut} as changed from public.issues i where i.created_at <= {cut}),
up as (select t.key as child, t.parent_key as at, 1 as depth from stood t where t.priority is null and t.parent_key is not null
  union all select up.child, p.parent_key, up.depth + 1 from up join stood p on p.key = up.at where p.priority is null and p.parent_key is not null and up.depth < 40),
steps as (select up.at, count(*) as n from up group by up.at),
changed as materialized (select t.key, exists (select from public.events e where e.issue_key = t.key and e.type in {STATE} and e.created_at > {cut}) as state_changed from stood t where t.changed)
select 'WALK {name}', 'issues then', (select count(*) from stood), 'with a priority of their own', (select count(*) from stood where priority is not null), 'changed since', (select count(*) from changed), 'by a state event', (select count(*) from changed where state_changed),
  'walk from', (select count(distinct child) from up), 'steps', (select coalesce(sum(n), 0) from steps), 'deepest', (select max(depth) from up), 'parents', (select count(*) from steps),
  'steps through a changed parent', (select coalesce(sum(s.n), 0) from steps s join changed c on c.key = s.at), 'changed parents', (select count(*) from steps s join changed c on c.key = s.at), 'most steps through one', (select max(s.n) from steps s join changed c on c.key = s.at);""")
