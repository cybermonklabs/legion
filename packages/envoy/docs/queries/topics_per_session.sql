-- Topics per session.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each session with an accepted registration record (status 200, committed)
-- whose own timestamp lies in the window: the `topics` of its latest such registration, since a
-- session registers again about every 103 seconds and its last registration is its state.
-- `topics` is the number of topics that the request names, not the number that the listener stores.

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
    SELECT written_at, payload->>'session_id' AS session_id, (payload->>'topics')::BIGINT AS topics
    FROM entries
    WHERE payload->>'msg' = 'envoy census record' AND payload->>'kind' = 'registration'
        AND (payload->>'committed')::BOOLEAN AND (payload->>'status')::INTEGER = 200
)

SELECT session_id, arg_max(topics, written_at) AS topics
FROM accepted, window_bounds
WHERE written_at >= window_start AND written_at < window_end
GROUP BY session_id
ORDER BY session_id;
