-- Ending mode is written atomically with the verdict; an unknown historical mode
-- must not authorize new land-mode head checks.
alter table merge_bot_stagings add column ended_mode text;
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_land_heads_pending on merge_bot_stagings (repo, ended_at, id)
where ended_at is not null and ended_mode = 'land' and verdict in ('passed', 'lands') and tree_heads_recorded_at is null;
