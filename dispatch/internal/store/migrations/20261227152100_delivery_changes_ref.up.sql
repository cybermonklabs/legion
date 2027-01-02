-- pgmigrate:non-transactional
-- A run or a pull request whose keys change must find its logged changes, which name it in ref as text. The keys of an
-- issue and of a project never change, so the index leaves their changes out, which are most of the log.
create index concurrently if not exists delivery_changes_ref
    on public.delivery_changes (ref) where kind in ('pull_request', 'run', 'run_job');
