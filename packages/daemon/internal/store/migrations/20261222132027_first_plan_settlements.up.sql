-- Plan rows can exist before selection, so they cannot establish that a first plan was settled.
-- No backfill is needed: an in-flight generation may settle again at promotion.
-- To roll back, stop every daemon using the database; removing the marker leaves the plans in place.
--
-- begin;
-- drop table if exists first_plan_settlements;
-- delete from schema_version where version = 20261222132027;
-- commit;

create table if not exists first_plan_settlements (
  issue text not null,
  generation bigint not null,
  primary key (issue, generation)
);
