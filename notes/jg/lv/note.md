**The four tables leave the key fill in `second-wave`; `final-drops` deletes them.**

One migration, `20270103090000_unused_tables_leave_the_key_fill`, ends the key fill of `comment_fallback_copies`, `doc_conditional_edit_queue`, `embedding_window_states` and `event_write_ids`. It is on `scratch/INFRA-10507-w2-leave-key-fill` (`f80c8e4e7f`), rendered on the join of #20221 with the train's group (`ed1379684a`).

- **It replaces** the drop of the edit queue on `scratch/INFRA-10507-w2-edit-queue` (`4ed1b5ece7`). Do not take `20270103090002` or `row_security_edit_queue.go` from there.
- **In `final-drops`,** move the four entries to `droppedTables` in `row_security_classes.go` and keep `Leaving` on them. Without the entry, the key fill of the new build would not end the row again after a restore.
- **No row of `key_fills` goes in `second-wave`.** A server of an earlier release adds a missing row again at each start. `final-drops` deletes the rows.
- **Floor of `final-drops`:** the release that carries `second-wave`. An older server still fills these tables.
- The migration is rendered again when its base moves.
- **Tests:** those that expected keys in the four tables now leave them out. The timing test of the key fill also clears rows that its own issues leave in `issues_never_appended`, because both tables can now come into one group. The tests that failed before all pass (run `20270102T132927Z-f80c8e4e7fc7-ccad`).

**A second repair for `second-wave`: a restore no longer stops the key fill at a table that a server dropped.** A running server drops `embedding_issue_sources` and `search_coverage_issues` by itself. The reset after a data-only restore opened their steps again, and the fill stopped with SQLSTATE 42P01. Now `endStepsOfLeavingTables` ends the steps of these tables where they are gone. It is one commit on top, `e293b66a20` on `scratch/INFRA-10507-w2-server-dropped-steps`, with a new case of `TestTheKeyFillEndsWheneverItsTablesAreRetired` that passes (run `20270102T133259Z-e293b66a2086-8158`).
