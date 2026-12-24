-- κ_f and β_f of one past day, from the stream copy and the listener's subscribe, unsubscribe and
-- reaper lines (cmd/fanout-pastday).
--
-- Parameters: window_start and window_end, the day; stream, the stream copy; lines, subjects and
-- matches, what `fanout-pastday prepare` wrote; unsubscribe and reaped, the log read's files of
-- those lines.
-- A session is a candidate at time t when it has a subscribe line at or before t and no
-- unsubscribe or reaper line after that line and before t. Its topics at t are its newest
-- subscribe line's at or before t. It is a recipient of each message stored at t whose subject the
-- filter the listener builds for those topics matches (matches.jsonl), with each controller notice
-- lane it named kept, since no copy holds role claims. A dead letter to a sender (source envoy, a
-- dedupe key that starts envoy.dead-letter.) is the family sender_notice.
-- Parts: inputs, the rows each input holds; histogram, κ_f, each family's messages at each number
-- of session recipients, zero included; copies, each family's session copies and copies a second;
-- bytes, β_f, each family's data bytes times session recipients, and that a second; lanes, the
-- copies and bytes only a kept controller notice lane gives; role_forwards and other_forwards, the
-- copies and bytes of the messages the envelope classes as a forward of a role message or as
-- another forward, which the totals hold.
--
-- Cannot see:
-- a session whose last subscribe line is older than the log read (an unchanged heartbeat's line is
-- at DEBUG, which the log does not keep), which is no candidate;
-- topics a session's row holds beyond its newest line's (the row merges every registration's
-- topics and a role claim's), and topics an unsubscribe took out short of all;
-- role claims, so every controller notice lane a session named counts;
-- a session whose unsubscribe or reaper line was lost, which stays a candidate;
-- whether a candidate's consumer existed, or delivered;
-- a message the stream deleted before the copy;
-- the listener build that ran on the day: the filter is this checkout's.

SET TimeZone = 'UTC';

WITH
window_bounds AS (
    SELECT
        coalesce(getvariable('window_start')::TIMESTAMPTZ, error('window_start is not set')) AS window_start,
        coalesce(getvariable('window_end')::TIMESTAMPTZ, error('window_end is not set')) AS window_end
),

stored AS (
    SELECT DISTINCT ON (s.seq)
        s.seq, s.time, s.subject, s.data_bytes, s.role_forward,
        coalesce(s.source = 'envoy' AND s.dead_letter, false) AS sender_notice
    FROM read_json(
        getvariable('stream'),
        format = 'newline_delimited',
        columns = {seq: 'UBIGINT', time: 'TIMESTAMPTZ', subject: 'VARCHAR', data_bytes: 'UBIGINT', source: 'VARCHAR', dead_letter: 'BOOLEAN', role_forward: 'VARCHAR'}
    ) AS s, window_bounds
    WHERE s.time >= window_start AND s.time < window_end
),

subjects AS (
    SELECT subject, family
    FROM read_json(getvariable('subjects'), format = 'newline_delimited', columns = {subject: 'VARCHAR', family: 'VARCHAR'})
),

messages AS (
    SELECT s.*, CASE WHEN s.sender_notice THEN 'sender_notice' ELSE coalesce(f.family, 'other') END AS family
    FROM stored s
    LEFT JOIN subjects f USING (subject)
),

lines AS (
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

matches AS (
    SELECT subject, epoch, session_id, own, lane, topic
    FROM read_json(
        getvariable('matches'),
        format = 'newline_delimited',
        columns = {subject: 'VARCHAR', epoch: 'BIGINT', session_id: 'VARCHAR', own: 'BOOLEAN', lane: 'BOOLEAN', topic: 'BOOLEAN'}
    )
),

pairs AS (
    SELECT m.seq, m.time, x.session_id, x.epoch, x.lane AND NOT x.topic AND NOT x.own AS lane_only
    FROM messages m
    JOIN matches x USING (subject)
),

newest AS (
    SELECT p.*, l.ts AS line_ts, l.epoch AS line_epoch
    FROM pairs p
    ASOF JOIN lines l ON l.session_id = p.session_id AND l.ts <= p.time
),

ended AS (
    SELECT n.*, e.ts AS end_ts
    FROM newest n
    ASOF LEFT JOIN ends e ON e.session_id = n.session_id AND e.ts > n.line_ts
),

recipients AS (
    SELECT seq, session_id, lane_only
    FROM ended
    WHERE line_epoch = epoch AND (end_ts IS NULL OR end_ts >= time)
),

per_message AS (
    SELECT
        m.seq, m.family, m.data_bytes, m.role_forward,
        count(r.session_id) AS recipients,
        count(r.session_id) FILTER (WHERE r.lane_only) AS lane_recipients
    FROM messages m
    LEFT JOIN recipients r USING (seq)
    GROUP BY m.seq, m.family, m.data_bytes, m.role_forward
),

seconds AS (
    SELECT epoch(window_end - window_start) AS seconds FROM window_bounds
)

SELECT 'inputs' AS part, input AS family, NULL::BIGINT AS recipients, rows AS messages,
    NULL::BIGINT AS copies, NULL::BIGINT AS bytes, NULL::DOUBLE AS per_second
FROM (
    SELECT 'stream' AS input, count(*) AS rows FROM stored
    UNION ALL SELECT 'lines', count(*) FROM lines
    UNION ALL SELECT 'ends', count(*) FROM ends
    UNION ALL SELECT 'matches', count(*) FROM matches
)
UNION ALL
SELECT 'histogram', family, recipients, count(*), NULL, NULL, NULL
FROM per_message
GROUP BY family, recipients
UNION ALL
SELECT 'copies', family, NULL, count(*), sum(recipients)::BIGINT, NULL, sum(recipients) / any_value(seconds)
FROM per_message, seconds
GROUP BY family
UNION ALL
SELECT 'bytes', family, NULL, count(*), NULL, sum(data_bytes * recipients)::BIGINT, sum(data_bytes * recipients) / any_value(seconds)
FROM per_message, seconds
GROUP BY family
UNION ALL
SELECT 'lanes', family, NULL, count(*), sum(lane_recipients)::BIGINT, sum(data_bytes * lane_recipients)::BIGINT,
    sum(data_bytes * lane_recipients) / any_value(seconds)
FROM per_message, seconds
WHERE lane_recipients > 0
GROUP BY family
UNION ALL
SELECT CASE role_forward WHEN 'role' THEN 'role_forwards' ELSE 'other_forwards' END, family, NULL, count(*),
    sum(recipients)::BIGINT, sum(data_bytes * recipients)::BIGINT, sum(data_bytes * recipients) / any_value(seconds)
FROM per_message, seconds
WHERE role_forward IN ('role', 'other')
GROUP BY role_forward, family
ORDER BY part, family, recipients;
