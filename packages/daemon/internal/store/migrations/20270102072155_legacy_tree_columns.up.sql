-- The refill row and refilled_at tell the daemon whether a project needs a refill.
-- The memory assignment holds the carry mark that the daemon uses.
--
-- It carries no way back: supported releases use those fields and neither dropped column.
do $retire$
begin
  if exists (
    select from issues i where i.memory_carried and not exists (
      select from experiment_assignments a
      where a.issue_key = i.key and a.experiment = 'memory' and a.unit = 'tree' and a.carried
    )
  ) then
    raise check_violation using message = 'Cannot retire a memory carry mark without its assignment';
  end if;
end $retire$;
alter table dispatch_issue_refills drop column marked_at;
alter table issues drop column memory_carried;
