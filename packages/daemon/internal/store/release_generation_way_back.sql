delete from outbox
  where kind = 'supervise' and payload->>'op' = 'start' and payload ? 'releaseGeneration'
    and split_part(issue, '-', 1) = '<PROJECT>';
