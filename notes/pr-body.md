**Outcome:** The next cut of Dispatch's migration baseline goes through on today's `main` with no edited list and no corrected test, and it no longer loses a value, a right or the state of a trigger without a stop or a printed line.

**Why:** `baseline cut` refused the newest `main` for two reasons, and four forms of a migration passed its proof although the new baseline lacked their work (INFRA-10598).

**Change:**

- The cut carries the comments that migrations put on tables, columns, indexes, constraints, triggers, functions, policies, rules and schemas, and the proof compares them. It still refuses a comment that no dump holds: on the database, on an extension or on a built-in object.
- It stops, and names the column or the object, for a seeded clock with an offset, a seeded day such as `current_date`, a time that a migration gives without its zone, a day that a block writes into a default, and the trigger of a foreign key that stays disabled. To find the days, its two replays run in two time zones 26.5 hours apart.
- For a `REVOKE` in `dumpedBlocks` or `retired`, the cut or the proof prints each table, sequence and function that is left without it, and does not stop.
- A migration that only got another number before a server could run it no longer stops the cut, and two tests that failed beside each new baseline pass there.
- After a stop, the command prints only the advice for that stop. It no longer leads a reader to leave the baselines out of a test that judges statements.
- Two faults of tests that the cut must pass are repaired. `TestTheReleaseBeforeWritesAfterEachFileOfTheStamps` runs its files in eight groups, so it stays clear of the 60 s that one case may take. And a two-build test takes its process slot before it makes a template: until now, all tests of a part could stand still until its time was up.

**Proven by:** `baseline cut` of `5e645c737cb4`, to which the head adds one test, run on a build machine outside the pod, on a scratch `main` that holds that commit as a squash merge onto GitHub's `main` @MAIN@: exit 0, with no edited list (run `@CUTRUN@`). Beside the baseline that it made, and with no test edited, 41 of the 42 test targets that a cut must pass do so in one job (run `20270102T101510Z-992fcce8ff10-b7d4`). The last one, `store_test_shard_9`, failed there for time alone: one case took 60.7 s of its 60 s. Run again, as the command's step 6 says, it passes, and the case takes 27.9 s (run `20270102T103907Z-992fcce8ff10-d150`). The 25 other targets pass: the rest of the store's BUILD file except `store_calibration_test`, `squawk_migrations` and `pgchannels_test` (runs `20270102T101510Z-992fcce8ff10-0f26` and `@REST@`). The same script cuts an older `main` again and gives the 4,810,812 bytes of the baseline of `a3b77741789a`, with the same SHA-256.

**Not proven:** That each form which a later migration can take is found. The package comment of the command names what its checks miss, such as a clock value that a file rounds to a month. And no baseline lands here: the next cut for `main` waits until each deployed database ran `20270102033233_search_candidates_dropped`.

## Contract change census

No API, table, field or file format changes. Two things that a person or a test reads do:

- **The output of `baseline cut`, `baseline prove` and `baseline inventory`.** A search of the whole repository for the changed sentences finds only the command and its own tests. No workflow parses them.
- **The text of a new baseline**, which can now hold `COMMENT ON` statements. Its readers are the runner (`pgmigrate`), the proof, and the tests that read migration texts. The tests that the command names ran beside such a baseline: see "Proven by".

The change needs no order of rollout: production never runs a baseline, and `main` gets no new one here.

## Verification

The commands below ran on build machines with `$LEGION_REMOTE_TEST` where the pod is not named. Each run's name holds the commit that it tested. After `5e645c737cb4`, this branch changes only `next_test.go`.

- The command's own tests at the head: `baseline_test`, `baseline_prove_test`, `coldmigration_test`, `edited_migrations` and `source_guards_test` pass (run `@OWNRUN@`).
- The two-build targets, whose template opening changed: @SLOTS@. `TestATestTakesItsProcessSlotBeforeItMakesATemplate` passes in 0.4 s; without the repair, it stands still until the time of the test is up. In a job of all 224 targets of the package, 222 pass (run `20270102T094432Z-5e645c737cb4-2fe0`). Two `dispatch_twobuild_release_one_*` targets gave up a wait near their deadline there, and each passes alone (runs `20270102T100517Z-5e645c737cb4-30df` and `20270102T102923Z-5e645c737cb4-0825`).
- `store_test_shard_8` at the base and with the split of its slow test, each alone: the case takes 44.6 s before (run `20270102T091641Z-77da914969b8-91e0`) and 20.0 s after (run `20270102T091641Z-2f1c5fcc6db3-1a2b`).
- In the pod: `gofmt -l` names no file, `go vet -tags testhooks` passes for each changed package and with `twobuild,twobuild_release_one` for `cmd/dispatch`, and `bazel run //:gazelle` changes no file.
- Controls. The command of #21983 on `main` `18b283ff09` stops for `20270102020000_meaning_vectors_fill_runs_by_itself.up.sql`; with only that repaired, it refuses the comment. It ends with a proven baseline for a clock with an offset, `current_date`, `now()` in a `date` column, a time without a zone, the disabled trigger of a foreign key and a `REVOKE` on two functions, and each of these baselines lacks the work. `baseline prove` fails for a copy of the new baseline without the comment on `comments.note`. With `delete from public.comments;` in the new baseline, `TestNoMigrationWritesAProjectedTable` fails and names the file.


@CHAIN@Checks: `dispatch results --issue INFRA-10598` at @HEAD@
