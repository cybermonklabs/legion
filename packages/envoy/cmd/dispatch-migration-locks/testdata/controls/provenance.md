# Original migrations of the controls

`TestTheControls` runs three migrations as their authors first wrote them.
Each file was captured from its source with the command below, not retyped.
The test reads each file from the path below and refuses bytes whose SHA-256 is not the one below (`historical.read`, `controls_test.go`).

| Rows | File | Source | Capture command | sha256 |
| --- | --- | --- | --- | --- |
| `question_map_original` | `packages/envoy/internal/dispatch/store/storetest/testdata/20261203165018_question_map_revisions.e46dcf5c.up.sql`, storetest's capture, read where it is and not copied here | #6986's migration as `main` held it at `e46dcf5c721846e320443b925260e7d4e23ffa22` | `git show e46dcf5c:packages/envoy/internal/dispatch/store/migrations/20261203165018_question_map_revisions.up.sql` | `e1b5d4fa6545e51a61eb16565cb75c40406b4df84f4c60482e45333452618c63` |
| `send_key_original` | `20261204090404_message_send_request_key.8added0b.up.sql` | #7080's migration as `main` held it at `8added0b518674f7a4d3818f681e77aed86a8f65` | `git show 8added0b:packages/envoy/internal/dispatch/store/migrations/20261204090404_message_send_request_key.up.sql` | `866ed3e85f5e4d24f7421865c2da887aaa42cd2b9ba2865c82479a184c060804` |
| `role_grammar_default`, `role_grammar_500` | `20261202192055_check_results_role_grammar.16a30b68.up.sql` | #6875's migration at that pull request's head `16a30b68c604085819684b32742b6aba4bd35b5c` | `gh api 'repos/cybermonklabs/legion/contents/packages/envoy/internal/dispatch/store/migrations/20261202192055_check_results_role_grammar.up.sql?ref=16a30b68c604085819684b32742b6aba4bd35b5c' -H 'Accept: application/vnd.github.raw'` | `95d87f5fa83077cfb92c29667f34b69cf99f49c3ac999791f067668645c43d65` |

- Captured: 2026-12-07, 19:18 UTC, each command's output written to a file byte for byte.
- Checked again on 2026-12-07 in this checkout: the output of each `git show` command above has the SHA-256 the table gives.
- The commit `16a30b68` is not among this checkout's objects, so the role-grammar file is the `gh api` answer as it was captured; its SHA-256 is that answer's.

How the rows run them:

- The base of every row is each embedded migration below version `20261203165018` (`controlBaseBefore`): the schema #6986's migration first ran on, as `storetest.OpenAtQuestionMapRevisionsFirstText` applies it.
- None of the three versions, `20261203165018`, `20261204090404` and `20261202192055`, is recorded on that base, so each original runs under its own version and file name, and no control is renumbered.
- `role_grammar_500` runs the role-grammar text with one line, `set local lock_timeout = '500ms';`, added before it; its statements are otherwise the file's own.
