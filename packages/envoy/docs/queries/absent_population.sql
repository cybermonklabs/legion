-- The absent population at each minute of the measured day; A is the largest returned count.
--
-- Parameters: window_start and window_end, the day; entries, the copy of the census records
-- from 72 hours and 5 minutes before the day to 5 minutes after it; registry, the reads of the session
-- registry from at least 72 hours before the planned day through the measured day, whose
-- updated_at is the entry's own last registration time.
-- A session is seen by an accepted registration or a relay-socket record in the preceding
-- 72 hours. It is present with a registration at most 300 seconds old or a socket with no closed
-- record before the minute whose lifetime has a kept record of any kind at or after the minute, the
-- socket's own closed record included.
-- The registry's updated_at substitutes for an accepted registration only in a span left
-- unproven by record_gaps_tails.sql's reading, for seen and present alike. That timestamp can
-- also move on a role claim or a refused edge heartbeat, so those can imply presence there.
-- spans holds a copy of that reading, from 72 hours before the window to its end, so a change to
-- the reading is made in record_gaps_tails.sql too.
-- Limits that no row shows. The copy must begin 72 hours and 5 minutes before the day: one that
-- begins 5 minutes before it loses a session last seen hours earlier on a listener that has since
-- stopped. Missed registry reads in an unproven span make a session that kept registering read as
-- absent. To see this number's unproven spans, run record_gaps_tails.sql from 72 hours before the
-- day too: over the day alone it names no gap of the look-back.
-- A registration that the listener refuses is not an accepted one, also where it renews the
-- session's entry because a list could not be read (the causes private_projects_unknown and
-- repositories_unknown). Outside an unproven span, while such a list is unread for more than 300
-- seconds, a session whose registration needs that list can count as absent if it still runs and has
-- no relay socket, so a minute of that outage can be the day's largest. The rise of
-- envoy_registrations_refused_total by `cause` shows the outage.

SET TimeZone = 'UTC';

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

records AS (
    SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'record_seq')::UBIGINT)
        written_at,
        payload,
        payload->>'replica' AS replica,
        payload->>'lifetime_id' AS lifetime_id,
        (payload->>'lifetime_start')::TIMESTAMPTZ AS lifetime_start,
        (payload->>'record_seq')::BIGINT AS record_seq,
        payload->>'kind' AS kind,
        payload->>'session_id' AS session_id,
        (payload->>'pairing')::UBIGINT AS pairing,
        (payload->>'shutdown_completed')::BOOLEAN AS shutdown_completed,
        (payload->>'serves_relay_sockets')::BOOLEAN AS serves_relay_sockets,
        (payload->>'relay_sockets_open')::BIGINT AS relay_sockets_open
    FROM entries
    WHERE payload->>'msg' = 'envoy census record'
),

lifetimes AS (
    SELECT
        lifetime_id,
        any_value(replica) AS replica,
        any_value(lifetime_start) AS lifetime_start,
        min(record_seq) AS first_seq,
        arg_min(written_at, record_seq) AS first_kept_at,
        arg_max(written_at, record_seq) AS last_kept_at,
        count(*) FILTER (WHERE written_at < window_start - INTERVAL 72 HOUR) AS kept_before_window
    FROM records, window_bounds
    GROUP BY lifetime_id
),

next_lifetimes AS (
    SELECT l.lifetime_id, min(n.lifetime_start) + INTERVAL 1 SECOND AS next_start
    FROM lifetimes l
    JOIN lifetimes n ON n.replica = l.replica AND n.lifetime_start > l.lifetime_start
    GROUP BY l.lifetime_id
),

stops AS (
    SELECT DISTINCT
        lifetime_id,
        written_at AS stopped_at,
        coalesce(shutdown_completed AND (NOT serves_relay_sockets OR relay_sockets_open = 0), false) AS last_record
    FROM records
    WHERE kind = 'stopping'
),

spans AS (
    SELECT lifetime_id, least(written_at, next_written_at) AS span_start, greatest(written_at, next_written_at) AS span_end
    FROM (
        SELECT
            *,
            lead(record_seq) OVER lifetime AS next_seq,
            lead(written_at) OVER lifetime AS next_written_at
        FROM records
        WINDOW lifetime AS (PARTITION BY lifetime_id ORDER BY record_seq)
    )
    WHERE next_seq > record_seq + 1
    UNION ALL
    SELECT lifetime_id, greatest(window_start - INTERVAL 72 HOUR, lifetime_start), first_kept_at
    FROM lifetimes, window_bounds
    WHERE first_seq > 1 AND kept_before_window = 0
    UNION ALL
    SELECT s.lifetime_id, s.stopped_at, least(s.stopped_at + INTERVAL 60 SECOND, n.next_start)
    FROM stops s
    LEFT JOIN next_lifetimes n USING (lifetime_id)
    WHERE NOT s.last_record
    UNION ALL
    SELECT l.lifetime_id, l.last_kept_at, coalesce(n.next_start, window_end)
    FROM lifetimes l
    LEFT JOIN next_lifetimes n USING (lifetime_id), window_bounds
    WHERE l.lifetime_id NOT IN (SELECT lifetime_id FROM stops)
),

registry AS (
    SELECT r.read_time, r.session_id, r.updated_at
    FROM read_json(
        getvariable('registry'),
        format = 'newline_delimited',
        columns = {read_time: 'TIMESTAMPTZ', session_id: 'VARCHAR', updated_at: 'TIMESTAMPTZ'}
    ) AS r
),

accepted AS (
    SELECT written_at, session_id
    FROM records
    WHERE kind = 'registration'
        AND (payload->>'committed')::BOOLEAN AND (payload->>'status')::INTEGER = 200
),

registry_registrations AS (
    SELECT DISTINCT r.updated_at AS written_at, r.session_id
    FROM registry r
    WHERE EXISTS (
        SELECT 1 FROM spans s
        WHERE s.span_start <= s.span_end
            AND r.updated_at >= s.span_start AND r.updated_at <= s.span_end
    )
),

registrations AS (
    SELECT written_at, session_id FROM accepted
    UNION
    SELECT written_at, session_id FROM registry_registrations
),

observed AS (
    SELECT written_at, session_id
    FROM registrations
    UNION
    SELECT written_at, session_id
    FROM records
    WHERE kind IN ('relay_socket_opened', 'relay_socket_closed')
),

minutes AS (
    SELECT minute
    FROM window_bounds,
        generate_series(window_start, window_end - INTERVAL 1 MINUTE, INTERVAL 1 MINUTE) AS m(minute)
),

seen_periods AS (
    SELECT session_id, min(seen_from) AS seen_from, max(seen_to) AS seen_to
    FROM (
        SELECT *, count(*) FILTER (WHERE starts) OVER (PARTITION BY session_id ORDER BY seen_from) AS period
        FROM (
            SELECT *, coalesce(max(seen_to) OVER (PARTITION BY session_id ORDER BY seen_from ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) < seen_from, true) AS starts
            FROM (
                SELECT session_id, written_at AS seen_from, written_at + INTERVAL 72 HOUR AS seen_to
                FROM observed
            )
        )
    )
    GROUP BY session_id, period
),

seen AS (
    SELECT m.minute, p.session_id
    FROM minutes m
    JOIN seen_periods p ON m.minute >= p.seen_from AND m.minute <= p.seen_to
),

live_registrations AS (
    SELECT DISTINCT minute, session_id
    FROM registrations, minutes
    WHERE written_at <= minute
        AND written_at >= minute - INTERVAL 300 SECOND
),

live_sockets AS (
    SELECT DISTINCT m.minute, o.session_id
    FROM minutes m
    JOIN records o ON o.kind = 'relay_socket_opened' AND o.written_at <= m.minute
    WHERE EXISTS (
        SELECT 1 FROM records p
        WHERE p.lifetime_id = o.lifetime_id AND p.written_at >= m.minute
    ) AND NOT EXISTS (
        SELECT 1 FROM records c
        WHERE c.kind = 'relay_socket_closed' AND c.lifetime_id = o.lifetime_id
            AND c.pairing = o.pairing AND c.written_at < m.minute
    )
),

present AS (
    SELECT minute, session_id FROM live_registrations
    UNION
    SELECT minute, session_id FROM live_sockets
),

absent AS (
    SELECT s.minute, s.session_id
    FROM seen s
    LEFT JOIN present p USING (minute, session_id)
    WHERE p.session_id IS NULL
)

SELECT m.minute, count(DISTINCT a.session_id) AS absent
FROM minutes m
LEFT JOIN absent a ON a.minute = m.minute
GROUP BY m.minute
ORDER BY m.minute;
