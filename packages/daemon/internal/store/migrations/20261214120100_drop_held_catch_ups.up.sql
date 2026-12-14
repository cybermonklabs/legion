-- 20261214120100_drop_held_catch_ups.up.sql — no catch-up waits on the wake pacing.
--
-- A daemon of an earlier release wrote the catch-up a start made in place of a launch held, at
-- next_at 2100-01-01, until its wake pacing let the row out. This release writes every catch-up due
-- at once and has no pacing that lets such a row out, so a held row is deleted rather than made due.
-- The fresh catch-up rests on the cutover: each project moves to this release booted paused
-- (`start_paused`), and the resume of that pause starts each architect again, whose ready writes a
-- fresh catch-up naming the decisions the deleted row had claimed. Every queued notice loses the
-- keys of the pacing's account of a catch-up's wait (paced_at, paced_from, paced_turns, paced_due,
-- paced_passed_by, paced_left_ahead and paced_late),
-- which this release's notice does not carry and its strict decode refuses.
--
-- The way back takes nothing back: a release before this one reads a catch-up without those keys
-- as one no pacing held, and a deleted held row is one its architect's next ready writes again.
-- Run it with every daemon sharing the database stopped.
--
-- begin;
-- delete from schema_version where version = 20261214120100;
-- commit;
delete from outbox where kind = 'notice' and payload->>'kind' = 'catch-up' and next_at = '2100-01-01T00:00:00Z';
update outbox
	set payload = payload - 'paced_at' - 'paced_from' - 'paced_turns' - 'paced_due' - 'paced_passed_by' - 'paced_left_ahead' - 'paced_late'
	where kind = 'notice' and payload ?| array['paced_at', 'paced_from', 'paced_turns', 'paced_due', 'paced_passed_by', 'paced_left_ahead', 'paced_late'];
