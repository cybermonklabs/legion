SELECT m.host AS host, t.issue_key AS issue, m.worker_role AS role, toString(t.day) AS day, t.attribution AS attribution,
    sum(t.working_s) AS workingSeconds, sum(t.waiting_s) AS waitingSeconds, sum(t.missing_s) AS missingSeconds
FROM events.session_issue_time(
    issues = '%',
    since = parseDateTime64BestEffort({from:String}, 3, 'UTC'),
    until = parseDateTime64BestEffort({to:String}, 3, 'UTC')
) AS t
INNER JOIN members AS m ON t.host = m.host AND t.session_id = m.session_id
WHERE m.host IN {hosts:Array(String)} AND (
    t.attribution = 'unattributed' OR t.issue_key IN {keys:Array(String)} OR
    (t.issue_key = '' AND hasAny(t.issues, {keys:Array(String)}))
)
GROUP BY host, issue, role, day, attribution
ORDER BY day, issue, role, host, attribution
LIMIT 20001
SETTINGS max_memory_usage = 1500000000
