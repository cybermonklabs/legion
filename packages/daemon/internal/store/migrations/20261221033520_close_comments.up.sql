-- 20261221033520_close_comments.up.sql — the comment a close of task pull requests writes on each
-- pull request it closes (record's CloseComment).
--
-- close_comments holds one row for each comment, keyed by the operation: a SHA-256 of the
-- repository, the pull request, the method, the path and the digest of the comment's body
-- (record.CloseCommentKey). body_digest is that digest, which a rename of the repository makes the
-- key again from. marker is the id of the hidden marker the comment ends with, the key's first 16
-- digits when the row was made, which a rename keeps, so a read after the rename finds a comment
-- sent before it. The row is written before the comment is sent, so a close row that runs
-- again after an answer that was lost finds it: attempted_at is the latest send whose outcome is not
-- known, posted_at the moment the comment was found written, with GitHub's comment_id where its
-- answer named one. A send GitHub refused clears attempted_at. A run reads the pull request's
-- comments for the marker before it sends again.
--
-- No row is converted from what came before: a comment a release before wrote has no row.
--
-- There is no down file. The way back is the transaction that ends this header, its last
-- paragraph (migrations.WayBack). The release before reads no row of this table and writes the
-- comment of every close it runs, so a close this release left unresolved writes its comment once
-- more there. The way back drops the table and deletes this migration's schema_version row, so the
-- roll forward applies this file again. Run it with every project's daemon on that database
-- stopped. Each statement runs again with no error.
--
-- begin;
-- drop table if exists close_comments;
-- delete from schema_version where version = 20261221033520;
-- commit;
create table close_comments (
  key text primary key check (key ~ '^[0-9a-f]{64}$'),
  issue text not null references issues (key) on delete cascade,
  repo text not null check (btrim(repo) <> ''),
  number integer not null check (number > 0),
  body_digest text not null check (body_digest ~ '^[0-9a-f]{64}$'),
  marker text not null check (marker ~ '^[0-9a-f]{16}$'),
  attempted_at timestamptz,
  posted_at timestamptz,
  comment_id bigint check (comment_id > 0));
create index close_comments_issue on close_comments (issue);
