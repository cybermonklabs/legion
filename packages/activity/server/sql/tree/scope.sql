SELECT
    issue_key AS key,
    JSONExtractString(snapshot, 'title') AS title,
    JSONExtractString(snapshot, 'status') AS status,
    nullIf(JSONExtractString(snapshot, 'parent'), '') AS parentKey
FROM (
    SELECT issue_key, argMax(payload, tuple(issued_at, event_id)) AS snapshot
    FROM events.dispatch_events_public
    WHERE project IN {projects:Array(String)}
      AND type IN ('issue.created', 'issue.updated')
    GROUP BY issue_key
)
WHERE key IN {roots:Array(String)}
   OR hasAny(JSONExtract(snapshot, 'ancestors', 'Array(String)'), {roots:Array(String)})
   OR parentKey IN {roots:Array(String)}
ORDER BY key
LIMIT 2001
