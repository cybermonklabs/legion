-- Registrations accepted.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row: the listener's registration records (`envoy census record` of kind
-- `registration`) whose own timestamps lie in the window and whose answer was committed with
-- status 200.
-- Refusals by cause are the listener's refusal counter's, since many refusals, the rate limit's
-- among them, come before the route's handler and have no record.
-- A record counts once by its lifetime id and record sequence number, since a copy made again over
-- the same hours repeats entries.
-- The refusal counter, envoy_registrations_refused_total by `cause`, is scraped every 60 seconds,
-- so refusals after a process's last scrape are never read.
-- A session registers again about every 103 seconds, so this counts renewals too.
-- session_starts_ends.sql counts new sessions.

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
    SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'record_seq')::UBIGINT) written_at
    FROM entries
    WHERE payload->>'msg' = 'envoy census record' AND payload->>'kind' = 'registration'
        AND (payload->>'committed')::BOOLEAN AND (payload->>'status')::INTEGER = 200
)

SELECT count(*) AS accepted
FROM accepted, window_bounds
WHERE written_at >= window_start AND written_at < window_end;
