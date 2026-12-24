-- Full registrations a second over the 72 hours before one past day (cmd/fanout-pastday).
--
-- Parameters: window_start, the day's start; window_end, unread; lines, what
-- `fanout-pastday prepare` wrote, which holds every subscribe line from 72 hours before the day.
-- Answers one row: the subscribe lines in [window_start - 72 hours, window_start), and that over
-- the 259,200 seconds.
--
-- Cannot see:
-- an unchanged heartbeat's registration, whose line is at DEBUG, so the count is the full
-- registrations alone, a lower bound of R_reg: before the change that moved the heartbeat's line
-- to DEBUG was deployed, every heartbeat wrote one, so a span that holds that deploy counts both.

SET TimeZone = 'UTC';

WITH
window_bounds AS (
    SELECT coalesce(getvariable('window_start')::TIMESTAMPTZ, error('window_start is not set')) AS window_start
),

lines AS (
    SELECT timestamp AS ts
    FROM read_json(getvariable('lines'), format = 'newline_delimited', columns = {timestamp: 'TIMESTAMPTZ', session_id: 'VARCHAR', kind: 'VARCHAR'})
    WHERE kind = 'subscribe'
)

SELECT
    'registrations' AS part,
    window_start - INTERVAL 72 HOUR AS since,
    window_start AS until,
    full_lines,
    full_lines / (72 * 3600.0) AS per_second
FROM window_bounds, (
    SELECT count(*) AS full_lines
    FROM lines, window_bounds
    WHERE ts >= window_start - INTERVAL 72 HOUR AND ts < window_start
);
