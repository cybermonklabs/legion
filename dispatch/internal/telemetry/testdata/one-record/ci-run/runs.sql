SELECT repository, run_id, run_attempt, action, status, conclusion, pull_requests, run_started_at, updated_at, delivery_id
FROM events.ci_runs FINAL
WHERE repository = 'acme/gadgets'
ORDER BY run_id, run_attempt
