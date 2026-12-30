-- Find failed_alone exclusions by repository, pull request and head without scanning departure
-- history. mergebotstore.Store.ExcludedHeads reads this predicate in its failed_alone branch:
-- a group of one member, or of one stack's unit, that failed on readable evidence that is not
-- complete leaves whole (mergebot.LeftFailedAlone), and later groups leave each departed head out
-- until it changes, as they leave out a head that left for its own failure.
-- Rollout: an index on the bot-only departure table, with no stored reason or column changed. The
-- release before this one writes no failed_alone row, and only stage, drain and land write the
-- table, which production keeps off or in print mode until the owner's cutover, so the plain build
-- waits on no writer.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_staging_left_failed_alone on merge_bot_staging_left (repo,number,head)
where reason='failed_alone';
