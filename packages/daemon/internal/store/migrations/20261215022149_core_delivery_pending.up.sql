-- Delivery Need/NoNeed/Work effects remain unspent here until the sessions
-- consumer is integrated. They are distinct from the delivery model's next
-- alarm, which a runner sweep must deliver as a Tick after a restart.
--
-- Way back, with every daemon sharing this database stopped, first export
-- any pending effects that the previous release cannot consume:
--
-- begin;
-- drop table if exists core_delivery_alarms;
-- drop table if exists core_delivery_pending;
-- delete from schema_version where version = 20261215022149;
-- commit;
create table core_delivery_pending (
  core text not null,
  project text not null,
  effect bigint not null check (effect > 0),
  kind text not null check (kind in ('need', 'no_need', 'work')),
  payload jsonb not null,
  primary key (core, project, effect),
  foreign key (core, project) references core_obligation_tables (core, project)
);

create table core_delivery_alarms (
  core text not null,
  project text not null,
  effect bigint not null check (effect > 0),
  due bigint not null check (due > 0),
  primary key (core, project),
  foreign key (core, project) references core_obligation_tables (core, project)
);
create index core_delivery_alarms_due on core_delivery_alarms (core, due);
