WITH
    fromUnixTimestamp64Milli({atMs:Int64}, 'UTC') AS cutoff,
    project_coverage AS (
        SELECT toUnixTimestamp64Milli(minOrNull(issued_at)) AS start_ms
        FROM events.dispatch_events_public
        WHERE project = {project:String} AND issued_at > cutoff - INTERVAL 14 DAY AND issued_at <= cutoff
            AND type IN ('issue.created', 'issue.updated', 'issue.closed', 'child.status', 'issue.claimed')
    ),
    records AS (
        SELECT issue_key, issue_key IN {keys:Array(String)} AS in_scope, filed_at, status_at, status_to,
            status_at[arrayFirstIndex(state -> state = 'done', status_to)] AS first_done_at
        FROM events.issue_lives_public
        WHERE filed_at <= cutoff AND (
            issue_key IN {keys:Array(String)} OR (project = {project:String}
                AND first_done_at > cutoff - INTERVAL 14 DAY AND first_done_at <= cutoff)
        )
    )
SELECT issue_key, in_scope, toUnixTimestamp64Milli(filed_at) AS filed_ms,
    if(first_done_at > toDateTime64(0, 3, 'UTC') AND first_done_at <= cutoff,
        toUnixTimestamp64Milli(first_done_at), NULL) AS completed_ms,
    if(in_scope, arrayFilter(x -> x.1 <= {atMs:Int64}, arrayZip(
        arrayMap(t -> toUnixTimestamp64Milli(t), status_at), status_to)), []) AS states,
    (SELECT start_ms FROM project_coverage) AS project_observed_ms
FROM records
ORDER BY in_scope DESC, issue_key
LIMIT 20001
SETTINGS max_memory_usage = 1500000000
