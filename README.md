# Unit mutants of R5 (#8632)

Each patch here is one unit mutant of pull request #8632's R5 (a held stale-plugin refresh tells
its owner past `worker_background_hours`): the smallest change of production code under
`packages/daemon/` that gives the defect one Verification v9 control names, marked with a comment
that opens `// Mutant <id>:`. The set was verified on the code of
`f0432f1f2c69e2fd1a3382f812d369bdb4b7d9a0`. Each patch was made with `git diff` there, or, for the
rows that the reviewer's second pass added or changed, at the final head
`846677212d7095a4e0790edcd0e5621c08898d21`, whose code equals f0432f1f's: it adds two lines of docs
and no file under `packages/`. So every patch but the exit-wake fix's below names the blobs of both
commits and applies alone to either with `git apply`.

The exit-wake round (`9a82add03d6b4b179d3ad447019bb0d78f30576a`) keeps `deliverNotice`'s hold-back
one guard before the wake and the fence, which writes for every owner suspended other than by the
idle release, a tree root's architect its own exit suspended included. Its comment changed, so
`l4j-suspended-owner` was remade there with `git diff`, and it now also runs the suspended-root
test; `l4j-exit-skipped`, the round's control, is new. Every other patch applies alone to 9a82add0
too, and the round moves no line that another row names.

The merge of main `e8e1d26b` (`c436752f62a2f08a1f8b2a87d310b823529b2d6c`) changed the context of
two rows: #10082 rewrote `record/outbox.go`'s controller notice table, and main's
`permanentRefusal` case names `OutboxKindCoreOutage` too. So `controller-copy` and
`l4m3a-credential-dropped` were remade there with `git diff`, with the same changes, rows and
assertions, and each was seen red in the issue pod at c436752f: its named test passed unpatched,
and with the patch applied alone its first failure was its named line. Every other patch applies
alone to c436752f.

The merge of main `b57518e8`, the merge train's landed gn20e prefix
(`ea030c74da26996b6d813d8c085380a01c775814`, rehearsed on gn20e's full head as
`d7988110eda700ffa6db0c7fba93fb556482f079`, whose files these rows read are the same), gives
`refresh-held-alert` #10823's key `outbox/<row id>/<created_at>`, so `l4m3-alert-behind-message`,
whose context was the old key's line, was remade there with `git diff`, with the same inserted
lines, and seen red in the issue pod at d7988110: its two named tests failed at their named lines.
The merge also moves lines in `refresh_hold_handoff_alert_test.go` (one fewer above line 93),
`refresh_hold_test.go` (three more above line 682) and `refresh_hold_sweep_test.go` (two fewer
above line 66), so the rows that name lines below those moves name the new lines. Every other
patch applies alone to ea030c74.

The rehearsed merge of the merge train's sg1 head `6e17e16e` (`cbbf751c0a151c06f19fd869518bdccb0cec2bb0`)
rewrites the lines after `sendPending`'s stale-plugin guard (sg1's task send, e471e9cd), so
`task-arrival`, whose context was those lines, was remade there with `git diff`, with the same
inserted lines inside the same guard. Every other patch applies alone to cbbf751c.

The rehearsed merge of the merge train's base `89be59bb` (`5b3c76268fb0cd15a925c77a15173f49486a7a1d`)
runs a refused no-reader notice's finish under the project barrier, so the lines after the
unheard telling in `finishRefused` changed, and `l4i-message-refused`, whose context was those
lines, was remade there with `git diff`, with the same deleted block. Every other patch applies
alone to 5b3c7626.

The merge of sg4's head `af328ed0` and the commits on it (`71be8b467e924264b10689757de50870dc8ff816`)
rewrite the comment above `deliverNotice`'s hold-back, which names a project release's suspension
now, and add the row "a project release" to the suspended-root test and a line to its comment, so
its message check moves down two lines. So `l4j-suspended-owner` and `l4j-exit-skipped`, whose
context was that comment, were remade there with `git diff`, with the same deleted and inserted
lines, and both name that check at its new line, `refresh_hold_handoff_endings_test.go:505`. Every
other patch applies alone to 71be8b46.

The rehearsed merge of the merge train's sg6 head (`a6d56b59` at `3a0ba95ed291f8e322edea6a698d4e0541dc6a9e`,
then sg7's pushed head `0c4c5c15`, which carries sg6, at `7f30c92ad14722f051814c92d5c98ceaab1494bf`)
adds the row `ProductionCheckHeldNotice` above `MergeUnreadNotice` in `record/outbox.go`'s
controller notice table, so `controller-copy`, whose context was those rows, was remade there with
`git diff`, with the same inserted lines. The merge also rewrites the comment above
`deliverNotice`'s hold-back, which now says what a lingering tree does, so `l4j-exit-skipped`,
whose context was that comment, was remade there with the same change, and `l4j-suspended-owner`
deletes the same block, with that comment as it now reads. The three were seen red at 3a0ba95e
(run `20261222T200811Z-7090e9035604-bd4a`). Every patch applies alone to 7f30c92a.

The implementer's commits on 7f30c92a (`579df94267ec481a31e2b3f52ed6d5fe74c49da8`) rewrite the
comment above `deliverNotice`'s hold-back and give its guard the `lingers` that the check above it
already read, so `l4j-exit-skipped` and `l4j-suspended-owner`, whose context was that comment and
that guard, were remade there with `git diff`: the same inserted lines, on the new guard, and the
same deleted block, with that comment as it now reads. No row's named line moved. Every patch
applies alone to 579df942.

The merge of main `b00a6a46` into 7323e11d (`ecb5a95c19c9f2ecff259641bab7c9e437cdfa88`) takes
main's infallible rule of whether a launch installs a plugin, so `sendPending` asks
`staleRefusesClaim()` with main's comment above it, and the comment above `tellHeldRefreshes`
loses its sentence on a failed read of the lane's rule. `task-arrival`, whose context was that
check, and `sweep-pass` and `sweep-no-workflow`, whose context was that comment, were remade there
with `git diff`, with the same changed lines. No row's named line moved. Every patch applies alone
to ecb5a95c. The three remade rows bit at their named lines (run
`20261223T052315Z-1c67a60bc5c7-77bd`) on `09d16262`, whose code differs from ecb5a95c's in one
comment, one blank line and one word of the changelog fragment.

The merge of main `eea266e7` into 4e911a72 (`b464fbe4d369012030874b39c2f1c980563f2c0c`) takes
main's deletion of the daemon's hand-written comments, and the cleanup after it
(`46b7d57f6daea16ed595f18104809285bc347a8b`) deletes this pull request's, both in code and in
tests. Twenty-four patches whose context was such a comment were remade on the prepared head
(`8172329bc781e4dd66536ec4dadf0abe53223f8a`): fourteen by a three-way merge of the patched file,
eight with GNU patch at fuzz 3, each with the same changed lines, and two by hand, whose own
lines main or the cleanup changed: `l13-owner-worker` adds the same clause to main's return of
`NoticeStartsAtParent`, which no longer names `PRMergedIntoBaseNotice` (main's #12247), and
`l4j-suspended-owner` deletes the same `waitsOnSuspendedOwner` block, whose comment the cleanup
already deleted. At fuzz 3 an insertion with no context left lands at its old line number, so
`l4m3-owner-behind-message`'s block is placed by hand where it was, in `deliverNotice` after the
`waitsOnSuspendedOwner` block. Every row's named file:line is mapped to the prepared head from
4e911a72, where the named test files equal ecb5a95c's: 99 named lines moved and none changed its
text. Every patch applies alone to 8172329b.

The merges of main `2cc10ea7` (`22a7d4f916d0615f556b35d254c3f3d8f6d78d5f`) and `d047804a`
(`4ec0f7f05e4db870ed04289996762ed28143c742`) move none of the 99 named lines.
Main's #11295 rewrites the outbox's refused-comment log line and its read of posted bodies, so
`l4m4-no-alert` and `l4m5-message-behind-alert` are made again on that context with the same
changed lines, and `l4m4-no-error-line` makes the same change, ERROR to WARN, on main's rewritten
line. The merges of main `89f09d9e` (`0a6c4e344265be28a5425ba0280f2b9e2fcac4b8`) and `9100113b`
(`dd5bedc469f178d1fec32c67c47beb7247aedf35`) move none of the named lines either; main's #12529
removes the issue-branch case of `permanentRefusal`, so `l4m3a-credential-dropped` is made again
on that context with the same changed lines. Every patch applies alone to dd5bedc4.

The test-only commit `9516b6012aebd4d58d12f3f3e7c2cac681b2e6f3`, on #8632's head `a7fd3b8b`, sends
each command of the operator that the telling names to the daemon's operator route, as
`legion claims` sends it (`POST /legion/v1/operator/claims/<token>/<command>` with the operator's
bearer), where the actions row had posted the machine request that the command makes. It moves the
lines that the four rows of the actions row name, so `act-unserved`, `fresh-in-turn`,
`operator-stop-ignored` and `operator-suspend-ignored` name the new lines, and
`operator-route-unserved`, which stops serving the operator's suspend route, is new. Run
`20261225T004127Z-4ee2a11a0a3c-b5cd` ran those five rows at
`4ee2a11a0a3c97cc5e57e8c1983e462264e495ed`, which is 9516b601 plus `.github/ci-images.yaml`
restored from `1fd3bab8` so that the runner starts PostgreSQL and NATS, with
`bash mutants/run.sh <row id>...`, taking this directory from `19c2a3b7c300fc6df1e228b43243d1f2813c7558`,
whose patches and rows are these. The named test passed unpatched, and all five rows bit. Those
five rows are marked **9516b601** below. Every patch applies alone to 9516b601.

Every row but the two of the exit-wake round was seen red in builds-bet Jobs
(`legion/remote-test/legion-remote-test.sh --namespace builds-bet --mem 8Gi --sh 'bash mutants/run.sh …'`)
on a run branch that is the commit it names plus this directory, `rows.tsv` and `run.sh`:
`legion/BET-2550.mutant-run-f043` at f0432f1f, and
`legion/BET-2550.mutant-run-8466` at 84667721. For the rows it runs, `run.sh` first runs each
named test unpatched and requires a top-level `--- PASS` for every one. Then it applies each patch
alone, runs the row's pattern and takes the patch back. A row bites only where the run fails, every
file:line the row names is seen, and each failing test's first file:line is one the row names.

- Runs `20261218T000236Z-919db3040de7-aa34`, `-5210`, `-8c58` and `-d564` (shards 0 to 3 of 4, at
  `919db3040de75a98fc33d069c07f1740612204a8`) ran all 53 rows. Every named test passed unpatched.
  52 rows bit. `sent-twice` failed at its named lines, but some subtests failed first at
  `refresh_hold_handoff_endings_test.go:167`, its once-only mark's check, which the row did not
  name then.
- With the row naming that check too, run `20261218T003607Z-ca1a92f5f84a-9c39` (at
  `ca1a92f5f84ada37c9d084dc8373469d890057ba`, `bash mutants/run.sh 29 53`) ran `sent-twice` alone.
  Its named tests passed unpatched, and the row bit.
- Then the reviewer's second pass changed two rows and added two. `l10-memory-told` was remade, so
  that the told mark this process keeps in memory guards every teller path, the log line of a
  deployment with no workflow too, and the once-only mark stops no telling. `l5a-later-task` keeps
  its patch and also names the other-project and no-workflow tests. `l4m3-owner-behind-message`
  and `l4j-owner-copy-ended` are new. Runs `20261218T005640Z-821cd683f1cf-5db0` (the two changed
  rows) and `20261218T005640Z-821cd683f1cf-faa1` (the two new ones) ran them at
  `821cd683f1cf717617c562a229f7c949564c9c71`, on the run branch `legion/BET-2550.mutant-run-8466`
  (84667721 plus this directory), with `bash mutants/run.sh <row id>...`. Every named test passed
  unpatched, and all four rows bit. Those four rows are marked **84667721** below.
- The exit-wake round's two rows were seen red in the issue pod at 9a82add0, each with its patch
  alone and `go test -count=1 -run '<pattern>' ./internal/daemon`, after every named test passed
  unpatched; each failing test's first file:line is one its row names. Those two rows are marked
  **9a82add0, pod** below.

The assertion column gives the first failure each failing test prints with the patch applied. A
table-driven test prints the same line in each failing subtest, which the column names.

| id | control (Verification v9's words) | plan row | patch | package | test (`-run` pattern) | assertion that must fail (file:line, a substring of its message) | seen red |
| --- | --- | --- | --- | --- | --- | --- | --- |
| l2-start | a telling at the hold's start | L2a-d, L3 | [l2-start.patch](l2-start.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerOnlyPastTheLimit$` | `refresh_hold_test.go:94` "at the hold's start the outbox holds the tellings" (all 4 class subtests) | **f0432f1f** |
| l8-turn | a hold that starts again at a turn | L8 | [l8-turn.patch](l8-turn.patch) | daemon | `^TestAHeldRefreshKeepsItsStartThroughEveryChangeOfItsHold$` | `refresh_hold_test.go:407` "HeldSince:2026-12-15 05:00:00 +0000 UTC … want held since 2026-12-15 02:00:00 +0000 UTC" (the turn after the settled report) | **f0432f1f** |
| l8-reason | a hold that starts again at a change of its reason | L8, L8a | [l8-reason.patch](l8-reason.patch) | daemon | `^TestAHeldRefreshKeepsItsStartThroughEveryChangeOfItsHold$` | `refresh_hold_test.go:407` "HeldSince:2026-12-15 02:30:00 +0000 UTC … want held since 2026-12-15 02:00:00 +0000 UTC" (the first change, turn to background) | **f0432f1f** |
| l9-memory-start | a hold's start kept only in memory | L9 | [l9-memory-start.patch](l9-memory-start.patch) | daemon | `^TestAHeldRefreshKeepsItsStartAndItsTellingAcrossARestart$` | `refresh_hold_test.go:457` "past the start's limit after the restart the outbox holds 0 refresh-held tellings, want one" | **f0432f1f** |
| l10-memory-told | a told mark kept only in memory (also of the other-project alert and of the no-workflow log line) | L10, L4m8, L4m10 | [l10-memory-told.patch](l10-memory-told.patch) | daemon | `^(TestAHeldRefreshKeepsItsStartAndItsTellingAcrossARestart\|TestAHeldRefreshTellsItsOwnerTheOperatorByAnAlertOfARoleOnAnotherProjectsIssue\|TestAHeldRefreshTellsItsOwnerTheOperatorInTheLogWhereNoWorkflowRuns)$` | `refresh_hold_test.go:468` "after a restart that followed the telling the outbox holds the tellings" (on the issue); `refresh_hold_test.go:707` "a restarted daemon queued the alerts [… refresh-held-alert …], want none" (another project's issue, both subtests); `refresh_hold_test.go:791` "after a restart the daemon wrote 2 lines to the operator, want 1" (no workflow). Each path fails at its restart line | **84667721** |
| l13-owner | an owner other than the routing's: a held architect (its walk starts above its issue) | L13 | [l13-owner.patch](l13-owner.patch) | daemon (patch in record) | `^TestAHeldRefreshIsToldToTheOwnerOfItsIssue$` | `refresh_hold_kinds_test.go:306` "the owner walk of the telling names legion-legion-legion-208-architect, <nil>; want legion-legion-legion-209-architect" (subtest a child's architect) | **f0432f1f** |
| l13-owner-worker | an owner other than the routing's: a held worker (its walk starts elsewhere than the routing's start) | L13 | [l13-owner-worker.patch](l13-owner-worker.patch) | daemon (patch in record) | `^TestAHeldRefreshIsToldToTheOwnerOfItsIssue$` | `refresh_hold_kinds_test.go:306` "the owner walk of the telling names legion-legion-legion-208-architect, <nil>; want legion-legion-legion-209-architect" (subtest a child's phase worker under its running architect) | **f0432f1f** |
| task-arrival | a task's arrival that relaunches past the hold | task-arrival | [task-arrival.patch](task-arrival.patch) | daemon (patch in supervise) | `^TestATaskThatReachesAHeldIdleRoleWaitsAndTheSweepAloneTellsItsOwner$` | `refresh_hold_sweep_test.go:118` "implementer handled supervise.RequestDeliver: supervise: row \"queue the task and send it\" moved legion-legion-legion-484-implementer from idle to launching". The first failure is the machine's own row guard at the task's arrival: the state machine refuses the relaunch that the patch makes there, and the rig's `handle` fails the test on that refusal. The test's later "never relaunched" check is not reached | **f0432f1f** |
| sweep-pass | a telling only when the pass posts the claim or an event reaches it | L14a, task-arrival | [sweep-pass.patch](sweep-pass.patch) | daemon | `^(TestATaskThatReachesAHeldIdleRoleWaitsAndTheSweepAloneTellsItsOwner\|TestAHeldRefreshOfAFailedReadIsToldByTheSweepWhileTheGateIsFull)$` | `refresh_hold_sweep_test.go:140` (task-arrival) and `refresh_hold_sweep_test.go:285` (L14a) "past the limit the outbox holds 0 tellings, want one" | **f0432f1f** |
| sweep-no-workflow | the no-workflow sweep branch gated off | L4m10 | [sweep-no-workflow.patch](sweep-no-workflow.patch) | daemon | `^TestADaemonWithNoWorkflowTellsTheOperatorOfAHeldIdleRoleFromTheSweep$` | `refresh_hold_sweep_test.go:214` "past the limit the daemon wrote 0 lines to the operator, want one" | **f0432f1f** |
| l5a-later-task | no telling for a later task (also by the other-project alert and the no-workflow log line) | L5a, L4m8, L4m10 | [l5a-later-task.patch](l5a-later-task.patch) | daemon | `^(TestAWaitingTaskThatNoTellingNamedIsToldOncePastItsOwnLimit\|TestAHeldRefreshTellsItsOwnerTheOperatorByAnAlertOfARoleOnAnotherProjectsIssue\|TestAHeldRefreshTellsItsOwnerTheOperatorInTheLogWhereNoWorkflowRuns)$` | `refresh_hold_test.go:297` "past the waiting task's limit the outbox holds 1 tellings, want two" (both subtests); `refresh_hold_test.go:720` "past the waiting task's limit the outbox holds the alerts [], want one naming outbox:9" (both subtests); `refresh_hold_test.go:799` "past the waiting task's limit the daemon wrote 1 lines to the operator, want 2" | **84667721** |
| act-unserved | an action that the release stops serving | actions row | [act-unserved.patch](act-unserved.patch) | daemon (patch in supervise) | `^TestEachActAHeldRefreshsTellingNamesEndsTheHoldByItsOwnResult$`, run with `-timeout 150s`: the outside-a-turn moves to backlog and icebox wait in `awaitClaim` until the binary's deadline less 30 s | `refresh_hold_actions_test.go:127` "stop refused: the claim is idle/working (the claim's stale-plugin refresh is held)" (the controller's stop, both states); `:138` "the suspension in a turn left the role working (held false)" (the controller's suspension in a turn); `:142` "the suspension of the idle held role: … suspend refused" (the controller's suspension outside a turn); `:171` "the fresh session's suspension of the idle held role: suspend refused"; `:186`/`:187`, the moves to backlog and icebox, in a turn "left the role in a turn working (held false)", outside one "gave up waiting for implementer"; `:256` "`legion claims suspend` in a turn answered 409 … suspend refused" and `:260` "`legion claims suspend` of the idle held role answered 409 … suspend refused" (the operator's suspend); `:277` "`legion claims stop` answered 409 … stop refused" (the operator's stop, both states). Only the controller's fresh session in a turn passes: the telling does not offer that act there | **9516b601** |
| operator-route-unserved | an operator's command that the message names, no longer served | actions row | [operator-route-unserved.patch](operator-route-unserved.patch) | daemon (patch in api) | `^TestEachActAHeldRefreshsTellingNamesEndsTheHoldByItsOwnResult$`, run with `-timeout 150s` | `refresh_hold_actions_test.go:256` "`legion claims suspend` in a turn answered 404 {\"error\":\"no route\"}" (in a turn); `:260` "`legion claims suspend` of the idle held role answered 404 {\"error\":\"no route\"}" (outside a turn); subtests the operator's suspend, then resume | **9516b601** |
| fresh-in-turn | a fresh session taken in a turn | actions row | [fresh-in-turn.patch](fresh-in-turn.patch) | daemon (patch in supervise) | `^TestEachActAHeldRefreshsTellingNamesEndsTheHoldByItsOwnResult$` | `refresh_hold_actions_test.go:163` "the fresh session's suspension in a turn answered the suspension is held for the agent's turn to end, want the refusal of a claim in a turn" (subtest held in a turn/the controller's fresh session) | **9516b601** |
| operator-stop-ignored | the operator's stop no longer ends the hold | actions row | [operator-stop-ignored.patch](operator-stop-ignored.patch) | daemon (patch in supervise) | `^TestEachActAHeldRefreshsTellingNamesEndsTheHoldByItsOwnResult$`, run with `-timeout 150s` | `refresh_hold_actions_test.go:277` "`legion claims stop` answered 200 {… \"state\":\"idle\"/\"working\" …}, want 200 with the role retired and no process" (subtests the operator's stop, both states) | **9516b601** |
| operator-suspend-ignored | the operator's suspend-then-resume no longer ends the hold | actions row | [operator-suspend-ignored.patch](operator-suspend-ignored.patch) | daemon (patch in supervise) | `^TestEachActAHeldRefreshsTellingNamesEndsTheHoldByItsOwnResult$`, run with `-timeout 150s`: outside a turn the act's suspension is waited for until the binary's deadline less 30 s | `refresh_hold_actions_test.go:256` "`legion claims suspend` in a turn answered 200 … want 202 with the role in its turn and its suspension waiting for the turn's end" (in a turn); `:262` "gave up waiting for implementer: the act's suspension to let the process go" (outside a turn) | **9516b601** |
| fresh-no-condition | a fresh session named without its condition | L4a-d, L4e | [fresh-no-condition.patch](fresh-no-condition.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerOnlyPastTheLimit\|TestAHeldRefreshTellsEachKindOfRoleTheActsThatEndItsHold)$` | `refresh_hold_test.go:116` and `refresh_hold_kinds_test.go:204` "the telling's the actions that end the hold is not" (every subtest of both) | **f0432f1f** |
| acts-extra | a list of actions that names one that does not end the hold (the backlog move offered to a role its leave keeps) | L4a-d, L4e | [acts-extra.patch](acts-extra.patch) | daemon | `^TestAHeldRefreshTellsEachKindOfRoleTheActsThatEndItsHold$` | `refresh_hold_kinds_test.go:204` "the telling's the actions that end the hold is not" (the kept kinds) | **f0432f1f** |
| acts-missing | a list of actions that leaves out one that does (no stop offered) | L4a-d, L4e | [acts-missing.patch](acts-missing.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerOnlyPastTheLimit\|TestAHeldRefreshTellsEachKindOfRoleTheActsThatEndItsHold)$` | `refresh_hold_test.go:116` (the 4 classes) and `refresh_hold_kinds_test.go:204` (the kinds whose list names the stop) "the telling's the actions that end the hold is not" | **f0432f1f** |
| l4f-finished-tree | a telling that ends undelivered without the message or the alert: an owner its finished tree suspended (deliverNotice) | L4f, L4k | [l4f-finished-tree.patch](l4f-finished-tree.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerByAMessageAndAnAlertWhereItsDeliveryEndsUndelivered\|TestAHeldRefreshTellsItsOwnerAtEveryUndeliveredEndingOfANotice)$` | `refresh_hold_handoff_endings_test.go:164` "Dispatch message rows [] were queued on LEGION-1, want one" (subtests `L4f_…`, both controller modes); L4k `refresh_hold_handoff_inventory_test.go:177` "call no writeUnheardTelling: [deliverNotice at outbox.go:3016:10]" | **f0432f1f** |
| l4g-architect-ended | … a root architect that will not hold its role again (noticeAnswered) | L4g, L4k | [l4g-architect-ended.patch](l4g-architect-ended.patch) | daemon | as l4f-finished-tree | `refresh_hold_handoff_endings_test.go:164` "Dispatch message rows [] were queued on LEGION-2" (subtests `L4g_…`, both modes); L4k `refresh_hold_handoff_inventory_test.go:177` "[noticeAnswered at notice_exceptions.go:299:10]" | **f0432f1f** |
| l4h-no-architect | … no architect for the issue (deliverNotice's errNoticeUnroutable) | L4h, L4k | [l4h-no-architect.patch](l4h-no-architect.patch) | daemon | as l4f-finished-tree | `refresh_hold_handoff_endings_test.go:164` (subtests `L4h_…`); L4k `refresh_hold_handoff_inventory_test.go:177` "[deliverNotice at outbox.go:2907:10]" | **f0432f1f** |
| l4i-delivery-mode | … a refused delivery mode (noticeAnswered) | L4i, L4k | [l4i-delivery-mode.patch](l4i-delivery-mode.patch) | daemon | as l4f-finished-tree | `refresh_hold_handoff_endings_test.go:164` (subtests `L4i_a_holder_that_does_not_take_the_delivery_mode…`); L4k `refresh_hold_handoff_inventory_test.go:177` "[noticeAnswered at notice_exceptions.go:253:10]" | **f0432f1f** |
| l4i-grant-denied | … a denied NATS grant (noticeAnswered) | L4i, L4k | [l4i-grant-denied.patch](l4i-grant-denied.patch) | daemon | as l4f-finished-tree | `refresh_hold_handoff_endings_test.go:164` (subtests `L4i_a_forward_the_listener's_NATS_grant_denies…`); L4k `refresh_hold_handoff_inventory_test.go:177` "[noticeAnswered at notice_exceptions.go:262:10]" | **f0432f1f** |
| l4i-copies-spent | … spent copies (reholdNotice) | L4i, L4k | [l4i-copies-spent.patch](l4i-copies-spent.patch) | daemon | as l4f-finished-tree | `refresh_hold_handoff_endings_test.go:164` (subtests `L4i_copies_spent…`); L4k `refresh_hold_handoff_inventory_test.go:177` "[reholdNotice at notice_exceptions.go:575:10]" | **f0432f1f** |
| l4i-message-refused | … a refused message (finishRefused) | L4i, L4k | [l4i-message-refused.patch](l4i-message-refused.patch) | daemon | as l4f-finished-tree | `refresh_hold_handoff_endings_test.go:164` (subtests `L4i_a_message_the_listener_refuses…`); L4k `refresh_hold_handoff_inventory_test.go:186` "finishRefused's branch for a message the listener refused does not call writeUnheardTelling for the owner's notice row" | **f0432f1f** |
| l4i-rehold-finished-tree | … the finished-tree check at a re-hold (reholdNotice) | L4i, L4k | [l4i-rehold-finished-tree.patch](l4i-rehold-finished-tree.patch) | daemon | as l4f-finished-tree | `refresh_hold_handoff_endings_test.go:164` (subtests `L4i_the_finished-tree_check_at_a_re-hold…`); L4k `refresh_hold_handoff_inventory_test.go:177` "[reholdNotice at notice_exceptions.go:557:11]" | **f0432f1f** |
| l4j-suspended-owner | … a telling that waits on a suspended owner without the message or the alert (waitsOnSuspendedOwner) | L4j, L4k | [l4j-suspended-owner.patch](l4j-suspended-owner.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerWhoseClaimIsSuspendedByAMessageAndAnAlertAheadOfTheFence\|TestAHeldRefreshTellsItsOwnerAtEveryUndeliveredEndingOfANotice\|TestAHeldRefreshTellsASuspendedRootByAMessageAndAnAlertWhateverItsWakeDoes)$` | `refresh_hold_handoff_endings_test.go:410` "Dispatch message rows [] were queued" (all 4 subtests); `refresh_hold_handoff_endings_test.go:505`, the same words (all 8 subtests); L4k `refresh_hold_handoff_inventory_test.go:189` "deliverNotice has no check of an owner whose claim is suspended (waitsOnSuspendedOwner)" | **9a82add0, pod** |
| l4j-owner-copy-ended | the suspended owner's copy ended once the message and the alert are made | L4j | [l4j-owner-copy-ended.patch](l4j-owner-copy-ended.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerWhoseClaimIsSuspendedByAMessageAndAnAlertAheadOfTheFence$` | `refresh_hold_handoff_endings_test.go:420` "the owner's telling rows [], want both still waiting for the owner" (all 4 subtests) | **84667721** |
| l4j-exit-skipped | the write skipped for an owner its own exit suspended whose wake is due (`claimWake.resume`) | L4j | [l4j-exit-skipped.patch](l4j-exit-skipped.patch) | daemon | `^TestAHeldRefreshTellsASuspendedRootByAMessageAndAnAlertWhateverItsWakeDoes$` | `refresh_hold_handoff_endings_test.go:505` "Dispatch message rows [] were queued on LEGION-3, want one" (subtests its own exit, of an issue a wake reaches; its recorded session held by another claim; its session held by another claim and a start of it queued; while the project is paused); the out-of-workflow, controller, daemon and project-release rows pass | **9a82add0, pod** |
| no-message | no message (the writer queues the alert alone) | L4f-L4j | [no-message.patch](no-message.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerByAMessageAndAnAlertWhereItsDeliveryEndsUndelivered$` | `refresh_hold_handoff_endings_test.go:164` "Dispatch message rows [] were queued on LEGION-1, want one" (every subtest) | **f0432f1f** |
| no-alert | no alert (the message alone) | L4f-L4j | [no-alert.patch](no-alert.patch) | daemon | as no-message | `refresh_hold_handoff_endings_test.go:164` "refresh-held-alert rows [] were queued on LEGION-1, want one" (every subtest) | **f0432f1f** |
| sent-twice | a message or alert sent twice (the once-only mark dropped) | L4f-L4j, L4m2 | [sent-twice.patch](sent-twice.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerByAMessageAndAnAlertWhereItsDeliveryEndsUndelivered\|TestAHeldRefreshTellsItsOwnerByOneMessageAndOneAlertAcrossARunAgainAndARestart)$` | `refresh_hold_handoff_endings_test.go:164` "Dispatch message rows [2 4] were queued on LEGION-1, want one" (among them L4f and the re-hold finished-tree check); `refresh_hold_handoff_endings_test.go:167` "no once-only mark of the message and the alert of the telling under …" (the subtests that pass :164); `refresh_hold_handoff_alert_test.go:121` "Dispatch message rows [2 4 6] were queued on LEGION-9, want one" (L4m2) | **f0432f1f** |
| controller-copy | a telling also sent to the controller | L4f-L4j | [controller-copy.patch](controller-copy.patch) | daemon (patch also in record) | as no-message | `refresh_hold_handoff_endings_test.go:179` "1 publishes to the controller's role topic, want none: the controller gets no copy of a telling" (subtests L4f, L4g and the re-hold finished-tree check, both modes). The patch also puts `RefreshHeldNotice: ClassWake` back in `record/outbox.go`'s controller notice table; without it the outbox refuses the copy before the check | **c436752f, pod** |
| alert-no-role | an alert built with no held role | L4f-L4j | [alert-no-role.patch](alert-no-role.patch) | daemon | as no-message | `refresh_hold_handoff_endings_test.go:164` "the alert topic took 0 refresh-held-alerts of LEGION-1, want one" (every subtest) | **f0432f1f** |
| alert-other-start | an alert built with another start than the hold's | L4f-L4j | [alert-other-start.patch](alert-other-start.patch) | daemon | as no-message | `refresh_hold_handoff_endings_test.go:164` "the alert's summary is \"refresh-held-alert on LEGION-2, role implementer: 2026-12-18T…\", want \"…: 2026-12-15T02:00:00Z\"" (every subtest) | **f0432f1f** |
| l4l-owner-takes | a message or alert where the owner takes the telling | L4l | [l4l-owner-takes.patch](l4l-owner-takes.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerNoMessageAndNoAlertWhereTheOwnerTakesIt$` | `refresh_hold_handoff_endings_test.go:294` "Dispatch message rows [2] and 1 posts, want none" (all 4 subtests) | **f0432f1f** |
| l4m-dropped | a message or alert dropped on a failed first attempt | L4m, L4m1 | [l4m-dropped.patch](l4m-dropped.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerByAMessageAndAnAlertQueuedAgainAfterAQueueFailed$` | `refresh_hold_handoff_alert_test.go:92` "message rows [] and alert rows [2] after the failed run, want none" (both subtests) | **f0432f1f** |
| l4m-mark-apart | the mark committed apart from either row | L4m, L4m1 | [l4m-mark-apart.patch](l4m-mark-apart.patch) | daemon | as l4m-dropped | `refresh_hold_handoff_alert_test.go:92` "the once-only mark under legion-outbox:1 stands after the failed run, want it rolled back with the rows" (both subtests) | **f0432f1f** |
| l4m3-alert-behind-message | a message failure that holds back the alert | L4m3, L4m3a | [l4m3-alert-behind-message.patch](l4m3-alert-behind-message.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerByAnAlertWhileDispatchDoesNotAnswerTheMessage\|TestAHeldRefreshTellsItsOwnerByAMessageTriedAgainAfterDispatchRefusedTheCredential)$` | `refresh_hold_handoff_alert_test.go:138` "the alert topic took 0 alerts while Dispatch does not answer, want one" and `:177` "… while Dispatch refuses the credential, want one" | **f0432f1f** |
| l4m3-owner-behind-message | a message failure that holds back the owner's copy | L4m3 | [l4m3-owner-behind-message.patch](l4m3-owner-behind-message.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerByAnAlertWhileDispatchDoesNotAnswerTheMessage$` | `refresh_hold_handoff_alert_test.go:151` "the resumed owner took [], want the telling once" | **84667721** |
| l4m3a-credential-dropped | a credential refusal dropped | L4m3a | [l4m3a-credential-dropped.patch](l4m3a-credential-dropped.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerByAMessageTriedAgainAfterDispatchRefusedTheCredential$` | `refresh_hold_handoff_alert_test.go:173` "message rows [] after 1 refused posts, want the row kept to be tried again" | **c436752f, pod** |
| l4m4-no-error-line | a refused message with no ERROR line | L4m4 | [l4m4-no-error-line.patch](l4m4-no-error-line.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerByAnAlertWhereDispatchRefusesTheMessageForGood$` | `refresh_hold_handoff_alert_test.go:206` "the lines of the refused message row 2 are [… level:WARN …], want one at ERROR naming LEGION-9" | **f0432f1f** |
| l4m4-no-alert | a refused message with no alert | L4m4 | [l4m4-no-alert.patch](l4m4-no-alert.patch) | daemon | as l4m4-no-error-line | `refresh_hold_handoff_alert_test.go:210` "the alert topic took 0 alerts, want one" | **f0432f1f** |
| l4m5-alert-dropped | an alert dropped on a failed first attempt | L4m5, L4m6 | [l4m5-alert-dropped.patch](l4m5-alert-dropped.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerByAMessageWhileTheAlertTopicRefusesTheAlert\|TestAHeldRefreshTellsItsOwnerByAnAlertLineWhereNoAlertTopicIsSet)$` | `refresh_hold_handoff_alert_test.go:248` "alert rows [] and alerts taken [] while the topic refuses, want the alert row kept and nothing taken" (both subtests); `:298` "0 lines \"outbox alert finished undelivered\" of the alert, want one" | **f0432f1f** |
| l4m5-message-behind-alert | an alert failure that holds back the message | L4m5 | [l4m5-message-behind-alert.patch](l4m5-message-behind-alert.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerByAMessageWhileTheAlertTopicRefusesTheAlert$` | `refresh_hold_handoff_alert_test.go:245` "Dispatch took 0 messages while the alert topic refuses, want one" (both subtests) | **f0432f1f** |
| l4m5-owner-behind-alert | an alert failure that holds back the owner's copy | L4m5 | [l4m5-owner-behind-alert.patch](l4m5-owner-behind-alert.patch) | daemon | as l4m5-message-behind-alert | `refresh_hold_handoff_alert_test.go:251` "the owner's telling rows [1] while the alert is owed, want 0" (subtest no architect for the issue) | **f0432f1f** |
| l4m9-no-commands | the operator's commands left out | L4m9 | [l4m9-no-commands.patch](l4m9-no-commands.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerTheOperatorsCommandsForEachKindOfRole\|TestAHeldRefreshTellsItsOwnerTheOperatorByAnAlertOfARoleOnAnotherProjectsIssue\|TestAHeldRefreshTellsItsOwnerTheOperatorInTheLogWhereNoWorkflowRuns\|TestAHeldRefreshTellsEachKindOfRoleTheActsThatEndItsHold)$` | `refresh_hold_handoff_endings_test.go:235` "the message on LEGION-2 names the operator's commands [], want …"; `refresh_hold_test.go:659` (the alert of another project's issue) and `:767` (the log line) "the telling's the actions that end the hold is not"; `refresh_hold_kinds_test.go:227` "the line to the operator names the commands" | **f0432f1f** |
| l4m9-root-stop | the stop named for a tree's root architect | L4m9 | [l4m9-root-stop.patch](l4m9-root-stop.patch) | daemon | `^(TestAHeldRefreshTellsItsOwnerTheOperatorsCommandsForEachKindOfRole\|TestAHeldRefreshTellsItsOwnerTheOperatorByAnAlertOfARoleOnAnotherProjectsIssue\|TestAHeldRefreshTellsEachKindOfRoleTheActsThatEndItsHold)$` | the root subtests: `refresh_hold_handoff_endings_test.go:235` "the message on LEGION-1 names the operator's commands [… legion claims stop …]"; `refresh_hold_test.go:659`; `refresh_hold_kinds_test.go:227` | **f0432f1f** |
| root-from-record | root-ness read from the issue record alone | L4m9 | [root-from-record.patch](root-from-record.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerTheOperatorsCommandsForEachKindOfRole$` | `refresh_hold_handoff_endings_test.go:235` "the message on LEGION-9 names the operator's commands [… stop …]" (subtest L4h a root's architect on an issue no workflow record holds) | **f0432f1f** |
| l4m7-repeats | the de-duplication removed | L4m7 | [l4m7-repeats.patch](l4m7-repeats.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerByAMessageWithinDispatchsBounds$` | `refresh_hold_test.go:921` "the message at its largest … is one Dispatch refuses" (subtests a report that repeats one kind) and `:936` "the telling of a report of 6 kinds reads … (subagent, async-job, subagent, …" (subtest the report's kinds with repeats removed) | **f0432f1f** |
| l4m7-error-cut | the `FarSideErrorRunes` cut removed with a 40,000-character error | L4m7 | [l4m7-error-cut.patch](l4m7-error-cut.patch) | daemon | as l4m7-repeats | `refresh_hold_test.go:921` "the message at its largest (41368 bytes) is one Dispatch refuses: body block 1 (text) is 8922 characters over the 32000-character block limit" (all 4 bounds subtests) | **f0432f1f** |
| l4m8-no-alert | no alert for another project's issue | L4m8 | [l4m8-no-alert.patch](l4m8-no-alert.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerTheOperatorByAnAlertOfARoleOnAnotherProjectsIssue$` | `refresh_hold_test.go:649` "past the limit the outbox holds 0 refresh-held-alerts, want one" (both subtests) | **f0432f1f** |
| l4m10-no-line | no log line in a deployment with no workflow | L4m10 | [l4m10-no-line.patch](l4m10-no-line.patch) | daemon | `^TestAHeldRefreshTellsItsOwnerTheOperatorInTheLogWhereNoWorkflowRuns$` | `refresh_hold_test.go:761` "at the limit and a second the daemon wrote 0 lines to the operator, want 1" | **f0432f1f** |
| l4m10-repeated-line | a repeated log line | L4m10 | [l4m10-repeated-line.patch](l4m10-repeated-line.patch) | daemon | as l4m10-no-line | `refresh_hold_test.go:783` "the once-only marks of the telling and of outbox:7 are not both written", then `:785` "at a later decision the daemon wrote 2 lines to the operator, want 1". The patch leaves the tasks a line names unmarked, so the mark's check fails first and the repeated line follows | **f0432f1f** |
| line-before-commit | the no-workflow line written before the commit | L4m10 | [line-before-commit.patch](line-before-commit.patch) | daemon | `^TestADaemonWithNoWorkflowWritesNoLineForATellingItsStoreDoesNotCommit$` | `refresh_hold_test.go:837` "the daemon wrote 1 lines to the operator of a telling whose commit the store refused, want none" | **f0432f1f** |
| controller-report-hold | the background-work or missing-report hold applied to the controller | tester's row | [controller-report-hold.patch](controller-report-hold.patch) | supervise | `^TestReplacementHoldOfEachReading$` | `plugin_hold_test.go:106` "ReplacementHold(idle claim, {… Background:true Kinds:[async-job]}, error <nil>) = \"background\", want \"\"" (subtest controller-running) and `= "unreported"` (subtest controller-unreported); controller-idle and controller-turn pass | **f0432f1f** |

In the table, `\|` is Markdown's escape of `|`: drop the backslash when you copy a pattern.

Retired rows of the old set (`884d7f88`, made for `f27333cd`), whose controller copy spec v7
removed: the "without the hand-off" forms of `l4f-finished-tree`, `l4g-architect-ended`,
`l4h-no-architect`, `l4i-delivery-mode`, `l4i-grant-denied`, `l4i-copies-spent`,
`l4i-message-refused`, `l4i-rehold-finished-tree` and `l4j-suspended-owner` (the ids are reused
above for the rows of the message and the alert), and `l4l-no-enqueue`, `l4l-no-alert`,
`l4l-repeat-alert`, `l4l-wait-unregistered`, `l4l-wait-gone`, `l4l-wait-heldback`, `l4l4-every`,
`l4l6-alert-drops-copy`, `l4l10-copy-behind-alert`, `l4l7-mark-before-taken`,
`l4l8-no-alert-refused`, `l4l12-no-alert-failed-publish` and `owed-alert-dropped`.

The command the tester runs for each row, from the repository's root:

```sh
git apply mutants/<id>.patch && (cd packages/daemon && go test -count=1 -run '<pattern>' ./internal/<pkg>); git apply -R mutants/<id>.patch
```

`run.sh` runs them all with their checks: `bash mutants/run.sh` for every row, or
`bash mutants/run.sh <shard> <shards>` for one share of them, or `bash mutants/run.sh <row id>...`
for the rows named.
