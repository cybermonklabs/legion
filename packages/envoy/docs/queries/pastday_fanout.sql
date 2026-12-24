-- κ_f and β_f of one past day, from the stream copy and the listener's lines
-- (cmd/fanout-pastday).
--
-- Parameters: window_start and window_end, the day; stream, the stream copy; lines, subjects and
-- matches, what `fanout-pastday prepare` wrote; lifetime, the log read's start lines of the
-- listener pods; gauge and entries, the Cloud Monitoring reads, which show the minutes each pod
-- ran.
-- S(t) is the earliest start, by its start line, of the listener pods that ran in the 300 seconds
-- before t, read at t's minute: a pod ran in a minute with a gauge point or an entry count, and
-- the minutes from five before t's minute through it are read. A pod with no start line in the
-- log read started before it, and a minute no pod ran in has no bound.
-- A session is a candidate at t when it has a subscribe or refusal line at or after S(t) and at
-- or before t, and no reaper line after its newest such line, up to t. Its topics are the union of
-- all its subscribe lines in the log read, which an unsubscribe does not narrow; a session with a
-- refusal line alone takes the day's most recipient-heavy topic set (epochs.jsonl). A candidate is
-- a recipient of each message whose subject the filter the listener builds for those topics
-- matches (matches.jsonl), with each controller notice lane it named kept, since no copy holds
-- role claims; no live count caps the recipients. A dead letter to a sender (source envoy, a
-- dedupe key that starts envoy.dead-letter.) is the family sender_notice.
-- Parts: inputs, the rows each input holds; histogram, κ_f, each family's messages at each number
-- of session recipients, zero included; copies, each family's session copies and copies a second;
-- bytes, β_f, each family's data bytes times session recipients, and that a second; lanes, the
-- copies and bytes only a kept controller notice lane gives; role_forwards and other_forwards, the
-- copies and bytes of the messages the envelope classes as a forward of a role message or as
-- another forward, which the totals hold.
--
-- Cannot see:
-- a session whose newest subscribe or refusal line is older than the log read, or older than the
-- earliest start of the pods then running, which is no candidate;
-- topics a role claim added to a session's row;
-- role claims, so every controller notice lane a session named counts;
-- a session whose reaper line was lost, which stays a candidate;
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
    SELECT s.*, date_trunc('minute', s.time) AS minute,
        CASE WHEN s.sender_notice THEN 'sender_notice' ELSE coalesce(f.family, 'other') END AS family
    FROM stored s
    LEFT JOIN subjects f USING (subject)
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

running AS (
    SELECT DISTINCT date_trunc('minute', time) AS minute, pod
    FROM read_json(getvariable('gauge'), format = 'newline_delimited', columns = {time: 'TIMESTAMPTZ', pod: 'VARCHAR'})
    UNION
    SELECT minute, pod
    FROM read_json(getvariable('entries'), format = 'newline_delimited', columns = {minute: 'TIMESTAMPTZ', pod: 'VARCHAR', lines: 'DOUBLE'})
    WHERE lines > 0
),

bound AS (
    SELECT m.minute, min(coalesce(s.started, TIMESTAMPTZ '-infinity')) AS since
    FROM (SELECT DISTINCT minute FROM messages) m
    JOIN running r ON r.minute >= m.minute - INTERVAL 300 SECOND AND r.minute <= m.minute
    LEFT JOIN starts s USING (pod)
    GROUP BY m.minute
),

matches AS (
    SELECT subject, session_id, own, lane, topic
    FROM read_json(
        getvariable('matches'),
        format = 'newline_delimited',
        columns = {subject: 'VARCHAR', epoch: 'BIGINT', session_id: 'VARCHAR', own: 'BOOLEAN', lane: 'BOOLEAN', topic: 'BOOLEAN'}
    )
),

pairs AS (
    SELECT m.seq, m.time, m.minute, x.session_id, x.lane AND NOT x.topic AND NOT x.own AS lane_only
    FROM messages m
    JOIN matches x USING (subject)
),

newest AS (
    SELECT p.*, k.ts AS mark_ts
    FROM pairs p
    ASOF JOIN marks k ON k.session_id = p.session_id AND k.ts <= p.time
),

ended AS (
    SELECT n.*, r.ts AS reap_ts
    FROM newest n
    ASOF LEFT JOIN reaps r ON r.session_id = n.session_id AND r.ts > n.mark_ts
),

recipients AS (
    SELECT DISTINCT e.seq, e.session_id, e.lane_only
    FROM ended e
    LEFT JOIN bound b USING (minute)
    WHERE e.mark_ts >= coalesce(b.since, TIMESTAMPTZ '-infinity') AND (e.reap_ts IS NULL OR e.reap_ts > e.time)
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
    UNION ALL SELECT 'starts', count(*) FROM starts
    UNION ALL SELECT 'running', count(*) FROM running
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
