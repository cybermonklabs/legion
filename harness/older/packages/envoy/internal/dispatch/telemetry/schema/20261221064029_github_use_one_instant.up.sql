-- One instant for the hourly views of GitHub API use (LINUX-2194). ClickHouse reads the clock
-- (now, now64) when it builds that function for a query, apart for each view the query reads, in an
-- order it does not fix. events.github_refused_hourly read events.github_use_hourly, and each took
-- its 35-day window from its own read of the clock and of the tables' newest hour: where
-- github_use_hourly read first and an hour turned before the refused view read, the window's oldest
-- hour gave 0 refused calls where it had some.
--
-- events.github_use_hourly_at gives what events.github_use_hourly gave, at the instant at and over
-- the window from first_hour, each a parameter, and reads no clock of its own. Each hourly view
-- reads the clock and the tables' newest hour once, and gives the instant and the window's first
-- hour to it: events.github_use_hourly gives its rows; events.github_refused_hourly takes its hours
-- and their state from it, and its refused calls from the same first hour. The two views write the
-- same window, so a change of the window changes both. The window ends at the newest hour of a
-- report legion_reader may read (20261221052310_github_use_visible_window), so private activity
-- does not move it. legion_dispatch_reader reads events.github_use_hourly_at as it reads every
-- view; legion_reader reads it through the two views.

CREATE VIEW IF NOT EXISTS events.github_use_hourly_at
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {at:DateTime64(9, 'UTC')} AS instant,
    {first_hour:DateTime('UTC')} AS first_hour,
    toStartOfDay(first_hour - INTERVAL 7 DAY) AS first_read,
    streams AS (
        SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started,
            min(seq_first) AS first_seq,
            max(seq_last) AS last_seq,
            if(last_seq - first_seq < 256, bitCount(groupBitOr(seq_bits)), 0) AS distinct_seqs,
            toDateTime(min(first_previous_read_at), 'UTC') AS first_previous_time
        FROM events.github_rate_stream_hours
        WHERE hour >= first_read AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
        GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started
    ),
    written AS (
        SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started, sum(messages) AS copies
        FROM events.github_rate_hour_cells
        WHERE hour >= first_hour AND row_kind = 0
        GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started
    ),
    read_once AS (
        SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started, copies = distinct_seqs AS summed
        FROM streams
        LEFT JOIN written USING (hour, scope_kind, scope_id, program, project, deployment, process, process_started)
        WHERE hour >= first_hour
    ),
    cells AS (
        SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, toUInt64(calls) AS calls
        FROM events.github_rate_hour_cells
        WHERE hour >= first_hour AND row_kind = 1
            AND (hour, scope_kind, scope_id, program, project, deployment, process, process_started) IN
                (SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started FROM read_once WHERE summed)
        UNION ALL
        SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, arraySum(tupleElement(maxMap(calls_by_seq), 2)) AS calls
        FROM events.github_rate_hour_cells
        PREWHERE hour >= first_hour AND row_kind = 1
            AND (hour, scope_kind, scope_id, program, project, deployment, process, process_started) IN
                (SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started FROM read_once WHERE NOT summed)
        GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started, caller, resource, status_class
    ),
    figures AS (
        SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, calls,
            countIf(resource != '') OVER (PARTITION BY hour, scope_kind, scope_id, program, caller) AS with_calls
        FROM (
            SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, sum(calls) AS calls
            FROM (
                SELECT hour, scope_kind, scope_id, program, CAST(caller AS String) AS caller, CAST(resource AS String) AS resource,
                    CAST(status_class AS String) AS status_class, calls
                FROM cells
                WHERE status_class != 'refused'
                UNION ALL
                SELECT hour, scope_kind, scope_id, program, caller, '' AS resource, '' AS status_class, toUInt64(0) AS calls
                FROM events.github_rate_hour_callers
                ARRAY JOIN CAST(listed_callers AS Array(String)) AS caller
                WHERE hour >= first_hour AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
            )
            GROUP BY hour, scope_kind, scope_id, program, caller, resource, status_class
        )
    ),
    listed AS (
        SELECT program, scope_kind, scope_id, groupUniqArrayArray(CAST(listed_callers AS Array(String))) AS listed_callers
        FROM events.github_rate_listed_callers
        WHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects))
        GROUP BY program, scope_kind, scope_id
    ),
    before_read AS (
        SELECT scope_kind, scope_id, program, project, deployment, process, process_started,
            max(seq_last) AS seq_before_read, max(hour_last) AS hour_before_read
        FROM events.github_rate_stream_days
        WHERE day < toDate(first_read) AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
        GROUP BY scope_kind, scope_id, program, project, deployment, process, process_started
    ),
    gaps AS (
        SELECT DISTINCT program, scope_kind, scope_id, gap_hour
        FROM (
            SELECT program, scope_kind, scope_id, arrayConcat(
                    if(distinct_seqs < last_seq - first_seq + 1, [hour], []),
                    arrayMap(s -> toDateTime(s, 'UTC'), range(
                        toUInt32(if(first_seq > seq_before + 1, if(first_seq = seq_before + 2, toStartOfHour(first_previous_time), hour_before), 0)),
                        toUInt32(if(first_seq > seq_before + 1, toStartOfHour(first_previous_time) + 1, 0)), 3600))) AS gap_hours
            FROM (
                SELECT program, scope_kind, scope_id, hour, first_seq, last_seq, distinct_seqs, first_previous_time,
                    lagInFrame(last_seq, 1, seq_before_read) OVER process_scope AS seq_before,
                    lagInFrame(hour, 1, if(seq_before_read = 0, toStartOfHour(toDateTime(process_started, 'UTC')), hour_before_read)) OVER process_scope AS hour_before
                FROM streams
                LEFT JOIN before_read USING (scope_kind, scope_id, program, project, deployment, process, process_started)
                WINDOW process_scope AS (PARTITION BY program, deployment, process, process_started, scope_kind, scope_id ORDER BY hour
                    ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW)
            )
        )
        ARRAY JOIN gap_hours AS gap_hour
    ),
    first_gaps AS (
        SELECT program, scope_kind, scope_id, min(gap_hour) AS first_gap
        FROM gaps
        WHERE gap_hour >= first_hour
        GROUP BY program, scope_kind, scope_id
    ),
    unclosed AS (
        SELECT program, scope_kind, scope_id,
            toStartOfHour(toDateTime(tupleElement(latest, 1), 'UTC')) AS last_hour
        FROM (
            SELECT program, scope_kind, scope_id, project, deployment, process, process_started,
                argMaxMerge(last_report) AS latest
            FROM events.github_rate_stream_days
            WHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects))
            GROUP BY program, scope_kind, scope_id, project, deployment, process, process_started
        )
        WHERE tupleElement(latest, 2) = 0
            AND tupleElement(latest, 1) < instant - INTERVAL 10 MINUTE
    ),
    heard AS (
        SELECT program, scope_kind, scope_id,
            arraySort(x -> tupleElement(x, 1), groupArray((hour, left_after))) AS seen
        FROM (
            SELECT program, scope_kind, scope_id, hour, argMaxMerge(last_leaving) AS left_after
            FROM events.github_rate_hour_callers AS heard_from
            WHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects)) AND hour >= first_read
            GROUP BY program, scope_kind, scope_id, hour
        )
        GROUP BY program, scope_kind, scope_id
    ),
    slots AS (
        SELECT program, scope_kind, scope_id, slot AS hour,
            tupleElement(seen[before + 1], 1) = slot AS has_figures,
            arrayLastIndex(x -> tupleElement(x, 1) < slot, seen) AS before,
            before > 0 AND tupleElement(seen[before], 1) >= slot - INTERVAL 7 DAY AND tupleElement(seen[before], 2) = 0 AS expected,
            (program, scope_kind, scope_id, slot) IN (SELECT program, scope_kind, scope_id, gap_hour FROM gaps) AS in_gap,
            (program, scope_kind, scope_id, slot) IN (SELECT program, scope_kind, scope_id, last_hour FROM unclosed) AS is_incomplete,
            multiIf(in_gap, 'not collected', has_figures AND is_incomplete, 'incomplete',
                has_figures, 'collected', expected, 'not collected', '') AS state
        FROM (
            SELECT program, scope_kind, scope_id, seen, first_gap
            FROM heard
            LEFT JOIN first_gaps USING (program, scope_kind, scope_id)
        )
        ARRAY JOIN arrayMap(s -> toDateTime(s, 'UTC'), range(
            toUInt32(if(toUInt32(first_gap) > 0, least(tupleElement(seen[1], 1), first_gap), tupleElement(seen[1], 1))),
            toUInt32(least(toStartOfHour(toDateTime(instant, 'UTC')), tupleElement(seen[-1], 1) + INTERVAL 7 DAY)) + 1, 3600)) AS slot
        WHERE slot >= first_hour
    )
SELECT slots.hour AS hour, scope_kind, CAST(scope_id AS String) AS scope_id, program, caller, resource, status_class,
    CAST(calls AS Nullable(UInt64)) AS calls, state
FROM slots
INNER JOIN figures USING (hour, scope_kind, scope_id, program)
WHERE state IN ('collected', 'incomplete') AND (resource != '' OR with_calls = 0)
UNION ALL
SELECT hour, scope_kind, CAST(scope_id AS String) AS scope_id, program, caller, '' AS resource, '' AS status_class,
    CAST(NULL AS Nullable(UInt64)) AS calls, state
FROM slots
INNER JOIN listed USING (program, scope_kind, scope_id)
ARRAY JOIN listed_callers AS caller
WHERE state = 'not collected';

CREATE OR REPLACE VIEW events.github_use_hourly
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(9, 'UTC') AS instant,
    least(toStartOfHour(toDateTime(instant, 'UTC')), (SELECT max(hour) FROM events.github_rate_hour_callers
        WHERE project = '' OR project IN (SELECT project_key FROM events.public_projects))) - INTERVAL 35 DAY AS first_hour
SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, calls, state
FROM events.github_use_hourly_at(at = instant, first_hour = first_hour);

CREATE OR REPLACE VIEW events.github_refused_hourly
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(9, 'UTC') AS instant,
    least(toStartOfHour(toDateTime(instant, 'UTC')), (SELECT max(hour) FROM events.github_rate_hour_callers
        WHERE project = '' OR project IN (SELECT project_key FROM events.public_projects))) - INTERVAL 35 DAY AS first_hour,
    refused_cells AS (
        SELECT hour, scope_kind, scope_id, program, caller, resource, sum(by_process) AS attempts, toUInt8(1) AS has_counts
        FROM (
            SELECT hour, scope_kind, CAST(scope_id AS String) AS scope_id, program, CAST(caller AS String) AS caller,
                CAST(resource AS String) AS resource, arraySum(tupleElement(maxMap(calls_by_seq), 2)) AS by_process
            FROM events.github_rate_hour_cells
            WHERE hour >= first_hour AND row_kind = 1 AND status_class = 'refused'
                AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
            GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started, caller, resource
        )
        GROUP BY hour, scope_kind, scope_id, program, caller, resource
    )
SELECT hour, scope_kind, scope_id, program, caller, ifNull(resource, '') AS resource,
    CAST(if(has_counts = 1, ifNull(attempts, 0), NULL) AS Nullable(UInt64)) AS refused, state
FROM (
    SELECT DISTINCT hour, scope_kind, scope_id, program, caller, state, toUInt8(state IN ('collected', 'incomplete')) AS has_counts
    FROM events.github_use_hourly_at(at = instant, first_hour = first_hour)
) AS caller_hours
LEFT JOIN refused_cells USING (hour, scope_kind, scope_id, program, caller, has_counts);

GRANT ON CLUSTER events SELECT ON events.github_use_hourly_at TO legion_dispatch_reader;
