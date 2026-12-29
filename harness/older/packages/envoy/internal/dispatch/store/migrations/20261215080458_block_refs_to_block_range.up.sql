-- pgmigrate:non-transactional
-- 20261215080458_block_refs_to_block_range.up.sql
--
-- The index of the links of block_refs into blocks by a range of their node ids, in byte order, for
-- the references read's in statement: the sibling of refs_to_block_range (20261215080457), whose
-- comment says why the statement reads the links into the blocks of each of the issue's own
-- documents and items by a range of their node ids, written `collate "C"`, and why the index is
-- partial on the block kinds of to_kind. block_refs_to_source (20261120222732), `block_refs
-- (to_kind, to_id, ((artifact_id)::text))`, is block_refs' index of targets, in the database's
-- collation, so no index of block_refs served the range; it stays, since an equality in the
-- database's collation cannot read a `"C"` index. The key is its first two columns, with to_id in
-- `"C"`, and the predicate the block kinds of to_kind, as refs_to_block_range's are.
--
-- It is built `concurrently`, outside the runner's transaction, because block_refs is written by
-- every index of a document's version (store/README.md, "An index on a large table can be built
-- concurrently"), as refs_to_block_range is. A failed build leaves an INVALID index of this name on
-- block_refs, which the runner drops with DROP INDEX CONCURRENTLY and builds again on its next
-- attempt or boot.
create index concurrently if not exists block_refs_to_block_range on block_refs (to_kind, to_id collate "C")
    where to_kind in ('block', 'comment_block', 'message_block', 'ask_block');
