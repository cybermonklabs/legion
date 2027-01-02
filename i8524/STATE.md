# INFRA-8524, the daemon's part: where it stands

Written 2027-01-02, 05:35Z. The pod's disk goes with the migration today. Everything needed to go on is on the branches below.

## Branches

- `legion/INFRA-8524-daemon` at 876c1a546: pull request #22269 (draft), the state lane and the worker lane.
- `legion/INFRA-8524-daemon-sessions` at f2b58ad1d: session read and stop, pull request #22571 (draft). It is built on eec67909b of #22472 plus the commits of #22269.
- `scratch/INFRA-8524-lanes-with-rights` at 9afcbfd1e: #22269 merged with #22220, with the three texts that the two together make untrue already corrected (`packages/envoy/ARCHITECTURE.md`, `docs/site/src/content/docs/dispatch/envoy.md`, `packages/daemon/internal/intake/auth_service_grant_test.go`). Take these texts for the real merge.

## Order

#22220, then #22269. The sessions' pull request needs #22269 and #22472 on `main`. Each should be on `main` before 4 January 04:00Z. Then write its merge commit on INFRA-10219.

## Proven

- #22269 at 876c1a546: every lane test, the boot event test and both wait tests pass in the ordinary shards (`legion-rt-z2gnn`; its 34 red targets are special-purpose targets that the filter made run these tests without their database or tools).
- #22269 at 18b49ad3e: store check 38 of 38 (`legion-rt-q4gcm`), the daemon's test parts 27 (`legion-rt-ch5md`).
- #22269 at ae8fdd50a: record, store, notify, publish, migration rollback, Gazelle, changelog (`legion-rt-htfj8`).
- #22269 with #22220: both tests of the daemon's rights pass, shards 61 and 70, and `intake_test` (`legion-rt-fvfd7`). Without #22220 both are red (`legion-rt-sk5sw`).
- Sessions at f2b58ad1d: `notify_test`, Gazelle, changelog (`legion-rt-f2pdw`); the daemon's session tests in every ordinary shard (`legion-rt-8tbcp`, 6 special-purpose targets red because of the filter); three deliberate faults each turn their test red (see `body-b.md`).

## Open

- Settled: the eleven other failures of the daemon's suite at 18b49ad3e (`legion-rt-sk5sw`). Each test ran in 26 ordinary shards at 876c1a546 (`legion-rt-trx78`) and in 42 at the base 6c544c329 (`legion-rt-l49cw`); both Jobs were stopped after that.
  - Ours, red every time at the head and green every time at the base: the two tests of the daemon's rights. They need #22220.
  - `main`'s, red every time at both, green in the suite on PR B's newer base: `TestAForgedDispatchEventAppliesNothing`, `TestAParkedTaskEndWhoseIssueIsGoneComesBackWithoutStoppingTheBootAndRunsAsAnyEndOfAGoneIssue`, `TestParentMoveOfADoneIssueKeepsTheCloseReadFailure`, `TestStateEventsGolden`, `TestTheDaemonEndsAnExpiredOrARefusedNotice`, `TestTheGoalCheckFollowsTheRootsLifecycle`.
  - By chance, green every time at both: `TestTheOwedPassTimer`, `TestAClaudeCodePodMadeBeforeTheStateReadCredentialIsReplacedByAFloorRound`, `TestAPersonCanStopAReopenedRootDuringItsArchitectsTurn`.
- The daemon's whole suite at f2b58ad1d: 157 of 159 targets pass (`legion-rt-cxjvk`). Only the two tests of the rights are red, in shards 80 and 88, until #22220 is in. None of the other nine is red there.
- #22269's whole suite has to pass at its final head, after the merge of `main` with #22220.
- Both descriptions are up to date; `body.md` and `body-b.md` are their sources.

## How to run

`"$LEGION_REMOTE_TEST" --ref <full pushed commit> --bazel <label>`. Name ordinary shards (`:daemon_test_shard_61`) and give no `-test.run` filter on `:daemon_test`. `fails.py <log>` names the failed tests of each red target.

## Review of PR B (#22571), 2 January 06:10Z
- INFRA-7344's reviewer (`01a2d1d8-92e9-789d-bc6a-daa8c4696f3f`, role topic `notifications.role.legion-infra-infra-7344-reviewer`) read f2b58ad1d and gave four points. All four are fixed in one commit, `17951a4f7467ed3629d8bb09c503ecc3f529a82c`, and answered on Envoy.
- PR B is now TWO commits to carry onto `main`: f2b58ad1d and 17951a4f7.
- The approval comes at the head after #22269 and #22472 are in: name that head to the reviewer.
- body-b.md here is ahead of the description on GitHub: put it there with the final results.
- #22472 at b6191e1f6 leaves the forms of both calls as they were.
- Jobs at 17951a4f7: `daemon_test_shard_1` with a filter on the daemon's stop tests passed in 5.6 s (`builds/legion-rt-qhz8h`; its log does not name the tests that ran), and `notify_test`, Gazelle and changelog passed (`builds/legion-rt-njcqm`). The reviewer has no finding open at this head.
- 06:33Z: #22220 (eb7f9dc0f) and #22472 (b6191e1f6) are approved and not yet merged.

## Trial merge on today's main, 2 January 06:50Z
- #22269 and #22571 conflict with `main` (GitHub says so too). Cause: #22498 moved the first-attempt time from the claim to the first publish. Only notices read that time, and the lanes never wrote it on `main` either.
- `scratch/INFRA-8524-lanes-on-main` at `2c88bd6f5102035282901a430ea8776d04f00325`: main 81aa4dd52 + #22220 (eb7f9dc0f) as one commit 60e2696c9 + PR A (876c1a546). It settles every conflict. For the real merge, take these files from it: `packages/daemon/internal/record/store.go`, `packages/envoy/ARCHITECTURE.md`, `docs/site/src/content/docs/dispatch/envoy.md`, `packages/daemon/internal/intake/auth_service_grant_test.go`.
- Jobs at that commit: `job-main-suite.log` (the daemon's whole suite) and `job-main-rest.log` (record, store, store check, notify, intake, publish, Gazelle, changelog).
- With PR A in place, #22472 (b6191e1f6) and PR B (17951a4f7) merge onto it with no conflict.
- I am now subscribed to #22220, #22472, #22269 and #22571. I was not before.

## First suite on the trial merge, and the second one (2 January 07:45Z)
- At 2c88bd6f5: the other tests 69 of 69 (`builds/legion-rt-68fl7`); the daemon's suite 150 of 160 (`builds/legion-rt-kzgcr`). Both tests of the daemon's rights are green with #22220. Eleven tests are red in ten targets:
  - Seven are `main`'s task-end and first-attempt tests. #22783 (0fc78673d, on `main` at 07:26Z) repairs them.
  - Three ran out of their target's time: `TestTheModelsFailedArchitectsAndTheirRetriesComeToRest`, `TestASettlementLeavesTheApprovalOfAnotherRunOrTree`, `TestTheEndOfAWorkersWaitReachesAStoppedWorkerOnceItIsRetried`.
  - Open: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost`, "received 2 notices, want 1". PR A does not touch its path by reading. Measured now, 120 runs each: with PR A `job-twice-with.log`, without `job-twice-without.log`.
- New trial merge: `scratch/INFRA-8524-lanes-on-main-2` at `0a630e71627703a8b9f0679900cfecd06e03557f` = main a81f3478b + #22220 as 490b08152 + PR A, with the same changes as before. Take the settled files from it. The whole suite runs there now: `job-main-suite-2.log`.
- Settled, 07:50Z: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost` is red on `main`, not through PR A. At 490b08152 (main + #22220, without PR A) it failed in 120 of 120 runs. INFRA-9239 saw the same on `main` alone. Open repairs: #22731 and #22864. Nothing to do here.
- Other open repairs of `main` that can show as red in `job-main-suite-2.log`: #22820 (the outbox's clock), #22920 (a refused close's new request), #22876 (the news tests' words).

## Second suite, 08:25Z
- At 0a630e716 the daemon's suite passes 164 of 167 (`builds/legion-rt-f8vzw`). Red: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost` (also 120 of 120 with PR A, 120 of 120 without), `TestAnAgentReadsEachPieceOfNewsOnceInItsNewestWords`, `TestOneOtherWordInTheTreeLeavesAWrittenTextAlone`. All three are `main`'s: repaired by #22731 (08:02Z) and #22876 (07:59Z).
- Third trial merge: `scratch/INFRA-8524-lanes-on-main-3` at `58a657c7a09b3bfa96fcaa164b651d3db906b2dc` = main 617ea8c8d + #22220 as 49dbaab53 + PR A. Same changes of PR A. Take the settled files from it. The three tests and the two tests of the rights run there: `job-last-red.log`.
- #22220: approved, green, CLEAN, in no queue. I asked the controller at 08:30Z to have it merged.
- #22472: approved, `ci` red since 06:33Z at `TestTheLogLacksTheNewestList/the_log_is_lost_twice_within_the_hour` (94 s where 60 s is allowed). Told the controller.
- Next: give the third trial merge to PR A's reviewer (`01a29eba-3aaf-75d6-88a3-2db9cb261c38`) to read ahead, once those tests are green.

## 08:40Z
- At 58a657c7a the five tests pass (`builds/legion-rt-b4cxp`). PR A's reviewer has that commit to read ahead, as `git diff 49dbaab53 58a657c7a`. When the real merge is made, name them the new head and its difference from 58a657c7a.
- The controller (08:26Z): #22220 goes with the merge train's group 4, on `main` about 10:00Z to 11:00Z, and the controller sends me the merge commit. The controller repairs #22472 itself, and keeps early morning of 3 January for it.
- The real merge, also from a new pod: check out `legion/INFRA-8524-daemon`, merge `main`, take the four settled files from 58a657c7a (store.go, the two guides, auth_service_grant_test.go) unless `main` changed them since, compare `git diff <main> <merge>` with `git diff 49dbaab53 58a657c7a`, push once, run the whole suite with `run.sh`.
- #22269 has no reviewer: INFRA-7350's reviewer is stopped since 04:04Z. I asked the controller at 08:40Z to assign INFRA-7344's reviewer. Once assigned, send that reviewer what stands above to read.
- `body-final.md` is #22269's last description. Fill in @HEAD@, @SUITE@, @SUITEJOB@, @REST@ and @RESTJOB@. The caller census was repeated at 58a657c7a: no new sender, and one new recorder of the route, in the table.

## Review of PR A (#22269), 09:10Z
- INFRA-7344's reviewer (`01a2d1d8-92e9-789d-bc6a-daa8c4696f3f`) reads #22269, as the controller decided. The architect assigns the pull request only just before the submission: name the architect the final head then.
- First finding, fixed in `edd7e1984188cc7c1d4e35e8aecf7a53798d36c7` (the head of #22269): a lane message that is too large ends its row, in both lanes. The boot test reads `state_published` in place of the listener. No path found on which a message is lost or counted twice. The two audits still run.
- Trial merge with the fix: `9973397b8d10472b9598fd6728dd03ab67201f53` (`scratch/INFRA-8524-lanes-on-main-3`). For the real merge, take the four settled files from there.
- Jobs: `job-large-red.log` (1f38036e4, the tests without the fix, has to fail) and `job-large-green.log` (9973397b8). Send the reviewer the result.

## Second answer of the reviewer, 09:12Z (7da4064452791d5ed62029912cc03d15), done in `f3e9b19615dd051b0a3a0e0674a9a20d16ab6657` (the head of #22269)
- Five texts, the test `TestAStateRowSentAgainWithMoreRowsIsStoredAgain`, `phaseOf` deleted, `publish.ParseNonce` in the nonce test.
- Trial merge: `2dcb0b0425aa0555d71ddc436de1570713861472` (`scratch/INFRA-8524-lanes-on-main-3`). `52029afcb` before it holds conflict markers: do not use it. The real merge takes `packages/envoy/ARCHITECTURE.md` (the login's sentence of #22220, then my two) and the worker row of `daemonGrantCalls` ("by a plain JetStream publish") from there. `main` changed `packages/envoy/ARCHITECTURE.md` and `docs/.../dispatch/envoy.md` after the trial's base, so settle those two again.
- Left for #22571: `alertLane` holds a lane for up to 5 s for each message while the alert topic hangs (`retryUntilApplied` in `workflow_boot.go` is the pattern).
- Jobs: `large-red` (1f38036e4), `id-red` (7745f856b, has to fail), `large-green` (9973397b8), `lanes-green` and `rest-green` (2dcb0b042). If the pod was replaced before their results, start them again: `pick.sh` and `run.sh`.

## 14:12Z
- Reviewer: no open finding on #22269 at f3e9b1961. For the submission they need: the difference of the real merge from 2dcb0b042, each new test red without its fix and green with it, the two tests that wait for #22220 green, the vets and the changed packages' tests green at that head.
- Jobs, all as they should be: red `legion-rt-dm8zs`, `legion-rt-sq98m`; green at 2dcb0b042 `legion-rt-lpd7l` (lanes), `legion-rt-x6k8w` (the rest, 21 of 21).
- #22220 was still open at 14:12Z; the controller is asked. The real merge: `real-merge.sh <main>`. It carries the trial's change and had no conflict on main b8100733a with #22220.
- #22472's head 44a1431c2 is a merge of main alone: nothing to change in #22571.

## 14:20Z
- The controller: #22220 comes with the train's next landing (READY only at 14:07Z). It sends the merge commit. Then `real-merge.sh <main>`, and compare that main with `161690f9dd16` (the suite's main): run again only the tests that the changes in between reach.
- Whole suite and the other suites run at `b99a7ac310362fe986c370e94483984741cb830b` (`scratch/INFRA-8524-lanes-on-main-4`): `job-suite-4.log`, `job-rest-4.log`.
- #22571 on that tree with #22472: `73b5b925121e268f0440515f6f200f909f7aec69` (`scratch/INFRA-8524-sessions-on-main`), three commits: f2b58ad1d and 17951a4f7 carried, and the new one, "an alert topic that hangs holds up no lane". Its test without the change: `b3af9b255` (`scratch/INFRA-8524-alert-red`). Jobs `alert-red` (has to fail) and `alert-green`. Cherry-pick these three onto main when #22269 and #22472 are there.
