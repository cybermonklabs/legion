-- pgmigrate:non-transactional
create index concurrently if not exists check_state_sets_pull_scope_owed
  on check_state_sets (issue_key)
  where pull_checks->>'event_seq' is distinct from event_seq::text;
