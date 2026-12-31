-- 20261231005425_intake_failures_reconciled.up.sql — a replay that reconciles a project issue's
-- give-up from current facts (dispatch://INFRA-9179).
--
-- Under native custody the issue worker takes a project issue from Dispatch's current facts, and
-- the daemon recovers a missed notification the same way, not by replaying it (R53). The
-- operator's or the controller's replay of such an issue's given-up event therefore applies no
-- fact: it wakes the issue's reconcile and closes the give-up as 'reconciled' (intake's
-- GiveUps.replayOne, record's IntakeReconciled). intake_failures_closed_how admits the fifth way a
-- give-up closes.
--
-- Run the way back with every daemon sharing the database stopped. The give-ups closed as
-- reconciled are deleted, as a release before this one closes no give-up so, and the check admits
-- the four ways it admitted before.
--
-- begin;
-- delete from intake_failures where closed_how = 'reconciled';
-- alter table intake_failures drop constraint intake_failures_closed_how;
-- alter table intake_failures add constraint intake_failures_closed_how check (
--   (closed_at is null and closed_how is null)
--   or (closed_at is not null and closed_how is not null
--     and closed_how in ('applied', 'already applied', 'no fact', 'discarded')));
-- delete from schema_version where version = 20261231005425;
-- commit;
alter table intake_failures drop constraint intake_failures_closed_how;
alter table intake_failures add constraint intake_failures_closed_how check (
  (closed_at is null and closed_how is null)
  or (closed_at is not null and closed_how is not null
    and closed_how in ('applied', 'already applied', 'no fact', 'reconciled', 'discarded')));
