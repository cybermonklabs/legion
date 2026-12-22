-- The absent population's registrations: each session that registered in the window.
--
-- Parameters: window_start and window_end, the window, which is the measured day of every other
-- number; entries, the copy (schemas.md).
-- Answers one row for each session with an accepted registration record (status 200, committed)
-- whose own timestamp lies in the window: those registrations, and the first and last of them.
-- This file reads the records alone. The measurement joins its rows by session id with its
-- repeated reads of the session registry, which keeps a session's record for 2 hours after its
-- last registration, so a session the registry holds while it does not register shows there.
-- A record counts once by its lifetime id and record sequence number, since a copy made again over
-- the same hours repeats entries.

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
        payload->>'session_id' AS session_id
    FROM entries
    WHERE payload->>'msg' = 'envoy census record' AND payload->>'kind' = 'registration'
        AND (payload->>'committed')::BOOLEAN AND (payload->>'status')::INTEGER = 200
)

SELECT
    session_id,
    count(*) AS registrations,
    min(written_at) AS first_registered,
    max(written_at) AS last_registered
FROM accepted, window_bounds
WHERE written_at >= window_start AND written_at < window_end
GROUP BY session_id
ORDER BY session_id;
