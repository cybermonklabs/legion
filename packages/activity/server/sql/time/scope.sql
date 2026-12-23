WITH
    parseDateTime64BestEffort({from:String}, 3, 'UTC') AS lower,
    parseDateTime64BestEffort({to:String}, 3, 'UTC') AS upper,
    mapped AS (
        SELECT toString(host) AS host, session_id,
            if(uniqExactIf(worker_role, worker_role != '') = 1, anyIf(toString(worker_role), worker_role != ''), '') AS worker_role,
            max(coalesce(ended_at, started_at)) AS mapped_end
        FROM events.issue_sessions FINAL
        WHERE issue_key IN {keys:Array(String)} AND started_at < upper AND is_deleted = 0
        GROUP BY host, session_id
    ),
    latest AS (
        SELECT toString(host) AS host, session_id, max(coalesce(ended_at, started_at)) AS recorded_end
        FROM transcripts.sessions_latest
        WHERE (toString(host), session_id) IN (SELECT host, session_id FROM mapped)
        GROUP BY host, session_id
    ),
    members AS (
        SELECT mapped.host AS host, mapped.session_id AS session_id, mapped.worker_role AS worker_role
        FROM mapped LEFT JOIN latest ON mapped.host = latest.host AND mapped.session_id = latest.session_id
        WHERE greatest(mapped.mapped_end, coalesce(latest.recorded_end, mapped.mapped_end)) >= lower
    )
