**Outcome:** The next cut of Dispatch's migration baseline goes through on today's `main` with no edited list and no corrected test, and it no longer loses a value, a right or the state of a trigger without a stop or a printed line.

**Why:** `baseline cut` refused the newest `main` for two reasons, and four forms of a migration passed its proof although the new baseline lacked their work (INFRA-10598).

**Change:**

- The cut carries the comments that migrations put on tables, columns, indexes, constraints, triggers, functions, policies, rules and schemas, and the proof compares them. It stops for each comment that the baseline would lose, because `pg_dump` leaves it out: on the database, on an extension, on a built-in object, or on what PostgreSQL makes beside an object, such as the trigger of a partition, an inherited check or the row type of a table.
- It stops, and names the column or the object, for each value of its own run that a baseline would hold for ever: a clock with an offset, a day such as `current_date`, a clock that a file rounds to the minute or to the hour, a clock in a column that is not a `timestamptz`, and such a value in a default, a name, a key or a sequence. It also stops for a time that a migration gives without its zone, and for the trigger of a foreign key that stays disabled. To find them, its two replays run in two time zones 26.5 hours apart, and the second one starts a minute after the first one ended. So a cut takes one minute more.
- Where it cannot judge, it says so and goes on. It prints the file and the line of each `date_bin` and `date_trunc` that the newest baseline does not cover. For a `REVOKE` in `dumpedBlocks` or `retired`, the cut or the proof prints each table, sequence, function with its argument types, type, domain and schema that is left without it. For a `REVOKE` on another kind of object, or on all objects of a schema, it says that it did not look.
- A migration that only got another number before a server could run it no longer stops the cut. One that once stood alone on `main` still does. And two tests that failed beside each new baseline pass there.
- After a stop, the command prints only the advice for that stop. It no longer leads a reader to leave the baselines out of a test that judges statements.
- Four tests that the cut must pass no longer depend on the load of the machine. `TestOnePlanForEveryRowReadsNoMoreThanARowsOwn` came near the 60 s of one case, and now runs in four parts. `TestAStepAtItsLimitGetsOneCancelHoweverLongItCleansUp` could read a clock that was still on its way. `TestAnAgentFailureOfABusyIssueIsToldToTryAgain` held its next writes to a limit that is only for the refused one. And `store_generated_sql_test`, which ran out of its 60 s, is two targets now.
- The rollback floor rises to `legion-envoy-v107.0.0`, because a release before it holds no file of some migrations that the new baseline covers. So the deployment takes this release only while production runs a build that contains 107.0.0.

**Proven by:** The cut ran on today's `main` with no edited list, and its proof held, in three places:

- On a build machine, on a scratch `main` that holds `41f92485ce18` merged onto GitHub's `main` `95695611e6ff` (run `20270102T135131Z-41f92485ce18-ad64`). The head adds to that commit one paragraph of a package comment, a changelog line, one printed sentence and repaired tests. In the same run, the proof fails for a copy of the baseline without one comment, and Ctrl-C leaves no database on the server.
- In the pod, with the rows of production and of staging, on `main` `39cbe6f25e64`.
- In the pod, at `6acbdd40ca2c`, with the same rows and the 21 migrations of the open train group: dispatch://INFRA-10598/comment/2fc13024-862e-42b0-8bcf-9fec28813c58. Below its header, this baseline is byte for byte the one of `main` alone.

Two cuts in one job write the same bytes: 4,810,812 of them. With one more seeded row, the second baseline differs (run `20270102T135131Z-41f92485ce18-5e74`).

**Not proven:** That each form which a later migration can take is found. The package comment of the command gives the causes that hide a value from it, such as a clock that a file rounds to a month. And the new baseline is not here yet: it comes to this pull request as its last commits, when the code has passed its test.

## Contract change census

No API, table, field or file format changes. Three things that a person, a test or the deployment reads do:

- **The output of `baseline cut`, `baseline prove` and `baseline inventory`.** A search of the whole repository for the changed sentences finds only the command and its own tests. No workflow parses them.
- **The text of a new baseline**, which can now hold `COMMENT ON` statements. Its readers are the runner (`pgmigrate`), the proof, and the tests that read migration texts. The tests that the command names ran beside such a baseline: see "Proven by".

- **The rollback floor** (`ROLLBACK_FLOOR_COMMIT`). Its readers are the deployment, the two-build tests, `build-dispatch-build.sh`, `retention-pair.ts` and the guides `running-dispatch.md`, `processes.md` and `packages/dispatch/e2e/README.md`. Found with a search of the repository for `ROLLBACK_FLOOR`, for the old release `102.3.0` and for the old commit. Each one names 107.0.0 now. The lines that say which release to run before this one stay, because they are about the way up.

The order of the rollout: production runs 107.0.0 or a later release first, and the deployment holds this by itself. Nothing else needs an order: a server never runs the command, and a deployed database runs no statement of a baseline.

## Verification

The commands below ran on build machines with `$LEGION_REMOTE_TEST` where the pod is not named. Each run's name holds the commit that it tested.

- The command's own tests: `baseline_test`, `baseline_prove_test`, `coldmigration_test`, `edited_migrations` and `source_guards_test` pass at `708739042398` (run `20270102T141425Z-708739042398-d9c7`), to which the head adds one printed sentence; the two tests that reach it pass in the pod.
- Each target that starts the build of the new rollback floor passes: ten at `41f92485ce18` (run `20270102T135217Z-41f92485ce18-ffa4`). The eleventh, `dispatch_head_publisher_previous_order_test`, relied on a default that 107.0.0 changed. It passes at `708739042398` (run `20270102T141425Z-708739042398-d9c7`).
- `store_generated_sql_1_test` and `store_generated_sql_2_test` pass in 23 s each, and so do `store_builtin_ranker_test`, `newest_public_release_test`, `gazelle_test` and the checks of the format (run `20270102T135149Z-41f92485ce18-2a12`).
- The targets that the command names, beside a baseline that an earlier commit of this branch made: 39 of 42 pass in one job (`09fc475c398a`). The other three ran out of time there. Alone, on the same tree with and without that baseline, they fail less with it: parts 22 and 29 of `store_test` pass in 124 s and 110 s, and fail after 226 s without it; `dispatch_twobuild_same_test` fails in 1 of 19 parts, and in 10 without it (runs `20270102T135811Z-09fc475c398a-70a6` and `20270102T135820Z-58253691cf3e-971e`). Each is one run.
- `TestOnePlanForEveryRowReadsNoMoreThanARowsOwn`, in a job that runs all 30 parts of `store_test` on one machine: its four parts take 18 to 27 s (run `20270102T121119Z-6f5140943d5d-1ace`). One of its two halves took 60.7 s in such a job before (run `20270102T101510Z-992fcce8ff10-b7d4`).
- In the pod, `TestAStepAtItsLimitGetsOneCancelHoweverLongItCleansUp` with a pause of 20 ms where the fake clock stops at a timer: the old test fails at the line where it failed in a crowded job, and the new one passes 22 of 22 times. `TestAnAgentFailureOfABusyIssueIsToldToTryAgain` passes.
- In the pod: `gofmt -l` names no file, `go vet -tags testhooks` passes for each changed package, and `bazel run //:gazelle` changes no file.
- Controls. The command of #21983 on `main` `18b283ff09` stops for `20270102020000_meaning_vectors_fill_runs_by_itself.up.sql`; with only that repaired, it refuses the comment. It ends with a proven baseline for a clock with an offset, `current_date`, `now()` in a `date` column, a time without a zone, the disabled trigger of a foreign key and a `REVOKE` on two functions, and each of these baselines lacks the work. `baseline prove` fails for a copy of the new baseline without the comment on `comments.note`. With `delete from public.comments;` in the new baseline, `TestNoMigrationWritesAProjectedTable` fails and names the file.


Checks: `dispatch results --issue INFRA-10598` at `6efdefba4ec757dde027e620859d1bc3b945900c`
