SELECT DISTINCT issue_key AS issueKey, ask_id AS askId
FROM events.person_waits_public
WHERE project IN {projects:Array(String)} AND issue_key IN {keys:Array(String)} AND open = 1
  AND ask_id IN {askIds:Array(String)}
LIMIT 2001
