WITH
    parseDateTime64BestEffort({from:String}, 3, 'UTC') AS lower,
    parseDateTime64BestEffort({to:String}, 3, 'UTC') AS upper,
    claims AS (
        SELECT DISTINCT
            issue_key AS claimIssue,
            coalesce(nullIf(JSONExtractString(payload, 'claim', 'actor', 'act', 'session'), ''),
                nullIf(JSONExtractString(payload, 'claim', 'actor', 'id'), ''), actor_id) AS claimSession
        FROM events.dispatch_events_public
        WHERE project IN {projects:Array(String)} AND issue_key IN {keys:Array(String)}
          AND type = 'issue.claimed' AND actor_kind = 'session' AND issued_at < upper
    ),
    sessions AS (
        SELECT
            session_id AS id,
            toString(host) AS host,
            coalesce(nullIf(title, ''), nullIf(role, ''), 'Agent session') AS label,
            parent_session AS parentId,
            started_at,
            ended_at,
            coalesce(nullIf(extract(coalesce(title, ''), '^Legion ([^·]+) · [A-Z][A-Z0-9]*-[0-9]+$'), ''),
                nullIf(t.role, '')) AS role,
            extract(coalesce(title, ''), '^Legion [^·]+ · ([A-Z][A-Z0-9]*-[0-9]+)$') AS titleKey,
            upperUTF8(extract(coalesce(cwd, ''), '^/legion/workspaces/[^/]+/[^/]+/([a-z][a-z0-9]*-[0-9]+)(?:/|$)')) AS folderKey
        FROM transcripts.sessions_latest AS t
        WHERE started_at < upper AND coalesce(ended_at, started_at) >= lower
    ),
    ties AS (
        SELECT id, host, label, parentId, started_at, ended_at, role,
            if(titleKey != '', titleKey, folderKey) AS issueKey,
            'direct' AS level,
            if(titleKey != '', 'Legion session title', 'Legion working folder') AS source
        FROM sessions WHERE issueKey IN {keys:Array(String)}
        UNION ALL
        SELECT id, host, label, parentId, started_at, ended_at, role, claimIssue AS issueKey,
            'claim' AS level, 'Dispatch claim' AS source
        FROM sessions INNER JOIN claims ON sessions.id = claims.claimSession
        WHERE claimIssue != if(titleKey != '', titleKey, folderKey)
    )
SELECT id, host, label, parentId, issueKey, level, source, started_at, ended_at, role
FROM ties
