-- 20261218183712_close_entry_generation.up.sql — the entry of each waiting issue, stamped once in its generation.
--
-- This release counts a read of an issue's checks only where the read is of the issue's generation
-- and began after the issue's newest entry, stamped in that generation (record.CloseFacts'
-- freshAnswer; CL-18/20). The stored wait keeps the entry (issues.close_wait's `entered`) and, from
-- this release, the generation it was stamped in (`enteredGeneration`, record.StoredWait). This
-- release stamps both at each entry it makes: the merge's entry into verifying, the start and the
-- end of a next change, and a lingering tree's entry again. An issue that already waited when it
-- was deployed holds none of its generation, so this migration stamps it once: each issue in
-- verifying, or on a next change (next_change is its generation, record.OnNextChange), whose stored
-- wait is missing, names no entry or the zero one, or names an entry of another generation (an
-- entry an earlier release stored names none) takes the upgrade's moment as its entry, in its
-- generation. Every other key of its stored wait stays. An issue whose entry is of its generation
-- keeps it, and an issue that waits for nothing is not touched. A read made before the upgrade then
-- counts for no such issue, and the next read does. The daemon has no code of its own for this: the
-- close core's loader contract (Cores/Close/Rules.lean, Loaded) is what the migrated rows meet, and
-- its Migrated is what this file writes.
--
-- The release before reads and writes `entered` as it did and names no `enteredGeneration`: it
-- keeps the stamped moment as the entry, and a stored wait it writes again drops the generation.
--
-- There is no down file. This directory keeps none, so the way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every daemon of the
-- database stopped and before the release before starts, through
-- PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1, in its place among the
-- ways back of the rollback ("The ways back a rollback runs" in docs/kubernetes.md). It takes
-- `enteredGeneration` out of every stored wait, which the release before never names, and deletes
-- this migration's version row, which no other way back reads or writes. The entries this
-- migration stamped stay as the release before's entries. The roll-forward runs this file again,
-- which stamps each waiting issue once more, so a read made before it counts for none of them. Each
-- statement runs again with no error.
--
-- begin;
-- update issues set close_wait = close_wait - 'enteredGeneration' where close_wait ? 'enteredGeneration';
-- delete from schema_version where version = 20261218183712;
-- commit;
update issues
set close_wait = coalesce(close_wait, '{}'::jsonb) || jsonb_build_object('entered', to_jsonb(now()), 'enteredGeneration', generation)
where (phase = 'verifying' or (next_change is not null and next_change = generation))
  and (close_wait is null
    or coalesce(close_wait->>'entered', '') in ('', '0001-01-01T00:00:00Z')
    or coalesce(close_wait->>'enteredGeneration', '0') <> generation::text);
