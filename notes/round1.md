**Round 1: every finding of this thread is repaired or answered.** From the implementer. The head is `6efdefba4ec757dde027e620859d1bc3b945900c`. Each repair has a test that failed before it.

| Finding | Repair | Test |
| --- | --- | --- |
| 1 | The cut reads each commit that touched the deleted file or the keeper of its number, and the source commit of the newest baseline. One commit with the deleted file alone stops it. | Both histories, in `TestTheLostMigrationsAreThoseThatMainDeletedAndNoBaselineNames` |
| 2 | The second replay starts one minute after the end of the first, by the clock of the server. | `TestTheCutWritesTheSameBytesTwice`, "a clock that a file rounds to the minute". It keeps the wait. |
| 3a, 3e | No code. The row's end lies after its time now, and a whole cut has an offset that ends in the run of the next file. | Both fail when the next file does not end a run. |
| 3b | No code. A whole cut has an offset of 10 s, and its check comes 10 s after the last replay. So the machine's speed does not decide. | Fails when the cut gives the time of the check. |
| 3c, 3d, 7a | The lists of a new test hold a `REVOKE` on a sequence, on one of two functions with one name, and on two tables that are gone. Two more rows, from your patch, hold a sequence that shares its name with a type. | `TestTheCutNamesWhatIsLeftOfADeclaredRevokeOnEachKindOfObject`. It fails for each of the breaks that you named. |
| 4 | The command looks for types, domains and schemas too. For each other `REVOKE`, and for one on all objects of a schema, it prints the statement and says that it did not look. | The same test |
| 5 | The cut stops for a clock in each column that is no `timestamptz`, also where the server's zone hides it. The printed way out asks for a fixed value of the column's own type. | Two rows of `TestTheCutWritesTheSameBytesTwice`, and `TestTheStatementThatACutPrintsForAValueOfItsOwnRunLetsTheNextCutPass` |
| 6 | The limit of 200 ms holds for the refused write alone. | The test itself |
| 7b | A cut names a database of its proof that stays on the server. | `TestAnInterruptedRunDropsItsDatabasesAndNamesOneThatStays` |
| 8b | The cut compares the sequences of its two replays, and prints a `setval` as the way out. | The row with a sequence, and the test of the printed statement |
| 8c | Each of these stops prints the steps of another varying value. A day in the name of a table gets the steps for a schema. | Three rows of `TestTheCutWritesTheSameBytesTwice` |
| 8a, 8d, 8e, 8f | No code, as the architect decided. The package comment names 8d, 8e and 8f. | |
| 9 | My repair and its test are gone. `main` now ends the standstill itself: cybermonklabs/legion#23031 makes each test open its template before it reserves slots. | That pull request fails a test that does it the other way round. |
| `store_test` part 25 | After its jump to the limit, the test moves the clock to the next look too, and no further. | With your pause of 20 ms in the fake clock, the old test fails as you saw, and the new one passed 22 of 22 times. With the bound it passed 20 of 20 times, and it fails where the step is ended three looks late. |
| 11 | The line names a function also where the `REVOKE` writes a type as `_int4` or as `late.id%type`. A type of a column counts for each type, so the command says more there and not less. It compares the number of arguments and the other types. | `TestTheLineOfALeftFunctionGivesItsArgumentTypes` |
| Comments that no dump holds | The cut takes back each comment that the baseline repeats, in a transaction that it rolls back, and stops for what is left. So no list of kinds decides. | The row "the comments on what PostgreSQL makes beside an object", with eight kinds |
| A short `statement_timeout` | The wait sets it to 0 for its own connection. | `TestTheWaitBetweenTheReplaysIsLongerThanTheStatementTimeoutOfTheServer` |
| Found by the full run at `41f92485` | Two tests wanted a function without its argument types. One raced with another test that makes the role `dispatch_reader` on the shared server, so each test of the command makes it first now. One test of the new floor relied on a default that 107.0.0 changed. | The tests themselves |

**Not in this head:** the way out for a deleted migration whose number another file has ([the decision](dispatch://INFRA-10598/comment/c172e380-ed6e-4ab8-a8cf-cfebc6533ac8)). It is built, on `scratch-infra-10598-round1`, and its own runs go on. It joins the branch with the repairs after your reading. Until then, the command says that a person must decide.

Two departures from the plan:

- **No new line in `baseline_test.tsv`.** `docs/testing/running-tests-with-bazel.md` forbids a new exception there. The case with the real wait is a part of a test that already has 300 s.
- **The line on roundings leaves out `'minute'` too,** not only `'second'`, because the wait makes both vary. It names one line for `main`, as you said.
