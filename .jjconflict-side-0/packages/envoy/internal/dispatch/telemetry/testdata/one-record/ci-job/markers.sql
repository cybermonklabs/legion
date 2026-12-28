SELECT repository, delivery_id, event, object_id, action, body_bytes, reason
FROM events.ci_markers FINAL
WHERE repository = 'acme/gadgets'
