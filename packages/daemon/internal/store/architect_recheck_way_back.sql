-- An older daemon cannot decode the marked starts or the new model configuration notice.
-- Removing only the marker from a recheck would turn it into an ordinary start.
-- Replace <PROJECT> with the key of the project whose daemon rolls back.
delete from outbox
where split_part(issue, '-', 1) = '<PROJECT>'
  and (
    (kind = 'supervise' and payload->>'op' = 'start' and payload ? 'recheckFailedLaunch')
    or (kind = 'notice' and payload->>'kind' = 'core-obligation-config')
  );
