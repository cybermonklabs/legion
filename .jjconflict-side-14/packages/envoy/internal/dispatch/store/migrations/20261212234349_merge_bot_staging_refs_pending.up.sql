-- pgmigrate:non-transactional
-- Bound mergebotstore.Store.StagingRefsToDelete by repository and retention
-- deadline without sorting completed staging history.
-- Rollout: build concurrently before the reader depends on its bounded scan.
create index concurrently if not exists merge_bot_stagings_refs_pending
on merge_bot_stagings(repo,ended_at,id)
where ended_at is not null and refs_deleted_at is null;
