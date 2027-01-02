# Part (7) of second-wave: what is written, and what is left

Owner: implementer-7, since 2 January, 06:46Z. Branch to push: scratch/INFRA-10507-w2-old-queues, on top of #21499's branch after its merge with #11493.

`p7/funcs.py <commit>` prints the newest definition of each function that names a queue. `p7/write.py main.sql rq.sql` writes `p7/sql/*.up.sql` from two such outputs (`main` with #11493, and #21499). After implementer-8's push, one output of the merged head serves as both. All numbers are provisional.

`p7/edit.py` takes the files of `p7/o/` (#21499 at dff8d3c7a5), makes every code change, and writes `p7/w/`. It stops where a text it replaces is not there exactly once. `p7/edits.tsv` names each file. Commit `6c2a557a1f` (`p7c0`) holds all of it on dff8d3c7a5. Nothing of it has run or compiled.

To carry it: `git merge-tree --write-tree --name-only --merge-base=dff8d3c7a5a4 <new head of #21499> 6c2a557a1f`, then write `p7/sql/` again from the merged head.

Left:
- After the carry: a place that #11493 added and that names an old queue (git grep with the nine names; `message_comments_make` is one).
- The lock form: 20270103100002 takes ACCESS EXCLUSIVE on refs_forms_owed, so it gets an empty file in testdata/lock_form_migrations.d/ (after #22573).
- testdata/classof_sent.tsv.zst: take out the records that name a dropped queue, at the final carry: `p7/corpus.sh <commit>` writes p7/n/x.sent.zst (63 of 5,399 records at 951dcc6166).
- `vX.Y.Z` in the nine drops is the release with #21499.
- Runs: store_test in whole, store_generated_sql_test, store_table_classes_test, refs, docs, asks, dispatch-seed, the scripts' tests, squawk_migrations, the two-build tests of references. Control for the new key: TestASaveOwesATextThatALaterRuleOwesToo without 20270103100002.
- embedding_window_states belongs to scratch/INFRA-10507-w2-process: message_comment_delete and comment_message_delete name it too.

## The second-wave commit 4ed1b5ece7 must change at its carry (found by proof 2, 2 January 10:40Z)
- Take out 20270103090002_key_fill_forgets_role_holder_marks.up.sql: an older release's fill adds the row again or tries the table, and stops with 42P01 (runs 20270102T102114Z-21eb29d560d5-af81, 20270102T102354Z-21eb29d560d5-7325).
- Put back in backfills.md the words on the step of project_role_holder_marks (the query still has to leave it out).
- Take the sentence on the row out of the fragment and the commit message. The row goes in final-drops, once no release from the floor on walks the table.

## #20221's merge of main, once group g0102-5 has landed
- Solution: jg/solve.py on the five files, then the three commits after 80faaa3009 (README rule, changelog, corpus): head of scratch/INFRA-10507-floor-drops-on-g0102-5.
- At that push, change line 14 of the body (out/body_20221.md, "Key fills"): the row has both times, or the fill is paused, read right before the merge and right before the deploy. Update the Checks line.

## Tests that name the old queues (2 January, 11:21Z), folded into p7/c7
- Changed, so that they work with and without the old queues: storetest/base_message_index.go and message_shapes.go (`standingQueues`), apitest/release_one_capture.go (`AuditedRows` loses eight rows), store/moved_posts_copy_test.go (asks refs_forms_owed alone). p7/tests.py and p7/tests2.py made them.
- Not changed, and right: refs_forms_owed_rule_migrations_test.go and migration_locks_test.go run at older schemas, queue_trigger_owners_test.go looks with to_regclass.
- Release one's two-build tests (cmd/dispatch/twobuild_release_one_*_test.go) run RELEASE_ONE_BASE_COMMIT=42f3fd73 on today's schema, and that build writes and drains the old queues. Part (7) deletes NOTHING of them: INFRA-10495 wrote the deletion (`8b42653046f`, branch INFRA-10495/old-two-build-tests), and INFRA-10253 lands it in its pull request 3. Part (7) lands after that. Told the architect at 11:37Z.

## Four tables leave the key fill in second-wave, and final-drops deletes them (architect, 11:27Z, plan v72, dispatch://INFRA-10507/comment/e69906e0-3875-44ee-b376-369c794eeb93)
- comment_fallback_copies, doc_conditional_edit_queue, embedding_window_states, event_write_ids: one migration, `20270103090000_unused_tables_leave_the_key_fill`, written by the group's RowSecurityLeavingSQL. It replaces row_security_edit_queue.go and `withEditQueue`.
- jg/lv/edit.py makes the edits, jg/lv/render.sh <base> renders the file on the cluster and writes the commit to jg/lv/l1. Branch: scratch/INFRA-10507-w2-leave-key-fill.
- Render it again at each new base: the group's own leaving migrations write the same functions.
- The old drop of the edit queue stays at 4ed1b5ece7 on scratch/INFRA-10507-w2-edit-queue for final-drops. Name that branch in the note on the plan task.
- Tests that expect keys to be passed on to one of the four: see what fails in store_test. The other two branches have edits for the same tests (refs/impl7/process, refs/impl7/writes).
