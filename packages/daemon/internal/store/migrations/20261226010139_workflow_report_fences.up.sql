-- Way back:
-- begin;
-- drop trigger if exists workflow_report_launches_tree_fence on workflow_report_launches;
-- drop trigger if exists workflow_report_launches_truncate_fence on workflow_report_launches;
-- drop trigger if exists workflow_report_return_notices_tree_fence on workflow_report_return_notices;
-- drop trigger if exists workflow_report_return_notices_truncate_fence on workflow_report_return_notices;
-- delete from schema_version where version = 20261226010139;
-- commit;

create trigger workflow_report_launches_tree_fence
  after insert or update or delete on workflow_report_launches
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger workflow_report_launches_truncate_fence
  before truncate on workflow_report_launches
  for each statement execute function legion_tree_fence();

create trigger workflow_report_return_notices_tree_fence
  after insert or update or delete on workflow_report_return_notices
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger workflow_report_return_notices_truncate_fence
  before truncate on workflow_report_return_notices
  for each statement execute function legion_tree_fence();
