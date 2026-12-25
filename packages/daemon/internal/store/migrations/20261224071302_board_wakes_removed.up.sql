-- 20261224071302_board_wakes_removed.up.sql — the daemon queues no board wake to the controller.
--
-- The outbox would still publish earlier releases' queued board wakes, including held todo,
-- and their controller copies of worker-death notices. Keep every other row, including
-- worker-death notices addressed to the architect.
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
    and payload->>'kind' in (
        'tick', 'triage', 'todo', 'slot-free', 'project-paused', 'project-resumed', 'tree-stalled', 'worker-died'
    );
