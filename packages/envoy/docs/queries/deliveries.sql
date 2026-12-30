-- Deliveries a second to sessions and roles, counted on the acknowledgement, by subject family and
-- recipient kind.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each family and recipient kind of the `envoy.delivery` lines: the
-- deliveries whose receipt lies in the window. Deliveries a second are deliveries over the
-- window's seconds.
--
-- A delivery counts once for each recipient and stream sequence, by the delivery-outcome counters'
-- rule for a receipt: its first `received` line, or a `done` line where no `received` line came
-- first, so the earliest of its `received` and `done` lines. A frame the recipient did not confirm
-- has no such line, and a redelivery's lines count no second delivery.
-- The window is applied to that first line's own timestamp, after every kept line of the delivery
-- is read, so a delivery received before the window and done inside it counts in the window before.
-- The acknowledgements of service durables are durable_acks.sql's, and ClickHouse's reader's are a
-- query of ClickHouse.
-- Two limits that no row shows. A relay writes no `received` line for a message that was in the
-- stream before that relay started, or before the session's messages were last put back. Such a
-- message counts by its `done` line. Where the session never reports it done and no earlier relay
-- counted it, this count misses it. A message sent to a role counts under `role`, although a
-- session received it, so the `session` rows do not hold every delivery to a session.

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

receipts AS (
    SELECT
        payload->>'recipient_kind' AS recipient_kind,
        payload->>'recipient' AS recipient,
        (payload->>'stream_seq')::UBIGINT AS stream_seq,
        any_value(payload->>'subject_family') AS subject_family,
        min(written_at) AS received_at
    FROM entries
    WHERE payload->>'event' = 'envoy.delivery' AND payload->>'outcome' IN ('received', 'done')
    GROUP BY recipient_kind, recipient, stream_seq
)

SELECT subject_family, recipient_kind, count(*) AS deliveries
FROM receipts, window_bounds
WHERE received_at >= window_start AND received_at < window_end
GROUP BY subject_family, recipient_kind
ORDER BY subject_family, recipient_kind;
