-- Each outbox row may store the lane its writer assigns to its kind.
-- Writers of this release fill lane when inserting a row.
--
-- The release before names its columns in every outbox read and write, so it
-- neither reads nor writes lane and its inserts leave lane null. This release
-- continues to determine a null lane from the row's kind. The migration carries no way back:
-- a rollback leaves the unused nullable column standing.

alter table outbox add column lane text;
