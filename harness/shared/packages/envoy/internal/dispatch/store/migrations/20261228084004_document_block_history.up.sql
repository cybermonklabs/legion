-- 20261228084004_document_block_history.up.sql — the one relation a reader asks for a block's text at
-- a past version.
--
-- Why it exists. document_block_texts holds each text of each block whole, and its growth is bounded
-- by a later release, which stores an old text as a range of its version's Markdown. That release
-- redefines this view in the migration that changes the rows, so a server of this release, which
-- asks the view, reads each text right before and after it, in a rolling deploy and after a
-- rollback. That holds only while no reader names the table (packages/envoy/internal/textcheck,
-- TestABlocksTextIsReadThroughItsView).
--
-- present is whether the block stood in the version. A reader that asks only that takes it and
-- leaves text alone, since a later definition computes text. text_sha256 is the text's digest in the
-- form document_blocks.text_sha256 has, and opening its first 300 characters: a reader that compares
-- texts, or reads how one opens, takes these for the same reason.
--
-- security_invoker: a read through the view needs the caller's own right to the table, and a row
-- policy on the table judges the caller. Without it both would be judged as the view's owner.
--
-- dispatch_reader, the operators' read role, reads a column only once a migration grants it, so this
-- one grants the view's columns where the database holds the role.
--
-- What it locks. create view takes ACCESS SHARE on document_block_texts, which a write of a block
-- text does not wait for. A server of the release before never names the view, so a rollback leaves
-- it in place.
create view public.document_block_history (artifact_id, block_id, version, present, text, text_sha256, opening)
  with (security_invoker = on) as
  select artifact_id, block_id, version, text is not null, text,
         encode(sha256(convert_to(text, 'UTF8')), 'hex'), left(text, 300)
  from public.document_block_texts;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (artifact_id, block_id, version, present, text, text_sha256, opening)
      on public.document_block_history to dispatch_reader;
  end if;
end
$$;
