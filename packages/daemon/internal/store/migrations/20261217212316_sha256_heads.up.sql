-- A head a reported defect or a review assignment names is a whole commit id of either object
-- format GitHub names a repository's objects in: 40 hex digits for SHA-1, 64 for SHA-256
-- (reviewround.IsHead, the routes report_defect and assign_review). The two checks took 40 alone.
--
-- Way back: the preceding daemon writes 40-digit heads alone. The checks it held are put back not
-- valid, so a row this release wrote at a 64-digit head stays, and every row written after is held
-- to them. With the daemon stopped:
--
-- begin;
-- alter table defects drop constraint defects_check, add constraint defects_check check (kind <> 'defect' or head ~ '^[0-9a-f]{40}$') not valid;
-- alter table review_assignments drop constraint review_assignments_head_check, add constraint review_assignments_head_check check (head ~ '^[0-9a-f]{40}$') not valid;
-- delete from schema_version where version = 20261217212316;
-- commit;
alter table defects drop constraint defects_check,
  add constraint defects_check check (kind <> 'defect' or head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$');
alter table review_assignments drop constraint review_assignments_head_check,
  add constraint review_assignments_head_check check (head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$');
