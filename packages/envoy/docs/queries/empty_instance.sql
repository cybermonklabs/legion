-- The empty-instance count: accepted registrations, and their sessions, by whether the trimmed
-- client instance id is empty.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each value of `client_instance_id_empty` of the accepted registration
-- records (status 200, committed) whose own timestamps lie in the window: the registrations and
-- the distinct sessions.
-- A record of an undecoded body carries no flag and cannot be accepted, and a missing flag is no
-- evidence of an empty instance id, so it would make a row of its own, never one of `true`.
-- A record counts once by its lifetime id and record sequence number, since a copy made again over
-- the same hours repeats entries.
-- A count with no row of `true` proves nothing for the parts of the window that
-- record_gaps_tails.sql names, so its rows are reported beside this count.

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

accepted AS (
    SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'record_seq')::UBIGINT)
        written_at,
        payload->>'session_id' AS session_id,
        (payload->>'client_instance_id_empty')::BOOLEAN AS client_instance_id_empty
    FROM entries
    WHERE payload->>'msg' = 'envoy census record' AND payload->>'kind' = 'registration'
        AND (payload->>'committed')::BOOLEAN AND (payload->>'status')::INTEGER = 200
)

SELECT client_instance_id_empty, count(*) AS registrations, count(DISTINCT session_id) AS sessions
FROM accepted, window_bounds
WHERE written_at >= window_start AND written_at < window_end
GROUP BY client_instance_id_empty
ORDER BY client_instance_id_empty;
