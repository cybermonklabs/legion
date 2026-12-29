SELECT fact_key, delivery_id, repository, kind, action, JSONExtractString(payload, 'run_id')
FROM events.github_deliveries FINAL
WHERE repository = 'acme/widgets'
