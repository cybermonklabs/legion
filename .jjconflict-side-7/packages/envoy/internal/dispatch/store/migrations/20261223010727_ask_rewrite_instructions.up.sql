-- The instructions a person gave a Rewrite's run, null for none. A nullable column with no
-- default rewrites no row, and the build before inserts into the table without naming it, so that
-- build rolls beside this one. A run that build starts in place of one of this build's leaves the
-- column as it was, until this build's next run of the ask sets it.
alter table ask_rewrites
  add column instructions text;
