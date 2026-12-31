-- Live sessions, in each 5-minute window.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each 5-minute window from window_start to window_end: the distinct sessions
-- of the accepted registration records (status 200, committed) whose own timestamps lie in it, 0
-- where none. Each session registers again about every 103 seconds, so a live session shows in
-- each such window.
-- A registration that the listener refuses is not counted, also where it renews the session's entry
-- because a list could not be read (the causes private_projects_unknown and repositories_unknown),
-- so a window of such an outage can show fewer sessions than run. The rise of
-- envoy_registrations_refused_total by `cause` shows the outage.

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
    SELECT written_at, payload->>'session_id' AS session_id
    FROM entries
    WHERE payload->>'msg' = 'envoy census record' AND payload->>'kind' = 'registration'
        AND (payload->>'committed')::BOOLEAN AND (payload->>'status')::INTEGER = 200
),

buckets AS (
    SELECT bucket_start
    FROM window_bounds, generate_series(window_start, window_end - INTERVAL 1 MICROSECOND, INTERVAL 5 MINUTE) AS g(bucket_start)
),

live AS (
    SELECT time_bucket(INTERVAL 5 MINUTE, written_at, window_start) AS bucket_start, count(DISTINCT session_id) AS live_sessions
    FROM accepted, window_bounds
    WHERE written_at >= window_start AND written_at < window_end
    GROUP BY time_bucket(INTERVAL 5 MINUTE, written_at, window_start)
)

SELECT bucket_start, coalesce(live_sessions, 0) AS live_sessions
FROM buckets
FULL JOIN live USING (bucket_start)
ORDER BY bucket_start;
