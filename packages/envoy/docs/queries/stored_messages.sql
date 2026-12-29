-- Stored messages a second, and their size, by subject family.
--
-- Parameters: window_start and window_end, the window; stream, the stream read (schemas.md).
-- Answers one row for each subject family: the messages the stream stored in the window, by each
-- message's stored time, and the sum of their data bytes. Messages a second are messages over the
-- window's seconds, 86,400 for a day.
-- A sequence the read holds twice counts once, since a read made again over the same sequences
-- repeats their rows.

SET TimeZone = 'UTC';

WITH
window_bounds AS (
    SELECT
        coalesce(getvariable('window_start')::TIMESTAMPTZ, error('window_start is not set')) AS window_start,
        coalesce(getvariable('window_end')::TIMESTAMPTZ, error('window_end is not set')) AS window_end
),

stored AS (
    SELECT DISTINCT ON (s.seq) s.seq, s.family, s.data_bytes
    FROM read_json(
        getvariable('stream'),
        format = 'newline_delimited',
        columns = {seq: 'UBIGINT', time: 'TIMESTAMPTZ', family: 'VARCHAR', data_bytes: 'UBIGINT'}
    ) AS s, window_bounds
    WHERE s.time >= window_start AND s.time < window_end
)

SELECT family, count(*) AS messages, sum(data_bytes)::BIGINT AS data_bytes
FROM stored
GROUP BY family
ORDER BY family;
