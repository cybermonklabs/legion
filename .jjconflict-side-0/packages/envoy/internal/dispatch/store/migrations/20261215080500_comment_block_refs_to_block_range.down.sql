-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the references read's in statement (refs' linksInQuery) then reads the links of
-- comment_block_refs into the blocks of each of the issue's own documents and items through
-- comment_block_refs_to, by to_kind alone, with the range left as a filter.
drop index concurrently if exists comment_block_refs_to_block_range;
