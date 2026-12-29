-- pgmigrate:non-transactional
-- Keep waits independent of the number of other comments on the issue.
create index concurrently if not exists events_workflow_person_ask_reply
    on events (issue_key, (payload->>'ask_id'), seq desc)
    where type = 'comment.created' and actor->>'kind' = 'user'
      and payload->>'ask_waiting_on' = 'agent' and created_at is not null;
