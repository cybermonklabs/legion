-- An older daemon cannot decode the recheck marker. Removing that marker would turn the recheck into a normal start.
-- Replace <PROJECT> with the key of the project whose daemon rolls back.
delete from outbox
where kind = 'supervise' and payload->>'op' = 'start' and payload ? 'recheckFailedLaunch'
  and split_part(issue, '-', 1) = '<PROJECT>';
