-- Delete the queued close requests of <PROJECT> that only look whether they had closed their issue.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- close_look_way_back_test.go runs this artifact over a store.
delete from outbox
  where kind = 'dispatch_status' and payload->>'kind' = 'close' and payload->>'observedStatus' = 'done'
    and split_part(issue, '-', 1) = '<PROJECT>';
