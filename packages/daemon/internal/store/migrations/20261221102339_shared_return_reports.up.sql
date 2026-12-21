-- The report and the Envoy message commit together, so a queued or resumed task can carry the
-- report even after the outbox delivered the message. Rolling back drops only the task text
-- supplements: the attestation reports and queued messages stay readable by the earlier release.
--
-- drop table shared_return_reports;
-- delete from schema_version where version = 20261221102339;
create table shared_return_reports (
  issue text not null,
  generation bigint not null,
  task text not null,
  pass bigint not null check (pass > 0),
  place bigint not null check (place > 0),
  report text not null,
  version integer not null,
  ordinal bigint generated always as identity,
  body text not null,
  primary key (issue, generation, task, pass, place, report, version),
  foreign key (issue, generation, task) references plan_tasks (issue, generation, task) on delete cascade
);
