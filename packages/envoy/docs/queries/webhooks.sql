-- Webhook deliveries by route, event and hook, with their body sizes and check observations.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each program, route, event, action, hook, result and observation of the
-- `envoy.webhook` lines whose own timestamps lie in the window: the deliveries and the sum of their
-- body bytes. A reading takes the rows of the program that serves the public route, never the
-- listener's and the intake receiver's added together, so the program is a column.
-- A line counts once by its lifetime id and line number, since a copy made again over the same
-- hours repeats entries.
-- A request whose signature fails has no line, so `refused` holds signed deliveries alone.
-- Count repeated check runs by `observation`. A delivery with `redelivery` there can have the
-- result `stored`, where another message of that delivery was stored.
-- `dropped` counts the `Dispatch verification` runs of an App the listener does not list, which
-- its CI record dropped; they are no repeats.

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

webhook_lines AS (
    SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'line')::UBIGINT)
        written_at,
        payload->>'program' AS program,
        payload->>'route' AS route,
        payload->>'webhook_event' AS webhook_event,
        payload->>'action' AS action,
        payload->>'hook' AS hook,
        payload->>'result' AS result,
        payload->>'observation' AS observation,
        (payload->>'body_bytes')::BIGINT AS body_bytes
    FROM entries
    WHERE payload->>'event' = 'envoy.webhook'
)

SELECT
    program,
    route,
    webhook_event,
    action,
    hook,
    result,
    observation,
    count(*) AS deliveries,
    sum(body_bytes)::BIGINT AS body_bytes
FROM webhook_lines, window_bounds
WHERE written_at >= window_start AND written_at < window_end
GROUP BY program, route, webhook_event, action, hook, result, observation
ORDER BY program, route, webhook_event, action, hook, result, observation;
