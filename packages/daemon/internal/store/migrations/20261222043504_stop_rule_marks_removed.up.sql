-- 20261222043504_stop_rule_marks_removed.up.sql — the operator's stop rule and its two marks go.
--
-- 20261109191929_outbox_write_mark gave every outbox write and every claim's retirement a number
-- from one sequence, so that the repair of a start that can no longer act could tell a start the
-- workflow wrote after an operator's stop from one that stood in the outbox when the stop was
-- recorded. A claim is no longer retired, and an operator's stop no longer holds: a person stops
-- work by moving the issue to backlog or removing its legion label, and the desired state decides
-- what runs. That rule is gone, nothing reads either mark, and the two columns and their sequence go
-- with it.
--
-- Run the way back with every daemon sharing the database stopped, in its place among the ways back
-- the store's recorded application order determines ("The ways back a rollback runs" in
-- docs/kubernetes.md). It puts the sequence and both columns back: the outbox's rows take fresh
-- numbers, and every claim reads as one that has never retired, which is the release before's own
-- safe direction (its 20261109191929_outbox_write_mark says why).
--
-- begin;
-- create sequence outbox_write_mark_seq;
-- alter table outbox add column write_mark bigint not null default nextval('outbox_write_mark_seq');
-- alter table claims add column retired_at_write_mark bigint not null default 0;
-- delete from schema_version where version = 20261222043504;
-- commit;
alter table claims drop column retired_at_write_mark;
alter table outbox drop column write_mark;
drop sequence outbox_write_mark_seq;
