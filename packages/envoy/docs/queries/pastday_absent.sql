-- A of one past day, with the bounds beside it: C's overcount of the live sessions and the
-- shortfall where the live gauge holds more sessions than C (cmd/fanout-pastday).
--
-- Parameters: window_start and window_end, the day; lines, epochs and matches, what
-- `fanout-pastday prepare` wrote; unsubscribe, reaped and masking, the log read's files of those
-- reads; gauge, the gauge read's files; stream, the stream copy.
-- C(m) is the candidates at the minute m, as pastday_fanout.sql reads them: a session with a
-- subscribe line at or before m and no unsubscribe or reaper line after that line and before m.
-- S72(m) is the sessions with a subscribe, unsubscribe or reaper line in the 72 hours before m.
-- L(m) is the largest point any listener pod's live-session gauge has in m, each pod counting
-- the whole shared registry; where no pod has a point in m, it is the sessions with a subscribe
-- line in the 300 seconds before m, a much looser bound (live_from 'lines').
-- A(m) = |S72(m) ∪ C(m)| - L(m), and A is its largest value over the minutes no mask covers.
-- A minute masks where a listener pod that wrote lines before and after it wrote none in it.
-- Parts: inputs, the rows each input holds; minute, each minute's counts; masked, each masked
-- minute and its pod; a, A and its minute; overcount, the largest and the 99th percentile of
-- |C(m)| / L(m) over the minutes with a gauge point, beside the gone horizon and the reap interval
-- that bound how long a session whose end line was lost stays in C; shortfall, the minutes where
-- L(m) > |C(m)|, the excess counted as sessions holding the day's most recipient-heavy topic set
-- (the one whose filter matches the most of the day's messages), with the copies and bytes it adds.
--
-- Cannot see:
-- a session whose last subscribe line is older than the log read, unless it has an unsubscribe or
-- reaper line in the 72 hours;
-- a session whose end line was lost, which stays in C;
-- a gauge point of a pod whose scrape was missed, which is a gap: L(m) is the largest of the rest;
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

subscribes AS (
    SELECT timestamp AS ts, session_id, epoch
    FROM read_json(getvariable('lines'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR', epoch: 'BIGINT'})
),

ends AS (
    SELECT timestamp AS ts, session_id
    FROM read_json(getvariable('unsubscribe'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR'})
    UNION
    SELECT timestamp, session_id
    FROM read_json(getvariable('reaped'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR'})
),

-- Each session's candidacy: from a subscribe line to the first end line after it, that end
-- included; the subscribe lines before one end line share it, so they make one span.
candidacy AS (
    SELECT session_id, min(ts) AS since, coalesce(end_ts, TIMESTAMPTZ 'infinity') AS until
    FROM (
        SELECT s.session_id, s.ts, e.ts AS end_ts
        FROM subscribes s
        ASOF LEFT JOIN ends e ON e.session_id = s.session_id AND e.ts > s.ts
    )
    GROUP BY session_id, end_ts
),

candidates AS (
    SELECT DISTINCT m.minute, c.session_id
    FROM minutes m
    JOIN candidacy c ON c.since <= m.minute AND c.until >= m.minute
),

-- Each line keeps its session seen for 72 hours; lines less than 72 hours apart make one span.
events AS (
    SELECT ts, session_id FROM subscribes
    UNION
    SELECT ts, session_id FROM ends
),

seen_spans AS (
    SELECT session_id, min(ts) AS since, max(ts) + INTERVAL 72 HOUR AS until
    FROM (
        SELECT *, sum(CASE WHEN gap > INTERVAL 72 HOUR THEN 1 ELSE 0 END) OVER (PARTITION BY session_id ORDER BY ts) AS span
        FROM (SELECT *, ts - lag(ts) OVER (PARTITION BY session_id ORDER BY ts) AS gap FROM events)
    )
    GROUP BY session_id, span
),

seen AS (
    SELECT DISTINCT m.minute, s.session_id
    FROM minutes m
    JOIN seen_spans s ON s.since <= m.minute AND s.until >= m.minute
),

gauge AS (
    SELECT time, value
    FROM read_json(getvariable('gauge'), format = 'newline_delimited', columns = {time: 'TIMESTAMPTZ', value: 'DOUBLE'})
),

gauge_minutes AS (
    SELECT date_trunc('minute', time) AS minute, max(value) AS live
    FROM gauge
    GROUP BY 1
),

line_live AS (
    SELECT m.minute, count(DISTINCT s.session_id) AS live
    FROM minutes m
    JOIN subscribes s ON s.ts > m.minute - INTERVAL 300 SECOND AND s.ts <= m.minute
    GROUP BY m.minute
),

masking AS (
    SELECT timestamp AS ts, pod
    FROM read_json(getvariable('masking'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', pod: 'VARCHAR'})
),

pod_spans AS (
    SELECT pod, date_trunc('minute', min(ts)) AS first_minute, date_trunc('minute', max(ts)) AS last_minute
    FROM masking
    GROUP BY pod
),

written AS (
    SELECT DISTINCT pod, date_trunc('minute', ts) AS minute FROM masking
),

masked AS (
    SELECT m.minute, p.pod
    FROM minutes m
    JOIN pod_spans p ON m.minute > p.first_minute AND m.minute < p.last_minute
    LEFT JOIN written w ON w.pod = p.pod AND w.minute = m.minute
    WHERE w.pod IS NULL
),

per_minute AS (
    SELECT
        m.minute,
        (SELECT count(*) FROM seen s WHERE s.minute = m.minute) AS seen,
        (SELECT count(*) FROM candidates c WHERE c.minute = m.minute) AS candidates,
        (SELECT count(*) FROM (SELECT session_id FROM seen s WHERE s.minute = m.minute UNION SELECT session_id FROM candidates c WHERE c.minute = m.minute)) AS seen_or_candidate,
        coalesce(g.live, coalesce(l.live, 0)) AS live,
        CASE WHEN g.live IS NULL THEN 'lines' ELSE 'gauge' END AS live_from,
        m.minute IN (SELECT minute FROM masked) AS masked
    FROM minutes m
    LEFT JOIN gauge_minutes g USING (minute)
    LEFT JOIN line_live l USING (minute)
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

-- A topic set's matches leave out the session's own agent subject, which an unseen session would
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
    SELECT p.minute, p.live - p.candidates AS excess,
        (p.live - p.candidates) * coalesce(h.messages, 0) AS copies,
        (p.live - p.candidates) * coalesce(h.bytes, 0) AS bytes
    FROM per_minute p
    LEFT JOIN heavy_minutes h USING (minute)
    WHERE p.live > p.candidates
)

SELECT 'inputs' AS part, NULL::TIMESTAMPTZ AS minute, input AS pod, rows AS seen, NULL::BIGINT AS candidates,
    NULL::BIGINT AS seen_or_candidate, NULL::DOUBLE AS live, NULL::VARCHAR AS live_from, NULL::DOUBLE AS absent,
    NULL::BOOLEAN AS masked, NULL::DOUBLE AS ratio, NULL::VARCHAR AS note
FROM (
    SELECT 'lines' AS input, count(*) AS rows FROM subscribes
    UNION ALL SELECT 'ends', count(*) FROM ends
    UNION ALL SELECT 'masking', count(*) FROM masking
    UNION ALL SELECT 'gauge', count(*) FROM gauge
    UNION ALL SELECT 'stream', count(*) FROM stored
)
UNION ALL
SELECT 'minute', minute, NULL, seen, candidates, seen_or_candidate, live, live_from, seen_or_candidate - live, masked, NULL, NULL
FROM per_minute
UNION ALL
SELECT 'masked', minute, pod, NULL, NULL, NULL, NULL, NULL, NULL, true, NULL, NULL
FROM masked
UNION ALL
SELECT 'a', arg_max(minute, seen_or_candidate - live), NULL, NULL, NULL, NULL, NULL,
    CASE WHEN bool_or(live_from = 'lines') THEN 'lines' ELSE 'gauge' END,
    max(seen_or_candidate - live), false, NULL,
    CASE WHEN bool_or(live_from = 'lines')
        THEN (count(*) FILTER (WHERE live_from = 'lines'))::VARCHAR || ' unmasked minutes have no gauge point; their L is the sessions with a subscribe line in the 300 seconds before, a much looser bound'
    END
FROM per_minute
WHERE NOT masked
UNION ALL
SELECT 'overcount', NULL, NULL, NULL, NULL, NULL, NULL, 'gauge', NULL, NULL, max(ratio),
    'p99 ' || quantile_disc(ratio, 0.99)::VARCHAR || ' over ' || count(*)::VARCHAR || ' minutes; gone horizon 1h0m0s plus a reap interval of 1m0s'
FROM (SELECT candidates / live AS ratio FROM per_minute WHERE live_from = 'gauge' AND live > 0)
UNION ALL
SELECT 'shortfall', NULL, (SELECT topic_set FROM heavy), count(*), sum(excess)::BIGINT, sum(copies)::BIGINT, NULL, NULL, NULL, NULL,
    sum(bytes), count(*)::VARCHAR || ' minutes with L above |C|; candidates holds the excess session-minutes, seen_or_candidate the copies and ratio the bytes they add'
FROM shortfall
ORDER BY part, minute, pod;
