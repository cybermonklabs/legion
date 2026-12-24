-- The report and the Envoy message commit together, so a queued or resumed task can carry the
-- report even after the outbox delivered the message. Rolling back drops only the task text
-- supplements: the attestation reports and queued messages stay readable by the earlier release.
--
-- begin;
-- drop table if exists shared_return_reports;
-- delete from schema_version where version = 20261221102339;
-- commit;
create table shared_return_reports (
  issue text not null,
  generation bigint not null,
  task text not null,
  rework_head text not null check (rework_head <> ''),
  place bigint not null check (place > 0),
  report text not null,
  version integer not null,
  ordinal bigint generated always as identity,
  body text not null,
  primary key (issue, generation, task, rework_head, place, report, version),
  foreign key (issue, generation, task) references plan_tasks (issue, generation, task) on delete cascade
);
