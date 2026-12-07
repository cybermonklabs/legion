-- 20261207091011_check_a.up.sql — the check's migration a: a table of its own, check_a, which no release reads.
--
-- A release before this one reads no such table, so a daemon of it runs on beside it. Its way back drops the table and
-- this migration's version row.
--
-- begin;
-- drop table if exists check_a;
-- delete from schema_version where version = 20261207091011;
-- commit;
create table check_a (id bigint primary key);
