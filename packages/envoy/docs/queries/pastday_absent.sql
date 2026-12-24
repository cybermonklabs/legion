-- A of one past day, with the bounds beside it (cmd/fanout-pastday).
--
-- Parameters: window_start and window_end, the day; lines, epochs and matches, what
-- `fanout-pastday prepare` wrote; lifetime, the log read's start lines of the listener pods;
-- entries, each listener pod's lines a minute, by Cloud Logging's count; gauge, the gauge read's
-- files of envoy_active_sessions and envoy_active_interests; stream, the stream copy.
-- Candidates and S(t) are pastday_fanout.sql's, read at each minute from 72 hours before the day
-- to its end: a session is a candidate at the minute m when its newest subscribe or refusal line
-- at or before m is at or after S(m), and no reaper line after it is at or before m.
-- A(m) is the sessions that were candidates at any minute of the 72 hours before m, less those of
-- them with a subscribe or refusal line in the 300 seconds before m. It is read at the minutes no
-- mask covers, and A is its largest value. Beside it, as a diagnostic, the same count less the
-- smallest of the pods' envoy_active_sessions points in m.
-- A pod counts at a minute while it runs: its first minute with lines in the day is at or before
-- the minute and its last at or after it, or it has a gauge point in the minute. A minute masks
-- where a pod that counts then wrote no line (no count, or 0); the reaper writes a line each minute
-- it runs.
-- Parts: inputs, the rows each input holds; minute, each minute's counts; masked, each masked
-- minute and its pod; a, A and its minute; live, the largest and the 99th percentile of the
-- candidates over the largest envoy_active_sessions point, beside the gone horizon and reap
-- interval that bound how long a session whose reaper line was lost could have been live;
-- shortfall, the minutes where the largest envoy_active_interests point is above the candidates,
-- each session beyond them counted as holding the day's most recipient-heavy topic set, with the
-- copies and bytes it adds (an estimate on envoy_active_sessions where no interests point exists);
-- start_spacing, each pod start that is S(m) at a minute of the day, and the seconds since the one
-- before; pod, each listener pod that served on the day and its first start line in the log read;
-- oldest_pod, the oldest of those and whether every pod's start lies inside the read.
--
-- Cannot see:
-- a session whose newest subscribe or refusal line is older than the log read;
-- a session whose reaper line was lost, which stays a candidate;
-- a gauge point of a pod whose scrape was missed: the other pods' points stand for it;
-- the start of a pod that started before the log read, which has no start line in it;
-- a minute where every listener pod's lines were lost, which masks nothing.

SET TimeZone = 'UTC';

WITH
window_bounds AS (
    SELECT
        coalesce(getvariable('window_start')::TIMESTAMPTZ, error('window_start is not set')) AS window_start,
        coalesce(getvariable('window_end')::TIMESTAMPTZ, error('window_end is not set')) AS window_end
),

grid AS (
    SELECT minute
    FROM window_bounds,
        generate_series(window_start - INTERVAL 72 HOUR, window_end - INTERVAL 1 MINUTE, INTERVAL 1 MINUTE) AS m(minute)
),

minutes AS (
    SELECT minute FROM grid, window_bounds WHERE minute >= window_start
),

lines AS (
    SELECT timestamp AS ts, session_id, kind
    FROM read_json(getvariable('lines'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR', kind: 'VARCHAR'})
),

marks AS (
    SELECT ts, session_id FROM lines WHERE kind IN ('subscribe', 'refusal')
),

reaps AS (
    SELECT ts, session_id FROM lines WHERE kind = 'reaped'
),

starts AS (
    SELECT pod, min(timestamp) AS started
    FROM read_json(getvariable('lifetime'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', pod: 'VARCHAR'})
    GROUP BY pod
),

gauge AS (
    SELECT gauge, time, value, pod
    FROM read_json(getvariable('gauge'), format = 'newline_delimited', columns = {gauge: 'VARCHAR', time: 'TIMESTAMPTZ', value: 'DOUBLE', pod: 'VARCHAR'})
),

entries AS (
    SELECT minute, pod, lines
    FROM read_json(getvariable('entries'), format = 'newline_delimited', columns = {minute: 'TIMESTAMPTZ', pod: 'VARCHAR', lines: 'DOUBLE'})
),

ran AS (
    SELECT DISTINCT date_trunc('minute', time) AS minute, pod FROM gauge
    UNION
    SELECT minute, pod FROM entries WHERE lines > 0
),

bound AS (
    SELECT g.minute, min(coalesce(s.started, TIMESTAMPTZ '-infinity')) AS since
    FROM grid g
    JOIN ran r ON r.minute >= g.minute - INTERVAL 300 SECOND AND r.minute <= g.minute
    LEFT JOIN starts s USING (pod)
    GROUP BY g.minute
),

-- Each subscribe or refusal line is a session's newest from its time until its next such line or
-- the first reaper line after it.
spans AS (
    SELECT k.session_id, k.ts AS mark_ts, least(k.next_ts, coalesce(r.ts, TIMESTAMPTZ 'infinity')) AS until
    FROM (
        SELECT session_id, ts, coalesce(lead(ts) OVER (PARTITION BY session_id ORDER BY ts), TIMESTAMPTZ 'infinity') AS next_ts
        FROM marks
    ) k
    ASOF LEFT JOIN reaps r ON r.session_id = k.session_id AND r.ts > k.ts
),

candidate_minutes AS (
    SELECT DISTINCT g.minute, s.session_id
    FROM grid g
    JOIN spans s ON s.mark_ts <= g.minute AND g.minute < s.until
    LEFT JOIN bound b USING (minute)
    WHERE s.mark_ts >= coalesce(b.since, TIMESTAMPTZ '-infinity')
),

candidate_spans AS (
    SELECT session_id, min(minute) AS since, max(minute) AS until
    FROM (
        SELECT *, minute - to_minutes(row_number() OVER (PARTITION BY session_id ORDER BY minute)) AS island
        FROM candidate_minutes
    )
    GROUP BY session_id, island
),

within_72 AS (
    SELECT DISTINCT m.minute, c.session_id
    FROM minutes m
    JOIN candidate_spans c ON c.since <= m.minute AND c.until >= m.minute - INTERVAL 72 HOUR
),

recent AS (
    SELECT DISTINCT m.minute, k.session_id
    FROM minutes m
    JOIN marks k ON k.ts > m.minute - INTERVAL 300 SECOND AND k.ts <= m.minute
),

gauge_minutes AS (
    SELECT
        date_trunc('minute', time) AS minute,
        min(value) FILTER (WHERE gauge = 'envoy_active_sessions') AS sessions_least,
        max(value) FILTER (WHERE gauge = 'envoy_active_sessions') AS sessions_most,
        max(value) FILTER (WHERE gauge = 'envoy_active_interests') AS interests_most
    FROM gauge
    GROUP BY 1
),

interests_read AS (
    SELECT count(*) FILTER (WHERE gauge = 'envoy_active_interests') > 0 AS has_points FROM gauge
),

written AS (
    SELECT DISTINCT pod, minute FROM entries WHERE lines > 0
),

running AS (
    SELECT m.minute, p.pod
    FROM minutes m
    JOIN (SELECT pod, min(minute) AS first_minute, max(minute) AS last_minute FROM written GROUP BY pod) p
        ON m.minute >= p.first_minute AND m.minute <= p.last_minute
    UNION
    SELECT DISTINCT date_trunc('minute', g.time), g.pod
    FROM gauge g, window_bounds
    WHERE g.time >= window_start AND g.time < window_end
),

masked AS (
    SELECT r.minute, r.pod
    FROM running r
    LEFT JOIN written w USING (pod, minute)
    WHERE w.pod IS NULL
),

per_minute AS (
    SELECT
        m.minute,
        (SELECT count(*) FROM within_72 w WHERE w.minute = m.minute) AS candidates_72h,
        (SELECT count(*) FROM within_72 w JOIN recent r USING (minute, session_id) WHERE w.minute = m.minute) AS recent,
        (SELECT count(*) FROM candidate_minutes c WHERE c.minute = m.minute) AS candidates,
        g.sessions_least,
        g.sessions_most,
        CASE WHEN (SELECT has_points FROM interests_read) THEN g.interests_most ELSE g.sessions_most END AS interests,
        m.minute IN (SELECT minute FROM masked) AS masked
    FROM minutes m
    LEFT JOIN gauge_minutes g USING (minute)
),

stored AS (
    SELECT DISTINCT ON (s.seq) s.seq, s.time, s.subject, s.data_bytes
    FROM read_json(
        getvariable('stream'),
        format = 'newline_delimited',
        columns = {seq: 'UBIGINT', time: 'TIMESTAMPTZ', subject: 'VARCHAR', data_bytes: 'UBIGINT'}
    ) AS s, window_bounds
    WHERE s.time >= window_start AND s.time < window_end
),

heavy AS (
    SELECT min(epoch) AS epoch, any_value(array_to_string(topics, ' ')) AS topic_set
    FROM read_json(getvariable('epochs'), format = 'newline_delimited', columns = {epoch: 'BIGINT', topics: 'VARCHAR[]', heavy: 'BOOLEAN', refusal_only: 'BOOLEAN'})
    WHERE heavy AND NOT refusal_only
),

-- The heavy set's matches leave out its session's own agent subject, which a session beyond the
-- candidates would not share.
heavy_minutes AS (
    SELECT date_trunc('minute', s.time) AS minute, count(*) AS messages, sum(s.data_bytes) AS bytes
    FROM heavy h
    JOIN read_json(
        getvariable('matches'),
        format = 'newline_delimited',
        columns = {subject: 'VARCHAR', epoch: 'BIGINT', own: 'BOOLEAN', lane: 'BOOLEAN', topic: 'BOOLEAN'}
    ) AS x ON x.epoch = h.epoch AND (x.topic OR x.lane)
    JOIN stored s USING (subject)
    GROUP BY 1
),

shortfall AS (
    SELECT p.minute, p.interests - p.candidates AS excess,
        (p.interests - p.candidates) * coalesce(h.messages, 0) AS copies,
        (p.interests - p.candidates) * coalesce(h.bytes, 0) AS bytes
    FROM per_minute p
    LEFT JOIN heavy_minutes h USING (minute)
    WHERE p.interests > p.candidates
),

spacing AS (
    SELECT since, pod, epoch(since - lag(since) OVER (ORDER BY since)) AS seconds
    FROM (
        SELECT DISTINCT b.since, s.pod
        FROM bound b
        JOIN starts s ON s.started = b.since, window_bounds
        WHERE b.minute >= window_start
    )
),

served AS (
    SELECT s.pod, l.started
    FROM (SELECT DISTINCT pod FROM running) s
    LEFT JOIN starts l USING (pod)
),

estimate AS (
    SELECT CASE WHEN has_points THEN '' ELSE 'an estimate: no envoy_active_interests point was read, so this reads envoy_active_sessions; ' END AS note
    FROM interests_read
)

SELECT 'inputs' AS part, NULL::TIMESTAMPTZ AS minute, input AS pod, rows AS candidates_72h, NULL::BIGINT AS recent,
    NULL::BIGINT AS candidates, NULL::DOUBLE AS absent, NULL::DOUBLE AS live, NULL::DOUBLE AS diagnostic,
    NULL::BOOLEAN AS masked, NULL::DOUBLE AS ratio, NULL::VARCHAR AS note
FROM (
    SELECT 'lines' AS input, count(*) AS rows FROM lines
    UNION ALL SELECT 'starts', count(*) FROM starts
    UNION ALL SELECT 'entries', count(*) FROM entries
    UNION ALL SELECT 'gauge', count(*) FROM gauge
    UNION ALL SELECT 'stream', count(*) FROM stored
)
UNION ALL
SELECT 'minute', minute, NULL, candidates_72h, recent, candidates, candidates_72h - recent, sessions_least,
    candidates_72h - sessions_least, masked, interests, NULL
FROM per_minute
UNION ALL
SELECT 'masked', minute, pod, NULL, NULL, NULL, NULL, NULL, NULL, true, NULL, NULL
FROM masked
UNION ALL
SELECT 'a', arg_max(minute, candidates_72h - recent), NULL, NULL, NULL, NULL, max(candidates_72h - recent), NULL,
    max(candidates_72h - sessions_least), false, NULL,
    count(*)::VARCHAR || ' unmasked minutes; diagnostic is the largest count less the smallest envoy_active_sessions point'
FROM per_minute
WHERE NOT masked
UNION ALL
SELECT 'live', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, max(ratio),
    'candidates over the largest envoy_active_sessions point: p99 ' || coalesce(quantile_disc(ratio, 0.99)::VARCHAR, 'none')
        || ' over ' || count(*)::VARCHAR || ' minutes; gone horizon 1h0m0s plus a reap interval of 1m0s'
FROM (SELECT candidates / sessions_most AS ratio FROM per_minute WHERE sessions_most > 0)
UNION ALL
SELECT 'shortfall', NULL, (SELECT topic_set FROM heavy), count(*), sum(excess)::BIGINT, sum(copies)::BIGINT, NULL, NULL, NULL, NULL, sum(bytes),
    (SELECT note FROM estimate) || count(*)::VARCHAR
        || ' minutes above the candidates; pod holds the heaviest topic set, recent the sessions beyond the candidates summed over those minutes, candidates the copies and ratio the bytes they add'
FROM shortfall
UNION ALL
SELECT 'start_spacing', since, pod, NULL, NULL, NULL, NULL, NULL, NULL, NULL, seconds,
    'a pod start that is S at a minute of the day; ratio is the seconds since the one before'
FROM spacing
UNION ALL
SELECT 'pod', started, pod, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    CASE WHEN started IS NULL THEN 'no start line in the log read: it started before the read' END
FROM served
UNION ALL
SELECT 'oldest_pod', min(s.started), arg_min(s.pod, s.started), NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    CASE WHEN bool_and(s.started IS NOT NULL) AND min(s.started) >= any_value(window_end) - INTERVAL 30 DAY
        THEN 'every pod started inside the 30 days the log keeps'
        ELSE 'NOT every pod started inside the 30 days the log keeps'
    END
FROM served s, window_bounds
ORDER BY part, minute, pod;
