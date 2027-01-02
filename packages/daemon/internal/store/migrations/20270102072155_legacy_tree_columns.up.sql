-- The refill row and refilled_at tell the daemon whether a project needs a refill.
-- The memory assignment holds the carry mark that the daemon uses.
--
-- It carries no way back: supported releases use those fields and neither dropped column.
alter table dispatch_issue_refills drop column marked_at;
alter table issues drop column memory_carried;
