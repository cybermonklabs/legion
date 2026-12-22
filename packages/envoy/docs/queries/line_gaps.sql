-- The gaps in the lines' sequences: the lines and marks the copy lost.
--
-- Parameters: window_start and window_end, the window; entries, the copy (schemas.md).
-- Answers one row for each gap: the program, replica and lifetime id, the first and last line
-- number missing, and the part of the window between the kept entries around the gap, where the
-- lost lines were written. A gap qualifies the numbers that read that program's lines, and never
-- the numbers of the listener's census records, whose own sequence record_gaps_tails.sql reads.
--
-- Each lifetime numbers its lines 1, 2, 3 and so on across every kind, its marks included, so a
-- lost line or a lost mark is a number between two kept entries. The gaps are read over every
-- kept entry of the copy, which runs past each bound of the window, so a line lost just inside the
-- window has kept neighbours outside it; a gap is named where those neighbours' times enclose part
-- of the window.
-- The gaps do not show a loss after a lifetime's last kept entry, a loss before its first kept
-- entry where none of it is kept before the window, or a lifetime with no kept entry: a comparison,
-- for each replica and minute, of the count of lines with the growth of the program's counter of
-- the same outcomes shows those.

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

-- Every kind of line that takes a number of the sequence.
numbered AS (
    SELECT
        written_at,
        payload->>'program' AS program,
        payload->>'replica' AS replica,
        payload->>'lifetime_id' AS lifetime_id,
        (payload->>'line')::BIGINT AS line
    FROM entries
    WHERE payload->>'event' IN (
        'envoy.delivery',
        'envoy.durable_ack',
        'envoy.mark',
        'envoy.webhook',
        'envoy.deregistration',
        'envoy.session_start',
        'envoy.session_end',
        'envoy.role_send',
        'envoy.jetstream_api_error'
    )
),

neighbours AS (
    SELECT
        *,
        lead(line) OVER lifetime AS next_line,
        lead(written_at) OVER lifetime AS next_written_at
    FROM numbered
    WINDOW lifetime AS (PARTITION BY lifetime_id ORDER BY line)
)

SELECT
    program,
    replica,
    lifetime_id,
    line + 1 AS first_missing,
    next_line - 1 AS last_missing,
    greatest(written_at, window_start) AS span_start,
    least(next_written_at, window_end) AS span_end
FROM neighbours, window_bounds
WHERE next_line > line + 1
    AND greatest(written_at, window_start) < least(next_written_at, window_end)
ORDER BY program, replica, lifetime_id, first_missing;
