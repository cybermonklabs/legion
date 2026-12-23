SELECT working_s, waiting_s, missing_s
FROM events.session_issue_time(
    issues = '%',
    since = parseDateTime64BestEffort({from:String}, 3, 'UTC'),
    until = parseDateTime64BestEffort({to:String}, 3, 'UTC')
)
LIMIT 0
SETTINGS max_memory_usage = 1500000000
