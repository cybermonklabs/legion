WITH
    fromUnixTimestamp64Milli({atMs:Int64}, 'UTC') AS cutoff,
    snapshots AS (
        SELECT issue_key,
            argMaxIf(JSONExtractString(payload, 'parent'), tuple(issued_at, event_id), JSONHas(payload, 'parent')) AS parent_key,
            argMaxIf(JSONExtract(payload, 'blocked_by', 'Array(String)'), tuple(issued_at, event_id), JSONHas(payload, 'blocked_by')) AS blocked_by,
            countIf(JSONHas(payload, 'blocked_by')) > 0 AS has_blockers
        FROM events.dispatch_events_public
        WHERE issue_key IN {keys:Array(String)} AND issued_at <= cutoff
            AND type IN ('issue.created', 'issue.updated', 'issue.closed')
        GROUP BY issue_key
    ),
    statuses AS (
        SELECT issue_key, argMax(status, last_event_at) AS status
        FROM events.issue_lives_public
        WHERE issue_key IN (SELECT arrayJoin(blocked_by) FROM snapshots)
        GROUP BY issue_key
    )
SELECT links.issue_key AS issue_key, links.parent_key AS parent_key, links.has_blockers AS has_blockers,
    arraySort(groupArrayIf(tuple(links.blocker, statuses.status), links.blocker != '')) AS blockers
FROM (
    SELECT issue_key, parent_key, has_blockers, arrayJoin(emptyArrayToSingle(blocked_by)) AS blocker
    FROM snapshots
) AS links
LEFT JOIN statuses ON statuses.issue_key = links.blocker
GROUP BY links.issue_key, links.parent_key, links.has_blockers
ORDER BY issue_key
LIMIT 2001
SETTINGS max_memory_usage = 1500000000
