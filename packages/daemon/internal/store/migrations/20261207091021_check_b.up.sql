-- 20261207091021_check_b.up.sql — the check's migration b: a table of its own, check_b, which no release reads.
--
-- A release before this one reads no such table, so a daemon of it runs on beside it. Its way back drops the table and
-- this migration's version row.
--
-- begin;
-- drop table if exists check_b;
-- delete from schema_version where version = 20261207091021;
-- commit;
create table check_b (id bigint primary key);
