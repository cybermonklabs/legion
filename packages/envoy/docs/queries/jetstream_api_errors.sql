-- JetStream API errors by error code, with the caller of each error.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each program, API family, error code and caller of the
-- `envoy.jetstream_api_error` lines whose own timestamps lie in the window: their number.
-- The totals of calls and errors are each server's /jsz `api.total` and `api.errors`, which also
-- hold the answers nats.go handles inside itself and no line names, so they are no sum of these
-- rows.
-- A line counts once by its lifetime id and line number, since a copy made again over the same
-- hours repeats entries.
-- No row holds a direct get that found no message, a refused key-value write, or an answer to a
-- program other than the listener, Dispatch, the intake receiver, the role service and the daemon.
-- A row is not always a failure: the expiry walk reads the stream by number, and each number with
-- no message is answered 10037.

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

error_lines AS (
    SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'line')::UBIGINT)
        written_at,
        payload->>'program' AS program,
        payload->>'family' AS family,
        (payload->>'code')::BIGINT AS code,
        payload->>'caller' AS caller
    FROM entries
    WHERE payload->>'event' = 'envoy.jetstream_api_error'
)

SELECT program, family, code, caller, count(*) AS errors
FROM error_lines, window_bounds
WHERE written_at >= window_start AND written_at < window_end
GROUP BY program, family, code, caller
ORDER BY program, family, code, caller;
