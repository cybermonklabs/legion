-- Deliveries a second to service durables, counted on the acknowledgement, by durable and subject
-- family.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each durable, by its logical name, and family of the `envoy.durable_ack`
-- lines: the messages it acknowledged whose first acknowledgement lies in the window.
--
-- A message counts once for each durable and stream sequence, by its `ack` lines alone: a nak asks
-- for the message again, and a term or a give-up ends it unprocessed, a give-up also where the
-- program acknowledges it to the server, as Dispatch does.
-- The window is applied to the first `ack` line's own timestamp, after every kept line of the
-- message is read, so a message acknowledged twice, before the window and inside it, counts in the
-- window before.
-- A durable that writes no line, ClickHouse's reader's among them, has no row here: its count is
-- its own record's, ClickHouse's for clickhouse-notifications.
-- A durable that no running program reads has no row either.
-- An `ack` does not say that the program applied the message: a program also acknowledges a message
-- that it does not handle and, on some durables, one that it cannot decode. A GitHub job message
-- counts on both `delivery-events` and `delivery-jobs`.
-- The rows of `dispatch-ci` and `dispatch-ci-receipts` are of other streams than the notification
-- stream, so a total for the notification stream leaves them out.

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

acks AS (
    SELECT
        payload->>'durable' AS durable,
        (payload->>'stream_seq')::UBIGINT AS stream_seq,
        any_value(payload->>'subject_family') AS subject_family,
        min(written_at) AS acked_at
    FROM entries
    WHERE payload->>'event' = 'envoy.durable_ack' AND payload->>'outcome' = 'ack'
    GROUP BY durable, stream_seq
)

SELECT durable, subject_family, count(*) AS acks
FROM acks, window_bounds
WHERE acked_at >= window_start AND acked_at < window_end
GROUP BY durable, subject_family
ORDER BY durable, subject_family;
