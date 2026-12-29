-- The rollback an operator runs by hand after 20261222175308's and 20261222175307's: it drops the
-- function their triggers run. While either trigger stands, Postgres refuses the drop because the
-- trigger depends on the function, and the refusal rolls back the whole script, which runs as one
-- transaction, so it cannot run out of order. task_progress_owed and its rows stay: no earlier
-- build reads them, and a build that carries these migrations counts every row left there at its
-- next boot. It also takes the migration's version off schema_migrations, so the next boot of any
-- build that carries the migration creates the function again through the migration runner, before
-- the triggers that run it.
begin;
drop function if exists task_progress_owe();
delete from schema_migrations where version = 20261222175306;
commit;
