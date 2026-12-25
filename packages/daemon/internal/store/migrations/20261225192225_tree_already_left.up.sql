-- 20261225192225_tree_already_left.up.sql — the leave that already stopped a tree (record.Issue.TreeAlreadyLeft).
--
-- A tree leaves the workflow once: that leave stops its members, ends their claims and queues the
-- tree's close. A later leave of the same root, a person's backlog or icebox of a closed root among
-- them, must not stop it a second time. The root's phase cannot tell the two apart, because the root
-- arrives at phase done and leaves in one fact. tree_already_left is written beside that phase by the
-- stop alone (workflow.stopTree), and every write that moves the root off phase done, or makes it a
-- member of another tree, clears it (record.putIssueSQL), so no re-admission has to remember it.
-- Every root at phase done when this migration runs has left, and reads so.
--
-- The release before neither reads nor writes the column, so it runs over it untouched. A rollback
-- past this migration runs its way back first, the last paragraph of this header
-- (migrations.WayBack), with every daemon of the database stopped: it drops the column and deletes
-- this migration's version row, so a roll forward runs this file again. The release before reads a
-- root at phase done as a tree that has left, which is what the dropped column held. Each statement
-- runs again with no error.
--
-- begin;
-- alter table issues drop column if exists tree_already_left;
-- delete from schema_version where version = 20261225192225;
-- commit;
alter table issues add column tree_already_left boolean not null default false;

update issues set tree_already_left = true where key = tree and phase = 'done';
