-- A failed delivery with no proven ownership is not an unowned event.
-- A null class keeps the existing meaning for old writers and all other intake failures.
alter table intake_failures add column failure_class text
  check (failure_class in ('owner_unread'));
