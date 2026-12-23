SELECT toString(host) AS host, pending_sessions AS pending, isNotNull(cut_taken_at) AS hasCut
FROM events.session_intervals_lag
WHERE host IN {hosts:Array(String)}
ORDER BY host
LIMIT 1001
SETTINGS max_memory_usage = 1500000000
