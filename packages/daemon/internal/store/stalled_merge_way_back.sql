-- Substitute the project key as described in
-- docs/rollbacks/sections/rolling-back-the-release-that-lists-overdue-merges.md.
update outbox set payload = payload - 'stalledMerges'
  where kind = 'controller_notice' and payload->>'kind' = 'tick'
    and issue = '<PROJECT>' and payload ? 'stalledMerges';
