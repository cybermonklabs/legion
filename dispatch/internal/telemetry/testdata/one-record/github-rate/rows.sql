SELECT message_id, scope_kind, scope_id, app_id, installation_id, account, deployment, project, program, process, process_started_at, seq,
    read_at, previous_read_at, leaving, source, malformed
FROM events.github_rate FINAL
ORDER BY message_id
