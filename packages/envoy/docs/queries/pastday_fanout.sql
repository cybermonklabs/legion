-- κ_f and β_f of one past day, from the stream copy and the listener's lines
-- (cmd/fanout-pastday).
--
-- Parameters: window_start and window_end, the day; stream, the stream copy; lines, pods, subjects,
-- matches, epochs, versions and heavy, what `fanout-pastday prepare` wrote; lifetime, the log
-- read's start lines of the listener pods; gauge and entries, the Cloud Monitoring reads, which
-- show the minutes each pod ran.
-- S(t) is the earliest start, by its start line, of the listener pods that ran in the window
-- before t and wrote a subscribe or refusal line at or before t (pods.jsonl), read at t's minute.
-- A pod ran in a minute with a gauge point or an entry count. The window is the gone horizon plus
-- one reap interval, 61 minutes, widened by each minute in it no pod ran in: the 61 minutes up to
-- t's in which some pod ran. A pod with no start line in the log read started before it, and a
-- minute with no such pod has no bound.
-- A session is a candidate at t when it has a subscribe or refusal line at or before t and no
-- reaper delete line after its newest such line, up to t, and that line is at or after S(t) or a
-- kept line (the reaper kept a record it could not delete) follows it before its next one: a kept
-- record stays a candidate until its delete line, whatever S is. Its topics are the union of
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
-- another forward, which the totals hold; unsubscribed, the copies and bytes the union of a
-- session's topics gives from an unsubscribe line of the session on that its topics with each
-- unsubscribe line before then removed (versions.jsonl) do not; refusal_only, the copies and bytes
-- of the candidates with a refusal line and no subscribe line in the log read, which take the
-- heaviest topic set; heavy, that set, the first session that holds it and that session's epoch
-- (recipients, empty where it is no candidate), and the messages and bytes its filters match.
--
-- Cannot see:
-- a session whose newest subscribe or refusal line is older than the log read, or older than the
-- earliest start of the pods then running, which is no candidate;
-- topics a role claim added to a session's row;
-- role claims, so every controller notice lane a session named counts;
-- a session whose reaper line was lost, which stays a candidate;
-- whether a candidate's consumer existed, or delivered;
-- a message the stream deleted before the copy;
-- the listener build that ran on the day: the filter is this checkout's;
-- a subscribe line after an unsubscribe line that names a topic again, so unsubscribed is the most
-- the union can add, and an unsubscribe of a session with no subscribe line.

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

kepts AS (
    SELECT ts, session_id FROM lines WHERE kind = 'kept'
),

starts AS (
    SELECT pod, min(timestamp) AS started
    FROM read_json(getvariable('lifetime'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', pod: 'VARCHAR'})
    GROUP BY pod
),

pods AS (
    SELECT pod, first_mark
    FROM read_json(getvariable('pods'), format = 'newline_delimited', columns = {pod: 'VARCHAR', first_mark: 'TIMESTAMPTZ'})
),

running AS (
    SELECT DISTINCT date_trunc('minute', time) AS minute, pod
    FROM read_json(getvariable('gauge'), format = 'newline_delimited', columns = {time: 'TIMESTAMPTZ', pod: 'VARCHAR'})
    UNION
    SELECT minute, pod
    FROM read_json(getvariable('entries'), format = 'newline_delimited', columns = {minute: 'TIMESTAMPTZ', pod: 'VARCHAR', lines: 'DOUBLE'})
    WHERE lines > 0
),

run_minutes AS (
    SELECT minute, row_number() OVER (ORDER BY minute) AS idx FROM (SELECT DISTINCT minute FROM running)
),

indexed AS (
    SELECT m.minute, r.idx AS k
    FROM (SELECT DISTINCT minute FROM messages) m
    ASOF JOIN run_minutes r ON r.minute <= m.minute
),

bound AS (
    SELECT i.minute, min(coalesce(s.started, TIMESTAMPTZ '-infinity')) AS since
    FROM indexed i
    JOIN run_minutes rm ON rm.idx > i.k - 61 AND rm.idx <= i.k
    JOIN running r ON r.minute = rm.minute
    JOIN pods p ON p.pod = r.pod AND p.first_mark < i.minute + INTERVAL 1 MINUTE
    LEFT JOIN starts s ON s.pod = r.pod
    GROUP BY i.minute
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

followed AS (
    SELECT e.*, k.ts AS next_ts
    FROM ended e
    ASOF LEFT JOIN marks k ON k.session_id = e.session_id AND k.ts > e.mark_ts
),

kept AS (
    SELECT f.*, k.ts AS kept_ts
    FROM followed f
    ASOF LEFT JOIN kepts k ON k.session_id = f.session_id AND k.ts > f.mark_ts
),

recipients AS MATERIALIZED (
    SELECT DISTINCT e.seq, e.session_id, e.lane_only
    FROM kept e
    LEFT JOIN bound b USING (minute)
    WHERE (e.reap_ts IS NULL OR e.reap_ts > e.time)
        AND (e.mark_ts >= coalesce(b.since, TIMESTAMPTZ '-infinity') OR (e.kept_ts IS NOT NULL AND e.kept_ts < coalesce(e.next_ts, TIMESTAMPTZ 'infinity')))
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

versions AS MATERIALIZED (
    SELECT row_number() OVER () AS version, session_id, since, coalesce(until, TIMESTAMPTZ 'infinity') AS until, subjects
    FROM read_json(
        getvariable('versions'),
        format = 'newline_delimited',
        columns = {epoch: 'BIGINT', session_id: 'VARCHAR', since: 'TIMESTAMPTZ', until: 'TIMESTAMPTZ', topics: 'VARCHAR[]', subjects: 'VARCHAR[]'}
    )
),

version_subjects AS (
    SELECT version, unnest(subjects) AS subject FROM versions
),

-- The copies a recipient takes while an unsubscribe line of its session has removed every topic
-- whose filter matches the message's subject; the subjects are joined as rows, since a list
-- carried through the join is copied into each row it makes.
unsubscribed AS (
    SELECT c.seq, c.family, c.data_bytes
    FROM (
        SELECT m.seq, m.family, m.data_bytes, m.subject, v.version
        FROM recipients r
        JOIN messages m USING (seq)
        JOIN (SELECT version, session_id, since, until FROM versions) v
            ON v.session_id = r.session_id AND v.since <= m.time AND m.time < v.until
    ) c
    ANTI JOIN version_subjects s ON s.version = c.version AND s.subject = c.subject
),

epochs AS (
    SELECT session_id, refusal_only
    FROM read_json(getvariable('epochs'), format = 'newline_delimited', columns = {session_id: 'VARCHAR', refusal_only: 'BOOLEAN'})
),

refusal_recipients AS (
    SELECT m.seq, m.family, m.data_bytes
    FROM recipients r
    JOIN epochs e ON e.session_id = r.session_id AND e.refusal_only
    JOIN messages m USING (seq)
),

heavy AS (
    SELECT session_id, epoch, topics, messages, bytes
    FROM read_json(
        getvariable('heavy'),
        format = 'newline_delimited',
        columns = {bytes: 'BIGINT', epoch: 'BIGINT', messages: 'BIGINT', session_id: 'VARCHAR', topics: 'VARCHAR[]'}
    )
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
    UNION ALL SELECT 'versions', count(*) FROM versions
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
UNION ALL
SELECT 'unsubscribed', family, NULL, count(DISTINCT seq), count(*), sum(data_bytes)::BIGINT, sum(data_bytes) / any_value(seconds)
FROM unsubscribed, seconds
GROUP BY family
UNION ALL
SELECT 'refusal_only', family, NULL, count(DISTINCT seq), count(*), sum(data_bytes)::BIGINT, sum(data_bytes) / any_value(seconds)
FROM refusal_recipients, seconds
GROUP BY family
UNION ALL
SELECT 'heavy', session_id || ' ' || array_to_string(topics, ','), epoch, messages, NULL, bytes, NULL
FROM heavy
ORDER BY part, family, recipients;
