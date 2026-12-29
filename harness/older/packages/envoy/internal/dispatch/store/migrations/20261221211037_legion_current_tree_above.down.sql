-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the scope walk of a Legion facts pass then reads a project's `tree` rows by its range
-- of the primary key.
drop index concurrently if exists legion_current_tree_above;
