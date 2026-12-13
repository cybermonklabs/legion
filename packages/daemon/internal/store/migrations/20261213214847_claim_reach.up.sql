-- Reach observations must survive daemon restarts without being overwritten by stale machine
-- snapshots. The committed relaunch allowance belongs to the claim's transaction instead.
-- Existing claims have no observations and have spent no reach-relaunch allowance.
--
-- This migration carries no way back: the previous release names neither additive column,
-- and its claim writes leave both untouched.
alter table claims add column reach jsonb not null default '{}'::jsonb;
alter table claims add column relaunched_at timestamptz;
