-- Deregistrations by result and caller: the answers of the session delete route.
--
-- Parameters: window_start and window_end, the window; entries, the copy (schemas.md).
-- Answers one row for each result and caller of the `envoy.deregistration` lines whose own
-- timestamps lie in the window: their number.
-- A line whose caller had gone before the answer (`caller_gone`) counts with the others under its
-- result and caller, since that result is still the route's: the listener carries out such a stop.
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

deregistration_lines AS (
    SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'line')::UBIGINT)
        written_at,
        payload->>'result' AS result,
        payload->>'caller' AS caller
    FROM entries
    WHERE payload->>'event' = 'envoy.deregistration'
)

SELECT result, caller, count(*) AS deregistrations
FROM deregistration_lines, window_bounds
WHERE written_at >= window_start AND written_at < window_end
GROUP BY result, caller
ORDER BY result, caller;
