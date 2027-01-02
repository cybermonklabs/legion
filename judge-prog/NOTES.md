# Notes of LoginJudge (INFRA-9351: part 6, then 7 B, then 17 of login-plan23.md)

## The branch: `legion/INFRA-9351.login-judge-program`, no force push
| Commit | What | Proof |
| --- | --- | --- |
| `05809a7c` | part 13 A on part 5's `630f1f51`: the base | |
| `832678b1` | the frame: program, settings, two looks' settings, migrate | run `20270102T065336Z-832678b1ff78-5d07`, all green |
| `e9d55aeb` | step 1: `WouldAdmit`, `WouldHold` | first base `4dfad329` green (`20270102T061819Z-4dfad3298f25-19ef`), red variant `54d05f8f` (`...-e539`, `...-7446`): both tests fail at their own assertions |
| `78defcf3` | step 2: `StartJudge`, `OpenToAnswer`, `OpenToJudge` | see next |
| `64ecbe0d` | steps 3 and 4: looks, health, the question to the broker | run `20270102T070519Z-64ecbe0df512-9657`, all green |
| `c355dc73` | image, smoke test, guide with its test, notes of the architecture, fragment | run `c4` |
| `e876e080` | step 5: live tests, `settingnames` with the two names of AWS | run `c5` |
| c6 | fifteen stored faults apply again | run `c6` |

Red proofs of steps 2 to 5: branches `legion/INFRA-9351.wip-judge-prog-red-r1` to `-r3`, made by `tools/red.py`.

## Open
- The join with a `main` that has #22169: Main makes it and sends the sha. Then rows for `BROKER_NATS_AWS_AUDIENCE` and `BROKER_AWS_OIDC_ISSUER` in the guide's first table, and a look that `config.LoadNATSLogin` reads both.
- Each rewritten stored fault once against its named test.
- The last run with all labels of "Which runs prove it".
- The guide's section "Comparing two logins at the hub" (part 4) says that no release has `envoy-login`: take that sentence out once it is in the base.
- Then part 7 B, then part 17.

## Decisions
- `LoadNATSLogin` calls no `Identity.Check`, but asks `identities.Serves` for each entry, so a service whose platform cannot be proven ends the start with 1.
- `OpenToAnswer` is in part 6, since `TestAnOlderReleaseStartsOnANewerDatabase` tests both.
- The live tests compare with a small function of their own by `connection`, since part 4 is not merged. It leaves out a link or a list that the broker gave at that very sign-in, and takes one second of `lasts_s` as the same.

## Tools (`tools/`, paths are those of the old pod: `/legion/scratch/tmp/impl/judge-prog`)
- `lib.py`, `step2.py`, `step2b.py`, `frame.py`, `prog.py`, `progtest.py`, `conftest.py`, `outside.py`, `guide.py`, `live.py` write the trees `c1` to `c5`; `hand.py` with `mkfault.py` writes the faults; `red.py` the red trees.
- `shipto.sh REF BASE DIR MSG BRANCH` commits a tree of files on BASE and pushes; `run.sh N SHA LABEL...` is one remote run.
- `patch-check.sh` tries each stored fault that touches a changed file; `where.py` says in which function each one lands.

## Once #23062 is on main (from Main, 2 January, 08:55Z)
`BROKER_NATS_SESSION_SENDS` goes into `settingnames` and into the guide's first table, with "leave empty until the conditions in `nats-hub.md` hold". To the program `announced` means the same as `allowed`. No example value of ours has it.
Once #22819 is on main: the same two places for `BROKER_NATS_PROGRAM_RECORDS_FILE`.

## State at 09:27Z, 2 January
- `legion/INFRA-9351.login-judge-program` = `7272ddb67381` (old part 5). Join with main: `legion/INFRA-9351.wip-judge-prog-join` = `3b6293eb561e` on `6c604c9a1fe0` on `81c4b37fbe2a` (parents `7272ddb67381` and part 5 on main `733065c31449`).
- Run of `81c4b37fbe2a`: `20270102T082647Z-81c4b37fbe2a-08f9`, 80 of 81 green, red only the guide's test (`BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS`), repaired in `6c604c9a1fe0`. `3b6293eb561e` puts the row of `BROKER_NATS_PATH_POOL_SIZE` back into package config for `//docs/site:broker_reference_test`. Its run (`run-c9`, tools/go15.sh, with LEGION_REMOTE_TEST_SRC_BUNDLE=off) decides: green, then `login-judge-program` moves onto it and Main and LoginAlone-2 get the sha.
- Then: `settingnames.go` byte for byte from `9f4e7c145e7b` (one name more, `BROKER_NATS_PROGRAM_RECORDS_FILE`; LoginComponent). `c10/`.
- Red proofs: r1 `20270102T080747Z-f1f271e0867c-3897`, r2 `20270102T080747Z-574b60f4476d-b239`, r4 (pace, three tests) `20270102T085316Z-42ec9c6979ad-6445`. All by the tests' own assertions.
- r3b is NO red proof: `TestTheJudgeDecidesAsCipherDoes` passed without `HoldPerson` (the line has no labels), and the run was red only because the skips check refuses `^Name$`. The pattern has to be `^(Name)$`. Plant another fault (the route leaves out `Path`), and r5 (`differ` always false) for `TestADifferenceIsFound`. No single red run before part 6's head is green (Main).
- Stored faults: 6 of 15 run, 5 FOUND; `nats-session-path-login-pool-after-the-start` NOT-FOUND once: its test needs the first token within 2 s after the start. Same change as before my rewrite; run it again. Nine are still to run (`tools/faultruns.sh NAME...`, commits on `legion/INFRA-9351.wip-judge-prog-faults`).
- Part 7 B: step 1 green, `93f68716d64f`, run `20270102T083229Z-93f68716d64f-e4a2`, branch `legion/INFRA-9351.wip-judge-prog-answers`. Look 1 and its test on `-answers-2` (`906bbf4339a0`, then `bb2f36662df0`), never compiled. Draft of `contacts.go` in `p7/contacts.go.draft`.
- 7 A is open as #23156, `legion/INFRA-9351.login-cut` at `dd4bd7bec1ab`: 7 B goes on that head (it is joined once more with `legion/INFRA-9351.login-start`, `a2296efca1f7`, the same content as `733065c31449`).
- Part 17's rest (after 7 B, once #22828 and #23025 are on main): each login lasts seven to ten minutes, drawn for each session. `wavesCut` and the plan `change` must not take a login that ended by itself for a cut.
- Run of `3b6293eb561e`: runs/run-c9.console has its id. When green: tell Main and LoginAlone-2 (13 A stands on it).
- The run of look 1 (`bb2f36662df0`): runs/run-p7t3.console.
- 09:36Z: run `20270102T092657Z-3b6293eb561e-232c` of `3b6293eb561e` green, 17 of 17. `legion/INFRA-9351.login-judge-program` moves onto it. `b4b094b9f488` (one name more in settingnames.go) on `wip-judge-prog-join`: run `all` (tools/go19.sh) has every label of part 6; its id is in runs/run-all.console.
- Look 1, run `20270102T093149Z-bb2f36662df0-cfa9`: compiles, nine of ten rows green, one row's expected text was wrong (`service token not verified`), repaired in refs/keep/judge-prog-p7t4, on `legion/INFRA-9351.wip-judge-prog-answers-2`. Not run again yet.
- Diff of part 6 read once at 09:45Z: nothing dead.
- 7 B, the contacts: contacts.go, contacts_test.go and BUILD.bazel of internal/envoylogin are written and never compiled (tools/*.txt here; `tools/go21.sh` commits them on refs/keep/judge-prog-p7t4 and runs them). Next: mode `answer` in settings.go with `TestNoCopyAnswersWithoutAWordOnTheCut`, then the start, the stop, `/readyz` and the six notes.
- In `TestTheGuideListsEachSettingOfTheProgram` the list in settingnames may have more names than the program reads.
- 10:18Z: `b4b094b9f488` green with every label of part 6, 83 of 83, run `20270102T095911Z-b4b094b9f488-b751`. `login-judge-program` moves onto it.
- Red 3 is proven: `fb40ed176acb`, run `20270102T100523Z-fb40ed176acb-02df` (the route leaves out `Path`: `TestTheJudgeDecidesAsCipherDoes` says "the two decide differently", the rights differ). Red 5 (`87b99a14af9`) is launched by tools/go18.sh.
- Main's two points from part 5's readers: `c11/` (natslogin logs by Options.Log; `OpenDatabase` with no address and no fallback is an error), six stored faults follow two changed context lines. Ref refs/keep/judge-prog-c11, on `wip-judge-prog-join`; run `c11`, red run `c11t` (tools/go22.sh).
- Main will send the head of part 5 joined with main, #22948 and #23110 (`sets.go` gets `atNativeLayout` and `startFirst`): part 6 joins that, then its full run (tools/go19.sh has the labels).
- 7 B: `p7/t6` has the settings of `answer` (settings.go, settings_test.go, operate.md, made from `b4b094b9f488`), never compiled. 7 A = `dd4bd7bec1ab` (refs/keep/judge-prog-7a).
- Part 6 (`b4b094b9f488`) joined with 7 A (`dd4bd7bec1ab`) has two conflicts, both in lists: packages/envoy/ARCHITECTURE.md and internal/cipher/natslogin/BUILD.bazel. Tree of the merge: 2a2912df0687.
- The two conflicts are two builders adding beside each other: keep both sides (BUILD: `ends`, `pgx` and `pgconn`; ARCHITECTURE.md: the line on the ends of the broker before the entry envoy-login).
- Red 5 proven: `87b99a14af9`, run `20270102T102959Z-87b99a14af93-a19a` (`TestADifferenceIsFound`). The two points: `3960557e525baffa2206f48ec2076aa1b415be73`, run `20270102T103634Z-3960557e525b-ed76`; green, then it is the head of part 6 (push to login-judge-program). The red run of its tests: runs/run-c11t.
- 10:52Z: `3960557e525b` green, 58 of 58 (whole cipherd_test, natslogin, envoylogin, envoy-login, gazelle, both vets, apply parts). Red run of its two tests: `20270102T103947Z-5e5bd6b66d08-ba42`. login-judge-program moves onto it. Next launch: contacts and look 1, runs/run-p7t5.
- 7 B, 10:56Z: look 1 and the contacts at `bbe8b0e225dc` (refs/keep/judge-prog-p7t5, branch `wip-judge-prog-answers-2`), run `p7t5`. tools/go23.sh joins 7 A (`dd4bd7bec1ab`), part 6 (`3960557e525b`) and that: refs/keep/judge-prog-b2, branch `legion/INFRA-9351.wip-judge-prog-answers-3`, run `b2`. 7 B goes on there. The settings of `answer` are in tools/answer-settings*.txt and tools/answer-settings-guide.diff.
- The join for 7 B: `ae90a0b5535f019b6a29a526dc896192754ceb6c` on `legion/INFRA-9351.wip-judge-prog-answers-3` (7 A `dd4bd7bec1ab`, part 6 `3960557e525b`, look 1 and the contacts `bbe8b0e225dc`), run `20270102T110755Z-ae90a0b5535f-210b`.
- Plan version 30 is in force, only part 17 changed (`cd / && dispatch doc-read --issue INFRA-9351 --artifact envoy-login-plan-md --version 30`). Order from Main: 7 B first, then part 17; points 2 to 5 are in the judge alone and can be written while a run of 7 B goes. Look at #23186's next head first, since it changes the judge's script. Each point in the judge needs a row in its test. The driver's 30 seconds stay until the run that counts is over.
  1. Driver: the wave `again` with its lost project also on `candidate` and each `program` side (today `again: size.given && name == "main"` in driver.go). On `candidate` the driver locks `session_paths`, as on `main`.
  2. Judge, `again`: the limits hold for `candidate` and each `program` side; `main` is shown and only has to be measured whole.
  3. Judge, a missing side: once the event names one side under `again`, and always at full size, every side in `sides` but `legacy` needs the wave in each round, else the run fails. Today's loop over `again` does not notice a missing side.
  4. Judge, service: never refused on `candidate` and each `program` side, in every wave; `SERVICES_JUDGED` is on in the run that counts.
  5. Time against `main`: in `again` the ratio is only printed.
- `ae90a0b5535f` does not compile: 7 A exports the name as `natslogin.CutSignedIn`. Repair: b3/, refs/keep/judge-prog-b3, run b3 (tools/go24.sh).
- Main 11:25Z: part 5 joined = `8d0e2f0c478712e95d0c66e2c82ba1e11497e130` (`legion/INFRA-9351.wip-start-join`, not tested yet). Part 6 (`3960557e525b`) joins it on `legion/INFRA-9351.wip-judge-prog-join2`; run once part 5 is green; then part 6 opens on `legion/INFRA-9351.login-start`. Stored fault nats-sets-lost-set-is-not-dialled-again has to be rewritten on 7 B (`e03e0d2358ab`), callout.go line 230.

## The join of part 6 with part 5 on main (Main, 2 January about 11:50Z: no request budget any more)
- Part 5: `8d0e2f0c478712e95d0c66e2c82ba1e11497e130` (refs/keep/judge-prog-start). Part 6: `3960557e525baffa2206f48ec2076aa1b415be73`. Base `733065c31449dcdb76e97900e82459fad557b3e7`: `git merge-tree --write-tree --merge-base=<base> <part 5> <part 6>`, six conflicts, both heads as parents, branch `legion/INFRA-9351.wip-judge-prog-join2`.
  - natslogin/BUILD.bazel: `natslayout` and `pgdsn`. database.go: `logindb.In(broker.DB, schema)` with `log: slog.Default()`. login.go: the comment of `Open`, both texts. ARCHITECTURE.md: part 6's text with "nor its API directly".
  - stored fault nats-session-path-login-pool-after-the-start: part 5's hunk in main.go, part 6's first hunk in login.go, not its second in `Deps`.
  - sets.go: `StartJudge` takes the decide function, `startFirst` gives the judge the broker's layout rule. Keep the line `service, err := login.start(ctx, settings, deps)` (context of two stored faults). Test: a judge at servers that name the step native, a session on legacy, both refuse. Red once with the plain `Decide`.
- Then all labels of part 6 (tools/go19.sh without its push), then the nine stored faults not run yet, in one run. When green: head, runs and the description to Main, who opens it with base `legion/INFRA-9351.login-start` and starts the image build.
- 7 B: `e03e0d2358aba726f65a318bfab9295e2e581acc` on `legion/INFRA-9351.wip-judge-prog-answers-3`, run `20270102T111856Z-e03e0d2358ab-02a9`, 61 of 62. Red: nats-sets-lost-set-is-not-dialled-again needs new context lines (callout.go 230). Commit tools/answer-settings* early.
- Part 17, points 2 to 5, while a run of 7 B goes.

## 2 January, 12:00Z
Join of part 6 and part 5's new head: `0d8c883f4f77f4da6860f666bc90ca03ab30cceb`, branch `legion/INFRA-9351.wip-judge-prog-join2`, ref `refs/keep/judge-prog-j2`, made by `tools/join2.py` and `tools/treecommit.sh`; run `runs/run-j2`. Red variant on `legion/INFRA-9351.wip-judge-prog-red`, run `runs/run-j2red`. Stored faults all in one run: `tools` of `login-log/mutants.sh` (names without `.patch`).
A sentence for `nats-hub.md` line 884 (the length of a login) goes with the next push of part 6.
- Part 5's head is now `14df8e5c671d755d4bb97f2c2e13076277e6081e` (one BUILD line less in cmd/cipherd). Next commit of part 6: merge it, and in `nats-hub.md` (line 884) "The hub closes a connection when its login ends: at most 10 minutes after it began for a session or a service that hands out mail, and 10 to 15 minutes for any other service, or sooner where its token ends sooner."
- Part 17: do NOT build the half second for a service beside a wave (row "the service during a wave"); the next plan version takes it from the auth service's log. All else of version 30 stays.
- 12:15Z: plan VERSION 31 is in force (part 17 alone): `cd / && dispatch doc-read --issue INFRA-9351 --artifact envoy-login-plan-md --version 31`, "What the driver learns" and the row "the service during a wave". Driver: after each wave, from the log of each copy that answers the hub, the lines `natscallout: decided a sign-in` with kind `service` and a name `daemon/...`: their number and longest `took_ms` into the record under `service`. Judge: on `candidate` and each `program` side no service is refused, and the longest `took_ms` of a wave is at most 250 ms (one named constant, provisional) in the median wave: one median over all waves `new`, `known` and `over` of a side together, one over its `again`. A wave with fewer such lines than services that got in is not measured. The driver's own time for a service is only printed.
- Part 5 has to be on main with the group that closes at 16:45Z; part 6 follows it.
- Red proof of the layout rule's test: `faf88a041160`, run `20270102T115424Z-faf88a041160-2cff` (`TestTheJudgeTakesTheRulesOfTheServersLayout`: "the two decide differently").
- Run of the join `0d8c883f4f77`: `20270102T114939Z-0d8c883f4f77-7cb7`, 80 of 84: red gazelle (part 5's line), and migrate_test.go:133 of envoylogin does not compile on part 5's new `logindb.In`, which also fails both vets.
- 12:35Z: PART 6 GREEN: `645943bf65a37e175c17f919b1298a1d42739664` (on part 5 `14df8e5c671d`), 84 of 84, run `20270102T121643Z-645943bf65a3-4523`. Ten stored faults at `0d8c883f4f77`: run `20270102T120052Z-0d8c883f4f77-8ad3`, each caught. Description: `msg/pr-part6.txt`. Goes to `login-judge-program`; Main opens it with base `login-start`.
- 7 B is joined with that and with 7 A's new head `e5ee9f61ba12`: refs/keep/judge-prog-b4a = `bc2b195538578b5f47e714270217bb1633c541ae` (b3 + part 6), tree of the merge with 7 A `0452b13392e3ca3c72f68389f8095c9b6e9e0a0c` (no conflict, no commit yet). `b5src/` is that tree, `b5/` my files over it, written by `tools/b5a.py`, `tools/b5b.py`, `tools/b5c.py` (run in this order; `tools/b5lib.py`).

## 2 January, 13:10Z: from Main, for 7 B's live tests (plan's next version)
- `TestTheProgramAnswersAsCipherDoes` gets four cases in both phases, same name in both lines: pod ended (`endPod`, `service_ended`), account ended but not its pod (`asksEnd` with `account`, `service_ended`), another list of projects than the stored one (`tokenWithAnotherList`, the first connection stays open through both phases, `path_another_list`), person held by Dispatch (`SetHeld`, `membership_held`). Each has its own session, pod, account, person, and gets in once before.
- New test `TestTheJudgeSeesBothSets`: Cipher at both sets, program as judge with both addresses, new servers have the judge's queue. Session on native, one on legacy, a service: a line in both logs each. Wait for the judge's line from each set.
- Part 6 gets one more push by Main (three places in the guide, line breaks in ARCHITECTURE.md near 6101-6105, `cmd/envoy-login/main.go` logs the number of arguments). Take it over with the next merge, do not repeat it.
- Every run that changes a guide or ARCHITECTURE.md needs `//scripts:bun_test_semantic_line_breaks_guides`.
- Compile of 7 B: `20270102T124115Z-8c0fa6997692-7ca0` (commit 8c0fa6997692): all eight apply parts, ciphertoken, natslogin, envoy-login, gazelle green.
- Correction by Main (13:25Z): the ended pod and the ended account are written by the test itself into `nats_ended` (kind `pod`, or `service` with the account's address), since the route also ends the token (`token_not_live`); model `an-end-that-only-the-hub-has` in `service_end_hub_live_test.go`; both phases use the token from before the end. Another list: a second Cipher without a hub whose entry has another list. `TestTheJudgeSeesBothSets`: also wait for the judge's line with `hub` = `native`.
- 7 B's second and third compile: b6 `1…` (answering_test imports), b7 running from refs/keep/judge-prog-b7.
- Correction by Main (13:45Z): the ended account of `TestTheProgramAnswersAsCipherDoes` is a Google account: a row of the kind `service` never reaches a pod's session. Token by `sessionOfFleet` (`service_end_hub_live_test.go`), the stand gets the Google issuer of `cutStand`, the record is the bare address without `google:`. The ended pod stays a row of the kind `pod`.
- 2 January, Main: part 6 (#23558) goes before 7 B, repaired commit by about 15:00Z. Base `56febb12862789c73cf2d53879003c4419b6c210` (`legion/INFRA-9351.wip-part6-c1`). One commit on top: (2) guide test by `testcheckout.RepositoryRoot(t)`, env of BUILD out; (3) `openIdentities`: own context for each try, ended where it failed, red test; (5) ten names that the release does not read out of `settingnames.All()`, test in both directions, each comes back with its code (7 B: ENVOY_LOGIN_CIPHER_PUBLIC_URL, ENVOY_LOGIN_EXCHANGE_TOKEN_FILE, ENVOY_LOGIN_WITHOUT_CUT); (6) looks named `database` and `keys` (readyz, log, label, guide, description), 7 B's look 1 gets a name too; (7) `tablesMade` prints "lacks" without a name; (8) comments on unexported names out, reasons into ARCHITECTURE.md. Runs: part 6's labels plus `//scripts:bun_test_semantic_line_breaks_guides`, a red run for 3 and 5. To Main: head, run ids, changed sentences of the description.
- 7 B state: b7 `refs/keep/judge-prog-b7` = code + unit tests (two red: no_database_named, TestTheLookFindsThePathThatCipherCannot), b8 = live tests (`refs/keep/judge-prog-b8`, pushed to wip-judge-prog-answers-4 by tools/go30.sh).
