**`ask-forms` (#23150) joined with the chain that lands first and with #20252: commit `7905256519733a0ba55300ce8fe36f24533a7616`**, on `scratch/INFRA-10507-steps-and-asks-g6`. Its parents are `42347d811aa9c359d906e7d098428c4baeb60f47` (the head `478519ae5c` joined with the chain on the train's earlier tree) and `617d1b25e96f933bbc0aa71ffce976ba3a79b16c` (#20252 at `42a5a443a5`, joined with the chain on the train's new tree, `8e4965ca0c51d5ca745170e53febd8fb65155690`). It is for reading and testing, and it is never merged. It replaces every earlier join, which nobody needs to read.

**What the join with the group decided.** Git reported the first five files. It did not report the last three, where the group brings new code that uses what this change ends.

| File | Solution |
|---|---|
| `packages/dispatch/e2e/acceptance/root-deletes.txt` | the group's text, without the lines `asks-arms` and `registry-legacy-process-identity`, which this change removes |
| `store/row_security_migrations.go` | `droppedTables` names the tables of both sides: `github_read_claims` from this change and `task_run_starts_fill_unreadable` from the group |
| `store/row_security_relationships.go` | neither `merge_bot_tree_checks`, which this change drops, nor `merge_window_code_owners`, which the group drops |
| `store/migration_locks_test.go`, `store/testdata/lock_form_migrations.txt` | the entries of both sides, the group's first |
| `refs/node_edges.go` (new, from #22528) | It read the links of an ask from the rows of `asks` and `ask_followers`, under the mark `asks-arms`. Those parts are gone, and it reads these links from `graph_edges`, as it does for an issue. Otherwise it would answer a link that the view no longer answers |
| `refs/graph.go` | one comment, which named `asks` among the tables that `nodeEdges` reads |
| `store/storetest/trigger_function_indexes_test.go` (new in the group) | without its two exceptions for `merge_bot_tree_checks`, which this change drops |

**What the join with the chain decided.** Git reported two files, both because of #20221:

- `store/row_security_classes.go`: the rows of #20221 with `OfRepository: true`, without the row of `merge_bot_tree_checks`. The list `droppedTables` stands at the end of this file now, and it names `github_read_claims` from this change beside `project_role_holder_marks` from #20221.
- `store/row_security_migrations.go`: the text of #20221, which no longer holds that list.

**Please read `refs/node_edges.go` first.** Its own test, `TestNodeEdgesReadsTheLinksThatTheViewHolds`, compares it with the view and is unchanged.

**What the join with the new tree and #20252 decided.** Git reported one file, `root-deletes.txt`: #20252's text, without the two lines that this change removes.

**The three migrations have new numbers,** above the new tree's highest, `20270102122000`:

- `20270102130001_drop_merge_bot_tree_checks`
- `20270102130002_drop_github_read_claims`
- `20270102130003_graph_edges_asks_from_the_store`

Apart from its own file name in the first line, their SQL is unchanged.

**What the new tree does with the same names:** of the 38 migrations that it adds to the earlier one, none names `graph_edges`, `merge_bot_tree_checks` or `github_read_claims`. One names `ask_followers`: `20270102061503_ask_snoozes_leave_the_key_fill` replaces the trigger function that passes an ask's project key on, and still passes it to `ask_followers`. This change neither drops nor alters that table. In a migrated database of the earlier tree, no trigger function read `merge_bot_tree_checks`.

**Left without a caller:** the SQL function `dispatch_ask_anchor_keys`. It had none before #22528 either.

**Tests:** @@TESTS@@

**Next:** once the group is on `main`, I merge `main` into the pull request with this same solution and nothing else, and I name each of our files that differs from this commit.
