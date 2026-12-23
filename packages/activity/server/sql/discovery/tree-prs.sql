SELECT DISTINCT issue_key AS issueKey
FROM events.issue_pull_requests_public
WHERE project IN {projects:Array(String)} AND issue_key IN {keys:Array(String)} AND number > 0
LIMIT 2001
