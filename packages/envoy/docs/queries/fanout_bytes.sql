-- β_f, the bytes of fan-out: the sum, for each subject family, of each message's data bytes times
-- its eligible session recipients.
--
-- Parameters: window_start and window_end, the window; entries, the copy; stream, the stream
-- read; consumers, the consumer-list reads (schemas.md).
-- Answers one row for each family of messages stored in the window, dead letters to a sender
-- excluded: their number, data bytes, session recipients and bytes times session recipients.
-- Receipts remain ordinary stored messages, including those with zero session recipients.
--
-- The recipients are recipients.sql's session recipients, worked out by its rules over the same
-- inputs, so β_f and κ_f read one day and one set of them; a durable line makes only a durable
-- recipient, which this file does not count. Only kind `session` counts: a role recipient belongs
-- to the role-copy count, not the session copies measured here.
-- Two limits that no row shows. A message forwarded for a role whose only trace is its session's
-- bulk expired line counts as one session recipient, and with its role line as none. A minute with
-- no consumer-list read loses each recipient of its messages that has no line.
-- A notice's delivery belongs to its own sequence, never the message that caused it.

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

CREATE OR REPLACE TEMP MACRO is_own_subject(subject, session) AS
    subject_matches(subject, 'notifications.agent.' || session)
    OR subject_matches(subject, 'notifications.agent.*.' || session)
    OR subject_matches(subject, 'notifications.dispatch.agent.*.' || session)
    OR subject_matches(subject, 'notifications.github._._.merge_state.' || session || '.>')
    OR subject_matches(subject, 'notifications.envoy.brokerwake.' || session)
    OR subject_matches(subject, 'notifications.envoy.notice.*.' || session);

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
    SELECT DISTINCT ON (s.seq) s.seq, s.time, s.subject, s.family, s.data_bytes
    FROM read_json(
        getvariable('stream'),
        format = 'newline_delimited',
        columns = {seq: 'UBIGINT', time: 'TIMESTAMPTZ', subject: 'VARCHAR', family: 'VARCHAR', data_bytes: 'UBIGINT', sender_notice: 'VARCHAR'}
    ) AS s, window_bounds
    WHERE s.time >= window_start AND s.time < window_end
        AND coalesce(s.sender_notice, '') <> 'dead_letter'
),

line_recipients AS (
    SELECT DISTINCT
        (payload->>'stream_seq')::UBIGINT AS seq,
        CASE payload->>'event' WHEN 'envoy.delivery' THEN payload->>'recipient_kind' ELSE 'durable' END AS recipient_kind,
        CASE payload->>'event' WHEN 'envoy.delivery' THEN payload->>'recipient' ELSE payload->>'durable' END AS recipient
    FROM entries
    WHERE payload->>'event' IN ('envoy.delivery', 'envoy.durable_ack')
        AND payload->>'stream_seq' IS NOT NULL
),

consumers AS (
    SELECT
        c.read_time,
        c.name,
        c.created,
        c.filters,
        c.delivered_stream_seq,
        coalesce(c.metadata['envoy.session_id'], CASE WHEN starts_with(c.name, 's-') THEN c.name[3:] END) AS session,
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
        s.subject,
        c.name,
        c.session,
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
        m.session,
        m.logical,
        CASE
            WHEN m.name LIKE 'keep-to-max-age-g%' THEN 'retention_durable'
            WHEN is_own_subject(m.subject, m.session) AND m.seq IN (
                SELECT seq FROM line_recipients WHERE recipient_kind = 'role'
            ) THEN 'role_holder'
            WHEN m.session IS NULL AND f.delivered < m.seq THEN 'never_delivered'
        END AS left_out
    FROM matched m
    JOIN furthest f USING (name)
    WHERE NOT EXISTS (
        SELECT 1
        FROM line_recipients l
        WHERE l.seq = m.seq
            AND l.recipient = coalesce(m.session, m.logical)
            AND l.recipient_kind = CASE WHEN m.session IS NOT NULL THEN 'session' ELSE 'durable' END
    )
),

recipients AS (
    SELECT seq, recipient_kind, recipient
    FROM line_recipients
    UNION
    SELECT seq, CASE WHEN session IS NOT NULL THEN 'session' ELSE 'durable' END, coalesce(session, logical)
    FROM judged
    WHERE left_out IS NULL
),

session_recipients AS (
    SELECT seq, count(*) AS recipients
    FROM recipients
    WHERE recipient_kind = 'session'
    GROUP BY seq
)

SELECT
    s.family,
    count(*) AS messages,
    sum(s.data_bytes)::BIGINT AS data_bytes,
    coalesce(sum(r.recipients), 0)::BIGINT AS session_recipients,
    coalesce(sum(s.data_bytes * r.recipients), 0)::BIGINT AS bytes_times_recipients
FROM stored s
LEFT JOIN session_recipients r USING (seq)
GROUP BY s.family
ORDER BY s.family;
