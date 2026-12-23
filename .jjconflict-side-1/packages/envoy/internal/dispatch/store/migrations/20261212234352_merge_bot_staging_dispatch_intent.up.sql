-- Persist the UUIDv7 identity of each staging push's workflow dispatch before sending it.
-- The claim retains the identity across a retry, so the dispatch's run name identifies only
-- its own run after an ambiguous response. Existing pushes have no intent until claimed.
alter table merge_bot_staging_pushes add column dispatch_intent uuid;
