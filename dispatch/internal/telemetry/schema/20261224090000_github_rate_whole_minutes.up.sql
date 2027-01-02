ALTER TABLE events.github_rate_stream_days_mv MODIFY QUERY
SELECT
    scope_kind,
    scope_id,
    program,
    project,
    deployment,
    process,
    assumeNotNull(process_started_at) AS process_started,
    toDate(assumeNotNull(read_at)) AS day,
    max(seq) AS seq_last,
    max(toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC'))) AS hour_last,
    argMaxState(tuple(assumeNotNull(read_at), toUInt8(leaving AND JSONExtractUInt(payload, 'part') = JSONExtractUInt(payload, 'parts'))), seq) AS last_report
FROM events.github_rate
WHERE empty(malformed)
GROUP BY scope_kind, scope_id, program, project, deployment, process, process_started, day;
