-- The log line of the failed build that a member's own failure departure names: the first line
-- of the failing action's stderr, as the staging run's failed-target file gave it
-- (mergebot.CauseTarget.Log), which R8's comment on the member's issue prints. '' where the
-- departure has none: a failed test, or any other reason.
-- Rollout: one constant-default column on the bot-only departure table, so no row is rewritten
-- and nothing is locked past the catalog change. The release before this one names its columns
-- in every insert and leaves this one at its default, and it reads no departure by position, so
-- it rolls beside this one (internal/dispatch/store/README.md, "Rolling releases").
alter table merge_bot_staging_left add column log text not null default '';
