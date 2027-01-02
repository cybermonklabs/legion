-- Eligible recipients by family: the durables that each stored message reaches.
--
-- Parameters: window_start and window_end, the window; entries, the copy; stream, the stream
-- read; consumers, the consumer-list reads.
-- The `recipients` part gives, for each family, the family's stored messages and their distinct
-- recipients, summed over messages. A family with no recipient has no `recipients` row;
-- stored_messages.sql counts its messages.
-- The `left_out` part gives each excluded consumer, its reason and its matched message count.
--
-- A message's recipients are the distinct durables of its `envoy.durable_ack` lines, each by its
-- logical name, and each consumer whose filters match its subject and that has no line for its
-- sequence: a durable that no program of Envoy acknowledges writes none.
-- A session is no recipient here: it reads the copies in its mailbox, which is no consumer of this
-- stream.
-- A limit that no row shows. A minute with no consumer-list read loses each recipient of its
-- messages that has no line.
-- Dispatch's CI lanes `dispatch-ci` and `dispatch-ci-receipts` acknowledge the CI copies and
-- receipts streams, whose sequences are not the notification stream's, so their lines name no
-- stored message here; `dispatch-ci-notifications` reads the notification stream and counts.
-- The window holds the messages stored in it, with every kept line of each, since a message stored
-- just before the window's end is delivered after it.
-- A consumer matches through the read of the message's minute, and only where it was made at or
-- before the message, so a consumer made later in that minute does not count for it.
-- Left out: the retention durable (keep-to-max-age-g<gen>), which nothing reads; and any other
-- durable whose reads never show its delivered sequence at or above the message's
-- (never_delivered), as a durable with no reader.

SET TimeZone = 'UTC';

-- A NATS filter's match: `*` takes one token and `>` the rest, one token at least.
CREATE OR REPLACE TEMP MACRO subject_matches(subject, filter) AS
    regexp_full_match(
        subject,
        array_to_string(
            list_transform(
                string_split(filter, '.'),
                lambda token: CASE token WHEN '*' THEN '[^.]+' WHEN '>' THEN '.+' ELSE regexp_escape(token) END
            ),
            '\.'
        )
    );

WITH
window_bounds AS (
    SELECT
        coalesce(getvariable('window_start')::TIMESTAMPTZ, error('window_start is not set')) AS window_start,
        coalesce(getvariable('window_end')::TIMESTAMPTZ, error('window_end is not set')) AS window_end
),

entries AS (
    SELECT e.timestamp AS written_at, e.jsonPayload AS payload
    FROM read_json(
        getvariable('entries'),
        format = 'newline_delimited',
        columns = {timestamp: 'TIMESTAMPTZ', severity: 'VARCHAR', jsonPayload: 'JSON'}
    ) AS e
),

stored AS (
    SELECT DISTINCT ON (s.seq) s.seq, s.time, s.subject, s.family
    FROM read_json(
        getvariable('stream'),
        format = 'newline_delimited',
        columns = {seq: 'UBIGINT', time: 'TIMESTAMPTZ', subject: 'VARCHAR', family: 'VARCHAR'}
    ) AS s, window_bounds
    WHERE s.time >= window_start AND s.time < window_end
),

line_recipients AS (
    SELECT DISTINCT
        (payload->>'stream_seq')::UBIGINT AS seq,
        payload->>'durable' AS recipient
    FROM entries
    WHERE payload->>'event' = 'envoy.durable_ack'
        AND payload->>'durable' NOT IN ('dispatch-ci', 'dispatch-ci-receipts')
),

consumers AS (
    SELECT
        c.read_time,
        c.name,
        c.created,
        c.filters,
        c.delivered_stream_seq,
        coalesce(c.metadata['envoy.logical'], c.name) AS logical
    FROM read_json(
        getvariable('consumers'),
        format = 'newline_delimited',
        columns = {
            read_time: 'TIMESTAMPTZ',
            name: 'VARCHAR',
            created: 'TIMESTAMPTZ',
            filters: 'VARCHAR[]',
            metadata: 'MAP(VARCHAR, VARCHAR)',
            delivered_stream_seq: 'UBIGINT'
        }
    ) AS c
),

furthest AS (
    SELECT name, max(delivered_stream_seq) AS delivered
    FROM consumers
    GROUP BY name
),

matched AS (
    SELECT DISTINCT
        s.seq,
        c.name,
        c.logical
    FROM stored s
    JOIN consumers c
        ON date_trunc('minute', c.read_time) = date_trunc('minute', s.time) AND c.created <= s.time,
        unnest(CASE WHEN len(c.filters) = 0 THEN ['>'] ELSE c.filters END) AS f(filter)
    WHERE subject_matches(s.subject, f.filter)
),

judged AS (
    SELECT
        m.seq,
        m.name,
        m.logical,
        CASE
            WHEN m.name LIKE 'keep-to-max-age-g%' THEN 'retention_durable'
            WHEN f.delivered < m.seq THEN 'never_delivered'
        END AS left_out
    FROM matched m
    JOIN furthest f USING (name)
    WHERE NOT EXISTS (
        SELECT 1
        FROM line_recipients l
        WHERE l.seq = m.seq AND l.recipient = m.logical
    )
),

recipients AS (
    SELECT seq, recipient
    FROM line_recipients
    UNION
    SELECT seq, logical
    FROM judged
    WHERE left_out IS NULL
),

family_messages AS (
    SELECT family, count(*) AS messages
    FROM stored
    GROUP BY family
)

SELECT
    'recipients' AS part,
    s.family,
    fm.messages,
    count(*) AS recipients,
    NULL::VARCHAR AS consumer,
    NULL::VARCHAR AS reason
FROM recipients r
JOIN stored s USING (seq)
JOIN family_messages fm USING (family)
GROUP BY s.family, fm.messages
UNION ALL
SELECT 'left_out', NULL, count(DISTINCT seq), NULL, name, left_out
FROM judged
WHERE left_out IS NOT NULL
GROUP BY name, left_out
ORDER BY part, family, consumer, reason;
