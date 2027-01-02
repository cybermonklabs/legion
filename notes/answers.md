**The answer to each open finding.** All of it is in cybermonklabs/legion#@PR@, in the commits that each line names. "C" is @C@ (the command), and "G" is @G@ (the two tests of other packages).

**The points of [this issue's first spec](dispatch://INFRA-10598/spec@v2)**

| Point | Answer |
| --- | --- |
| 1 | Repaired in C. The cut carries comments, so no migration is needed and no list holds the statement. The first real cut then met a second stop: the migration that #22486 gave another number. C repairs that too. |
| 2 | Repaired in G. The guard takes the one write of `comments` by the SHA-256 of the function's body, in a baseline too. |
| 3 | Repaired in C. The text on `retired` asks for each object that the statement names. The cut and the proof print each table, sequence and function that is left. |
| 4 | Repaired in C. The test starts from a set that still owes the index. |
| 5 | Repaired in C. Step 5 has a line of its own for a test that judges statements. It says: keep the baselines in, and permit the statement by its text. |
| 6 | Repaired in C. A clock value must lie in the run of a file that writes it, that inserts into its table, or that wrote its row last. An offset in the last file ends after the replay, so it stops the cut. |
| 7 | Repaired in C. The two replays run in two time zones, 26.5 hours apart. The cut compares their schemas too. |
| 8 | Repaired in C. An `assertion` line, or a `rows` line with a time, no longer leads to `guards`. |
| 9 | Repaired in C. `TestTheProofComparesEachCellThatHoldsAFixedTimeInAColumnWithAClock` changes one fixed time in a column with a clock. |
| 10 | Repaired in C. `pg_dump` does lose the state. The cut stops, and names the constraint and the table. |
| 11 | Repaired in C. Ctrl-C and SIGTERM end the run in order. Each database that stays is named. @CTRLC@ |
| 12 | Rejected. Each such set stops with a message, `main` holds none of them, and the report on this issue lists them. |
| 13 | Repaired in C. The undo reads only the changelog directory. |
| 14 | Rejected. Each failed proof prints the line on `dumpedBlocks`, so a test of its words shows nothing of the case. The line of the case is `relation "next_part" does not exist`, and the test asks for it. |
| 15 | Rejected. Without the call, the second replay lacks the covered files and fails by itself. |
| 16 | Repaired in C. Step 6 says what to do for a test that step 5 ran, for a job that prints no `--- FAIL`, and for a pull request that must become a draft again. |
| 17 | Not built. The spec's Decisions say why: no run with a trial baseline in CI, and no check for the author of a migration. |
| 18 | Repaired in C. The text names types and schemas, and says for which objects no proof shows the loss. |
| 19 | The next table. |

**The points of the review of #21983** (dispatch://INFRA-10147/comment/a5cc0036-d8b7-46a8-ba08-6dd3208331e2)

| Point | Answer |
| --- | --- |
| 1 | Repaired in C: point 13 above. |
| 2 | Rejected. `main` holds no file name with a `$`. Such a name makes the printed line find nothing, which the reader sees. |
| 3 | Rejected. `main` has no such rename, and the calibration stops with a message of its own. |
| 4 | Repaired in C. The line says only what the rows show. |
| 5 | Repaired in C. The line is right where no cut goes on too. |
| 6 | Repaired in C, and for two more refusals that missed the sentence. |
| 7 | Gone from `main` before this change. |
| 8 | Rejected. Over 1,592 texts of migrations, the pattern loses no function. |
| 9 | Point 15 above. |
| 10 | Point 14 above. |
| 11 | Repaired in C. The two tests ask only for what their case shows. |
| 12 | Rejected. The two sentences quote a message so that a reader can recognise it. Each says what the message means in its own words too, so a changed message costs a reader a moment and no wrong step. |
| 13 to 18 | Rejected, all six. None of them changes what a cut writes, prints or loses. The plan permits them only after the last real cut, and a change of the command then needs that cut, the tests beside its baseline and the review again. The person who next changes one of these functions can take its point with that change. |
| 19 | Repaired in C. Each of the three comments is now true beside a second baseline. |
| 20, 21 | Repaired in C: point 3 above. The text also says that no test reads `retired`. |
| 22 | Repaired in C. The package comment says which objects `leftOf` does not find. |
| 23 | Repaired in C: point 5 above. |
| 24 | Repaired in C: point 1 above. |

**The smaller findings** (dispatch://INFRA-10147/comment/3f40732e-1836-4640-8f94-0a674354b26c)

- `TestTheOlderRepeatKeysStandUntilTheOwedOneIsBuilt`: point 4 above.
- **Found in this work, a deadlock of the two-build tests.** Beside the first new baseline, one part of `dispatch_twobuild_same_test` stood still until its time was up. Six tests held process slots and waited for a template, and the test that made the template waited for a slot. The baseline has no part in it. @S@ takes one slot before the template, in the one function that opens it. A test forces the order of the two: it passes in 0.4 s, and without the repair it stands still in the same way.
- `TestTheReleaseBeforeWritesAfterEachFileOfTheStamps` over its 60 s: @W@ runs its files in eight groups that run beside each other, each from its own template. On a build machine its part alone gives 44.6 s before (run `20270102T091641Z-77da914969b8-91e0`) and 20.0 s after (run `20270102T091641Z-2f1c5fcc6db3-1a2b`). Four groups gave 25.4 s.
- `issues_test` near its limit: #22767 on `main` runs it as three parts. On the heavy-run route they took 134 s, 170 s and 149 s of their 300 s (run `20270102T082413Z-99f548b898ca-6754`).

**What an agent that does not know this issue read in the changed texts**

Three agents read the texts that the command printed for nine made-up stops: two clock values with an offset, a time without its zone, a day in a row, a day in a default, a block that drops one of two functions of a `REVOKE`, and three failed proofs. One of them also read steps 5 and 6. Each of them reached the right repair in each case, and for a test that judges statements each one kept the baselines in. They also named what could lead a careful person to a wrong step. All of this is repaired in C:

- **More than one part of the text fitted one stop.** The first part that fitted told the reader to add an `INSERT` to `carried`. The command now prints only the part that belongs to the stop.
- **The last lines were right only after a change of a list.** They said not to commit, and to run again at once. There are now two endings: one for a list, and one for a new migration, with its own pull request and the wait for its deploy.
- **After a failed proof, the line on `guards` came before the lines that fit better.** The lines are now in an order, and the first that fits decides.
- **The text on `retired` never said that an entry and a new migration can go together**, and it said that the next proof judges the entry. Both are corrected.
- **The text on a value did not say which value to write.** It now says so for each case: a fixed time with its zone for a day and for a time without a zone, and the plain clock for an interval, which the code that reads the row then adds.
- **Step 6 had no line for a lost machine**, and did not say when it ends. It has both.

Not changed: how a migration is named and when it needs a down file. The README of the store says that.

Two more agents then read the repaired texts for the same stops. They again chose the right repair in each case. What could still mislead them is repaired in C too:

- **The text asked for a condition that spares a changed row, and gave none.** The condition that comes to mind fails in an empty database, so the next cut would stop again. The text now gives the whole statement. It changes the row only in a new database. A test runs it: the cut passes, and the row of a deployed database stays as it is.
- **The text on a schema said "write the object again"**, which can be read as a new table. It now says: set the default, the constraint, the comment or the name again, and drop no table.
- **A new migration for a `REVOKE` could be forgotten**, because it had to be on `main` only before the cut merges. It must now be there before the command runs again.
- **The line on `retired` gave a condition that the text below it broke.** Both now say the same.
- **Step 5 told the reader to look for "the same statement"**, and PostgreSQL writes it in another form. It now says to look for the name of the object.
- Smaller repairs: where the lists and the test stand, what an entry holds, which machine failure to ignore, and what a test outside of `store_test` must do if it reads the migrations.

One last agent read the texts after those repairs. It chose the right repair in each of five cases, and named eight places to make clearer. C takes each of them. The main ones: the code that adds the interval goes into the same pull request, and only where no other row of the column holds the interval. The value for a default comes from a deployed database, not from the two replays. And the statement asks that each deployed database ran the older file more than one hour before.

**The experiment on a clock that does not vary**

Dropped. Over the 1,625 files of `main`, 90 columns hold a value and a clock fills 8 of them. All 8 vary, so the check refuses none of those. But it refuses the one way out that the command prints. After a new migration writes a fixed value, the older statement with the clock is still a source of the column, and the value no longer varies. The same holds for a column with `default now()` whose rows give a fixed time. And the program that finds the sources of a column cannot parse `20261231030353_full_member_session_rule.up.sql`, so one column, `session_projects_filled.filled_at`, could not be judged. The package comment names the two classes that no check finds: a clock value rounded in a fixed zone, and one rounded to a week, a month, a quarter or a year.
