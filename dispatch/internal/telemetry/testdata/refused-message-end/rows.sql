SELECT session_id, stream_id, stream_seq, outcome, arrayStringConcat(classes, ','), project_key
FROM events.envoy_delivery_ends FINAL
ORDER BY session_id, stream_id, stream_seq
