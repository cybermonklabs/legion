-- 20261222050053_outbox_lane.up.sql — each outbox row may store the lane its writer assigns to
-- its kind. Writers of this release fill lane when inserting a row. This release still
-- determines the lane from the row's kind when the column is null.
--
-- It carries no way back: an earlier release neither reads nor writes lane. Its inserts leave
-- the column null. A rollback leaves the nullable column in place.

alter table outbox add column lane text;
