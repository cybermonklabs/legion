SELECT repository, toString(run_id) AS runId, toString(job_id) AS jobId, run_attempt AS attempt,
  argMax(name, received_at) AS label,
  min(created_at) AS queuedAt, min(started_at) AS startedAt,
  dateDiff('second', queuedAt, startedAt) AS gapSeconds
FROM events.ci_jobs_public
WHERE received_at >= parseDateTime64BestEffort({from:String}, 3, 'UTC')
  AND received_at < parseDateTime64BestEffort({to:String}, 3, 'UTC')
  AND repository IN {repos:Array(String)} AND toString(run_id) IN {runIds:Array(String)}
  AND job_id > 0
GROUP BY repository, run_id, job_id, run_attempt
HAVING gapSeconds >= 25 * 60
  AND startedAt >= parseDateTime64BestEffort({from:String}, 3, 'UTC')
  AND startedAt < parseDateTime64BestEffort({to:String}, 3, 'UTC')
ORDER BY gapSeconds DESC, repository, jobId LIMIT 2001
