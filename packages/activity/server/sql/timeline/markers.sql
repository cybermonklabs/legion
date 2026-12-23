WITH
    parseDateTime64BestEffort({from:String}, 3, 'UTC') AS lower,
    parseDateTime64BestEffort({to:String}, 3, 'UTC') AS upper,
    prs AS (
        SELECT DISTINCT issue_key, toString(repo) AS repository, number
        FROM events.issue_pull_requests_public
        WHERE project IN {projects:Array(String)} AND issue_key IN {keys:Array(String)}
    ),
    pr_heads AS (
        SELECT DISTINCT prs.issue_key AS issue_key, prs.repository AS repository, prs.number AS number,
            JSONExtractString(g.payload, 'head_sha') AS sha
        FROM events.github_deliveries_public AS g
        INNER JOIN prs ON (g.repository, g.number) = (prs.repository, prs.number)
        WHERE g.received_at >= lower - INTERVAL 7 DAY AND g.received_at < upper
          AND g.kind = 'pr' AND sha != ''
    ),
    markers AS (
        SELECT
            concat(issue_key, '-', toString(event_id)) AS id, issue_key AS issueKey,
            issued_at AS ts, 'dispatch' AS source,
            if(type = 'comment.created' AND JSONExtractBool(payload, 'answers'), 'ask.answered', toString(type)) AS kind,
            coalesce(nullIf(JSONExtractString(payload, 'body'), ''), nullIf(JSONExtractString(payload, 'question'), ''), JSONExtractString(payload, 'status')) AS detail,
            if(kind = 'ask.answered' AND type = 'comment.created', JSONExtractString(payload, 'ask_id'), JSONExtractString(payload, 'id')) AS ref,
            '' AS repository, toUInt64(0) AS number
        FROM events.dispatch_events_public
        WHERE project IN {projects:Array(String)} AND issue_key IN {keys:Array(String)}
          AND issued_at >= lower AND issued_at < upper
          AND (type IN ('issue.created', 'issue.closed', 'issue.claimed', 'issue.released', 'issue.unclaimed', 'comment.created', 'ask.opened', 'ask.answered', 'ask.resolved')
            OR (type = 'issue.updated' AND has(JSONExtract(payload, 'changed', 'Array(String)'), 'status')))
        UNION ALL
        SELECT
            concat(issue_key, '-', vid), issue_key, assumeNotNull(started_at), 'legion',
            stage, result, session, '', toUInt64(0)
        FROM events.stage_visits_public
        WHERE project IN {projects:Array(String)} AND issue_key IN {keys:Array(String)}
          AND started_at >= lower AND started_at < upper
        UNION ALL
        SELECT
            concat(prs.issue_key, '-', g.fact_key), prs.issue_key, g.received_at, 'github',
            multiIf(g.kind = 'pr' AND g.action = 'closed' AND JSONExtractBool(g.payload, 'merged'), 'merged',
                g.kind = 'review', concat('review ', JSONExtractString(g.payload, 'state')),
                g.kind = 'checks', 'checks', toString(g.action)),
            if(g.kind = 'checks', concat(toString(JSONExtractUInt(g.payload, 'passed')), ' passed · ',
                toString(JSONExtractUInt(g.payload, 'failed')), ' failed · ',
                toString(JSONExtractUInt(g.payload, 'running')), ' running'),
                coalesce(nullIf(JSONExtractString(g.payload, 'title'), ''), JSONExtractString(g.payload, 'state'))),
            toString(JSONExtractUInt(g.payload, 'review_id')), prs.repository, prs.number
        FROM events.github_deliveries_public AS g
        INNER JOIN prs ON (g.repository, g.number) = (prs.repository, prs.number)
        WHERE g.received_at >= lower AND g.received_at < upper
          AND (g.kind IN ('review', 'checks') OR (g.kind = 'pr' AND g.action IN ('opened', 'reopened', 'closed')))
        UNION ALL
        SELECT
            concat(prs.issue_key, '-', toString(run_id), '-', toString(run_attempt), '-', toString(c.action)),
            prs.issue_key, coalesce(c.updated_at, c.received_at), 'github', 'check',
            concat(c.name, ' · ', if(c.conclusion = '', toString(c.status), toString(c.conclusion))),
            toString(c.run_id), prs.repository, prs.number
        FROM (SELECT *, arrayJoin(pull_requests) AS prNumber FROM events.ci_runs_public
            WHERE received_at >= lower AND received_at < upper) AS c
        INNER JOIN prs ON (c.repository, c.prNumber) = (prs.repository, prs.number)
        WHERE coalesce(c.updated_at, c.received_at) >= lower AND coalesce(c.updated_at, c.received_at) < upper
        UNION ALL
        SELECT
            concat(h.issue_key, '-', toString(c.run_id), '-', toString(c.run_attempt), '-', toString(c.action)),
            h.issue_key, coalesce(c.updated_at, c.received_at), 'github', 'check',
            concat(c.name, ' · ', if(c.conclusion = '', toString(c.status), toString(c.conclusion))),
            toString(c.run_id), h.repository, h.number
        FROM events.ci_runs_public AS c
        INNER JOIN pr_heads AS h ON (c.repository, c.head_sha) = (h.repository, h.sha)
        WHERE c.received_at >= lower AND c.received_at < upper
            AND coalesce(c.updated_at, c.received_at) >= lower AND coalesce(c.updated_at, c.received_at) < upper
    )
SELECT DISTINCT id, issueKey, toFloat64(toUnixTimestamp64Milli(ts)) AS at, source, kind,
    substringUTF8(detail, 1, 600) AS detail, ref, repository, number
FROM markers ORDER BY at, id
LIMIT 20001
