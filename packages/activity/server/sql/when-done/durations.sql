WITH
    fromUnixTimestamp64Milli({atMs:Int64}, 'UTC') AS observed_at,
    scoped AS (
        SELECT project, issue_key, title, issue_type, status
        FROM events.issue_lives_public
        WHERE issue_key IN {keys:Array(String)}
    ),
    cohorts AS (SELECT DISTINCT project, issue_type FROM scoped WHERE issue_type NOT IN ('', 'unknown')),
    claims AS (
        SELECT project, issue_key,
            minOrNull(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'claim', 'at'), 3, 'UTC')) AS first_claim
        FROM events.dispatch_events_public
        WHERE type = 'issue.claimed' AND project IN (SELECT project FROM cohorts)
            AND issued_at <= observed_at
        GROUP BY project, issue_key
    ),
    history AS (
        SELECT l.project AS project, l.issue_type AS issue_type,
            groupArray(tuple(l.issue_key, dateDiff('millisecond', first_claim, l.done_at))) AS durations
        FROM events.issue_lives_public AS l
        INNER JOIN claims AS c ON l.project = c.project AND l.issue_key = c.issue_key
        WHERE (l.project, l.issue_type) IN (SELECT project, issue_type FROM cohorts)
            AND l.issue_key NOT IN {keys:Array(String)} AND l.status = 'done'
            AND l.done_at <= observed_at AND first_claim <= l.done_at
        GROUP BY l.project, l.issue_type
    )
SELECT s.project AS project, s.issue_key AS issue_key, s.title AS title, s.issue_type AS issue_type,
    s.status AS status, toUnixTimestamp64Milli(c.first_claim) AS first_claim_ms, h.durations AS durations
FROM scoped AS s
LEFT JOIN claims AS c ON s.project = c.project AND s.issue_key = c.issue_key
LEFT JOIN history AS h ON s.project = h.project AND s.issue_type = h.issue_type
WHERE s.status NOT IN ('done', 'canceled', 'cancelled', 'closed')
ORDER BY issue_key
LIMIT 2001
SETTINGS max_memory_usage = 1500000000
