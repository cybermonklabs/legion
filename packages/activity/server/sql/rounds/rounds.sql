WITH
    fromUnixTimestamp64Milli({fromMs:Int64}, 'UTC') AS window_start,
    fromUnixTimestamp64Milli({toMs:Int64}, 'UTC') AS cutoff,
    arrayZip({repos:Array(String)}, {numbers:Array(UInt64)}) AS pulls,
    receipts AS (
        SELECT repository, kind, number, received_at, delivery_id, payload
        FROM events.github_deliveries_public
        WHERE (repository, number) IN pulls AND kind IN ('review', 'checks')
            AND received_at >= window_start AND received_at <= cutoff
    ),
    reviews AS (
        SELECT repository, number, toUInt64OrZero(JSON_VALUE(payload, '$.review_id')) AS native_id,
            argMax(payload, tuple(received_at, delivery_id)) AS last_payload
        FROM receipts WHERE kind = 'review' AND native_id > 0
        GROUP BY repository, number, native_id
    ),
    snapshots AS (
        SELECT repository, number, toUInt64OrZero(JSON_VALUE(item, '$.id')) AS native_id,
            min(received_at) AS observed_at,
            argMax(tuple(JSONExtractString(item, 'name'), JSONExtractString(item, 'conclusion'),
                JSONExtractString(payload, 'sha')), tuple(received_at, delivery_id)) AS snapshot
        FROM receipts ARRAY JOIN JSONExtractArrayRaw(payload, 'check_runs') AS item
        WHERE kind = 'checks' AND native_id > 0
        GROUP BY repository, number, native_id
    ),
    workflow_links AS (
        SELECT repository, arrayJoin(pull_requests) AS number, run_id, run_attempt
        FROM events.ci_runs_public
        WHERE repository IN {repos:Array(String)} AND received_at >= window_start AND received_at <= cutoff
            AND (repository, number) IN pulls
        GROUP BY repository, number, run_id, run_attempt
    ),
    jobs AS (
        SELECT repository, job_id, run_id, run_attempt,
            argMax(tuple(name, workflow_name, head_sha, status, conclusion, started_at, completed_at),
                tuple(action_rank, received_at, delivery_id)) AS record
        FROM events.ci_jobs_public
        WHERE repository IN {repos:Array(String)} AND received_at >= window_start AND received_at <= cutoff
            AND ((repository, run_id, run_attempt) IN (SELECT repository, run_id, run_attempt FROM workflow_links)
                OR (repository, job_id) IN (SELECT repository, native_id FROM snapshots))
        GROUP BY repository, job_id, run_id, run_attempt
    ),
    links AS (
        SELECT repository, number, native_id FROM snapshots
        UNION DISTINCT
        SELECT w.repository, w.number, j.job_id AS native_id
        FROM workflow_links AS w INNER JOIN jobs AS j
            ON j.repository = w.repository AND j.run_id = w.run_id AND j.run_attempt = w.run_attempt
    ),
    entries AS (
        SELECT l.repository AS repo, l.number AS number, toString(l.native_id) AS id, 'check' AS kind,
            if(j.job_id > 0, j.record.1, s.snapshot.1) AS label,
            coalesce(nullIf(j.record.5, ''), nullIf(s.snapshot.2, ''), nullIf(j.record.4, ''), 'not recorded') AS verdict,
            if(j.job_id > 0, j.record.3, s.snapshot.3) AS revision,
            j.record.2 AS workflow, nullIf(toString(j.run_id), '0') AS run_id,
            coalesce(j.record.6, j.record.7, nullIf(s.observed_at, toDateTime64(0, 3, 'UTC'))) AS plotted_at,
            j.record.6 AS started_at, j.record.7 AS ended_at,
            if(j.job_id > 0,
                concat('https://github.com/', l.repository, '/actions/runs/', toString(j.run_id), '/job/', toString(l.native_id)),
                concat('https://github.com/', l.repository, '/runs/', toString(l.native_id))) AS source,
            nullIf(j.run_attempt, 0) AS attempt
        FROM links AS l
        LEFT JOIN snapshots AS s ON s.repository = l.repository AND s.number = l.number AND s.native_id = l.native_id
        LEFT JOIN jobs AS j ON j.repository = l.repository AND j.job_id = l.native_id
        UNION ALL
        SELECT repository AS repo, number, toString(native_id) AS id, 'review' AS kind,
            JSONExtractString(last_payload, 'author') AS label,
            JSONExtractString(last_payload, 'state') AS verdict,
            JSONExtractString(last_payload, 'commit_id') AS revision,
            '' AS workflow, NULL AS run_id,
            parseDateTime64BestEffortOrNull(JSONExtractString(last_payload, 'submitted_at'), 3, 'UTC') AS plotted_at,
            NULL AS started_at, plotted_at AS ended_at,
            concat('https://github.com/', repository, '/pull/', toString(number), '#pullrequestreview-', toString(native_id)) AS source,
            nullIf(toUInt32(0), 0) AS attempt
        FROM reviews
    )
SELECT repo, number, id, kind, label, verdict, revision, workflow, run_id, attempt,
    toUnixTimestamp64Milli(plotted_at) AS at,
    toUnixTimestamp64Milli(started_at) AS started_at_ms, toUnixTimestamp64Milli(ended_at) AS ended_at_ms, source
FROM entries
WHERE coalesce(ended_at, plotted_at) >= window_start AND plotted_at <= cutoff
ORDER BY if({limit:UInt32} = 1, -toUnixTimestamp64Milli(plotted_at), toUnixTimestamp64Milli(plotted_at)),
    repo, number, kind, id
LIMIT {limit:UInt32}
SETTINGS max_memory_usage = 1500000000
