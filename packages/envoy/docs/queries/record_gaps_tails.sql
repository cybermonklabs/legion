-- The reading of the listener's census records: their gaps, and the unproven starts and tails of
-- each lifetime, which sit beside the empty-instance count and every number that reads the
-- records.
--
-- Parameters: window_start and window_end, the window; entries, the copy, which runs
-- from 5 minutes before the window to 5 minutes after it. For absent_population.sql's number the
-- window begins 72 hours before the day, since over the day alone no gap of that look-back is named.
-- Answers one row for each part of the window that the kept records leave unproven, with its kind,
-- replica and lifetime id, and the part of the window it covers:
--   gap: the record sequence numbers first_missing to last_missing were lost, between the kept
--   records around them;
--   unproven_start: the lifetime's first kept record is not its number 1, and none of it is kept
--   before the window, so the records before it may be lost, from the later of the window's start
--   and the lifetime's own start to that record;
--   unproven_tail: what follows a lifetime's last record may be lost: after a stopping record whose
--   Shutdown did not complete or that counts an open relay socket, to 60 seconds after it or to
--   the start of the replica's next lifetime where that comes first, since a listener's ordered
--   stop exits within its budget, 28 seconds from the stop's start, which ends before 60 seconds
--   after its stopping record; and after the last kept record of a lifetime with no kept stopping
--   record, as a killed process's, to the start of the replica's next lifetime or to the window's
--   end. A lifetime's start is in whole seconds, rounded down, so the tail that it ends runs to
--   one second after it, the latest instant that the start can be, and a lifetime that starts
--   within the second of the replica's previous start does not end that one's tail.
--
-- The records are read over every kept entry of the copy, so a kept record after the window bounds
-- a lifetime's tail at its end, and one before it bounds its start. A stopping record whose
-- Shutdown completed with no relay socket open is the lifetime's last record, with no tail. A
-- lifetime with no kept record is not seen.
-- A record takes its number before its time, so a record numbered after another can carry the
-- earlier time: a gap spans its neighbours' times from the earlier to the later. Each span holds
-- both its ends and is named where it shares an instant with the window, so a gap whose neighbours
-- were written at one time inside it is named at that time.
-- A lifetime ends at its stopping record where no tail follows that, and at the end of its tail
-- otherwise. A stop that uses its whole budget before its stopping record, and an exit through the
-- listener's exitListener, write no stopping record, so both read as a killed process.
-- These are unproven too, and have no row: a request refused before the registration route's
-- handler; a handler that panicked before any status, whose record has `committed` false; the end
-- of a socket whose process ended without its closed record; and a socket's client build and
-- instance status, which no record holds.
-- absent_population.sql holds a copy of this reading, from 72 hours before the window to its end,
-- for the spans where the registry read stands in for the records, so a change to this reading is
-- made there too.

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
    SELECT
        written_at,
        payload->>'replica' AS replica,
        payload->>'lifetime_id' AS lifetime_id,
        (payload->>'lifetime_start')::TIMESTAMPTZ AS lifetime_start,
        (payload->>'record_seq')::BIGINT AS record_seq,
        payload->>'kind' AS kind,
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
        count(*) FILTER (WHERE written_at < window_start) AS kept_before_window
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
    SELECT 'gap' AS kind, lifetime_id, record_seq + 1 AS first_missing, next_seq - 1 AS last_missing,
        least(written_at, next_written_at) AS span_start, greatest(written_at, next_written_at) AS span_end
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
    SELECT 'unproven_start', lifetime_id, NULL, NULL, greatest(window_start, lifetime_start), first_kept_at
    FROM lifetimes, window_bounds
    WHERE first_seq > 1 AND kept_before_window = 0
    UNION ALL
    SELECT 'unproven_tail', s.lifetime_id, NULL, NULL, s.stopped_at, least(s.stopped_at + INTERVAL 60 SECOND, n.next_start)
    FROM stops s
    LEFT JOIN next_lifetimes n USING (lifetime_id)
    WHERE NOT s.last_record
    UNION ALL
    SELECT 'unproven_tail', l.lifetime_id, NULL, NULL, l.last_kept_at, coalesce(n.next_start, window_end)
    FROM lifetimes l
    LEFT JOIN next_lifetimes n USING (lifetime_id), window_bounds
    WHERE l.lifetime_id NOT IN (SELECT lifetime_id FROM stops)
)

SELECT
    spans.kind,
    l.replica,
    spans.lifetime_id,
    spans.first_missing,
    spans.last_missing,
    greatest(spans.span_start, window_start) AS span_start,
    least(spans.span_end, window_end) AS span_end
FROM spans
JOIN lifetimes l USING (lifetime_id), window_bounds
WHERE spans.span_start <= spans.span_end
    AND spans.span_start < window_end
    AND spans.span_end >= window_start
ORDER BY replica, lifetime_id, span_start, kind;
