-- Roles held, each minute.
--
-- Parameters: window_start and window_end, the window; entries, the copy (schemas.md).
-- Answers one row for each minute of the window that holds a listener's mark line: the
-- `roles_held` of the latest such mark in the minute, and the replica that wrote it.
--
-- A listener's mark carries the roles its copy of the role claim bucket holds, which leaves a
-- deleted claim out, where the bucket's key count holds its delete marker. Every listener copies
-- the one bucket, so a minute takes one listener's mark, never a sum across listeners. The number
-- counts claims, which can be a few more than the distinct holders. Marks of other programs carry
-- no roles.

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

marks AS (
    SELECT
        written_at,
        payload->>'replica' AS replica,
        payload->>'lifetime_id' AS lifetime_id,
        (payload->>'line')::UBIGINT AS line,
        (payload->>'roles_held')::BIGINT AS roles_held
    FROM entries
    WHERE payload->>'event' = 'envoy.mark' AND payload->>'program' = 'listener'
),

latest AS (
    SELECT date_trunc('minute', written_at) AS minute, roles_held, replica
    FROM marks, window_bounds
    WHERE written_at >= window_start AND written_at < window_end
    QUALIFY row_number() OVER (
        PARTITION BY date_trunc('minute', written_at)
        ORDER BY written_at DESC, lifetime_id, line
    ) = 1
)

SELECT minute, roles_held, replica FROM latest ORDER BY minute;
