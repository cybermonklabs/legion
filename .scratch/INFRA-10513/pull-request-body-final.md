**Outcome:** The next release can delete the table `comment_thread_follows` while a key fill runs, and neither the fill nor a save of a comment meets a table that is gone.

**Why:** Who follows a thread is read from the links of the graph, and the table goes in the next release (INFRA-10513). The key fill of production starts on 2 January 2027. Without this change a server that fills keys would stop at the missing table, and a comment that changes its project would fail.

**Change:**

- The key fill no longer walks `comment_thread_follows`.
- A comment that changes its project, its owner or its readers no longer passes its keys on to the rows of that table.
- A migration, `20270102034000_thread_follows_leave_the_key_fill`, writes the one function again that passed them on, without the table. It also ends the table's step in `key_fills`, with both times, so a server of an earlier release that is filling keys goes on without it. It locks no table.
- The table and its own triggers stay. A server of `legion-envoy-v102.3.0` still writes rows, each row gets its keys with the write, and its trigger still makes the link.
- The key fill no longer waits for the table's step anywhere. The step `direct_posts` waited until each table that takes keys from a comment had ended, this one too. Where a restore has opened the table's row in `key_fills` again, the fill ends it. It does the same for `answer_agreements`, whose name is a view, so the key fill ends after a restore.
- A table's entry in `RowSecurityClasses` can now name, in `Leaving`, the migration with which it leaves the key fill. Each older migration is rendered as before. The code of this form comes from INFRA-10253 (commits 5c602d149718 and cf11b123a6e4).

**Proven by:** the results are on INFRA-10513.

- The tests that the change reaches, on the build cluster at this pull request's head: `store_test` with all its shards, and the targets that the pull request's own run leaves out.
- A server of `legion-envoy-v102.3.0` that fills keys while the migration runs, under load, in three positions: its fill stands before the table, at it, and after it.
- The migration's function differs from the one in force in the table's two blocks and its name in one list, and in nothing else.

**Not proven:** nothing here ran on production. The run beside `legion-envoy-v102.3.0` has the migration of this pull request, and not its later changes of the fill, which that server does not have.

## Contract change census

The row of `comment_thread_follows` in `key_fills`, and the keys of the table's rows.

| Who | Reads or writes | Needs |
|---|---|---|
| The key fill of an earlier release | its step for the table | nothing: it passes over a step that has both times, and it adds a missing row again at each start but changes no row that is there |
| The key fill of this release | no step for the table | – |
| `KeyFillsDone` and the report of the fill | every row of `key_fills` | nothing: the row stays, as ended |
| `comments_row_security_propagate` | the keys of the table's rows | this migration takes the table out |
| The table's own triggers | the keys and the link of a new row | nothing: they stay |
| A follow or a leave, of this release and of `legion-envoy-v102.3.0` | writes a row of the table, and reads it only to find the row that it replaces. Who follows is read from the link, which has no project | nothing: a stored row keeps its old project after its comment moves, and no answer is read from it |
| The restore statement in `running-dispatch.md` | opens every row of `key_fills` again | nothing: the next round of the fill ends this row |
| The step `direct_posts` | waits until the step of each table that takes keys from a comment has ended | changed here: it no longer waits for this table |

**Order of the rollout:** this release, then the one that deletes the table. The second waits until every server runs this one.

## Verification

Checks: `dispatch results --issue INFRA-10513`, head `28a9312b9199bdcdb369ad41c9798e99be1a3996`
