SELECT deployment, project, run, outbox_key, event_index, kind, issue_key, role, session,
    JSONExtractString(event, 'delivery'), JSONExtractString(event, 'send'),
    JSONExtractString(event, 'outcome'), JSONExtractString(event, 'start'), at
FROM events.legion_worker_events FINAL
WHERE project = 'LEGION' AND outbox_key = 'legion-outbox:77:1797665400123456'
ORDER BY event_index
