SELECT message_id, tupleElement(w, 'resource') AS resource, tupleElement(w, 'limit'), tupleElement(w, 'remaining'), tupleElement(w, 'used'), tupleElement(w, 'reset')
FROM events.github_rate FINAL
ARRAY JOIN windows AS w
ORDER BY message_id, resource
