WITH
    fromUnixTimestamp64Milli({toMs:Int64}, 'UTC') AS cutoff,
    candidates AS (
        SELECT DISTINCT JSONExtractString(payload, 'repo') AS repo, JSONExtractUInt(payload, 'number') AS pr_number
        FROM events.dispatch_events_public
        WHERE type = 'issue.pull_request_attribution_changed' AND issue_key IN {keys:Array(String)}
            AND issued_at <= cutoff AND repo != '' AND pr_number > 0
    ),
    credits AS (
        SELECT JSONExtractString(payload, 'repo') AS repo, JSONExtractUInt(payload, 'number') AS pr_number,
            arraySort(x -> (x.1, x.2), groupArray(tuple(issued_at, event_id, JSONExtractString(payload, 'to')))) AS history
        FROM events.dispatch_events_public
        WHERE type = 'issue.pull_request_attribution_changed' AND issued_at <= cutoff
            AND (repo, pr_number) IN (SELECT repo, pr_number FROM candidates)
        GROUP BY repo, pr_number
    ),
    github AS (
        SELECT repository, number,
            argMax(tuple(received_at, payload), tuple(
                coalesce(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'updated_at'), 3, 'UTC'), received_at),
                received_at, delivery_id)) AS latest,
            minOrNullIf(received_at, action = 'opened') AS opened_at,
            minOrNull(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC')) AS merged_at
        FROM events.github_deliveries_public
        WHERE kind = 'pr' AND (repository, number) IN (SELECT repo, pr_number FROM candidates)
            AND received_at <= cutoff
        GROUP BY repository, number
    )
SELECT c.repo AS repo, c.pr_number AS number,
    arrayElement(c.history, -1).3 AS current_issue,
    arrayLast(x -> merged_at IS NOT NULL AND x.1 <= merged_at, c.history).3 AS merged_issue,
    toUnixTimestamp64Milli(merged_at) AS merged_at_ms, toUnixTimestamp64Milli(opened_at) AS opened_at_ms,
    nullIf(toUnixTimestamp64Milli(g.latest.1), 0) AS recorded_at_ms,
    JSONExtractString(g.latest.2, 'title') AS title, JSONExtractString(g.latest.2, 'state') AS state,
    JSONExtractRaw(g.latest.2, 'draft') IN ('true', '"true"') AS draft
FROM credits AS c
LEFT JOIN github AS g ON c.repo = g.repository AND c.pr_number = g.number
WHERE current_issue IN {keys:Array(String)} OR merged_issue IN {keys:Array(String)}
ORDER BY c.repo, c.pr_number
LIMIT 2001
SETTINGS max_memory_usage = 1500000000
