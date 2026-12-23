WITH fromUnixTimestamp64Milli({to:Int64}) AS cutoff,
imports AS (
    SELECT host, argMax(batch, tuple(loaded_at, batch)) AS lastBatch, max(loaded_at) AS loaded
    FROM transcripts.loads
    WHERE host IN {hosts:Array(String)} AND loaded_at BETWEEN cutoff - INTERVAL 7 DAY AND cutoff
    GROUP BY host
), frontiers AS (
    SELECT host, max(ts) AS newest
    FROM transcripts.messages INNER JOIN imports USING (host)
    WHERE host IN {hosts:Array(String)} AND ts BETWEEN cutoff - INTERVAL 7 DAY AND cutoff
      AND batch <= lastBatch AND kind != 'file'
    GROUP BY host
), files AS (
    SELECT host, session_id AS id, path, batch
    FROM transcripts.sessions_latest
    WHERE session_id IN {ids:Array(String)} AND host IN {hosts:Array(String)} AND started_at <= cutoff
)
SELECT toString(f.host) AS host, toUnixTimestamp64Milli(assumeNotNull(f.newest)) AS at,
    toUnixTimestamp64Milli(i.loaded) AS loadedAt, s.id AS id, s.path AS path,
    s.batch = i.lastBatch AS covered
FROM frontiers AS f INNER JOIN imports AS i ON f.host = i.host
LEFT JOIN files AS s ON f.host = s.host
LIMIT {limit:UInt32}
