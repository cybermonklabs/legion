-- Session starts and ends, by how each started or ended.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each event (`envoy.session_start`, `envoy.session_end`) and `how` of the
-- lines whose own timestamps lie in the window: their number.
-- A line counts once by its lifetime id and line number, since a copy made again over the same
-- hours repeats entries.
-- A session can have no end line, or two, so starts less ends is not the number of live sessions. A
-- session whose registration lapsed has an end line only where a later delete of its consumer lands,
-- and the line has the time of that delete. A session that registers again first, or whose consumer
-- the server removes first, has no end line. A stopped or reaped session has a `lapsed` line beside
-- its first one where the marker of its record's delete has aged out by the read that decides that
-- line.
-- A session whose first registration is stored while the answer to that write is lost has no start
-- line: its next registration finds the entry and writes none.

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
