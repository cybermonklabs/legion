WITH candidates AS (
    SELECT DISTINCT issue_key
    FROM events.dispatch_events_public
    WHERE type IN ('issue.created', 'issue.updated', 'issue.closed')
      AND (issue_key IN {roots:Array(String)}
        OR JSONExtractString(payload, 'parent') IN {roots:Array(String)}
        OR hasAny(JSONExtract(payload, 'ancestors', 'Array(String)'), {roots:Array(String)}))
)
SELECT
    issue_key AS key,
    JSONExtractString(snapshot, 'title') AS title,
    JSONExtractString(snapshot, 'status') AS status,
    nullIf(JSONExtractString(snapshot, 'parent'), '') AS parentKey
FROM (
    SELECT issue_key, argMax(payload, tuple(issued_at, event_id)) AS snapshot
    FROM events.dispatch_events_public
    WHERE issue_key IN (SELECT issue_key FROM candidates)
      AND type IN ('issue.created', 'issue.updated', 'issue.closed')
    GROUP BY issue_key
)
WHERE key IN {roots:Array(String)}
   OR hasAny(JSONExtract(snapshot, 'ancestors', 'Array(String)'), {roots:Array(String)})
   OR parentKey IN {roots:Array(String)}
ORDER BY key
LIMIT 2001
