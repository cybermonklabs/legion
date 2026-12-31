-- Run with the database's daemons stopped after substituting the project for <PROJECT>.
-- The earlier release cannot decode these rows or keep its promise of a retry.
begin;

delete from outbox
  where split_part(issue, '-', 1) = '<PROJECT>'
    and ((kind = 'supervise' and payload ? 'retryFailedLaunch')
      or (kind = 'notice' and payload ? 'childArchitectFailure'));

update outbox set payload = payload - 'claim', first_publish = null
  where split_part(issue, '-', 1) = '<PROJECT>'
    and kind = 'notice' and payload->>'kind' = 'worker-died'
    and payload->>'role' = 'architect' and payload ? 'claim';

commit;
