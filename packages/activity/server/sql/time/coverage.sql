SELECT scoped.host AS host, scoped.sessions AS sessions,
    if(lag.host = '', NULL, lag.pending_sessions) AS pending,
    isNotNull(lag.cut_taken_at) AS hasCut
FROM (SELECT host, count() AS sessions FROM members GROUP BY host) AS scoped
LEFT JOIN events.session_intervals_lag AS lag ON scoped.host = lag.host
ORDER BY sessions DESC, host
LIMIT 1001
SETTINGS max_memory_usage = 1500000000
