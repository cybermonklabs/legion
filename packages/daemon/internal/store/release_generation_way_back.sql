-- Drop generation-bound release starts of <PROJECT> with its daemon stopped.
-- The earlier daemon reconstructs the release starts it supports from the retained claims.
delete from outbox
  where kind = 'supervise' and payload->>'op' = 'start' and payload ? 'releaseGeneration'
    and split_part(issue, '-', 1) = '<PROJECT>';
