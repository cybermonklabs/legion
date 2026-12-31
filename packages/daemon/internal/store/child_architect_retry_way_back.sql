-- Run before pinning an image that predates automatic child architect retries.
-- Stop the database's daemons and substitute the project for <PROJECT>.
-- The earlier release cannot decode retryFailedLaunch, childArchitectFailure, or claim
-- on these rows. Delete the automatic retries and their notices. Keep named architect
-- worker failure notices, strip claim, and clear first_publish so the earlier daemon
-- composes those notices again without claim.
-- On the earlier release, an operator can retry the child architect. After rolling
-- forward, boot queues retries again for eligible stored failed child claims.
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
