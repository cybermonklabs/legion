-- These effects only belonged to the mid-step child stop. Finishing them at upgrade
-- does not retire a worker's pending delivery or send a stop that no longer applies.
-- The daemon resumes saved starts through its normal return path. The saved start is
-- the source for the task and step identity, not either of these effects.
--
-- This migration carries no way back: the earlier daemon can run without these effects.
delete from outbox
where kind = 'phase_ended'
   or (kind = 'supervise' and payload->>'op' = 'retire_task');
