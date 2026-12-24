-- 20261224071302_board_wakes_removed.up.sql — the daemon queues no board wake to the controller.
--
-- What this takes out: every queued outbox row of kind controller_notice whose payload kind is
-- tick, triage, todo, slot-free, project-paused or project-resumed, the held todo wakes included.
-- This release queues none of them, and its outbox would still send a row an earlier release
-- queued, so such a row would wake the controller once more. Every other row stays.
--
-- There is no down file: migrations here are forward-only. The way back is the one transaction that
-- closes this header (migrations.WayBack), run with every daemon of the database stopped and before
-- the release before starts. It deletes this migration's version row, so the roll-forward's Migrate
-- runs this file again and deletes the board wakes the release before queued in the meantime. A
-- deleted row cannot come back: after the rollback the controller is not told of a board change
-- made before it, and the release before queues the next wake of each kind as it did. The outbox
-- holds the rows of every project that shares the database, so every daemon of one database moves
-- back, and forward, together. It runs twice with no error.
--
-- begin;
-- delete from schema_version where version = 20261224071302;
-- commit;
delete from outbox
where kind = 'controller_notice'
    and payload->>'kind' in ('tick', 'triage', 'todo', 'slot-free', 'project-paused', 'project-resumed');
