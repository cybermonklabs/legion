SELECT concat(repository,'/',toString(run_id),'/',toString(attempt)) AS episode_key,
  concat(name, ': gap between recorded attempts') AS title,
  concat(toString(dateDiff('minute',previous_end,started)), ' minutes between the prior attempt’s completion and the next start on the same revision. The gap does not prove a hold.') AS reason,
  started AS occurred_at, concat('https://github.com/',repository,'/actions/runs/',toString(run_id),'/attempts/',toString(attempt)) AS evidence,
  concat('https://github.com/',repository,'/actions/runs/',toString(run_id),'/attempts/',toString(attempt-1)) AS other_evidence
FROM (
  SELECT repository,run_id,run_attempt AS attempt, any(name) AS name, min(run_started_at) AS started,
    lagInFrame(maxIf(updated_at,status='completed'),1) OVER (PARTITION BY repository,run_id,head_sha ORDER BY run_attempt) AS previous_end,
    lagInFrame(run_attempt,1) OVER (PARTITION BY repository,run_id,head_sha ORDER BY run_attempt) AS previous_attempt
  FROM events.ci_runs_public WHERE received_at >= {from:DateTime64(3)} AND received_at < {to:DateTime64(3)} AND run_attempt>0 AND head_sha!=''
  GROUP BY repository,run_id,run_attempt,head_sha
) WHERE started >= {from:DateTime64(3)} AND started < {to:DateTime64(3)}
  AND previous_attempt=attempt-1 AND previous_end IS NOT NULL AND dateDiff('minute',previous_end,started)>=60
ORDER BY dateDiff('minute',previous_end,started) DESC,repository,run_id LIMIT 5
