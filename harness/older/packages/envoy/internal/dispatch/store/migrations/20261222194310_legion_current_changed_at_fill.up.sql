-- 20261222194310_legion_current_changed_at_fill.up.sql
--
-- Fills legion_current.changed_at (20261222194300_legion_current_changed_at) for the rows it
-- already held when that migration committed, which hold none: each with its observed_at, the
-- best moment Dispatch knows its value began at. The history rows written before that migration
-- carry no moment of their own (legion_observations.changed_at is new and null on them), so a
-- row's observed_at is what the history could give: the intake writes a row of a field only where
-- its value moved (legion's recordObservations and recordEvents), so the newest row, the one
-- legion_current holds, is the field's newest change or its first sight. Where the daemon's clock
-- stood ahead of Dispatch's, that moment is the ordering moment the intake stamped the row at, as
-- every reader took it before; a row written from 20261222194300's commit on holds the moment the
-- intake saw the change at, and the fill leaves it: it fills only the rows whose changed_at is null.
--
-- One statement over legion_current, whose rows it reads in one pass and updates where changed_at
-- is null; it reads no history.
--
-- Locks: ROW EXCLUSIVE on legion_current, and a row lock on each row it fills until its commit; no
-- ACCESS EXCLUSIVE, which 20261222194300 took and released in a transaction of its own. A read of
-- legion_current waits for nothing: ROW EXCLUSIVE conflicts with no read's lock, and a read sees the
-- rows as they stood before the fill until it commits. The fill takes the observations' lock first
-- (legion.ObservationsLockKey, the transaction advisory lock (6901, 0) every insert of this build
-- into legion_observations takes before it writes), so an intake write of this build waits for that
-- lock until the fill commits, and never for a row the fill holds while the fill waits for one it
-- holds: the two take turns rather than lock each other's rows in two orders. A write of the build
-- before this one takes no such lock; it waits only where its trigger's upsert meets a row the fill
-- has filled, until the fill commits.
select pg_advisory_xact_lock(6901, 0);

update legion_current
   set changed_at = observed_at
 where changed_at is null;
