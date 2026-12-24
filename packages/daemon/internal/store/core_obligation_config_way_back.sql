-- An older daemon cannot decode the core-obligation-config notice.
-- Replace <PROJECT> with the key of the project whose daemon rolls back.
delete from outbox
where split_part(issue, '-', 1) = '<PROJECT>'
  and kind = 'notice' and payload->>'kind' = 'core-obligation-config';
