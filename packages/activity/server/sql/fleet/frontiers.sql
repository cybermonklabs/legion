WITH fromUnixTimestamp64Milli({to:Int64}) AS cutoff,
imports AS (
    SELECT host, argMax(batch, tuple(loaded_at, batch)) AS lastBatch, maxOrNull(loaded_at) AS loaded
    FROM transcripts.loads
    WHERE host IN {hosts:Array(String)} AND loaded_at <= cutoff
    GROUP BY host
), frontiers AS (
    SELECT host, max(ts) AS newest
    FROM transcripts.messages LEFT JOIN imports USING (host)
    WHERE host IN {hosts:Array(String)} AND ts BETWEEN cutoff - INTERVAL 7 DAY AND cutoff
      AND (loaded IS NULL OR batch <= lastBatch) AND kind != 'file'
    GROUP BY host
), files AS (
    SELECT host, session_id AS id, path, batch
    FROM transcripts.sessions_latest
    WHERE session_id IN {ids:Array(String)} AND host IN {hosts:Array(String)} AND started_at <= cutoff
)
SELECT toString(coalesce(nullIf(f.host, ''), i.host)) AS placementHost,
    toUnixTimestamp64Milli(coalesce(f.newest, i.loaded)) AS at,
    if(f.newest IS NULL, 'load', 'records') AS source,
    toUnixTimestamp64Milli(i.loaded) AS loadedAt, s.id AS id, s.path AS path,
    i.loaded IS NOT NULL AND f.newest IS NOT NULL AND s.batch = i.lastBatch AS covered
FROM frontiers AS f FULL OUTER JOIN imports AS i ON f.host = i.host
LEFT JOIN files AS s ON coalesce(nullIf(f.host, ''), i.host) = s.host
LIMIT {limit:UInt32}
