select c.issue, null::bigint as stood,
  jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', i.tree, 'role', c.role,
    'claim', nullif(c.token, 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role),
    'generation', case when c.role = 'architect' and c.issue = i.tree and coalesce(i.tree_generation, 0) <> 0
      then i.tree_generation else i.generation end)) as payload
from issue_releases m
join claims c on c.issue = m.issue and c.token = any(m.suspended)
join issues i on i.key = c.issue
where m.kind <> 'unowned' and not m.committed and not exists (select from pod_releases p where p.issue_release_id = m.id)
  and c.state = 'suspended' and c.suspended_by = 'released'
