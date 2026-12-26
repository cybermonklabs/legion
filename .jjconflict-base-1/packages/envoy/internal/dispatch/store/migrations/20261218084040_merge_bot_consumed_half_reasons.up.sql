-- The reason a split's half was consumed, keyed by the half's one-based ordinal, where its
-- consumption names one. Land lands only a staging it started itself, so before it starts a
-- staging, mergebotstore.Store.SettleStageEraHalves consumes each unconsumed half of a split that
-- land did not start, with the reason stage_era: that half was cut at another mode's group size,
-- and its members go back to the group as ordinary candidates. A half that a child's start or a
-- retirement consumed has no entry.
-- Rollout: a column with a constant default, which rewrites no row and keeps every insert and
-- update of the release before this one valid; that release never reads it.
alter table merge_bot_stagings add column consumed_half_reasons jsonb not null default '{}'::jsonb;
