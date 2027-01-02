# Part 13, pull request A: notes for whoever continues

Scope: pull request A alone, branch `legion/INFRA-9351.login-without-cipher`. Steps 2 to 4 (the component's core, the component, the guides) belong to another builder. Plan version 27 governs.

## Done: `envoy-login migrate`

- Newest commit: branch `legion/INFRA-9351.wip-alone-3`, d995799e431193d3302121195c4aa3ca029d6727.
- Base: d59d1da988dca656e32b1ea54e3b5ac64045bb05 (part 5, rows 1 to 3, `legion/INFRA-9351.wip-start-3`). `main` is not in it.
- On a newer base take two files anew and add the change again: `packages/envoy/internal/cipher/config/BUILD.bazel` (one line, `nats_login_database.go`), and `docs/site/src/content/docs/broker/operate.md` (one section, "The NATS login's tables without the broker", before "After a restore of the broker's database"). All other files are new.
- Labels: `//packages/envoy/internal/envoylogin:envoylogin_test`, `//packages/envoy/cmd/envoy-login:envoy-login_test`, `//packages/envoy/internal/cipher/config:config_test`, `//packages/envoy/internal/cipher/logindb:logindb_test`, `//packages/envoy/checks/subject-order:subject_order_test`, `//packages/envoy/cmd/cipher-refgen:cipher-refgen_test`, `//docs/site:broker_reference_test`, `//docs/site:broker_refusals_test`, `//:gazelle_test`, `//:changelog_fragments_test`.
- `//:gazelle_test` is red at the base for `packages/envoy/cmd/cipherd/BUILD.bazel`. Part 5 mends that.
- Red variants: branches `wip-alone-red1` (the command does nothing), `wip-alone-red2` (no look at later changes, with the tests of plan version 15), `wip-alone-red3` (each later database is refused), `wip-alone-red4` (no look at later changes).
- Left to part 6: the image, the README, the architecture notes, and the program without a command.

## `ENVOY_LOGIN_WITHOUT_CIPHER`, the half that needs part 6 alone

- Branch `legion/INFRA-9351.wip-alone-nocipher`, 0e2206562f7e2244c9950020c7a341168e38ad45, on `3b6293eb561e771a44e8eaa9a206071ad94de071` (`legion/INFRA-9351.wip-judge-prog-join`), which joins `main` and part 5 into `7272ddb67381` of `legion/INFRA-9351.login-judge-program`. The red variants are on `7272ddb67381` itself.
- It has: the setting; `ENVOY_LOGIN_DATABASE_ID` may be missing with it, and the copy then warns with the id that it found; look 2 passes where the answer names no database; a log line at the start; two rows and a section in the guide; the fragment; one live test with the real program, `TestTheProgramJoinsWithoutCipher`.
- The program waits for its tables and starts after `envoy-login migrate`: that half of `TestTheCommandMakesTheTables` is in the live test, since only the whole program shows it.
- Red variants: `wip-alone-nocipher-red1` (the setting does nothing) and `wip-alone-nocipher-red2` (look 2 lets a broker without an id pass, and does not compare with the copy's own database; a wrong word in the setting is taken; the guide lacks the row).
- Red at the base before its correction (`81c4b37fbe2a`), repaired by part 6's builder in `3b6293eb561e`: `TestTheGuideListsEachSettingOfTheProgram` (`BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS` is in neither list of the guide) and `//docs/site:broker_reference_test` (`broker-refgen` doesn't look for a setting's name in `settingsfields`, where `BROKER_NATS_PATH_POOL_SIZE` is now).
- To move it to another base: `alone/p13/a.py <unpacked base> <new directory>` writes every file anew, and stops where a text is not there once.

## Left for when part 7 B has a branch

- Look 1 asks for a service and not for a session.
- The start is refused with `ENVOY_LOGIN_EXCHANGE_TOKEN_FILE` or `ENVOY_LOGIN_CIPHER_PUBLIC_URL` beside the setting.
- No note of the copying, and no series with `part="copy"`: `TestASetupWithoutCipherHasNoNoteOfTheCopying`.
- `/readyz` stays at 503 until the hub has taken a copy, while the database has no note `login-program-at-hub` at all: `TestTheFirstCopyWithoutCipherWaitsForTheHub`. Its rows: no note and a silent hub (503 past ten seconds, 200 once the hub is there), an old note (200 after ten seconds), and without the setting (200 after ten seconds without a note too).
- `hub end --without-cipher` belongs to part 8's builder.

## Four review points of part 2, for its next join

- Branch `legion/INFRA-9351.wip-p2next`: the merge of `d30a11a749cb` and `e0e1af54f6bd` is `fc4f3dbca9d424faf52b215445f829fcec2630e2`, the four points are `251de3f676891581a3e33dd65d5dd14e7ddbc188`, and the three points of the approval are `e569947f2a1af10a970494b6f271b0d6874681ff`. The newest head is `3a54e28e38bbced3278106e06d41a847918181b1`: without it the live tests of `cmd/cipherd` don't compile. Its run on 2 January has the title "part 2, what waits for the next join".
- Red variant: `legion/INFRA-9351.wip-p2redC` (the broker's old text).
- `NewLoginReader` then needs a `ciphertoken.ContextAccount`. `*AccountToken` and `*GoogleAccount` are one, so `internal/envoylogin` compiles as it is.

## Fixes of part 2 (#22453), 2 January

- One commit on `acaf9216900`: `a3a7ddb43fff2795e69f4b6ae06a647df18dcf0c`, branch `legion/INFRA-9351.wip-p2fix`. The nine findings that Main sent.
- Red variants: `legion/INFRA-9351.wip-p2redA` (the new tests over the old code) and `legion/INFRA-9351.wip-p2redB` (the fix, with the order in `LoginReader.Read` turned and the code `HOLD_UNCHECKABLE` lost).
- No stored fault had to be written anew: `nats-loss-introspection-redirect-followed` applies with fuzz 1, the other ones on these files as before.

## Decisions of 2 January, 06:35Z

- `envoy-admin hub end --without-cipher` belongs to part 8's builder. Nothing of it is built here.
- `envoy-login migrate` opens as a pull request of its own once part 5 is on `main`. Its body text is `alone/migrate-body.md` (marks `@HEAD@` and `@MAIN@`). The fragment and the lines in `operate.md` are in `d995799e431193d3302121195c4aa3ca029d6727` already.
- Plan version 23 is in force. Its part 13 A differs from version 17 only in who builds B.
- Order of what is left of 13 A: the part that needs part 6 alone (the setting, `ENVOY_LOGIN_DATABASE_ID` may be missing, look 2, the guide's row, the fragment), then the part that needs 7 B (look 1 for a service only, the two refused settings, no note of the copying).

## Runs of 2 January

The log of a run is `gs://theorem-build-io/out/legion/<run>/pod.log`, also when the pod is gone. Start each new one with `LEGION_REMOTE_TEST_SRC_BUNDLE=off`, after the push.

- part 2, `3a54e28e38bb`, every label green: `20270102T092930Z-3a54e28e38bb-247f`. On `main` it becomes one commit once #22086 and #22453 are both there: the diff from `fc4f3dbca9d4` to it, and in `internal/cipher/api/server.go` the comment on the rate limits as `fc4f3dbca9d4` has it (lines 488 to 492, `readsTokensBack or readsForTheHubsLogin`). #22453 took that name out again in `eb9d6264626d`, so the diff alone leaves the comment false.
- part 2, `e569947f2a1a`: `20270102T085657Z-e569947f2a1a-ae72`, green but for the `cipherd` shards, which did not compile.
- part 2, red without the change: `20270102T082637Z-9206449c1891-ea73`, the two rows with `ACCOUNT_NOT_LISTED`.
- 13 A, `0e2206562f7e`, every label green: `20270102T093234Z-0e2206562f7e-70f6`.
- 13 A, red without the setting: `20270102T083225Z-c55df60f779b-9def`.
- 13 A, the second faulty variant, made anew on `0e2206562f7e` as `18ed1309a296` (branch `legion/INFRA-9351.wip-alone-nocipher-red2`): `20270102T100101Z-18ed1309a296-528a`, red in the five places that were expected.
- 13 A, `go_vet_linux` and `go_vet_darwin` on `0e2206562f7e`, green: `20270102T101433Z-0e2206562f7e-99cb`.
- Nothing of mine runs. What is left waits: part 2's one commit for #22086 and #22453 on `main`, the other half of 13 A for a branch of 7 B, `envoy-login migrate` for part 5 on `main`.

## `small-repairs-4`, put down at 11:25Z for part 4's repair

- Base: the join `2720f24bc4e50542def8660b464c5b0ff1bd6bf1` of `85581a2953e6` and `64581570e156`, without a conflict. Branch `legion/INFRA-9351.wip-small4-1` has it, and no change yet.
- `small4/unpack.sh` unpacks the join's files into `alone/s4/a` and merges the prepared files of `s11` and `s12` in. `small4/edit_a.py` then writes the first commit (#23032, #22548, the CI selector), `small4/edit_b.py` the second (#23205). Neither has run yet, so nothing is compiled.
- Left out, with the reason: the gauge of #23032 (the note `copy` of #23156 shows it; Main agrees), point 2 of #23205 (waits for #23110, which is open), the 100 rounds in the limit test (#22086 has them already at `e0e1af54f6bd`).
- Later, once #22086 is on `main`: `s11g/new-operate.md` and `s11g/new-nats-hub.md` as a commit of their own.
- Of `s11`, `ARCHITECTURE.md` and `connection_cut*.go` stand on an older `main`. Take only the sentences that `edit_a.py` names.
- Still to check: each stored fault that touches a changed file applies without fuzz, and the faulty variants (no lock of the grants in `adopt`, no count in the log, the log line of the 409 tied to the cut).


## Part 4's repair (#23279), from 11:20Z on 2 January 2027

- Base `e0b235759b7e51ecdbaeb21c060802d5dae036a3`, the repair is `7f657f448aaa7c790aa1511ad39ff355749d0901` (`refs/keep/alone2-p4fix`) on `legion/INFRA-9351.wip-compare-fix`. Never push to the PR's branch.
- Scripts in `part4/`: `repair.py` (code), `repair_tests.py`, `repair_guide.py`, each on the unpacked files of the base. `run6.sh` has the cases `p4a` (two small packages), `p4` (all labels of `rt/p4.txt`) and `p4red` (the new tests over the old code, with `let_in` written as `letin`).
- One exception to point G: an undecided refusal beside a decision of the same program stays as it was. The existing row "Cipher decides twice, once undecided" expects it, and no let-in is hidden so.
- The guide's filters name the container with a placeholder, since no component of this repository deploys the broker.
- Left out of the smaller points: the two lengths (600 and 560 against 640), an unknown member, the one-second window, a line outside the window, the lost line counted twice, a package of its own, `legacy` and `native` as literals.


## `small-repairs-4`, from 11:45Z on 2 January 2027

- New base: the join `7c2097224dda72828b0e2c1a93025471e33d1443` (`refs/keep/alone2-s4join3`) of `2720f24bc4e5` and #23319's `6dde15f9426e`. #23319 gets another head (a join and the constant in three guides), so the pull request is made on `main` once #23032, #23205 and #23319 are there.
- Three commits on it, `refs/keep/alone2-s4A4` (#23032, #22548, CI selector), `…-s4B4` (#23205), `…-s4C4` (#23319's points 2, 3 and 4), on `legion/INFRA-9351.wip-small4-1`. `small4/stack.sh` makes them, `small4/pick.sh` moves a commit to another base.
- The selector's test passes on the newer `main` and is red with the old `ci-required.py` (tried in the pod).
- Two stored faults on `ends.go` are written anew, since their lines changed: `nats-cut-answers-kept-in-memory` and `nats-cut-row-closes-at-the-logins-end`. They still have to be run once.
- Runs: `run7.sh` in `alone/p2/scripts`, cases `s4` (all), `s4r1` (four faults at once), `s4r2` (the hand-over as it was). The trees of the faulty variants are `alone/s4/red1` and `red2`.
- Description: `small4/body.md`.


## Part 4's repair is done (12:30Z on 2 January 2027)

- **Green head: `cba6f0ea2db94b9ec1175f8723ab1c8dbe997f3a`** on `e0b235759b7e`, named to Main. Runs: `20270102T121509Z-cba6f0ea2db9-ce34` (the head), `20270102T113408Z-7f657f448aaa-4322` (all labels, two steps before), red `20270102T114918Z-06ee2aaea86f-30ca` and `20270102T121802Z-8930e191a69a-a68a`.
- `b50b97ebf86dc960bcf1dc7f41a5ca36bb5dd839` does not compile. Never use it.
- Description: `part4/body.md`, with `@MAIN@` and `@HEAD@` for Main.

## `small-repairs-4`, 12:50Z

- **The order of Main:** #23156 lands first. It moves `cmd/cipherd/connection_cut.go` to `internal/cipher/natslogin/cut.go`. So the count in the log is a commit of its own (`952fac246c446d46d0bc3de2a8a54afcbe75b064`, `refs/keep/alone2-s4D5`, branch `legion/INFRA-9351.wip-small4-count`), which moves onto #23156 later. The pull request goes without it where it would wait for it. Its two rewritten stored faults (`nats-cut-answers-kept-in-memory`, `nats-cut-row-closes-at-the-logins-end`) have to be run once then.
- **The four other commits** stand on a join of `main` (`5f7afceaa3d`) with the heads of #23032, #23205 and #23319: `3f62983830bc3f01ef82c2f393eb1050367acb69` (`refs/keep/alone2-s4E6`) on `legion/INFRA-9351.wip-small4-1`. Once the three are on `main`, `small4/onto.sh` moves the commits, without its fourth join. #23156's head `e5ee9f61ba12` has conflicts with that `main`.
- All of it ran green at `bd6f87d5e2b2` (`20270102T115601Z-bd6f87d5e2b2-bc0c`) but for `//:ci_selector_dropped_tests_test`, a timeout at 60.1 s.
- **The stored fault `nats-people-ends-one-read-at-a-time`:** the test held the first read of `nats_ended` that came. The broker's own login for the cut reads that table too and signs in at the start. `small4/edit_e.py` has the test hold the read that names the first service's pod. The stop's stand has no such login. A scratch form that counts the rounds is on `legion/INFRA-9351.wip-small4-diag`, `run12.sh ediag`. The test is in `cipherd_ended_rights_test`, not in the shards of `cipherd_test`.
- Description: `small4/body.md`, with `@RUNS@`.
- Part 6 has the head `645943bf65a37e175c17f919b1298a1d42739664` now. `natscallout.StartJudge` takes the decide function last, `natslogin.startFirst` takes the login, and `store.Store` holds a `*store.DB`. 13 A has to follow when it moves.

## The blunt fault of the ends, 13:25Z

- **Two causes.** (1) The held read was the cut's own login in 69 of 400 rounds (`20270102T125011Z-c90177f4bd28-6080`, a counting form over the fault): then both services wait and either is first. (2) In the gVisor pod that runs the stored faults, the second service gets in right after the first gave up, and before the first one's refusal arrives. So with (1) repaired alone, the fault got past 5 of 5 times, and the sibling for the stop 2 of 2 (`20270102T125411Z-3f62983830bc-b5d4`).
- **The repair:** the hold names the pod, and a round counts only where both services get in: the first one's read is let go last. Under the fault the second can only get in after the first gave up, so the first is refused. Commit `8a6b970b2caeafd6e88dc9511f8054c9a815a82f` (`refs/keep/alone2-s4E6`, head of `wip-small4-1`). `ends2.sh` runs both faults several times over it.
- Red runs of the others: `20270102T130028Z-781da7c0e18d-7aaa` (four faults at once, each found) and `20270102T130255Z-d292cc5a51b5-400b` (the hand-over as it was, found).
- All of it on the newest base: `20270102T125753Z-3f62983830bc-4f65`, 65 of 66. `//:ci_selector_dropped_tests_test` runs out of its 60 s again. `run13.sh sel` and `selmain` run it alone on the change and on its base.
- 13 A on part 6's new head `645943bf65a3`: `291da481caf6d5b38e60ccb8728fb668cecdcf5e` (`refs/keep/alone2-p13n`), one conflict in a list of `cmd/cipherd/BUILD.bazel`. Nothing has run on it.

## What waits for what, 13:45Z

- **`small-repairs-4`:** head `8a6b970b2caeafd6e88dc9511f8054c9a815a82f`, reported to Main. Main writes when #23032, #23205 and #23319 are on `main` (about 16:00Z to 16:30Z). Then: `small4/onto.sh` without its four joins (pick the commits `alone2-s4A6`, `B6`, `C6`, `E6` onto `main`), `run13.sh s4`, fill `@MAIN@` and `@HEAD@` in `small4/body.md`, and report.
- The stricter test finds both faults: 4 of 4 and 3 of 3, run `20270102T131643Z-8a6b970b2cae-8291`, 9 of 9 with the two `read-alone` ones.
- `//:ci_selector_dropped_tests_test` alone: 31.2 s on the change (`20270102T132018Z-8a6b970b2cae-399a`), 25.2 s on the base (`20270102T132157Z-1e7b8eb26304-3d07`). Main asked for two more of each. `sel4.sh` runs them as `sel2`, `selmain2`, `sel3`, `selmain3`. If my rows in the selector cost the 6 s, the description has to say so.
- **The count in the log** (`952fac246c44`) waits for #23156 on `main`.
- **13 A:** part 6 gets one more commit this afternoon. Its two looks are then called `database` and `keys`, `settingnames.All()` names only what the program reads (so `ENVOY_LOGIN_WITHOUT_CIPHER` has to come back with the code of 13 A), and each try to open the platforms has a context of its own. Move 13 A only after Main's word. `291da481caf6` runs as `run14.sh p13k`.

- 13:56Z: the selector's slow test takes as long with my rows as without: 23.1, 27.3, 31.2 s against 23.3, 25.2, 29.8 s. The description says so.
- 13 A at `291da481caf6` is green, 13 of 13: `20270102T132912Z-291da481caf6-02fd`.
- `small4/onto-main.sh` moves the four commits onto `main`, and `run16.sh s4` runs them there.
- #23156 at `ee824fcf6434` has conflicts with a `main` that has #23032: `ARCHITECTURE.md`, `natslogin/cut.go` and its test, `oauthstore/ended_rights.go` and two stored faults.
- Nothing of mine runs. Everything left waits for Main's word.
