-- Role sends by caller.
--
-- Parameters: window_start and window_end, the window; entries, the copy.
-- Answers one row for each path, role, caller class and caller of the `envoy.role_send` lines: the
-- sends whose first line's own timestamp lies in the window.
--
-- The listener writes a line where a send enters. Each of its lines counts once by its lifetime id
-- and line number, which a copy that repeats the line repeats too. What a row counts depends on its
-- path:
--   publish: requests to publish to a role, whatever their answer. A client that repeats a request
--   adds a line, and no key joins the two.
--   send: sends marked with a role that their target does not hold. A marked send to the role's
--   holder is an ordinary send and has no line.
--   core_lane: messages on the role lane of core NATS. The listeners share one queue group there.
--   Where NATS refuses that group, a listener uses its machine's own, and one send can then have a
--   line for each machine.
--   outbox: role routes of Dispatch's events, not messages sent. Dispatch's outbox writes the line
--   of a role route on each pass that settles it, so each pair of event id and role route counts
--   once, whatever passes wrote it, at its first line.
-- For the caller classes `shared_token`, `core_unverified` and `other`, nothing proves the caller:
-- it is the source session that the message names.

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
