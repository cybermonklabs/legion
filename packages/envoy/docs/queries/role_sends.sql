-- Role sends by caller.
--
-- Parameters: window_start and window_end, the window; entries, the copy (schemas.md).
-- Answers one row for each path, role, caller class and caller of the `envoy.role_send` lines: the
-- sends whose first line's own timestamp lies in the window.
--
-- The listener writes one line where each send enters, so one of its lines is one send, by its
-- lifetime id and line number, which a copy that repeats the line repeats too. Dispatch's outbox
-- writes the line of a role route on each pass that settles it, and where a batch first holds it,
-- so its sends are its pairs of event id and role route, each counted once whatever passes wrote
-- it, at its first line.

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

sends AS (
    SELECT
        CASE payload->>'path'
            WHEN 'outbox' THEN ['outbox', payload->>'event_id', payload->>'role_route']
            ELSE ['line', payload->>'lifetime_id', payload->>'line']
        END AS send,
        any_value(payload->>'path') AS path,
        any_value(payload->>'role') AS role,
        any_value(payload->>'caller_class') AS caller_class,
        any_value(payload->>'caller') AS caller,
        min(written_at) AS sent_at
    FROM entries
    WHERE payload->>'event' = 'envoy.role_send'
    GROUP BY send
)

SELECT path, role, caller_class, caller, count(*) AS sends
FROM sends, window_bounds
WHERE sent_at >= window_start AND sent_at < window_end
GROUP BY path, role, caller_class, caller
ORDER BY path, role, caller_class, caller;
