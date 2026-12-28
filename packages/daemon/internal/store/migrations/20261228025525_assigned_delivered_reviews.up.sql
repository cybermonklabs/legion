-- Keep the generation, supervised entry and delivered inputs of an overdue review on its assignment.
-- Keep its report and GitHub receipt separately so replacing the assignment cannot overwrite the outcome.
--
-- Stop every daemon sharing the database before running the way back. The preceding daemon
-- refuses the unknown marker in an assigned-review start payload.
-- Remove those pending starts and their assignments. The preceding daemon ignores the report table.
-- Keep its rows so a roll forward can read any report whose delivery and joined inputs still stand.
--
-- begin;
-- delete from outbox where kind = 'supervise' and payload->>'deliveredReview' = 'true';
-- delete from review_assignments where delivered_review is not null;
-- alter table review_assignments drop column delivered_review;
-- delete from schema_version where version = 20261228025525;
-- commit;

alter table review_assignments add column delivered_review jsonb;

create table if not exists assigned_review_reports (
  entry bigint primary key check (entry > 0),
  issue text not null references issues (key) on delete cascade,
  generation bigint not null check (generation > 0),
  tree_generation bigint not null check (tree_generation > 0),
  repo text not null,
  number integer not null check (number > 0),
  head text not null,
  scope jsonb not null,
  session text not null,
  review_id bigint not null check (review_id > 0),
  handoff text not null,
  verdict text not null check (verdict in ('pass', 'fail'))
);

create index if not exists assigned_review_reports_issue_generation on assigned_review_reports (issue, generation);

drop trigger if exists assigned_review_reports_tree_fence on assigned_review_reports;
create trigger assigned_review_reports_tree_fence after insert or update or delete on assigned_review_reports
  for each row execute function legion_tree_fence('issue', 'issue');
drop trigger if exists assigned_review_reports_truncate_fence on assigned_review_reports;
create trigger assigned_review_reports_truncate_fence before truncate on assigned_review_reports
  for each statement execute function legion_tree_fence();
