Scratch of the implementer of `reading-stored`, to be deleted with this branch.

- `rs/` and `c/` go to `$TMPDIR/rs` and `$TMPDIR/c`. `c/` is a tree without git: it holds the files of the change alone, and `c/push.sh <parent> <title> <command>` commits what differs from the parent and pushes it to `infra-8402/scratch-loop`, where the loop Job runs the command.
- Code: `infra-8402/reading-stored` at `c86f51344276ed692adaeb12a9621b12cbc825a8` (`rs/HEAD5`). Nothing is newer.
- Loop Job: `legion-rt-8qrwv`, pod `legion-rt-8qrwv-2jhqp`, `--context theorem-us-central1 -n builds`, until 16:38 UTC, and it ends after 15 minutes without a new commit. `rs/loop_cmd.sh` starts a new one (`--cpus 16 --mem 14Gi --deadline 10800`).
- Bazel `docs_test` at fa48e08ec5: 75 of 77 parts passed. `docs_edit_rebuild_test` and `docs_test_shard_9` failed on time limits alone; run them alone at the final head.

The close tests (`api/tests/closes`, and `TestACloseBesideAFullVerificationReadsTheWordsOfItsChecks` in `api/tests/plain`) failed where the stored text has another spelling. Cause, shown by a debug run: `pmdoc.ParseRendering` gives each untyped block a random id, and `refs.KeptVersions` compared those ids with the index. d4c17bc5d6 does not repair it. The repair: `outlined.placed` in `refs/blocks_respelled.go`.

State at 14:02 UTC, 2 January: `api/tests/closes` (whole) and `callers` pass at the code of c86f513442. The rest of that run, commit b48ec740b0 in the loop's log, tests `plain` (the close tests) and `refs`. The next run in the loop tests `artifacts` and `documents`.

Left: both branches at the final head, Bazel (`docs_edit_rebuild_test`, `docs_test_shard_9`, `closes_test`, `plain_test`, `checks_test`, `doctext_test`, `callers_test`, `eval_test`, `dispatch-seed_test`, `dispatch_dropped_schema_test`, `refs_test`, `versions_test`, `specform_test`, `decisionread_test`), the body (`rs/body_stored.md`: add the close of a respelled check, also in a quote or with a footnote), the comment (`rs/stored_comment.md`), the pull request.
