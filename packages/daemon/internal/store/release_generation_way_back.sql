-- Delete the queued release restarts of <PROJECT> that carry a release generation, which an earlier daemon's decoder rejects.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- release_generation_way_back_test.go runs this artifact over a store.
delete from outbox
  where kind = 'supervise' and payload->>'op' = 'start' and payload ? 'releaseGeneration'
    and split_part(issue, '-', 1) = '<PROJECT>';
