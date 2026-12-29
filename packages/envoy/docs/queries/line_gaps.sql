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
-- window has kept neighbours outside it. A line takes its number and its time in one step, and the
-- clock can step back between two lines, so a line numbered after another can carry the earlier
-- time: a gap spans its neighbours' times from the earlier to the later, both included, and is
-- named where that span shares an instant with the window, so neighbours written at one time
-- inside it name the gap at that time.
-- The gaps do not show a loss after a lifetime's last kept entry, a loss before its first kept
-- entry where none of it is kept before the window, or a lifetime with no kept entry. For the
-- listener's envoy.delivery lines alone, a comparison for each replica and minute with the growth
-- of its counter of the same outcomes shows such a loss, each line that carries messages counted
-- as that many. A lost tail of any other line, as of Dispatch's or of envoy.webhook lines, shows
-- nowhere.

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
),

gaps AS (
    SELECT
        program,
        replica,
        lifetime_id,
        line + 1 AS first_missing,
        next_line - 1 AS last_missing,
        least(written_at, next_written_at) AS lost_from,
        greatest(written_at, next_written_at) AS lost_to
    FROM neighbours
    WHERE next_line > line + 1
)

SELECT
    program,
    replica,
    lifetime_id,
    first_missing,
    last_missing,
    greatest(lost_from, window_start) AS span_start,
    least(lost_to, window_end) AS span_end
FROM gaps, window_bounds
WHERE lost_from < window_end AND lost_to >= window_start
ORDER BY program, replica, lifetime_id, first_missing;
