**The deletions of this task's tables for `second-wave`** are commit `4ed1b5ece7` on the branch `scratch/INFRA-10507-w2-edit-queue`: one commit on top of `d6c56eef3a`, #20221's head, which holds #11493. It holds the edit queue and the last trace of `project_role_holder_marks`. implementer-2 (`ask-forms`) drops `merge_bot_tree_checks` and `github_read_claims` in its own pull request, as the architect agreed. The three migrations have provisional numbers, `20270103090000` to `090002`. Give the first one a number above every migration on `main` that writes `artifacts_row_security_propagate()`; today that is `20270101183001`.

| File | What it does | Form of the lock |
|---|---|---|
| `090000_key_fill_leaves_edit_queue` | ends the queue's step in `key_fills`, and writes `artifacts_row_security_propagate()` again without the queue | none of a standing table |
| `090001_drop_doc_conditional_edit_queue` | drops the table and its function `doc_conditional_edit_queue_row_security_stamp()` | waits 500 ms for `artifacts` alone, then takes the queue with `nowait` |
| `090002_key_fill_forgets_role_holder_marks` | deletes the row of `project_role_holder_marks` from `key_fills` | none |

**The release that stopped the use of the queue:** v71.1.0. Today's floor, v102.0.0, covers it.

**One departure from the plan: the row of the queue in `key_fills` stays.** The plan and INFRA-10019's condition delete it with the table. A server of the release before still lists the table, and at each start it adds a missing row again without a `done_at` (`NameKeyFillSteps`). The fill would then never count as done. So the row stays with both times, as the row of `project_role_holder_marks` does in #20221, and the release after this one can delete it. The row of `project_role_holder_marks` can go now, because the release before holds #20221 and no longer walks that table.

**Stored functions that name a table:** `artifacts_row_security_propagate()` and `doc_conditional_edit_queue_row_security_stamp()` name the queue, and no other does.

**Lists:**
- The queue: `row_security_classes.go`, `row_security_content.go`, `row_security_one_plan.go`, `sqlfunctions_generated.go`, `table_statements.txt`, `internal/sqlclass/class.go`, `testdata/classof_sent.tsv.zst`, and four tests.
- Older migrations still name the queue. The new `withEditQueue` (`row_security_edit_queue.go`) puts the queue back for the registries that render them, in the same way as `beforeAgreements`. #11493's `20270102002800_comment_act_tables` is one of them. Who adds a file that a registry renders, with a number below `090000`, puts `withEditQueue` around that registry.

**For who writes `artifacts_row_security_propagate()` again in `second-wave`:** put your change of the function into `090000`, or write it after that file. `RowSecurityEditQueueKeysEndSQL` renders it from the newest registry, so a table that leaves the registry leaves this file too.

**Part (7), the eight old queues, is no part of this commit.** I have a first commit of it, `6c2a557a1f`, on #21499's head `dff8d3c7a5`. Nothing of it has compiled or run. Since #11493, `message_comments_make(uuid[])` on `main` copies rows in each of the eight and names the key `(kind, id)` of `refs_forms_owed`. So that function is written again first, then `rule` enters the key, and then the queues go. I carry the commit once #21499 holds #11493, and push it to `scratch/INFRA-10507-w2-old-queues`.

**For the drop of `embedding_window_states`** (`scratch/INFRA-10507-w2-process`): two functions of the same file, `message_comment_delete` and `comment_message_delete`, delete rows of that table. They have to be written again as well.

**Tests:** the store suite is 36 targets, and 34 pass.
- At `4ed1b5ece7`, 13 targets ran: the 12 that had failed at the commit before, and `store_table_classes_test`. 11 pass (run `20270102T072646Z-4ed1b5ece7cb-6871`). Parts 6 and 7 of `store_test` fail on time alone: one test of `main` in each took 62 and 64 s against the limit of 60 s. No assertion fails.
- The other 23 pass at `d70022d15f`, the commit before (run `20270102T065220Z-d70022d15fb4-c1c3`). `4ed1b5ece7` differs from it in two places: the renderer of `20270102002800_comment_act_tables`, and one test that installed a function which names the queue.
- Not run: the API's tests, the two-build tests and a released server beside these three migrations. They come once the change stands on a release that holds #20221.

**Before the merge:** INFRA-10019's architect gets the file `090001`. Its condition is in [its comment](dispatch://INFRA-10507/comment/ae604004-7d10-4232-90cd-b354391423d6): live on every server by 8 January 08:00Z, or after the production key fill has ended.
