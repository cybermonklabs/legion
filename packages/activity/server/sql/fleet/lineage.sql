SELECT
    session_id AS id,
    argMaxIf(parent_session, tuple(n_lines, host), notEmpty(parent_session)) AS candidateParent,
    if(uniqExactIf(parent_session, notEmpty(parent_session)) = 1, candidateParent, NULL) AS parentId,
    argMax(coalesce(nullIf(t.title, ''), nullIf(role, 'main'), ''), tuple(notEmpty(t.title), n_lines, host)) AS title,
    argMax(extract(coalesce(t.title, ''), '^Legion [^·]+ · ([A-Z][A-Z0-9]*-[0-9]+)$'), tuple(notEmpty(t.title), n_lines, host)) AS titleKey,
    argMax(upperUTF8(extract(coalesce(cwd, ''), '^/legion/workspaces/[^/]+/[^/]+/([a-z][a-z0-9]*-[0-9]+)(?:/|$)')), tuple(notEmpty(cwd), n_lines, host)) AS folderKey,
    toUnixTimestamp64Milli(maxIf(ended_at, ended_at <= fromUnixTimestamp64Milli({to:Int64}))) AS recordedAt,
    toString(argMaxIf(host, tuple(ended_at, batch, host), ended_at <= fromUnixTimestamp64Milli({to:Int64}))) AS recordedHost
FROM transcripts.sessions_latest AS t
WHERE started_at <= fromUnixTimestamp64Milli({to:Int64})
    AND (
        session_id IN {ids:Array(String)}
        OR (
            parent_session IN {parents:Array(String)}
            AND coalesce(ended_at, started_at) >= fromUnixTimestamp64Milli({from:Int64})
        )
    )
GROUP BY session_id
LIMIT {limit:UInt32}
