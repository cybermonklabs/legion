-- Delete the queued Carry forward-merge reads of <PROJECT>, which the release before refuses to decode.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-asks-a-carry-read.md.
-- forward_merge_carry_way_back_test.go runs this artifact over a store.
delete from outbox
  where kind = 'forward_merge_read'
    and coalesce((payload->>'carry')::boolean, false)
    and split_part(issue, '-', 1) = '<PROJECT>';
