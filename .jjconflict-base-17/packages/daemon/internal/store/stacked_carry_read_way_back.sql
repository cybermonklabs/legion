-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-reads-whether-a-stacked-change-reached-the-default-branch.md.
begin;

delete from outbox where kind = 'stacked_carry_read' and project = '<PROJECT>';

commit;
