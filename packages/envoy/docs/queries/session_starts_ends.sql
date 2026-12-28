-- Session starts and ends, by how each started or ended.
--
-- Parameters: window_start and window_end, the window; entries, the copy (schemas.md).
-- Answers one row for each event (`envoy.session_start`, `envoy.session_end`) and `how` of the
-- lines whose own timestamps lie in the window: their number.
-- A line counts once by its lifetime id and line number, since a copy made again over the same
-- hours repeats entries.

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

session_lines AS (
    SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'line')::UBIGINT)
        written_at,
        payload->>'event' AS event,
        payload->>'how' AS how
    FROM entries
    WHERE payload->>'event' IN ('envoy.session_start', 'envoy.session_end')
)

SELECT event, how, count(*) AS lines
FROM session_lines, window_bounds
WHERE written_at >= window_start AND written_at < window_end
GROUP BY event, how
ORDER BY event, how;
