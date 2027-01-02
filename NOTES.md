# INFRA-10568: working notes of the implementer

- `INFRA-10568/scratch-first`: the first change (the range of scratch-g9 on main, without the 16 files).
- `INFRA-10568/scratch-last`: the last change, on top of the first (the 16 files, the remaining `/api/v1` lines, the address helpers).
- `INFRA-10568/scratch-all-joined`: the whole range joined with main of 2 January, 03:50Z.

Files that had a conflict when the range was joined, in the first change: check_states_live_done_reads_checks, check_states_live_github,
check_states_live, checker_wait (deleted on main), composed_workflows_live, done_by_checks_rig, done_by_checks, handoff_report_live (deleted on main),
issue_stop_live, outbox_scratch_dispatch, owner_steps_rig, person_handover_scratch_dispatch, plan_one_plan, plan_roles, rig_daemon_pane_live,
step_records_rig, task_backlog_reopen, tasks_live, tasks_release_rig. In the last change: composed_workflows_outside_live, dispatch_broker_live,
dispatch_broker_controller_live, step_models_live. Changed by the join without a conflict: late_count_recovery (the issue is read on each step).

Lines that stay on `/api/v1`, with the reason:
- Kubernetes or a Go import: cmd/legion/controller_exec, caller_records_boot, claude_plugin_layout_slots, podupdate_scoped_retention, runtime/sandbox/probe, actors/substrate/grpc.
- composed_workflows_v87_copy_live, composed_workflows_v87_preplan_writer_live: they drive the archived Dispatch of 0031d91331, which serves no `/api/v2`.
- composed_workflows_capture: the file runs in the archive of 4803fa099a; the text names the calls of that build's own helpers.
- scratch_dispatch_lines, role_holders_real_sessions_live: recorded log lines in testdata.
- store/plan_ratings_way_back, store/step_variant_way_back: recorded error texts.
- earlier_release_scratch_dispatch: SQL that puts a key on the route of the earlier release; no call.
- default-repository (architect_world_live, goal_context_recovery_live, project_release_kind_live, provider_capacity_native_slot): INFRA-10470.
- INFRA-10463's pull request 22098: late_count_http_deadline, late_count_recovery, step_model_legacy_delivery, outbox_core_outage, internal/dispatch.

An address helper must not be used in a file that runs in an archive: composed_workflows_capture, composed_workflows_v87_{plan,preplan,seal}_writer_live, composed_workflows_v87_chain_live.

## Runs of 2 January, from 04:20Z (remote Jobs, class build-nosandbox-spot)

- First change 60b834eae6: daemon_test in pod legion-rt-4q2kt-sbv4n; the part targets (bin/labels.sh) in legion-rt-6l28x-xwlbx.
- Last change 453d5c19b6: daemon_test in legion-rt-8h9nc-wpm5l; the part targets in legion-rt-c8pc6-jgkvp; live scripts (live.sh) in legion-rt-zlddr-q84t9;
  broker proofs and //:gazelle_test (labels-broker.txt); the composed tests that no target selects (composed.sh).
- `scripts/proof-selection.tsv` says which live test a Bazel target runs; proofs.py lists them for a diff.
- Gazelle cannot run in this pod (linux-sandbox ioctl); //:gazelle_test on the remote runner checks the same.
- INFRA-10463's #22098 is approved at 3f45a00c77 and merges cleanly with both changes.
- From 04:40Z on 453d5c19b6 (same tree as the last change 38d2c414aa): live.sh and composed.sh run again with `--pr-base main --omp`, in the Job's own TMPDIR (/work is not writable for uid 1000).
- The bodies of the two pull requests are drafts in pr-first.md and pr-last.md; FILL marks what the runs must give.
- 04:50Z: both changes stand on main 454c76d704 (has #22054, #22098 and the repair #22244): first 3c8494a1eb, last f10d9794c2. bin/all.sh runs every target of labels.txt for each (first-all, last-all).
- On the older base, first 60b834eae6: run 20270102T042012Z-60b834eae6e4-a7d2, all part targets passed but composed_workflows_test, which main's migration 20270101135900 broke (repaired by #22244).
- Asked the architect (04:55Z) whether the last pull request may open without waiting for INFRA-10463's next one: one conflict, in dispatch_board_test.go, against their snapshot f6b5b1a6e1.
- 05:05Z: daemon_test and composed_cancel_last_task_test were red by my change: POST /api/v2/artifacts/{id}/edits refuses a block delete without the document's token (428, since #20911). Repaired in four places. New heads: first a26e820c3b (scratch-first), last 2aaf30800f (scratch-last). Vet clean. Runs started: first-all2, last-all2 (all targets), last-size (plan-task-size.sh), last-late (late-completion.sh).
- Architect's answer (plan v4): open the last pull request as soon as its tests pass, from legion/INFRA-10568 with base INFRA-10568/first, ready for review. When the first has landed, set the base to main and join main; where main has the first one's text, keep the last one's.
- Control: composed_workflows_test on main d61a40279a without the change fails at migration 20270101135900 too (base-composed.log), so the earlier red of that target was main's.
- Size proof: its guide could not build schema 18 on today's main (image.link, since 26). Recipe corrected in scripts/e2e/docs/plan-task-size.md, a docs commit on top of 2aaf30800f. Run again as last-size2.
- check-states.sh reached its limit at 453d5c19b6. Runs last-states (2aaf30800f) and base-states (main 454c76d704) decide whether the change did it.
- late-completion.sh at 2aaf30800f (merged with main): exit 0, 503 s. Run 20270102T045112Z-2aaf30800f1b-c55a
- 05:04Z: first-daemon (older head 60b834eae6) ended: one failure, TestCarrierAuthoredPlanCancellationStoresItsReasonInDispatch (shard 110), the block delete repaired at a26e820c3b.
- 05:04Z: last-composed (453d5c19b6, merged with main) ended: all passed but TestQualifiedReferencesAcrossTwoDispatchBuilds (needs LEGION_E2E_QREFS_OLD_DISPATCH and _OLD_ROOT) and TestComposedWorkflowReturnLifecycleLive (4 cases wait 5 minutes for issue.pull_request_attribution_changed, one is refused PLAN_INPUT "no task checks work"). Control on main 454c76d704: base-cycle.

## Runs that can outlive this pod (written 05:10Z)

Read a finished run: `gcloud storage cat gs://theorem-build-io/out/legion/<run>/pod.log | tail -80`. Its last line is LEGION_REMOTE_TEST_EXIT=<code>. Move of the pod: about 09:30Z or 11:05Z; everything on GitHub by 08:45Z.

- last-daemon: 20270102T042334Z-453d5c19b646-4d36
- last-live: 20270102T043346Z-38d2c414aa40-a549
- first-all2: 20270102T044847Z-a26e820c3bf2-f4ed
- last-all2: 20270102T044847Z-2aaf30800f1b-ca13
- last-states: 20270102T045803Z-2aaf30800f1b-865d
- base-states: 20270102T045805Z-454c76d70479-0032
- last-size2: 20270102T050145Z-2aaf30800f1b-5283
- base-cycle: 20270102T050534Z-454c76d70479-79a0
- 05:08Z: last-daemon (older head 453d5c19b6): Executed 159 out of 159 tests: 157 tests pass and 2 fail locally. Both failures are the block delete, repaired at 2aaf30800f.
- 05:10Z: last-size2 (corrected recipe): the version-16 build's steps pass, then today's Dispatch refuses that build's database ("migrations refused": baseline #20938 needs release legion-envoy-v91.0.0 in between). So plan-task-size.sh cannot pass on main, with or without this change. last-size3 runs the same proof with the version-18 build as LEGION_E2E_SIZE_V16_BINARY (bin/size18.sh) to run the moved calls.
- 05:11Z: control base-states: check-states.sh fails on main 454c76d704 without the change. One row fails, "named", at stored-set: Dispatch names checks [k6 k1] on acme/legion#220, want [k6]. Compare last-states with this.
- 05:12Z: last-states (2aaf30800f) ended: the same 39 rows as on main, 36 ok, only `named` (and the summary lines) FAIL. The change did not break check-states.sh.
- 05:13Z: last-live ran check-states (see above), goal-context-reader, goal-context-recovery, handoff-records (all three pass). left-session-claims fails: three cases wait 300 s. first-message-receipt, -phase, -scope and goal-check-live --stage-only stopped at the setup (pinned listener commit without its files in the Job's checkout). bin/five.sh repeats these five on 2aaf30800f (last-five) and on main (base-five).
- last-five: 
- base-five: 
- last-size3: 20270102T051115Z-2aaf30800f1b-65ff
- 05:15Z: last-size3 passed: plan-task-size.sh with the version-18 build as the oldest, 44 s, run 20270102T051115Z-2aaf30800f1b-65ff.
- last-five: 20270102T051420Z-2aaf30800f1b-3c31
- base-five: 20270102T051422Z-454c76d70479-6c06
- 05:20Z: last-live ended. role-holders-real-sessions fails at 1d-a-role-the-daemon-starts-is-listed (waits 3 min for a task claim), left-session-claims fails in three cases (Legion did not start the planning). Controls on main: base-five (left-session-claims among them), base-holders .
- 05:25Z: first-all2 has one failure so far: daemon_step_models_chain_test ran out of its own 55 s budget ("the-chain failed and spent the test's budget of 55s"). It passed four times before with these changes, in 32 to 48 s. first-chain (a26e820c3b) and base-chain (main 454c76d704) run that target alone.
- about 05:28Z: last is now 6f445f7fea77bffefa9ca8fb9bf2ed5645ca5fe2 (one commit on 80a4ddf3f1): scripts/e2e/goal-context-reader.ts, which goal_context_reader_live_test.go runs, reads its own two documents at /api/v2. Its other three /api/v1 lines mirror packages/pi-shared/src/goal-context.ts (product code, still /api/v1: tell the architect). last-reader runs that proof on it.
- first-message-receipt.sh fails at rig_live_test.go:484 "dispatch_token_file names a file that could not be read" on last (last-five) AND on main (base-five): not this change.
- base-holders = control of role-holders-real-sessions.sh on main 454c76d704. role-holders on last fails at 1d-a-role-the-daemon-starts-is-listed.
- base-holders: 20270102T052237Z-454c76d70479-6e87
- first-chain: 20270102T052316Z-a26e820c3bf2-a66b
- base-chain: 20270102T052317Z-454c76d70479-f41d
- last-reader: 
- about 05:29Z: packages/pi-shared/src/goal-context.ts is INFRA-10464's move (its table: dispatch://INFRA-10464/comment/27b5ca65-b6db-465f-b63a-a96b223eb9ce); nothing to raise. Both heads merge cleanly onto main 27891442ab, no new /api/v1 line there.
- between 05:31Z and 05:34Z: daemon_step_models_chain_test fails on main 454c76d704 alone (base-chain, run 20270102T052317Z-454c76d70479-f41d: "did not hold its 5 records, each ended, within 30s: planner record still running"), and on last-all2 with the same words: NOT this change. first-all2 failed there by its 55 s budget. It passed with the change on main d61a40279a (4 runs).
- first-message-phase.sh fails on last-five and on base-five too (126 s and 119 s): compare the lines when the runs end.
- between 05:31Z and 05:34Z: chain-before (parent of 12f49adb41) and chain-at (12f49adb41 = #22009, dispatch steps reads the runs in one request) look for the change that broke daemon_step_models_chain_test on main. Report it on INFRA-9769 when they end.
- between 05:31Z and 05:34Z: base-cycle ended: TestComposedWorkflowReturnLifecycleLive fails on main 454c76d704 in the same five cases with the same words (four wait for issue.pull_request_attribution_changed, standalone-planner gets 400 PLAN_INPUT): NOT this change.
- 05:34Z: first-chain FAILED (57.2 s, alone), as base-chain on main. first-message-scope.sh fails on last-five and base-five.
- Files in the first change whose proof is open: left_session_claims_live_test.go only. role_holders, return_lifecycle and step_models are in the last change.
- 05:38Z: base-holders ended: role-holders-real-sessions.sh fails on main 454c76d704 at the same line (1389, task claim on ...-57 not started in 3 min): NOT this change.
- 05:39Z: last-reader passed at 6f445f7fea (goal-context-reader.sh exit 0), run 20270102T052853Z-6f445f7fea77-89af. goal-check-live.sh --stage-only fails on last-five and base-five.
- 05:40Z: goal-check-live.sh --stage-only stopped on both commits because LEGION_E2E_GH_HELP_PATH was not set (my setup, not main). last-goalcheck runs it at 6f445f7fea with /usr/local/libexec/gh-real: run 20270102T054003Z-6f445f7fea77-3ac0
- 05:42Z: last-goalcheck had no gh (the runner removes it). last-goalcheck2 downloads the pinned gh 2.106.0: run 20270102T054240Z-6f445f7fea77-ba0b
- 05:44Z: cause of the chain failure on main: #22009 (chain-before 470c3f87a6 passed, run 20270102T053234Z-470c3f87a6f4-0322; chain-at 12f49adb41 failed, run 20270102T053236Z-12f49adb41ec-61df). Reported: dispatch://INFRA-10468/comment/4e49b293-92c2-43e5-bb04-a7eb857b6f4c, its architect told.
- 05:47Z: first-all2 ENDED at a26e820c3b: 182 of 183 pass, last-all2 ENDED at 2aaf30800f: 182 of 183 pass; the one failure in each is daemon_step_models_chain_test (broken on main by #22009).
- The architect (05:45Z): (1) the "map" read of composed_workflows_qualified_refs_live_test.go goes to /api/internal/issues/{key}/map: done, it goes to the checkout's own build; last is now a9259afe8a700945b769b04cc0c0f5f9f1b679d6. last-qrefs runs that test with the older build c53f728e1e. (2) name in the last description every check removed because its /api/v2 twin stands beside it. A third pull request comes later: do not start it.
- last-qrefs: 
- 05:49Z: FIRST PULL REQUEST OPEN: https://github.com/cybermonklabs/legion/pull/22551, head a26e820c3bf24d8b2d87bcd2b190f3a7d10b87fe, base main, linked on the issue. Its body still says left-session-claims.sh is open: write the result of base-five there.
- 05:50Z: the architect read #22551 and sent it to INFRA-10463's reviewer. Its approval waits for left-session-claims.sh on main (base-five). When it ends: write the result into the body of #22551 and send the architect one line: the commit of main, and whether the same three cases fail at the same lines. If main passes: find the cause first, push the repair to INFRA-10568/first. Push nothing else there.
- last.md still has @@GOALCHECK@@, @@QREFS@@, @@LEFT@@, @@LASTHEAD@@, and its Not proven names TestQualifiedReferences… (rewrite it by last-qrefs).
- 05:50Z: go vet of internal/daemon (e2e and plain) is clean at a9259afe8a.
- 05:50Z: last-goalcheck2 PASSED at 6f445f7fea (goal-check-live.sh --stage-only, 349 s), run 20270102T054240Z-6f445f7fea77-ba0b. Open: last-qrefs, last-five and base-five (left-session-claims).
- 05:52Z: LAST PULL REQUEST OPEN: https://github.com/cybermonklabs/legion/pull/22562, branch legion/INFRA-10568, base INFRA-10568/first, head a9259afe8a700945b769b04cc0c0f5f9f1b679d6. Plan v5: our own reviewer reads both. Hand off as soon as left-session-claims.sh on main is explained in both descriptions; write last-qrefs later if it runs longer, one line to the reviewer.
- 05:53Z: base-five ENDED: left-session-claims.sh fails on main 454c76d704 in the same three cases at lines 137, 159 and 178: NOT this change. Both bodies updated. NEXT: read CI of both once, then handoff_complete with head a9259afe8a700945b769b04cc0c0f5f9f1b679d6. last-qrefs is the only open run.
- 05:54Z: architect told about left-session-claims; handing off at a9259afe8a. After it: write last-qrefs into the body of #22562 and send the reviewer (notifications.role.legion-infra-infra-10568-reviewer) one line.
- 06:00Z: HANDED OFF at a9259afe8a. last-qrefs FAILED before any moved line: the older build c53f728e1e reads the table search_builtin_ranking, which #19958 (1 January) deleted, so that test cannot pass on main either. Branch INFRA-10568/scratch-qrefs (not for merging) puts the table back and adds TestScratchMapAtBothAddresses; run last-qrefs2 runs both. Then: write the result into #22562 and one line to the reviewer.
- 06:03Z: last-qrefs2 at b022c6144f (scratch-qrefs): run id: gcloud storage ls gs://theorem-build-io/out/legion/ | grep b022c6144ff5

## Review round of 2 January (written 06:25Z, from `date -u`-stamped runs)

- State: #22551 (head a26e820c3b) and #22562 (head a9259afe8a) are open and in review. The reviewer's points: pull/22551#issuecomment-8300523502 and pull/22562#issuecomment-8300523750. All of them are right.
- The answer for #22551 is on `INFRA-10568/scratch-first` at 5c1a12f0d4: the three code fixes (58e1eda760) and the merge of main 33a246ccc7. One conflict, in scripts/e2e/docs/approved-version-news.md: the `/api/v2` addresses stay.
- #22562 takes that head by a merge; then `INFRA-10568/scratch-last`. Its body needs: the result of the two-build run, the reason of the four default-repository lines (PATCH /api/v2/projects/{key} with default_repository is the successor; INFRA-10470 moves them), and six helpers, not five (stepTasksPath).
- CI's "Larger package tests" on #22551 (run 53256256914, merged with main 05d81a8b1c) was red in shards 20, 21, 65, 103, 112 beside the chain test. Only shard 65 (TestBlockedIssuesAreNotStartedAgainstScratchDispatch) is in a file this change touches: every call was answered, and the daemon did not hand a child over after its root closed. main changed the retro after the close in between (#20618). Controls: red-main-a/b (main 05d81a8b1c) against red-first-a/b (5c1a12f0d4).
- Two-build proof (TestQualifiedReferencesAcrossTwoDispatchBuilds): the older build c53f728e1e cannot start on today's main, because #19958 deleted search_builtin_ranking. With the table put back (scratch-qrefs b022c6144f) it starts, and its own writes answer 500, SQLSTATE 42703: main has deleted columns it uses (#21907 dropped events.published_at). Its calls were on `/api/v2` before this change. The map answers the same 267 bytes at /api/v2 and /api/internal (TestScratchMapAtBothAddresses passes there).
- Next change of the issue (R4, plan block final-addresses): the same implementer prepares it on INFRA-10568/scratch-final, on top of legion/INFRA-10568, and opens no pull request until #22562 has merged.

## R4, the next change (branch INFRA-10568/scratch-final, on top of 2945402b0f)

- 7c01ea192d: step-tasks and role-holder-session-set are read at `/runs`. Vet is clean. Its run of all 66 labels is final-all1; compare with last-all3, which has the same base.
- PUT /issues/{key}/claim in left_session_claims_live_test.go waits: PATCH /issues/{key} has no claim field on main (06:25Z).
- bb15dbf7be: the mark `X-Dispatch-Test-Call: 1` on 28 request builders in 20 files, each on the request and never on a client. `rig_daemon_test.go` forwards the daemon's own calls in `ServeHTTP` and must stay without it.
- The literal header stands at each place on purpose: a helper would not exist in the archives of older builds that compile some of these files.
- Served by main at 06:25Z and able to carry our reads: `GET /issues/{key}/runs` (step-tasks, role-holder-session-set), `GET /schema`. Not served: /answers, /comments, /artifacts and /results as collections, /handoffs, /tokens, POST /asks, `GET /projects/{key}`; `GET /events` and `GET /asks` take no `issue=`; `GET /issues/{key}` has no include for checks or close.
- `/api/v2/block-schema` stays: plan_task_size_live_test.go also reads it from builds that serve no `/schema`.
- `role-holder-set` stays with the mark: its assertion is the fold of that address itself.
- `/runs` also lists native runs from the moment they are made, so a test that counts records exactly must be run.
- Inventory: final/bin/inventory.py (repo, the route table as Markdown, an output file) matches our `/api/v2` lines to INFRA-2946's table.

## The red shards of CI on #22551 (written 06:32Z)

- Control on main 05d81a8b1c, two runs (20270102T061454Z-05d81a8b1ce1-0b3d and -4504): shard 103 (TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost) and shard 112 (TestAProcessThatEndsIsAFailedStartUntilTheLauncherTellsItsConversation) fail in both, at the same lines as in CI. They are main's. INFRA-9239 has the first one; no issue names the second one.
- Shards 20, 21, 65, 99 and daemon_kept_property_test pass in both. So 20, 21 and 65 are decided by the runs with the change: red-first-a/b and first-all3 on 5c1a12f0d4.
- If shard 112 still fails in first-all3 (main 33a246ccc7), report it on INFRA-8609, which owns the launcher.
- 06:28Z: main has the revert of #22009 (f31eeba27c), so daemon_step_models_chain_test is green on main again. The runs in progress stand on main 33a246ccc7, without it, so it stays red in first-all3, last-all3 and final-all1. No new join for it: CI of #22551 tests the merge with main, and #22562 gets main when #22551 has landed.
- CORRECTION (07:16Z): shard numbers name other tests on another main. Compare by test name. red-first-a/b (5c1a12f0d4) ran the numbers of main 05d81a8b1c on main 33a246ccc7, so they say nothing about the red tests.
- By name: TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost fails on plain main 05d81a8b1c (2 of 2), in first-all3 and in last-all3. TestTheEndOfAWorkersWaitReachesAStoppedWorkerOnceItIsRetried fails on plain main 05d81a8b1c (2 of 2) and in last-all3, and passes in first-all3. We change neither file. The tests of CI's shards 20, 21 and 65 pass on plain main (2 of 2) and in last-all3.
- last-all3 (2945402b0f): 180 of 183. The chain test, shard 19 and shard 28, as above. Control: two-main-a/b/c (main 33a246ccc7) against two-last-a/b/c (2945402b0f), shards 19 and 28, where the numbers match.
- 06:30Z: #11493 is on main (1fa43df4aa): every plain-text post is a comment, and Dispatch carries each message into one. #22551 merges cleanly with it. #22562 has one conflict, in dispatch_broker_live_test.go (settledFor): keep `"/api/v2/comments/"+comment` and `read.Deliveries`. That join is ready on INFRA-10568/scratch-joined (worktree c/j); its run of all labels is joined-all1. Use it when #22551 has landed.
- R4: message_key_scratch_dispatch_test.go now wants `comment.created` for an older daemon's message, so the plan's words about `message.created` are older than main.
- first-all3 (5c1a12f0d4): 178 of 183. The chain test (main's, reverted at f31eeba27c). Shard 19: TestACIFailure… (main's, 40 of 40, INFRA-9239). Shard 28: two tests that ran out of time beside the 60-second worker-wait test, which #22383 moved out. Shard 3: TestGroupedTaskReportsDoNotReturnWorkDuringDaemonOutage, and //scripts:task_copies_test: both ran out of time; both pass in last-all3. Controls: three-main-a/b/c (33a246ccc7) against three-first-a/b/c (5c1a12f0d4). They decide the push of #22551.
- TestBlockedIssuesAreNotStartedAgainstScratchDispatch hangs by chance on main too (INFRA-7852, 2 of 4 on 4cd3655c, the same line). Cause, written there as comment 17d808d9: since #15170 the close of a tree waits for a task-finished notice, which waits for the retry of an older notice to a listener the test does not run.
- R4: final-all1 (7c01ea192d) was red in composed_workflows_test, by our change: the three TestTaskWorkflowImport… tests start released builds that serve no /runs (404 NO_ROUTE). Repair: that caller reads /step-tasks of the released build. The other reds of that run are main's, as above.
- R4 repair pushed: scratch-final is 92571ae954. composed_workflows_test runs on it as final-composed.
- Both descriptions are filled by $TMPDIR/bin/fill.py from *.pre10.md; what is open in them is the result of the controls two-* and three-*.
- 07:25Z: 5c1a12f0d4 is pushed to INFRA-10568/first (#22551), the description is set and the review points are answered. The architect and the reviewer have the head.
- #22562 is pushed ONCE only, with the join of main, when #22551 has landed (architect, 07:24Z). Its branch stays at a9259afe8a until then. The join is ready at 5747266007 (scratch-joined), its run is joined-all1.
- When three-* ends: put the result in the description of #22551 (the line of shard 3 and task_copies_test, and the row "not finished"). If the change is the cause, tell the reviewer and the architect at once.
- two-* (07:30Z): main 33a246ccc7 fails shard 19 (TestACIFailure…) and shard 28 in 3 of 3, shard 28 always with TestAReviewerRefusedAtA64DigitHeadGetsTheRoundOfItsPod: the shard passes its own time limit, and a test that starts later fails ("this give-up is collateral"). 2945402b0f: shard 19 in 3 of 3, shard 28 in 1 of 3. So shard 28 is main's. Runs 20270102T071522Z-33a246ccc713-771c, -40f2, -e006.
- 07:38Z: #22551 is APPROVED at 5c1a12f0d4. Its CI (run 53265963773) was still running.
- three-*: shard 3 fails on main 33a246ccc7 in 1 of 3, same test and case (TestGroupedTaskReports…/reviewer_first); with the change 0 of 3. task_copies_test passes in 6 of 6. The change's runs were slower only because both fast runs of main had another node pool (b011bc40); on pool 410ee091 main took 90 s and failed, the change 73 s.
- joined-all1 (5747266007 on main 1fa43df4aa): 172 of 183. Seven targets: tests that #22783 repaired on main (25, 53, 60, 62, 63, 80, 105). Shard 19: TestACIFailure…. Shard 112: time limit. Shard 38: every test passes, but TestTheEndOfAWorkersWait… took 62 s, cap 60 s (moved by #22383). Open: daemon_joined_checks_first_test, out of time after 39 s (it passed in 21 to 27 s in the three other full runs). Controls jc-main-* (a81f3478b3) and jc-join-* (813d98c1b3).
- New join: 813d98c1b3 on scratch-joined, main a81f3478b3, no conflict, 36 search lines.
- The reviewer read 5747266007 and has no open point on the code of #22562. For its approval: the new head on GitHub, the full run at that head, and the description with their three corrections (all three are in last.md). Tell them where the final join differs from 5747266007.
- R4: composed_workflows_test passes at 92571ae954 (run 20270102T072212Z-92571ae9541d-aaeb).
- $TMPDIR/bin/fails.py <log> lists the failed tests by name and target. It shows no target whose tests all pass and that broke a time cap: look for "cap 60 s" too.
- joined-all2: all 66 labels at 813d98c1b3 (vet clean), started 07:42Z.
- 07:54Z: jc-*: daemon_joined_checks_first_test passes in 3 of 3 on main a81f3478b3 and 3 of 3 on 813d98c1b3. In joined-all1 it was slow, not stuck: the log moves through all 39 seconds.
- #22551: approved, ci and merge-window green at 5c1a12f0d4. The architect is asked to have it merged. Next: base of #22562 to main, join main, push once, full run at that head, fill last.md, tell the reviewer where it differs from 5747266007.
- 07:55Z, the architect: the merge train has the READY for #22551 since 07:38Z and lands repairs of main first. NO pod stop today (INFRA moves on 4 January; dispatch://INFRA-10219/comment/354a8ac1-afff-4ce6-bea4-2296a5784011). #22562 needs no second full run: joined-all2 at 813d98c1b3 covers the change. At the final head run only the targets of test files that both we and the newer commits of main changed, and of files with a new conflict. Name both runs and both commits in the description. The reviewer knows this.
- 07:55Z, the reviewer agrees: one full run is enough for #22562, when (1) joined-all2 at 813d98c1b3 passes, or each red target also fails on main by test name, (2) the final head differs from 813d98c1b3 only by commits of main, (3) after a conflict solved by hand in a Go file, that file's tests run again, and all of internal/daemon when other files use what it declares (dispatch_broker_live_test.go). ci must be green at the final head before the merge, not before the approval.
- joined-all2 (813d98c1b3 on main a81f3478b3, run 20270102T074010Z-813d98c1b344-9deb): 187 of 190. Red, all in files we do not change: TestACIFailure… (now shard 82), TestAnAgentReadsEachPieceOfNewsOnceInItsNewestWords (83) and TestOneOtherWordInTheTreeLeavesAWrittenTextAlone (91). main repaired them in #22731 (9b9a53a434) and #22876 (9f3ce58c52). Controls on plain main a81f3478b3: s3-main-a/b/c. At the final head run shards of these three tests again.
- s3-main-a/b/c (plain main a81f3478b3): the same three tests fail in 3 of 3 (20270102T083418Z-a81f3478b34d-8619, -65f1, -5277). The reviewer's condition 1 is met. CI of #22551 settled green.
- 09:08Z: #22551 still open in the train (CLEAN). main ec8be67534 (18 newer) changes one file of ours, close_scratch_dispatch_test.go (#22543, the wording of one refusal): no conflict, 36 search lines in the merged tree. At the final head run its 12 tests and the three repaired ones, by name.
- Shards at 813d98c1b3 (from its logs, $TMPDIR/ev/j2log/x): the 12 tests of close_scratch_dispatch_test.go are in daemon_test_shard_2 to _13, the three repaired tests in 82, 83 and 91. bin/sametests.sh <clone> <rev> prints the tests that were added or removed since; when it prints none, the shard numbers hold.
- 10:33Z, the architect: #22551 is in the train's group g0102-5 (tip fd42363519, 294 other pull requests). Push nothing to #22551. The join of 813d98c1b3 with that tip is 9b2eb5a1dd6fb5d062a085ffa4f2d2d858f678d2 on INFRA-10568/scratch-group (NOT for legion/INFRA-10568: it holds the other pull requests' commits).
  - Edited by hand: native_root_reopen_live_test.go (the conflict: our /api/v2 address and the group's stepRecordsWait; the group's new read of the events goes to issueEventsPath with wholeList) and task_end_live_test.go (new with the group: documentReviewsPath, issueResultsPath). R1 search: 36 lines.
  - Runs: group-byname (22 tests by name, bin/byname.sh) and group-taskend (scripts/e2e/task-end-live.sh, bin/taskend.sh).
  - When the group is on main (the architect tells me): base of #22562 to main, join main itself, the same edits again, push once to legion/INFRA-10568. If another tree lands, compare it for the files that we touch.
  - scripts/e2e/task-end-live.sh --target deployed calls /api/v1 in 9 lines (INFRA-9410). Outside packages/daemon, so outside R1; 82 other scripts do so too.
- 10:43Z: the reviewer and the architect have read both hand edits at 9b2eb5a1dd and have no open point. Vet of it is clean. For the approval the reviewer needs: vet, the tests of native_root_reopen_live_test.go and TestTaskEndLive.
  - The reviewer's two points for the final join: take scripts/e2e/goal-context-reader.ts from main as it is (INFRA-10463 moved it whole, e96010a7ee), and take the paragraph about its three old addresses out of the description. Both done: c42a9f43da7733fea872b8bf6309664f9f3399d8 on scratch-group, and bin/fill-last.py.
  - With the group: 51 test files with moved lines, 138 calls of the six helpers, 36 search lines. fill-last.py has these numbers; count again at the final head.
  - Run group-reader: goal-context-reader.sh at c42a9f43da (the group's script with our lines in goal_context_reader_live_test.go).
  - The scripts under scripts/ that call /api/v1 are not ours (architect, 10:44Z): INFRA-10590 gives each route's team its own callers.
- R4 on the group: no new address. Still not served: GET /answers, /comments, /artifacts, /results, /handoffs as collections, POST /asks, GET /projects/{key}; GET /events and GET /asks take no issue=. So R4's first pull request stays as prepared (92571ae954), to be joined with the group (branch final-group in c/final, scratch).
- 10:50Z: the group g0102-5 (fd42363519) does NOT compile and does not land (#23235, 10:14Z): packages/envoy/frameprojects/frameprojects.go:26 and internal/dispatch/acpview/fold.go:324. The successor is in work: refs/train/check/g0102-5b-wip (11a28c41a5 at 10:50Z). It holds #22551 (5c1a12f0d4) and both files that I edited by hand, unchanged. The architect compares the two trees. No new join until the train has fixed its next tree.
  - group-taskend (20270102T103938Z-9b2eb5a1dd6f-34d7) stopped at the build of Dispatch: no result about our change. group-byname and group-reader stand on the same tree, so expect the same.
  - For the run only: branch group-run in c/j = c42a9f43da plus the repair of the two Go errors (the wrapper's new parameter, the field message in row). Never merge it.
- R4 stays at 92571ae954 (scratch-final). Its join with the broken group is only local (branch final-group in c/final).
- 10:57Z: the train's next tree 11a28c41a5 does not build Dispatch either (pmdoc/render.go:916, holdsHardBreak: #22379 against #22108; #22379 has the repair since 10:50Z, ec62894e43). The join with it is ready: 6d0f808217b652029fb8befb95594506fd0ecc84 on scratch-group5b. Leave it until the train has fixed its tree (architect).
- Test tree that builds: 0bde18b37fab9771204053ed27a43c6936b93f57 on INFRA-10568/scratch-proof = 813d98c1b3 + main 1f224b40e2 + #22540 (3cb1a595d8) + #22539 (d9292c004d) + #22667 (bcb7f6695e) + both hand edits. Runs: proof-byname (22 tests by name over the 110 shards), proof-taskend, proof-reader. The results go to the reviewer and the architect, with the numbers of the pull requests and this head.
- bin/byname.sh: give the shards only. With the suite daemon_test the name list also goes to targets with their own setup, and those fail.
- Results at 0bde18b37f (scratch-proof), 12:48Z: TestTaskEndLive passes (20270102T110025Z-0bde18b37fab-1954); goal-context-reader.sh passes (20270102T110024Z-0bde18b37fab-21ae, without #22790); the 7 tests of native_root_reopen_live_test.go (shards 40-46), the 12 of close_scratch_dispatch_test.go (shards 2-13) and the three repaired tests (82, 83, 91) pass, each confirmed by name in its shard's log (20270102T122944Z-0bde18b37fab-2fd7, bin/finalhead.sh).
- 20270102T110024Z-0bde18b37fab-669d (proof-byname) is no fair run: --test-arg -test.run replaces the sharding, so each of the 110 shards ran all 22 tests and 42 passed their time limit. To run single tests, name their shards and give no --test-arg.
- The shard numbers hold while the test list and shards = 110 stay the same: check with bin/sametests.sh, and confirm by name in the logs.
- 12:53Z: member commit of #22562 for the train's group after g0102-5b: 85f99c0c033356c6d3081674309d18fcd7b0577a on INFRA-10568/member-22562-g0102-5b (parents 22525e23fb32 and a9259afe8a; tree = 6d0f808217 joined with 22525e23fb32, no conflict; 89 files, the change of #22562 plus both hand edits, without goal-context-reader.ts). The architect registered it with the train as TEST-ONLY. No test run of our own for it. A new id, if needed, by 13:12Z.
- For the description of #22562: take out the sentence on the three /api/v1 addresses of goal-context-reader.ts if main has the train's state, and run the R1 search again.
- bin/vet.sh is not executable: run it with bash. bin/shardof.py does not match the real shards (no constant difference): do not use it.
- R4, 12:50Z on main 81a9b21091: the route table now has check-in/report-form -> GET /issues/{key}?include=check_in_form and claim-plan, claim-steps stay. GET /messages/{id} goes to GET /comments/{id}, which main serves. R4's join with 813d98c1b3 is clean: local branch final-main in c/final.
- R4, 12:57Z: 9921bceee27896c6a8ed32381f0b4c70608f9f26 on scratch-final = 92571ae954 + 813d98c1b3 (no conflict) + two reads moved from GET /messages/{id} to GET /comments/{id} (dispatch_broker_live_test.go roleMessage; task_launch_role_refusal_test.go, which reads addressed_to instead of target). Run r4-comments: daemon_task_launch_roles_test, //scripts:dispatch_broker_role_test and dispatch_broker_daemon_test.
- 12:54Z: vet of internal/daemon is clean at the member commit 85f99c0c03, with and without e2e. The architect has it.
- R4: r4-comments passes, 3 of 3, at 9921bceee2 (20270102T125501Z-9921bceee278-ec3d). R4 waits for #22562; then join it with main, compare the addresses again and open its first pull request.
- 13:30Z (architect): #22562 is in the train's group g0102-6 (final tree e93319c9db706aae2ad7085818f6861772b9bad6) at our member commit 85f99c0c03. The group brings four new /api/v1 calls in two new test files: listed_verified_close_scratch_dispatch_test.go:85 (#22843) and stop_many_agents_live_test.go:640, :642, :1032 (#22603). WE move them; ask the owners nothing.
  - The four edits are one commit on top of the group's tree: e81008568791f018db5c84f44c67f73439fb4a99 on INFRA-10568/scratch-group6 (not on scratch-final, whose tree lacks both files and must stay free of the group's commits). Take them with git cherry-pick, never by merging that branch.
  - Rule at the final push of #22562: if main has both files, the edits go into #22562. If not, they go into R4's first pull request, and the description of #22562 names #22843 and #22603 in one line. If main has one of the two, move that one in #22562.
  - R1 with the edits: the same 36 lines. R4 (9921bceee2) joins e810085687 without a conflict.
  - Runs: g6-stopmany (scripts/e2e/stop-with-many-agents.sh --stand-ins 30, bin/stopmany.sh) and g6-listed (TestAReadOfAVerifiedClosedRootKeepsItsCloseVerified alone in shard 1).
- 13:30Z: g0102-5b failed with 25 red tests, none with a known cause from #22551. The train lands the members without a red cause one by one, about 13:40Z to 15:00Z. The architect writes when #22551 is on main.
- 13:42Z, R4, final addresses of results, checks and handoffs (dispatch://INFRA-10568/comment/f10b9e02-ae31-494c-9e4b-7012fa7a4c5d; the old ones end 6 January, 12:00Z). At 9921bceee2 every call of ours to an old one goes through a marked builder, so the first pull request needs no new mark. None of the final addresses is served on main cf62c0671c or in e93319c9db. final/bin/builders.py lists the request builders with and without the mark.
  - Results, POST (issueResultsPath, 14 callers, and a 15th in task_end_live_test.go with #22539) -> POST /results with the issue in the body. Retract, PUT /results/{id}/state (5): composed_workflows_return_lifecycle_live_test.go, plan_production_check_test.go, repository_scoped_checks_test.go, task_standalone_tester_test.go, tasks_attestation_test.go -> PATCH /results/{id}.
  - Checks, GET (6): check_states_live_applicability, check_states_live_ci_from_events_reads (and ciEventsRoute), close_scratch_dispatch, done_by_checks_rig, rig_daemon_pane_live, task_ci_retro_merger -> GET /issues/{key}?include=check_heads or GET /results.
  - Handoffs: handoff_records_live_test.go (agentPost in the same-body case, two paths near the end), owner_steps_live_test.go, reason_802_two_generation_test.go (POST) -> GET or POST /handoffs. GET /handoffs/{id} stays. The awaited request and the path list of handoff_records (503, 661 at a9259afe8a) are INFRA-10471's.
  - No new helper for retract and handoff now: each call changes once more, and its method or body changes too.
  - parent_waits_live_test.go reads /workflow of a stand-in, so it needs no mark.
- g6-listed (20270102T133506Z-e81008568791-6a59) ran NO test: "no tests matched filter", because shard 1 is another slice. It says nothing about our edit. Repeated as g6-listed2 in shard 76.
- The train's group g0102-6 brings bazel/go/slices.bzl: 22 slices of 5 shards, a test's slice comes from its file's name. After it is on main, the shard numbers above (2 to 13, 40 to 46, 82, 83, 91) and bin/finalhead.sh are wrong. bin/sliceof.py <clone> <rev> <Test...> prints the shard label to use; with --test-arg -test.run=^(...)$ on that one label the named tests of the slice run once. A name that the slice does not have gives "no tests matched filter" and a red shard.
  In the group's tree: native_root_reopen_live_test.go is in shard 96 (TestTheRigDefers... in 41), close_scratch_dispatch_test.go in 106.
- The four edits (e810085687) are tested: stop-with-many-agents.sh --stand-ins 30 passes (20270102T133456Z-e81008568791-ebab, 314 s), TestAReadOfAVerifiedClosedRootKeepsItsCloseVerified passes in shard 76 (20270102T134720Z-e81008568791-7d1a), vet is clean. Nothing of ours runs now. Next: the architect's word that #22551 is on main.
