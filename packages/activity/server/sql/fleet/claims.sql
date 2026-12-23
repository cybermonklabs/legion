WITH coalesce(nullIf(JSONExtractString(payload, 'claim', 'actor', 'act', 'session'), ''),
    nullIf(JSONExtractString(payload, 'claim', 'actor', 'id'), ''), actor_id) AS claimSession
SELECT DISTINCT claimSession AS sessionId, issue_key AS issueKey
FROM events.dispatch_events_public
WHERE type = 'issue.claimed' AND actor_kind = 'session'
    AND issued_at <= fromUnixTimestamp64Milli({to:Int64}) AND claimSession IN {ids:Array(String)}
    AND match(issue_key, '^[A-Z][A-Z0-9]*-[0-9]+$')
LIMIT {limit:UInt32}
