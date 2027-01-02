ALTER TABLE events.github_deliveries_mv MODIFY QUERY
WITH
    JSONExtractString(body, 'payload') AS github,
    JSONExtractString(body, 'dedupe_key') = concat('github.', JSONExtractString(body, 'source_event_id')) AS is_delivery
SELECT
    if(is_delivery, JSONExtractString(body, 'dedupe_key'), concat('event.', JSONExtractString(body, 'event_id'))) AS fact_key,
    if(is_delivery, JSONExtractString(body, 'source_event_id'), '') AS delivery_id,
    JSONExtractString(body, 'event_id') AS event_id,
    lower(JSONExtractString(github, 'repo')) AS repository,
    JSONExtractString(github, 'kind') AS kind,
    JSONExtractString(github, 'action') AS action,
    toUInt64OrZero(trim(BOTH '"' FROM JSONExtractRaw(github, 'number'))) AS number,
    fromUnixTimestamp64Milli(JSONExtractInt(body, 'issued_at'), 'UTC') AS received_at,
    github AS payload,
    subject,
    '' AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.github.')
    AND JSONExtractString(body, 'source') = 'github'
    AND (is_delivery OR JSONExtractString(body, 'event_id') != '')
    AND NOT (endsWith(subject, '.body') AND length(splitByChar('.', subject)) = 5)
    AND subject != 'notifications.github.repository_cache';
