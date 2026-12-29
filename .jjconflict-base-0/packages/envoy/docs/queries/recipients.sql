-- Eligible recipients for each stored message, by subject family and recipient kind (κ_f).
--
-- Parameters: window_start and window_end, the window; entries, the copy; stream, the stream
-- read; consumers, the consumer-list reads (schemas.md).
-- Answers, for each family and recipient kind (`session`, `role`, `durable`), a `recipients` row:
-- the messages of the family that the stream stored in the window, and the sum over them of each
-- message's distinct recipients of that kind. Recipients for each message are recipients over
-- messages; a family with no recipient has no row, and stored_messages.sql counts its messages.
-- Then a `left_out` row for each consumer that matched a message and is no recipient of it, with
-- its reason and the number of messages it is left out for.
--
-- A message's recipients are the distinct recipients of its `envoy.delivery` lines (a session or a
-- role) and `envoy.durable_ack` lines (a durable, by its logical name), and each consumer whose
-- filters match its subject and that has no line for its sequence: a session whose owed messages
-- expired in bulk writes a line that names no sequence, and a durable that no program of Envoy
-- acknowledges writes none. The sender counts as any other recipient: its own consumer delivers
-- its message on a topic it follows.
-- Dispatch's CI lanes `dispatch-ci` and `dispatch-ci-receipts` acknowledge the CI copies and
-- receipts streams, whose sequences are not the notification stream's, so their lines name no
-- stored message here; `dispatch-ci-notifications` reads the notification stream and counts.
-- The window holds the messages stored in it, with every kept line of each, since a message stored
-- just before the window's end is delivered after it.
-- A consumer matches through the read of the message's minute, and only where it was made at or
-- before the message, so a consumer made later in that minute does not count for it.
-- Left out: the retention durable (keep-to-max-age-g<gen>), which nothing reads; any other
-- durable whose reads never show its delivered sequence at or above the message's
-- (never_delivered), as a durable with no reader; and, for a message with a role-kind line stored on
-- one of a session's own subjects, its agent subjects and its four per-session forms, that session's
-- consumer, whichever of its filters matches (role_holder): the message is delivered through it, and
-- the role line already counts that. Any other consumer that matches such a message and has no line
-- for it is still a recipient.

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

-- A session's own subjects, as bus.SessionOwnSubjects lists them. A consumer whose filter on a
-- followed topic holds one of them has no filter of its own for it.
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
        CASE payload->>'event' WHEN 'envoy.delivery' THEN payload->>'recipient_kind' ELSE 'durable' END AS recipient_kind,
        CASE payload->>'event' WHEN 'envoy.delivery' THEN payload->>'recipient' ELSE payload->>'durable' END AS recipient
    FROM entries
    WHERE payload->>'event' IN ('envoy.delivery', 'envoy.durable_ack')
        AND payload->>'stream_seq' IS NOT NULL
        AND NOT (payload->>'event' = 'envoy.durable_ack' AND payload->>'durable' IN ('dispatch-ci', 'dispatch-ci-receipts'))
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

family_messages AS (
    SELECT family, count(*) AS messages
    FROM stored
    GROUP BY family
)

SELECT
    'recipients' AS part,
    s.family,
    r.recipient_kind,
    fm.messages,
    count(*) AS recipients,
    NULL::VARCHAR AS consumer,
    NULL::VARCHAR AS reason
FROM recipients r
JOIN stored s USING (seq)
JOIN family_messages fm USING (family)
GROUP BY s.family, r.recipient_kind, fm.messages
UNION ALL
SELECT 'left_out', NULL, NULL, count(DISTINCT seq), NULL, name, left_out
FROM judged
WHERE left_out IS NOT NULL
GROUP BY name, left_out
ORDER BY part, family, recipient_kind, consumer, reason;
