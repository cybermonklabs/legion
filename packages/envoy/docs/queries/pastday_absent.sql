-- A of one past day, with the bounds beside it: C's overcount, the shortfall where the live
-- gauge holds more interests than C, and each listener pod's start (cmd/fanout-pastday).
--
-- Parameters: window_start and window_end, the day; candidacies, lines, epochs and matches, what
-- `fanout-pastday prepare` wrote; lifetime, the log read's lines a listener process writes at its
-- start; entries, each listener pod's lines a minute, by Cloud Logging's count; gauge, the gauge
-- read's files of envoy_active_sessions and envoy_active_interests; stream, the stream copy.
-- C(m) is the candidates at the minute m, as pastday_fanout.sql reads them. S72(m) is the
-- sessions with a subscribe, unsubscribe or reaper line in the 72 hours before m.
-- A(m) = |S72(m) ∪ C(m)| - the smallest of the pods' envoy_active_sessions points in m; a minute
-- with no point gives no value. A is the largest A(m) over the minutes no mask covers.
-- A pod counts at a minute while it runs: its first minute with lines in the day is at or before
-- the minute and its last at or after it, or it has a gauge point in the minute. A minute masks
-- where a pod that counts then wrote no line (no count, or 0); the reaper writes a line each minute
-- it runs.
-- Parts: inputs, the rows each input holds; minute, each minute's counts; masked, each masked
-- minute and its pod; a, A and its minute; overcount, the largest and the 99th percentile of
-- |C(m)| over the largest envoy_active_interests point in m, beside the gone horizon and reap
-- interval that bound how long a session whose end line was lost could have been live in C;
-- shortfall, the minutes where that point is above |C(m)|, each session beyond C counted as holding
-- the day's most recipient-heavy topic set (the one whose filter matches the most of the day's
-- messages), with the copies and bytes it adds; pod, each listener pod that served on the day and
-- its first start line in the log read; oldest_pod, the oldest of those and whether every pod's
-- start lies inside the read. Where no envoy_active_interests point exists, overcount and shortfall read
-- envoy_active_sessions' largest point and say they are an estimate.
--
-- Cannot see:
-- a session whose last subscribe line is older than the log read, unless it has an unsubscribe or
-- reaper line in the 72 hours;
-- a session whose end line was lost, which stays in C;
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

minutes AS (
    SELECT minute
    FROM window_bounds,
        generate_series(window_start, window_end - INTERVAL 1 MINUTE, INTERVAL 1 MINUTE) AS m(minute)
),

candidacies AS (
    SELECT session_id, since, coalesce(until, TIMESTAMPTZ 'infinity') AS until
    FROM read_json(
        getvariable('candidacies'),
        format = 'newline_delimited',
        columns = {session_id: 'VARCHAR', since: 'TIMESTAMPTZ', until: 'TIMESTAMPTZ', epoch: 'BIGINT'}
    )
),

candidates AS (
    SELECT DISTINCT m.minute, c.session_id
    FROM minutes m
    JOIN candidacies c ON c.since <= m.minute AND m.minute < c.until
),

lines AS (
    SELECT timestamp AS ts, session_id
    FROM read_json(getvariable('lines'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR', kind: 'VARCHAR'})
),

-- Each line keeps its session seen for 72 hours; lines less than 72 hours apart make one span.
seen_spans AS (
    SELECT session_id, min(ts) AS since, max(ts) + INTERVAL 72 HOUR AS until
    FROM (
        SELECT *, sum(CASE WHEN gap > INTERVAL 72 HOUR THEN 1 ELSE 0 END) OVER (PARTITION BY session_id ORDER BY ts) AS span
        FROM (SELECT *, ts - lag(ts) OVER (PARTITION BY session_id ORDER BY ts) AS gap FROM lines)
    )
    GROUP BY session_id, span
),

seen AS (
    SELECT DISTINCT m.minute, s.session_id
    FROM minutes m
    JOIN seen_spans s ON s.since <= m.minute AND s.until >= m.minute
),

gauge AS (
    SELECT gauge, time, value, pod
    FROM read_json(getvariable('gauge'), format = 'newline_delimited', columns = {gauge: 'VARCHAR', time: 'TIMESTAMPTZ', value: 'DOUBLE', pod: 'VARCHAR'})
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

entries AS (
    SELECT minute, pod, lines
    FROM read_json(getvariable('entries'), format = 'newline_delimited', columns = {minute: 'TIMESTAMPTZ', pod: 'VARCHAR', lines: 'DOUBLE'})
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
        (SELECT count(*) FROM seen s WHERE s.minute = m.minute) AS seen,
        (SELECT count(*) FROM candidates c WHERE c.minute = m.minute) AS candidates,
        (SELECT count(*) FROM (SELECT session_id FROM seen s WHERE s.minute = m.minute UNION SELECT session_id FROM candidates c WHERE c.minute = m.minute)) AS seen_or_candidate,
        g.sessions_least,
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

epochs AS (
    SELECT epoch, array_to_string(list_sort(topics), ' ') AS topic_set
    FROM read_json(getvariable('epochs'), format = 'newline_delimited', columns = {epoch: 'BIGINT', topics: 'VARCHAR[]', in_effect: 'BOOLEAN'})
    WHERE in_effect
),

-- A topic set's matches leave out the session's own agent subject, which a session beyond C would
-- not share.
set_matches AS (
    SELECT r.topic_set, x.subject
    FROM (SELECT topic_set, min(epoch) AS epoch FROM epochs GROUP BY topic_set) r
    JOIN read_json(
        getvariable('matches'),
        format = 'newline_delimited',
        columns = {subject: 'VARCHAR', epoch: 'BIGINT', own: 'BOOLEAN', lane: 'BOOLEAN', topic: 'BOOLEAN'}
    ) AS x ON x.epoch = r.epoch AND (x.topic OR x.lane)
),

heavy AS (
    SELECT topic_set
    FROM set_matches
    JOIN stored USING (subject)
    GROUP BY topic_set
    ORDER BY count(*) DESC, sum(data_bytes) DESC, topic_set
    LIMIT 1
),

heavy_minutes AS (
    SELECT date_trunc('minute', s.time) AS minute, count(*) AS messages, sum(s.data_bytes) AS bytes
    FROM heavy
    JOIN set_matches USING (topic_set)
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

lifetime AS (
    SELECT timestamp AS ts, pod
    FROM read_json(getvariable('lifetime'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', pod: 'VARCHAR'})
),

served AS (
    SELECT s.pod, l.started
    FROM (SELECT DISTINCT pod FROM running) s
    LEFT JOIN (SELECT pod, min(ts) AS started FROM lifetime GROUP BY pod) l USING (pod)
),

estimate AS (
    SELECT CASE WHEN has_points THEN '' ELSE 'an estimate: no envoy_active_interests point was read, so this reads envoy_active_sessions; ' END AS note
    FROM interests_read
)

SELECT 'inputs' AS part, NULL::TIMESTAMPTZ AS minute, input AS pod, rows AS seen, NULL::BIGINT AS candidates,
    NULL::BIGINT AS seen_or_candidate, NULL::DOUBLE AS live, NULL::DOUBLE AS absent,
    NULL::BOOLEAN AS masked, NULL::DOUBLE AS ratio, NULL::VARCHAR AS note
FROM (
    SELECT 'candidacies' AS input, count(*) AS rows FROM candidacies
    UNION ALL SELECT 'lines', count(*) FROM lines
    UNION ALL SELECT 'entries', count(*) FROM entries
    UNION ALL SELECT 'lifetime', count(*) FROM lifetime
    UNION ALL SELECT 'gauge', count(*) FROM gauge
    UNION ALL SELECT 'stream', count(*) FROM stored
)
UNION ALL
SELECT 'minute', minute, NULL, seen, candidates, seen_or_candidate, sessions_least, seen_or_candidate - sessions_least, masked, interests, NULL
FROM per_minute
UNION ALL
SELECT 'masked', minute, pod, NULL, NULL, NULL, NULL, NULL, true, NULL, NULL
FROM masked
UNION ALL
SELECT 'a', arg_max(minute, seen_or_candidate - sessions_least), NULL, NULL, NULL, NULL, NULL,
    max(seen_or_candidate - sessions_least), false, NULL,
    count(*)::VARCHAR || ' unmasked minutes with an envoy_active_sessions point'
FROM per_minute
WHERE NOT masked AND sessions_least IS NOT NULL
UNION ALL
SELECT 'overcount', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, max(ratio),
    (SELECT note FROM estimate) || 'p99 ' || coalesce(quantile_disc(ratio, 0.99)::VARCHAR, 'none') || ' over ' || count(*)::VARCHAR
        || ' minutes; gone horizon 1h0m0s plus a reap interval of 1m0s'
FROM (SELECT candidates / interests AS ratio FROM per_minute WHERE interests > 0)
UNION ALL
SELECT 'shortfall', NULL, (SELECT topic_set FROM heavy), count(*), sum(excess)::BIGINT, sum(copies)::BIGINT, NULL, NULL, NULL, sum(bytes),
    (SELECT note FROM estimate) || count(*)::VARCHAR
        || ' minutes above |C|; pod holds the heaviest topic set, candidates the sessions beyond C summed over those minutes, seen_or_candidate the copies and ratio the bytes they add'
FROM shortfall
UNION ALL
SELECT 'pod', started, pod, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    CASE WHEN started IS NULL THEN 'no start line in the log read: it started before the read' END
FROM served
UNION ALL
SELECT 'oldest_pod', min(s.started), arg_min(s.pod, s.started), NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    CASE WHEN bool_and(s.started IS NOT NULL) AND min(s.started) >= any_value(window_end) - INTERVAL 30 DAY
        THEN 'every pod started inside the 30 days the log keeps'
        ELSE 'NOT every pod started inside the 30 days the log keeps'
    END
FROM served s, window_bounds
ORDER BY part, minute, pod;
