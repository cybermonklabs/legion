-- It carries no way back: supported releases use neither dropped column.
alter table dispatch_issue_refills drop column marked_at;
alter table issues drop column memory_carried;
