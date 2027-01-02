# V2-E admission request for PR #22680

Diagnostic admission for the signed pull head. The incomplete guard coverage described below prevents a complete verification pass even if every executed arm meets its expected outcome.

- Pull head `11e15546b17e8ddaceee49f3b2fcbe4fdce0ec1a` · tree `8ba32f95549272e4dd4cb61f9f7a7a626cfd9758` · protected-main merge base `05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc`.
- Separate proposed merge `e3f3dadd43b282dc9db0296fdcd828e367fe8ce8` · tree `e5e7c026096b852b16596f17383d3f1998eb86d2` · main parent `96c9a9aeadf3a771c26a99c7d69805a238d6db70`. GitHub reports a valid signature. `git ls-remote origin refs/pull/22680/merge` returns this exact commit.
- Dispatch INFRA-9295 `verification.md` v1 checks `c-outbox-descriptors` and `c-paths` run on the pull head. `c-paths` compares that head with the merge base. The proposed-merge suite is separate.

## Exact launch command after admission

```sh
python3 /work/.tmp/session/outbox-9295-11e15546.n8ypelcx/launch.py run 11e15546b17e8ddaceee49f3b2fcbe4fdce0ec1a 05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc
```

The launcher invokes `LEGION_REMOTE_TEST` once, with these arguments and the SHA-256-checked embedded bootstrap as the final `--sh` argument. `--second-ref` is the runner’s same-Job checkout route. The driver verifies both the proposed merge commit and tree before vet, compile or tests.

```sh
"$LEGION_REMOTE_TEST" --owner engineering --project infra \
  --ref 11e15546b17e8ddaceee49f3b2fcbe4fdce0ec1a \
  --second-ref e3f3dadd43b282dc9db0296fdcd828e367fe8ce8 \
  --class build-nosandbox --submit-once --one-shot --cpus 16 --cpu-request 8 \
  --mem 48Gi --work-disk 96Gi --postgres-cpus 4 --postgres-data-disk 12Gi \
  --deadline 14400 --expect-secs 9000 --tail 0 --out /work/.tmp/session/outbox-9295-11e15546.n8ypelcx/runner-private.log \
  --artifacts /work/tmp/outbox-evidence --sh <verified bundle bootstrap>
```

The extended deadline applies to this one independent test Job. It allows for 40 serial controls and both Bazel configurations. The run record is create-only and binds raw evidence to its object generation and SHA-256. The merge-check exits and merge test terminals are recorded separately.

## Untouched Bazel labels

Run all 15 exact labels unfiltered twice. Arguments shared by both arms include `--config=ci --nocache_test_results`. The race arm adds `--config=race`. The exact focused target lists the 42 names below. Shard 106’s baseline comparator is run `20270102T073050Z-05d81a8b1ce1-2772`, with 12 identical failures. Classification of that shard alone may match the baseline only if the candidate has that sole failing test and the same receiver assertion.

- `//packages/daemon/internal/daemon:daemon_test_shard_9`
- `//packages/daemon/internal/daemon:daemon_test_shard_19`
- `//packages/daemon/internal/daemon:daemon_test_shard_31`
- `//packages/daemon/internal/daemon:daemon_test_shard_32`
- `//packages/daemon/internal/daemon:daemon_test_shard_37`
- `//packages/daemon/internal/daemon:daemon_test_shard_51`
- `//packages/daemon/internal/daemon:daemon_test_shard_89`
- `//packages/daemon/internal/daemon:daemon_test_shard_90`
- `//packages/daemon/internal/daemon:daemon_test_shard_91`
- `//packages/daemon/internal/daemon:daemon_test_shard_106`
- `//packages/daemon/internal/daemon:daemon_test_shard_109`
- `//packages/daemon/internal/daemon:daemon_outbox_descriptors_test`
- `//packages/daemon/internal/outbox:outbox_test`
- `//:gazelle_test`
- `//packages/envoy/cmd/architecture-check:architecture_notes`

## Exact named selectors and expected results

All named terminals must pass in the untouched Go arms and the separate merge arm. Zero absent or skipped cases. The Go commands use `-race -count=1 -json`; real Dispatch route tests add `-tags=testhooks`. The merge compiles and tests with `-tags e2e`.

### priority (2)

- `TestAParkedTaskEndWhoseIssueIsGoneComesBackWithoutStoppingTheBootAndRunsAsAnyEndOfAGoneIssue`
- `TestTheDaemonEndsAnExpiredOrARefusedNotice`

### bazel_named_tests (42)

- `TestACapPromptToAnOverClaimEndsAtOnceHeldOrEvicted`
- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend`
- `TestACIFailureReplaysAnAcceptedSendWhoseReplyWasLost`
- `TestAClosedChildNoticeDropsItsSavedFormerAncestorBeforeExecution`
- `TestADeadlineOfAWaitThatCanNeverBeCurrentAgainFinishes`
- `TestADroppedStartClosesOnlyTheCancelledPlanTasksOwe`
- `TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure`
- `TestAGateSeedAnswersAGateWaitOnlyWhenTheRequestIsWithTheAgent`
- `TestAHeldStartDoesNotResumePastItsSavedStop`
- `TestAHookPromptToARoleThatIsNotComingEndsAtOnceWithAMessageOnTheIssue`
- `TestAKeptStatusRowWritesUnderTheLockItsValidatorTook`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree`
- `TestAnImportedStartPointUsesTheNativeTaskRead`
- `TestANewsOnlyStartOfAChildsArchitectWithNoClaimFinishesWhileItsTreeDoesNotRun`
- `TestAnOldHeadNoticeDoesNotReachOrDelayItsReturningChecker`
- `TestAParkedTaskEndWhoseIssueIsGoneComesBackWithoutStoppingTheBootAndRunsAsAnyEndOfAGoneIssue`
- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead`
- `TestAPhaseEndedMessageToARoleThatIsNotComingEndsAtOnce`
- `TestAQueuedProductionCheckLookDoesNotStartAfterAnAncestorStop`
- `TestAStaleRowIsDroppedByItsValidator`
- `TestAStopSupersededByANewerStartNeverActs`
- `TestAStoppedStepsRoleStaysStoppedWhenItsIssueLeavesItsTree`
- `TestAStatusRowDroppedWhileItWaitsOnTheLockRunsNothing`
- `TestATaskEndTheListenerRefusesStaysQueued`
- `TestATaskEndWhoseArchitectWillNotHoldItsRoleAgainStaysQueued`
- `TestATaskEndWhoseReplyWasLostGoesAgainToTheArchitectItWasSentTo`
- `TestATaskEndWhoseReplyWasLostKeepsItsPlaceAtTheArchitectItWasSentTo`
- `TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession`
- `TestAWorkspaceRemovalOfATreeTheIssueLeftActsOnNothing`
- `TestAVerificationNoticeReadsTheChecksAfterItsEarlierNoticeFinishes`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite`
- `TestEveryEffectKindHasOneDescriptor`
- `TestOutboxTaskEndReplaysToItsActualMailbox`
- `TestPodUpdateAskForARoundTheClaimLeftPublishesNothing`
- `TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped`
- `TestProjectReleaseBootStartsTheAcceptanceArchitectWithEarlierRequests`
- `TestSuperviseDropsStaleRowsAmongCurrentRows`
- `TestTaskImportWakesTheEarlierWorkerAtItsRetainedDeadline`
- `TestTheDaemonEndsAnExpiredOrARefusedNotice`
- `TestTheOpeningOfACarriedGateTellsNoArchitectOfARunningTree`
- `TestTheWordOfARetainedWaitStartsNoWorkerOfAnImportedTask`
- `TestVerificationNoticeHandlesDispatchReadErrors`

### tests (47)

- `TestACapPromptToAnOverClaimEndsAtOnceHeldOrEvicted`
- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend`
- `TestACIFailureReplaysAnAcceptedSendWhoseReplyWasLost`
- `TestAClosedChildNoticeDropsItsSavedFormerAncestorBeforeExecution`
- `TestADeadlineOfAWaitThatCanNeverBeCurrentAgainFinishes`
- `TestADroppedStartClosesOnlyTheCancelledPlanTasksOwe`
- `TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure`
- `TestAGateSeedAnswersAGateWaitOnlyWhenTheRequestIsWithTheAgent`
- `TestAHeldStartDoesNotResumePastItsSavedStop`
- `TestAHookPromptToARoleThatIsNotComingEndsAtOnceWithAMessageOnTheIssue`
- `TestAKeptStatusRowWritesUnderTheLockItsValidatorTook`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree`
- `TestAnImportedStartPointUsesTheNativeTaskRead`
- `TestANewsOnlyStartOfAChildsArchitectWithNoClaimFinishesWhileItsTreeDoesNotRun`
- `TestAnOldHeadNoticeDoesNotReachOrDelayItsReturningChecker`
- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead`
- `TestAPhaseEndedMessageToARoleThatIsNotComingEndsAtOnce`
- `TestAQueuedProductionCheckLookDoesNotStartAfterAnAncestorStop`
- `TestAStaleRowIsDroppedByItsValidator`
- `TestAStopSupersededByANewerStartNeverActs`
- `TestAStoppedStepsRoleStaysStoppedWhenItsIssueLeavesItsTree`
- `TestAStatusRowDroppedWhileItWaitsOnTheLockRunsNothing`
- `TestATaskEndTheListenerRefusesStaysQueued`
- `TestATaskEndWhoseArchitectWillNotHoldItsRoleAgainStaysQueued`
- `TestATaskEndWhoseReplyWasLostGoesAgainToTheArchitectItWasSentTo`
- `TestATaskEndWhoseReplyWasLostKeepsItsPlaceAtTheArchitectItWasSentTo`
- `TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession`
- `TestAWorkspaceRemovalOfATreeTheIssueLeftActsOnNothing`
- `TestAVerificationNoticeReadsTheChecksAfterItsEarlierNoticeFinishes`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite`
- `TestEveryEffectKindHasOneDescriptor`
- `TestOutboxTaskEndReplaysToItsActualMailbox`
- `TestPodUpdateAskForARoundTheClaimLeftPublishesNothing`
- `TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped`
- `TestProjectReleaseBootStartsTheAcceptanceArchitectWithEarlierRequests`
- `TestSuperviseDropsStaleRowsAmongCurrentRows`
- `TestTaskImportWakesTheEarlierWorkerAtItsRetainedDeadline`
- `TestTheOpeningOfACarriedGateTellsNoArchitectOfARunningTree`
- `TestTheWordOfARetainedWaitStartsNoWorkerOfAnImportedTask`
- `TestVerificationNoticeHandlesDispatchReadErrors`
- `TestGoalCheckNoticeOnlyPublishesForItsRootsOpening`
- `TestANoticeTriesItsSavedPublicationAgainUnderTheKeyItKept`
- `TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume`
- `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost`
- `TestACopyOfAClosedChildCheckNoticeGoesOutUnderItsRowsKey`
- `TestDesignNewsReachesTheRoleOfARunningPlanRoleStep`
- `TestArchitectPersonWait`

### registry (3)

- `TestARegistryRefusesAKindWithNoDescriptorOrTwo`
- `TestADroppedRowRunsNoExecutor`
- `TestEachKindsRefusalIsPermanent`

### dispatch-route (2)

- `TestLegionOutageOpensCommentsAndClosesOnce`
- `TestLegionOutageJoinAfterItsItemEndedAnswersEnded`

### dispatch-client (1)

- `TestOutageWritesGoToTheDedicatedRouteUnderTheEffectKey`

### proposed-merge (6)

- `TestOutboxTaskEndReplaysToItsActualMailbox`
- `TestTheDaemonEndsAnExpiredOrARefusedNotice`
- `TestATaskEndTheListenerRefusesStaysQueued`
- `TestATaskEndWhoseArchitectWillNotHoldItsRoleAgainStaysQueued`
- `TestTaskImportWakesTheEarlierWorkerAtItsRetainedDeadline`
- `TestTheWordOfARetainedWaitStartsNoWorkerOfAnImportedTask`

### Standalone probes

- `TestIndependentSavedNoticeTopicWins`
- `TestIndependentOutboxDescriptorBelongsToDaemonState`

### Required subcases with exact run names

- `TestEveryEffectKindHasOneDescriptor/missing_core_point`
- `TestEveryEffectKindHasOneDescriptor/duplicate_notice`
- `TestAStaleRowIsDroppedByItsValidator/notice_deleted_under_its_lease`
- `TestAStaleRowIsDroppedByItsValidator/fresh_notice`
- `TestAStaleRowIsDroppedByItsValidator/pending_basis_no_longer_awaited`
- `TestAStaleRowIsDroppedByItsValidator/unchanged_gate_with_no_basis`
- `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_closed_issue`
- `TestAStaleRowIsDroppedByItsValidator/verification_read_answered_for_another_issue`
- `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_delivery_Dispatch_no_longer_reports`
- `TestAStaleRowIsDroppedByItsValidator/verification_read_whose_deliveries_no_longer_need_checks`
- `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_delivery_its_result_does_not_cover`
- `TestAStaleRowIsDroppedByItsValidator/design_news_with_no_standing_obligation`
- `TestAStaleRowIsDroppedByItsValidator/claim_release_with_no_held_claim`
- `TestAStaleRowIsDroppedByItsValidator/Dispatch_already_has_the_comment`
- `TestAStaleRowIsDroppedByItsValidator/role_message_for_a_superseded_pull_request_head`
- `TestAStaleRowIsDroppedByItsValidator/saved_role_message_without_an_attempt_for_a_superseded_head`
- `TestAStaleRowIsDroppedByItsValidator/saved_role_message_with_an_attempt_for_a_superseded_head`
- `TestAStaleRowIsDroppedByItsValidator/person_deadline_no_longer_awaited`
- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/no_step_waits`
- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/a_seed_of_another_generation`
- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/a_seed_of_a_registration_the_wait_was_replaced_since`
- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/the_root_left_under_a_release_that_ended_no_wait`
- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/the_root_leaves_while_the_runner_holds_the_seed`
- `TestATaskEndTheListenerRefusesStaysQueued/a_holder_that_refuses_the_delivery_mode`
- `TestATaskEndTheListenerRefusesStaysQueued/a_grant_that_denies_the_forward`
- `TestATaskEndTheListenerRefusesStaysQueued/a_message_too_large_to_forward`
- `TestATaskEndTheListenerRefusesStaysQueued/a_key_the_listener_ended`
- `TestARegistryRefusesAKindWithNoDescriptorOrTwo/a_kind_with_no_descriptor`
- `TestARegistryRefusesAKindWithNoDescriptorOrTwo/a_kind_with_two_descriptors`
- `TestARegistryRefusesAKindWithNoDescriptorOrTwo/a_descriptor_of_a_kind_the_outbox_does_not_run`
- `TestADroppedRowRunsNoExecutor/dropped`
- `TestADroppedRowRunsNoExecutor/failed`
- `TestADroppedRowRunsNoExecutor/owed`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_pod_pinned_to_the_tree_the_issue_left`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_claim_that_may_still_run_in_the_old_tree`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_claim_that_runs_nothing_in_the_old_tree`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_claim_its_new_tree_re-pointed`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_machine_in_a_third_tree`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_machine_whose_session_the_old_tree's_close_ended`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_close_with_no_claim`
- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/no_claim`
- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/check_passes`
- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_head_moves`
- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_head_moves_after_Envoy_accepted_the_send`
- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_merges`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/open_join`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/older_join_after_end`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/late_join_still_records_a_receipt`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/duplicate_join_of_an_open_outage`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/fresh_end`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/older_end`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/older_empty_end`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/late_end_still_records_a_receipt`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/duplicate_end`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/old_response_body_supplies_no_disposition`
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/end_before_join`
- `TestVerificationNoticeHandlesDispatchReadErrors/timeout_retries`
- `TestVerificationNoticeHandlesDispatchReadErrors/404_retires`
- `TestVerificationNoticeHandlesDispatchReadErrors/410_retires`
- `TestVerificationNoticeHandlesDispatchReadErrors/obsolete_list_retires`
- `TestVerificationNoticeHandlesDispatchReadErrors/current_list_publishes`
- `TestVerificationNoticeHandlesDispatchReadErrors/500_retries`
- `TestVerificationNoticeHandlesDispatchReadErrors/persistent_500_allows_the_later_notice_through`
- `TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure/a_due_point_of_an_open_obligation_is_delivered`
- `TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure/a_point_with_no_obligation_or_imported_work_is_dropped`
- `TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure/a_point_the_runner_refuses_is_a_failure`
- `TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped/Dispatch_moved_it_before_either_release_prediction`
- `TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped/moved_before_boot`
- `TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped/moved_after_the_outbox_accepted_its_start`
- `TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped/the_daemon_already_recorded_the_move`
- `TestProjectReleaseBootStartsTheAcceptanceArchitectWithEarlierRequests/a_queued_deadline_whose_ask_changed`
- `TestProjectReleaseBootStartsTheAcceptanceArchitectWithEarlierRequests/a_queued_start_of_an_older_generation`
- `TestAKeptStatusRowWritesUnderTheLockItsValidatorTook/Dispatch_accepts`
- `TestAKeptStatusRowWritesUnderTheLockItsValidatorTook/Dispatch_reply_is_lost`
- `TestAHeldStartDoesNotResumePastItsSavedStop/older_than_the_stop_on_ungated_pool`
- `TestAHeldStartDoesNotResumePastItsSavedStop/older_than_the_stop_on_gated_pool`
- `TestAHeldStartDoesNotResumePastItsSavedStop/at_the_stop_on_ungated_pool`
- `TestAHeldStartDoesNotResumePastItsSavedStop/at_the_stop_on_gated_pool`
- `TestAHeldStartDoesNotResumePastItsSavedStop/newer_than_the_stop_on_ungated_pool`
- `TestAHeldStartDoesNotResumePastItsSavedStop/newer_than_the_stop_on_gated_pool`
- `TestAHeldStartDoesNotResumePastItsSavedStop/no_stop_on_ungated_pool`
- `TestAHeldStartDoesNotResumePastItsSavedStop/no_stop_on_gated_pool`
- `TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume/a_pause_past_the_bound`
- `TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume/a_one-minute_pause`

## Omission arms and their expected first assertions

Each listed assertion must be the first failure for the named case. Other cases in that arm must pass. The code records absence, skips, unexpected failures and an unmatched assertion separately.

### a-empty-notice-verdict

Patch SHA-256 `7e24bc295cd3601adcdc7d0599c71e36f47b387faecf45095f775147f0280ea1`.

- `TestAStaleRowIsDroppedByItsValidator/notice_deleted_under_its_lease` must fail with first assertion matching `(executor ran|beforeExecute|executed).*`.

### b-last-descriptor-wins

Patch SHA-256 `ed151c4a0d7755909a65822d55c3a6b5154d0e8e1d48c0bc41ee17c4d710f196`.

- `TestEveryEffectKindHasOneDescriptor/duplicate_notice` must fail with first assertion matching `NewRegistry = .*want no registry and .*two descriptors`.

### c-drop-core-point

Patch SHA-256 `5d8af0dfda3a8ef431859b92b51c5046e9e88342c3409e9585979c7f61d555dd`.

- `TestEveryEffectKindHasOneDescriptor` must fail with first assertion matching `the registry of the outbox's descriptors: outbox kind has no descriptor: core_point`.

### d-remove-resend

Patch SHA-256 `849c33e8af5012a1844f966dcacbeb671d480c770806d9bd103cd19f6b7f4194`.

- `TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession` must fail with first assertion matching `offered .*after the first offer, want nothing published`.

### e-remove-saved-topic

Patch SHA-256 `e5114b30da0852e9593d0d857358e8fdea593ac2b9ddb5fb61bd143e3e285553`.

- `TestIndependentSavedNoticeTopicWins` must fail with first assertion matching `published to .*want the saved topic`.

### f-remove-both-replay-protections

Patch SHA-256 `ac27bdfa5d84d1d82f09e89ba52c356e254d1f45d9a0b19f15bf476e4ebfcabb`.

- `TestATaskEndWhoseReplyWasLostGoesAgainToTheArchitectItWasSentTo` must fail with first assertion matching `the end reached the topics .*want .* alone`.
- `TestATaskEndWhoseReplyWasLostKeepsItsPlaceAtTheArchitectItWasSentTo` must fail with first assertion matching `the ends reached .*want .*: LEGION-1's architect is told the end whose reply was lost before the later end`.
- `TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession` must fail with first assertion matching `offered .*after the first offer, want nothing published`.
- `TestOutboxTaskEndReplaysToItsActualMailbox` must fail with first assertion matching `after replay: queued=.*original copies=.*replacement copies=.*want false, 1, 0`.

### g-settle-any-nil-task-end

Patch SHA-256 `e762980c857749865640381868257697e894a19f2f12a07da38c205f9d849cf4`.

- `TestATaskEndWhoseArchitectWillNotHoldItsRoleAgainStaysQueued` must fail with first assertion matching `outbox logged 0 lines "outbox task end stays owed: no holder comes soon"`.
- `TestATaskEndTheListenerRefusesStaysQueued/a_holder_that_refuses_the_delivery_mode` must fail with first assertion matching `outbox holds 0 notice rows, want the task\x27s end kept`.
- `TestATaskEndTheListenerRefusesStaysQueued/a_grant_that_denies_the_forward` must fail with first assertion matching `outbox holds 0 notice rows, want the task\x27s end kept`.
- `TestATaskEndTheListenerRefusesStaysQueued/a_key_the_listener_ended` must fail with first assertion matching `outbox holds 0 notice rows, want the task\x27s end kept`.

### h-omit-outbox-component-path

Patch SHA-256 `3ed11cd184aa90f6a775f3a6a025299e6649ec1245617be98d763ae24298b453`.

- `TestIndependentOutboxDescriptorBelongsToDaemonState` must fail with first assertion matching `owns packages/daemon/internal/outbox/descriptor.go, want daemon-state`.

### i-supervise-drop-after-executor-entry

Patch SHA-256 `de939cbe468be057a7a3ef948f84ed700a44c9aaa18c8637ec435144855066d3`.

- `TestSuperviseDropsStaleRowsAmongCurrentRows` must fail with first assertion matching `stale supervise row .* reached execution or lacked a validator drop`.

### j-saved-check-drop-after-executor-entry

Patch SHA-256 `400333b45ce5967808acfb4203c64bee155e8265fb7e304f31a2de2441a5a983`.

- `TestAStaleRowIsDroppedByItsValidator/saved_role_message_without_an_attempt_for_a_superseded_head` must fail with first assertion matching `the executor ran for stale role_message row`.

### omit-pod-or-turn-fenced-old-tree-stop

Patch SHA-256 `d2746e8bbc5253be6e3fa709eb10761876f36ab2198fd4e4d0a7d0d1bcc6799e`.

- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_pod_pinned_to_the_tree_the_issue_left` must fail with first assertion matching `the stop entered the executor = true, want false`.

### omit-old-tree-machine-moved

Patch SHA-256 `68ef4b90ae1ea761965eafd735c32daa88c70f7a92e2c209d163c3e60d3cbc49`.

- `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_machine_in_a_third_tree` must fail with first assertion matching `the stop entered the executor = true, want false`.

### omit-queued-start-before-stop-fence

Patch SHA-256 `eba49debe0b54cd6f545c7be0a85298ad1f4079081b82f55b2bbd8bdf34dde1c`.

- `TestAHeldStartDoesNotResumePastItsSavedStop/older_than_the_stop_on_ungated_pool` must fail with first assertion matching `the start entered the executor = true, want false`.
- `TestAHeldStartDoesNotResumePastItsSavedStop/older_than_the_stop_on_gated_pool` must fail with first assertion matching `the start entered the executor = true, want false`.
- `TestAHeldStartDoesNotResumePastItsSavedStop/at_the_stop_on_ungated_pool` must fail with first assertion matching `the start entered the executor = true, want false`.
- `TestAHeldStartDoesNotResumePastItsSavedStop/at_the_stop_on_gated_pool` must fail with first assertion matching `the start entered the executor = true, want false`.

### omit-stopped-step-role

Patch SHA-256 `27232a339734ddbb960b3a0dce6c9e864bd27b5327783f5028f9020f1e4734b7`.

- `TestAStoppedStepsRoleStaysStoppedWhenItsIssueLeavesItsTree` must fail with first assertion matching `the stopped task's start entered the executor`.

### omit-stop-superseded-by-newer-start

Patch SHA-256 `eee9ed762e47d2e92bed308091ae5ba02a1f679a60d3a43fb5e077e878dfd682`.

- `TestAStopSupersededByANewerStartNeverActs` must fail with first assertion matching `superseded stop \d+ reached execution`.

### omit-supervise-generation

Patch SHA-256 `19fb27eac312b466c31384fe879c97133cea0971560cda72aadd10906d914ddf`.

- `TestSuperviseDropsStaleRowsAmongCurrentRows` must fail with first assertion matching `stale supervise row .*\(earlier generation\) reached execution or lacked a validator drop`.

### omit-supervise-phase

Patch SHA-256 `cb0c01711f220c24157a65385b5e1d09cb2ed0ab1190b9ab4f276524d38435c0`.

- `TestSuperviseDropsStaleRowsAmongCurrentRows` must fail with first assertion matching `stale supervise row .*\(phase the issue has left\) reached execution or lacked a validator drop`.

### omit-active-pause

Patch SHA-256 `68e6a928f0c41d1cf9da9d9c0b583e9046bcbf10592c482548e7af9cd5f6b2fb`.

- `TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume/a_one-minute_pause` must fail with first assertion matching `while paused.*want 0`.
- `TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume/a_pause_past_the_bound` must fail with first assertion matching `while paused.*want 0`.

### omit-held-session

Patch SHA-256 `80508aae9aaa6e38a1f6dfb9a833b7cb3076f883e0b76a9e6e0d52f306b42063`.

- `TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession` must fail with first assertion matching `offered .*after the first offer, want nothing published`.

### omit-core-point-in-lock-verdict

Patch SHA-256 `d482227d4170e3f935a8682eb14157413c150b23b2a075452479dd2b7434cd3d`.

- `TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure/a_point_with_no_obligation_or_imported_work_is_dropped` must fail with first assertion matching `the stale point had no validator drop`.

### omit-core-outage-ended

Patch SHA-256 `4c9153c1457c3f26096f9e941606142326db942238930668b7069dd9615d5c4a`.

- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/duplicate_end` must fail with first assertion matching `yielded drop .*want dropped=true`.
- `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/duplicate_join_of_an_open_outage` must fail with first assertion matching `yielded drop .*want dropped=true`.

### omit-saved-ci-wrong-head

Patch SHA-256 `da19b73db0dec4d7880c35da518dc6d48ae3e830aa3d256be0351b241ae2f1eb`.

- `TestAStaleRowIsDroppedByItsValidator/saved_role_message_with_an_attempt_for_a_superseded_head` must fail with first assertion matching `the executor ran for stale role_message row`.
- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_head_moves` must fail with first assertion matching `timed out waiting for 0 queued rows for|stale notice was sent again after the first reply was lost|session \S+ received [1-9]\d* notices, want 0`.
- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_head_moves_after_Envoy_accepted_the_send` must fail with first assertion matching `timed out waiting for 0 queued rows for|stale notice was sent again after the first reply was lost|session \S+ received [1-9]\d* notices, want 0`.

### omit-closed-child-saved-nonancestor

Patch SHA-256 `66db56fa184b32f2295d4eb0cdfe792ff5be748e607ed0103c9b9ea074848019`.

- `TestAClosedChildNoticeDropsItsSavedFormerAncestorBeforeExecution` must fail with first assertion matching `reached execution with a saved destination outside its ancestry`.

### omit-stale-table-lease

Patch SHA-256 `135dcb06b06d3a331eb4f0c195318b4bc3f248a384fa754966cbad17dbfc4bb3`.

- `TestAStaleRowIsDroppedByItsValidator/notice_deleted_under_its_lease` must fail with first assertion matching `the executor ran for stale notice row`.

### omit-stale-table-gate

Patch SHA-256 `7decbb77bf621f4020ac55c4c0027cb05ac39ddbac12539963883ecfacf51f9f`.

- `TestAStaleRowIsDroppedByItsValidator/unchanged_gate_with_no_basis` must fail with first assertion matching `the executor ran for stale gate_seed row`.

### omit-stale-table-basis-no-wait

Patch SHA-256 `def91f13787154186a1806017bbd4de8e800554081f3320bfc0a4c07a5f38724`.

- `TestAStaleRowIsDroppedByItsValidator/pending_basis_no_longer_awaited` must fail with first assertion matching `the executor ran for stale pending_basis_seed row`.

### omit-stale-table-basis-generation

Patch SHA-256 `e546d677f033a3d146854b9e79e198009249953905f4acce1ca12e59bda0dba2`.

- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/a_seed_of_another_generation` must fail with first assertion matching `the executor ran for stale pending-basis seed|Dispatch was read .*want none`.

### omit-stale-table-basis-registration

Patch SHA-256 `c90cea5e679a2eb0b762c3382aa6e270b5872df95eb1672baa0888525ee659c8`.

- `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/a_seed_of_a_registration_the_wait_was_replaced_since` must fail with first assertion matching `the executor ran for stale pending-basis seed|Dispatch was read .*want none`.

### omit-stale-table-verification-closed

Patch SHA-256 `c3d6d26a51f6a2be1b11648c6c1c30bf2e6bb578540ddad42c6ddb47e0bda906`.

- `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_closed_issue` must fail with first assertion matching `the executor ran for stale outstanding_delivery_check_read row`.

### omit-stale-table-verification-other

Patch SHA-256 `d8be5a417801c39b79c906156827e56acfeb3d8a37cecddff11734b249bb2440`.

- `TestAStaleRowIsDroppedByItsValidator/verification_read_answered_for_another_issue` must fail with first assertion matching `the executor ran for stale outstanding_delivery_check_read row`.

### omit-stale-table-verification-no-report

Patch SHA-256 `0cdaf643e5ce0c38825008a245832b6a7306b20e860e0309e362e93d063e8fd4`.

- `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_delivery_Dispatch_no_longer_reports` must fail with first assertion matching `the executor ran for stale outstanding_delivery_check_read row`.

### omit-stale-table-verification-no-checks

Patch SHA-256 `7e802ba6d3ec633483daa0655bb792ad437ce7b4394c761d48bde055d39b4424`.

- `TestAStaleRowIsDroppedByItsValidator/verification_read_whose_deliveries_no_longer_need_checks` must fail with first assertion matching `the executor ran for stale outstanding_delivery_check_read row`.

### omit-stale-table-verification-uncovered

Patch SHA-256 `7970c56fa2efe97620294f3173f6175fe1f739e280a75c17159abd26ea82a6b9`.

- `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_delivery_its_result_does_not_cover` must fail with first assertion matching `the executor ran for stale outstanding_delivery_check_read row`.

### omit-stale-table-design-news

Patch SHA-256 `73fde9d06fff2c798e825c459345dbf496b95436ffb06bce91c7ee0dca295aba`.

- `TestAStaleRowIsDroppedByItsValidator/design_news_with_no_standing_obligation` must fail with first assertion matching `the executor ran for stale design_changes row`.

### omit-stale-table-claim-release

Patch SHA-256 `c9dcd2067259d31fbff78f5aa20b54e53d2a197497f865bbef356514b3ed4a8c`.

- `TestAStaleRowIsDroppedByItsValidator/claim_release_with_no_held_claim` must fail with first assertion matching `the executor ran for stale claim_release row`.

### omit-stale-table-dispatch-comment

Patch SHA-256 `a0ac7c89bb07b270f4af61045ed0dd9c8c7f0b16780d15a9d79b4cfdc8e03d0e`.

- `TestAStaleRowIsDroppedByItsValidator/Dispatch_already_has_the_comment` must fail with first assertion matching `the executor ran for stale dispatch_message row`.

### omit-stale-table-person-wait

Patch SHA-256 `8e30abdb64d55676a56d7e56cb9d610dc923322ebba5238b734ab5fbefe58ba7`.

- `TestAStaleRowIsDroppedByItsValidator/person_deadline_no_longer_awaited` must fail with first assertion matching `the executor ran for stale wait_due row`.

### omit-saved-ci-pr-closed

Patch SHA-256 `4e16b6471dd157c510ce716335fb76bd1ce460867f7a5095c6472953fd4cbfa1`.

- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_merges` must fail with first assertion matching `timed out waiting for 0 queued rows for|stale notice was sent again after the first reply was lost|session \S+ received [1-9]\d* notices, want 0`.

### omit-saved-ci-current-head-not-failing

Patch SHA-256 `7dc804eaddc4516c6d9459d8e1ea491ceb52cee2401cb9b496c5949ea3a31f8f`.

- `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/check_passes` must fail with first assertion matching `the passing check left 0 saved sends waiting for a failure, want 1|the outbox sent a CI notice while the check passed|session \S+ received [1-9]\d* notices, want 0`.

### omit-saved-ci-attempt-bound-successor

Patch SHA-256 `7c3bc83e4b50930269549b31dae7dfcd1cc23481a8950a77a634babffda7f62e`.

- `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost` must fail with first assertion matching `timed out waiting for 0 queued rows for|send after A ended = .*want B\x27s own key and a new accepted copy for B|session ci-successor-\S+ received \d+ notices, want 1`.

## Guard binding findings

9 complete source bindings, 31 partial and 3 missing. All 43 entries retain a one-guard patch. Patches without a predeclared case and assertion remain in evidence with the reason they cannot prove the requirement. The aggregate refuses a verification pass when required coverage is incomplete.

### pod-or-turn-fenced-old-tree-stop (partial)

Patch `omit-pod-or-turn-fenced-old-tree-stop.patch` · SHA-256 `d2746e8bbc5253be6e3fa709eb10761876f36ab2198fd4e4d0a7d0d1bcc6799e`.

Fixture cases: `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_pod_pinned_to_the_tree_the_issue_left`.

Eligible cases: `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_machine_whose_session_the_old_tree's_close_ended`.

Pod fixture has the pre-execution assertion; no separate turn-start fixture or matching durable consumer check.

First-assertion expectations are in the corresponding control arm.

### old-tree-machine-moved (partial)

Patch `omit-old-tree-machine-moved.patch` · SHA-256 `68ef4b90ae1ea761965eafd735c32daa88c70f7a92e2c209d163c3e60d3cbc49`.

Fixture cases: `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_machine_in_a_third_tree`.

Eligible cases: `TestALeftTreeStopWaitsForTheMachineOfAStoredClaimInItsTree/a_machine_whose_session_the_old_tree's_close_ended`.

Test checks old third-tree machine state. No leased-row settlement or consumer assertion for the matching pair.

First-assertion expectations are in the corresponding control arm.

### queued-start-before-stop-fence (partial)

Patch `omit-queued-start-before-stop-fence.patch` · SHA-256 `eba49debe0b54cd6f545c7be0a85298ad1f4079081b82f55b2bbd8bdf34dde1c`.

Fixture cases: `TestAHeldStartDoesNotResumePastItsSavedStop/older_than_the_stop_on_ungated_pool`, `TestAHeldStartDoesNotResumePastItsSavedStop/at_the_stop_on_ungated_pool`, `TestAHeldStartDoesNotResumePastItsSavedStop/older_than_the_stop_on_gated_pool`, `TestAHeldStartDoesNotResumePastItsSavedStop/at_the_stop_on_gated_pool`.

Eligible cases: `TestAHeldStartDoesNotResumePastItsSavedStop/newer_than_the_stop_on_ungated_pool`, `TestAHeldStartDoesNotResumePastItsSavedStop/newer_than_the_stop_on_gated_pool`.

Rows use assigned IDs without a leased-row settlement. Resumes, tasks and start records are asserted.

First-assertion expectations are in the corresponding control arm.

### checker-start-outside-workflow (partial)

Patch `omit-checker-start-outside-workflow.patch` · SHA-256 `3bf82fa507123c1f81b086d161044c445595694b7270fbd4bd2287905c6d3b08`.

Fixture cases: `TestAQueuedProductionCheckLookDoesNotStartAfterAnAncestorStop`.

Eligible cases: none found.

The case sets a stopped look, which can be discarded by whyLookEnded before the isolated checker-start guard. No unmasked leased eligible pair.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### workflow-start-outside-workflow (partial)

Patch `omit-workflow-start-outside-workflow.patch` · SHA-256 `78333c5ac948038a6cb0f0c402f99ab1ab976fc89ce04431f16e9014946e7f27`.

Fixture cases: `TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped/the_daemon_already_recorded_the_move`.

Eligible cases: none found.

An end-to-end stopped architect reaches other admission guards too. No independent fixture pins this guard with the other guards eligible.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### first-architect-admission-stopped (missing)

Patch `omit-first-architect-admission-stopped.patch` · SHA-256 `59aa4d096bef388703d77fe64e14d8aa772371a39969096ba7cd01fc832c37f6`.

Fixture cases: none found.

Eligible cases: none found.

No test in the head found that isolates firstArchitectAdmissionStopped through the registry with a real leased row and an allowed first admission.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### released-acceptance-architect-inactive (partial)

Patch `omit-released-acceptance-architect-inactive.patch` · SHA-256 `fe108a03b593591efe644d963649a869b85f1a272bc918e59f68145d0f90fa83`.

Fixture cases: `TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped/moved_after_the_outbox_accepted_its_start`.

Eligible cases: `TestProjectReleaseBootStartsTheAcceptanceArchitectWithEarlierRequests/a_queued_deadline_whose_ask_changed`.

The case moves Dispatch state after outbox acceptance and tests the later process guard, not a controlled negative receipt at this registry validator.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### stopped-step-role (partial)

Patch `omit-stopped-step-role.patch` · SHA-256 `27232a339734ddbb960b3a0dce6c9e864bd27b5327783f5028f9020f1e4734b7`.

Fixture cases: `TestAStoppedStepsRoleStaysStoppedWhenItsIssueLeavesItsTree`.

Eligible cases: none found.

The real stale row settles and the implementer stays stopped, but no matched eligible row isolates this guard.

First-assertion expectations are in the corresponding control arm.

### member-of-lingering-tree (partial)

Patch `omit-member-of-lingering-tree.patch` · SHA-256 `89d0c2e1f9e7f5063fe10cf8755bc57284bf0bdfbf313b0cebf4bb3833c5502e`.

Fixture cases: `TestANewsOnlyStartOfAChildsArchitectWithNoClaimFinishesWhileItsTreeDoesNotRun`.

Eligible cases: none found.

News-only eligibility and start-root state overlap the lingering guard. No isolated lingering versus active leased pair.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### invalidated-wait (missing)

Patch `omit-invalidated-wait.patch` · SHA-256 `f531a72cd3de16604e1542dff0d9951516c84db6656a38b275065700333ce136`.

Fixture cases: none found.

Eligible cases: `TestProjectReleaseBootStartsTheAcceptanceArchitectWithEarlierRequests/a_queued_deadline_whose_ask_changed`.

No independent stale-with-no-resume supervise fixture found; TestADeadlineOfAWaitThatCanNeverBeCurrentAgainFinishes exercises wait_due instead.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### stop-superseded-by-newer-start (partial)

Patch `omit-stop-superseded-by-newer-start.patch` · SHA-256 `eee9ed762e47d2e92bed308091ae5ba02a1f679a60d3a43fb5e077e878dfd682`.

Fixture cases: `TestAStopSupersededByANewerStartNeverActs`.

Eligible cases: none found.

The test measures the refused stop and preserved new task, but does not settle the real leased row or pair an issue_close supersession case.

First-assertion expectations are in the corresponding control arm.

### invalidated-wait-valid-resume (partial)

Patch `omit-invalidated-wait-valid-resume.patch` · SHA-256 `68e83153ec5ba6a59f9dcbba841b1ffbc4df949b730ac655748b3bbd0c446a50`.

Fixture cases: `TestProjectReleaseBootStartsTheAcceptanceArchitectWithEarlierRequests/a_queued_deadline_whose_ask_changed`.

Eligible cases: none found.

The boot test can also recover through earlier-generation or phase conversion. No control-ready case isolates this wait conversion from other release paths.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### supervise-generation (partial)

Patch `omit-supervise-generation.patch` · SHA-256 `19fb27eac312b466c31384fe879c97133cea0971560cda72aadd10906d914ddf`.

Fixture cases: `TestSuperviseDropsStaleRowsAmongCurrentRows`.

Eligible cases: `TestSuperviseDropsStaleRowsAmongCurrentRows`.

The mixed case reaches the registry and settles rows, but its stale/current comparison uses beforeExecute and log text rather than the machine or a consumer.

First-assertion expectations are in the corresponding control arm.

### supervise-phase (partial)

Patch `omit-supervise-phase.patch` · SHA-256 `cb0c01711f220c24157a65385b5e1d09cb2ed0ab1190b9ab4f276524d38435c0`.

Fixture cases: `TestSuperviseDropsStaleRowsAmongCurrentRows`.

Eligible cases: `TestSuperviseDropsStaleRowsAmongCurrentRows`.

The mixed case reaches the registry and settles rows, but its stale/current comparison uses beforeExecute and log text rather than the machine or a consumer.

First-assertion expectations are in the corresponding control arm.

### task-end-saved-recipient (covered)

Patch `d-remove-resend.patch` · SHA-256 `849c33e8af5012a1844f966dcacbeb671d480c770806d9bd103cd19f6b7f4194`.

Fixture cases: `TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession`.

Eligible cases: `TestOutboxTaskEndReplaysToItsActualMailbox`.

Source contains an eligible pair and an omission assertion.

First-assertion expectations are in the corresponding control arm.

### notice-saved-topic (covered)

Patch `e-remove-saved-topic.patch` · SHA-256 `e5114b30da0852e9593d0d857358e8fdea593ac2b9ddb5fb61bd143e3e285553`.

Fixture cases: `TestIndependentSavedNoticeTopicWins`.

Eligible cases: `TestOutboxTaskEndReplaysToItsActualMailbox`.

Source contains an eligible pair and an omission assertion.

First-assertion expectations are in the corresponding control arm.

### active-pause (partial)

Patch `omit-active-pause.patch` · SHA-256 `68e6a928f0c41d1cf9da9d9c0b583e9046bcbf10592c482548e7af9cd5f6b2fb`.

Fixture cases: `TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume/a_one-minute_pause`, `TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume/a_pause_past_the_bound`.

Eligible cases: `TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume`.

Checks zero offers, pending while paused and retry on resume. It never delivers to a live mailbox in that paired case.

First-assertion expectations are in the corresponding control arm.

### held-session (covered)

Patch `omit-held-session.patch` · SHA-256 `80508aae9aaa6e38a1f6dfb9a833b7cb3076f883e0b76a9e6e0d52f306b42063`.

Fixture cases: `TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession`.

Eligible cases: `TestOutboxTaskEndReplaysToItsActualMailbox`.

Source contains an eligible pair and an omission assertion.

First-assertion expectations are in the corresponding control arm.

### listener-refusal (covered)

Patch `g-settle-any-nil-task-end.patch` · SHA-256 `e762980c857749865640381868257697e894a19f2f12a07da38c205f9d849cf4`.

Fixture cases: `TestATaskEndTheListenerRefusesStaysQueued/a_holder_that_refuses_the_delivery_mode`, `TestATaskEndTheListenerRefusesStaysQueued/a_grant_that_denies_the_forward`, `TestATaskEndTheListenerRefusesStaysQueued/a_key_the_listener_ended`.

Eligible cases: `TestATaskEndTheListenerRefusesStaysQueued`.

Source contains an eligible pair and an omission assertion.

First-assertion expectations are in the corresponding control arm.

### core-point-in-lock-verdict (covered)

Patch `omit-core-point-in-lock-verdict.patch` · SHA-256 `d482227d4170e3f935a8682eb14157413c150b23b2a075452479dd2b7434cd3d`.

Fixture cases: `TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure/a_point_with_no_obligation_or_imported_work_is_dropped`.

Eligible cases: `TestADuePointIsDeliveredAndAPointNoRunnerTakesIsAFailure/a_due_point_of_an_open_obligation_is_delivered`.

Source contains an eligible pair and an omission assertion.

First-assertion expectations are in the corresponding control arm.

### core-outage-ended (partial)

Patch `omit-core-outage-ended.patch` · SHA-256 `4c9153c1457c3f26096f9e941606142326db942238930668b7069dd9615d5c4a`.

Fixture cases: `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/late_join_still_records_a_receipt`, `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/duplicate_end`, `TestLegionOutageJoinAfterItsItemEndedAnswersEnded`.

Eligible cases: `TestCoreOutageUsesTheDecisionOfOneDispatchWrite/open_join`, `TestLegionOutageOpensCommentsAndClosesOnce`.

Provider cases prove keyed writes, ended receipts and no comment. The daemon stand-in invokes Registry.Run on a synthetic row without a leased-row settlement.

First-assertion expectations are in the corresponding control arm.

### saved-ci-issue-closed (missing)

Patch `omit-saved-ci-issue-closed.patch` · SHA-256 `6bf4a10c5b1827186e0710da5ad3cb69867579996b87e5b6ca507a7f55f3085a`.

Fixture cases: none found.

Eligible cases: `TestACIFailureReplaysAnAcceptedSendWhoseReplyWasLost`.

The authored pull-merges case closes the pull request only. No closed-issue attempt-bound counterpart was found.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### saved-ci-pr-closed (partial)

Patch `omit-saved-ci-pr-closed.patch` · SHA-256 `4e16b6471dd157c510ce716335fb76bd1ce460867f7a5095c6472953fd4cbfa1`.

Fixture cases: `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_merges`.

Eligible cases: `TestACIFailureReplaysAnAcceptedSendWhoseReplyWasLost`.

The real merged-pull fixture asserts sender/receiver counts and durable discard. A separate registry arm with pre-execution instrumentation for a closed pull was not found.

First-assertion expectations are in the corresponding control arm.

### saved-ci-wrong-head (covered)

Patch `omit-saved-ci-wrong-head.patch` · SHA-256 `da19b73db0dec4d7880c35da518dc6d48ae3e830aa3d256be0351b241ae2f1eb`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/saved_role_message_with_an_attempt_for_a_superseded_head`, `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_head_moves`, `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/pull_head_moves_after_Envoy_accepted_the_send`.

Eligible cases: `TestACIFailureReplaysAnAcceptedSendWhoseReplyWasLost`.

The registry stale head fixture asserts validator entry and settlement. The two real changed-head fixtures independently assert recipient counts, durable discard and no retry send.

First-assertion expectations are in the corresponding control arm.

### saved-ci-current-head-not-failing (covered)

Patch `omit-saved-ci-current-head-not-failing.patch` · SHA-256 `7dc804eaddc4516c6d9459d8e1ea491ceb52cee2401cb9b496c5949ea3a31f8f`.

Fixture cases: `TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend/check_passes`.

Eligible cases: `TestACIFailureReplaysAnAcceptedSendWhoseReplyWasLost`.

Source contains an eligible pair and an omission assertion.

First-assertion expectations are in the corresponding control arm.

### saved-ci-attempt-bound-successor (partial)

Patch `omit-saved-ci-attempt-bound-successor.patch` · SHA-256 `7c3bc83e4b50930269549b31dae7dfcd1cc23481a8950a77a634babffda7f62e`.

Fixture cases: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost`.

Eligible cases: `TestACIFailureReplaysAnAcceptedSendWhoseReplyWasLost`.

The exact successor-count test is present and names both recipients and keys. The original base was red, and its result at this corrected head cannot be inferred.

First-assertion expectations are in the corresponding control arm.

### closed-child-saved-nonancestor (partial)

Patch `omit-closed-child-saved-nonancestor.patch` · SHA-256 `66db56fa184b32f2295d4eb0cdfe792ff5be748e607ed0103c9b9ea074848019`.

Fixture cases: `TestAClosedChildNoticeDropsItsSavedFormerAncestorBeforeExecution`.

Eligible cases: `TestACopyOfAClosedChildCheckNoticeGoesOutUnderItsRowsKey`.

The real leased former-destination case asserts zero publishes; a separate eligible case routes the copy. The executor has a second ancestry check, so the isolated validator omission is caught by the hook rather than a real wrong publish.

First-assertion expectations are in the corresponding control arm.

### stale-table-lease (partial)

Patch `omit-stale-table-lease.patch` · SHA-256 `135dcb06b06d3a331eb4f0c195318b4bc3f248a384fa754966cbad17dbfc4bb3`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/notice_deleted_under_its_lease`.

Eligible cases: `TestAStaleRowIsDroppedByItsValidator/fresh_notice`.

The stale row is deleted to simulate lease loss. The test checks publish count and the eligible recipient/key, but not disposition of a row whose lease was superseded while it still exists.

First-assertion expectations are in the corresponding control arm.

### stale-table-gate (partial)

Patch `omit-stale-table-gate.patch` · SHA-256 `7decbb77bf621f4020ac55c4c0027cb05ac39ddbac12539963883ecfacf51f9f`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/unchanged_gate_with_no_basis`.

Eligible cases: `TestAGateSeedAnswersAGateWaitOnlyWhenTheRequestIsWithTheAgent`.

The table checks executor entry and row removal without asserting the relevant external effect.

First-assertion expectations are in the corresponding control arm.

### stale-table-basis-no-wait (partial)

Patch `omit-stale-table-basis-no-wait.patch` · SHA-256 `def91f13787154186a1806017bbd4de8e800554081f3320bfc0a4c07a5f38724`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/pending_basis_no_longer_awaited`.

Eligible cases: `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/the_root_left_under_a_release_that_ended_no_wait`.

The table checks executor entry and row removal without asserting the relevant external effect.

First-assertion expectations are in the corresponding control arm.

### stale-table-basis-generation (covered)

Patch `omit-stale-table-basis-generation.patch` · SHA-256 `e546d677f033a3d146854b9e79e198009249953905f4acce1ca12e59bda0dba2`.

Fixture cases: `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/a_seed_of_another_generation`.

Eligible cases: `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/the_root_left_under_a_release_that_ended_no_wait`.

Source contains an eligible pair and an omission assertion.

First-assertion expectations are in the corresponding control arm.

### stale-table-basis-registration (covered)

Patch `omit-stale-table-basis-registration.patch` · SHA-256 `c90cea5e679a2eb0b762c3382aa6e270b5872df95eb1672baa0888525ee659c8`.

Fixture cases: `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/a_seed_of_a_registration_the_wait_was_replaced_since`.

Eligible cases: `TestAPendingBasisSeedNoStepWaitsOnEndsWithoutARead/the_root_left_under_a_release_that_ended_no_wait`.

Source contains an eligible pair and an omission assertion.

First-assertion expectations are in the corresponding control arm.

### stale-table-verification-closed (partial)

Patch `omit-stale-table-verification-closed.patch` · SHA-256 `c3d6d26a51f6a2be1b11648c6c1c30bf2e6bb578540ddad42c6ddb47e0bda906`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_closed_issue`.

Eligible cases: none found.

The stale table observes the hook and row removal. No matched eligible verification-read fixture asserts the newly enqueued keyed notice for this predicate.

First-assertion expectations are in the corresponding control arm.

### stale-table-verification-other (partial)

Patch `omit-stale-table-verification-other.patch` · SHA-256 `d8be5a417801c39b79c906156827e56acfeb3d8a37cecddff11734b249bb2440`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/verification_read_answered_for_another_issue`.

Eligible cases: none found.

The stale table observes the hook and row removal. No matched eligible verification-read fixture asserts the newly enqueued keyed notice for this predicate.

First-assertion expectations are in the corresponding control arm.

### stale-table-verification-no-report (partial)

Patch `omit-stale-table-verification-no-report.patch` · SHA-256 `0cdaf643e5ce0c38825008a245832b6a7306b20e860e0309e362e93d063e8fd4`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_delivery_Dispatch_no_longer_reports`.

Eligible cases: none found.

The stale table observes the hook and row removal. No matched eligible verification-read fixture asserts the newly enqueued keyed notice for this predicate.

First-assertion expectations are in the corresponding control arm.

### stale-table-verification-no-checks (partial)

Patch `omit-stale-table-verification-no-checks.patch` · SHA-256 `7e802ba6d3ec633483daa0655bb792ad437ce7b4394c761d48bde055d39b4424`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/verification_read_whose_deliveries_no_longer_need_checks`.

Eligible cases: none found.

The stale table observes the hook and row removal. No matched eligible verification-read fixture asserts the newly enqueued keyed notice for this predicate.

First-assertion expectations are in the corresponding control arm.

### stale-table-verification-uncovered (partial)

Patch `omit-stale-table-verification-uncovered.patch` · SHA-256 `7970c56fa2efe97620294f3173f6175fe1f739e280a75c17159abd26ea82a6b9`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/verification_read_for_a_delivery_its_result_does_not_cover`.

Eligible cases: none found.

The stale table observes the hook and row removal. No matched eligible verification-read fixture asserts the newly enqueued keyed notice for this predicate.

First-assertion expectations are in the corresponding control arm.

### stale-table-design-news (partial)

Patch `omit-stale-table-design-news.patch` · SHA-256 `73fde9d06fff2c798e825c459345dbf496b95436ffb06bce91c7ee0dca295aba`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/design_news_with_no_standing_obligation`.

Eligible cases: `TestDesignNewsReachesTheRoleOfARunningPlanRoleStep`.

The table checks executor entry and row removal without asserting the relevant external effect.

First-assertion expectations are in the corresponding control arm.

### stale-table-claim-release (partial)

Patch `omit-stale-table-claim-release.patch` · SHA-256 `c9dcd2067259d31fbff78f5aa20b54e53d2a197497f865bbef356514b3ed4a8c`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/claim_release_with_no_held_claim`.

Eligible cases: none found.

The table checks executor entry and row removal without asserting the relevant external effect.

First-assertion expectations are in the corresponding control arm.

### stale-table-dispatch-comment (partial)

Patch `omit-stale-table-dispatch-comment.patch` · SHA-256 `a0ac7c89bb07b270f4af61045ed0dd9c8c7f0b16780d15a9d79b4cfdc8e03d0e`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/Dispatch_already_has_the_comment`.

Eligible cases: none found.

The table checks executor entry and row removal without asserting the relevant external effect.

First-assertion expectations are in the corresponding control arm.

### stale-table-unsaved-role-message (partial)

Patch `omit-stale-table-unsaved-role-message.patch` · SHA-256 `97f25e49c40144a25d1593d346e994c02dd457c6186ca820ce89c1bdf02484db`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/role_message_for_a_superseded_pull_request_head`.

Eligible cases: `TestAnOldHeadNoticeDoesNotReachOrDelayItsReturningChecker`.

The stand-in supplies a superseded head and no failing check. A second guard can still drop the notice after omitting the wrong-head predicate.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### stale-table-saved-role-no-attempt (partial)

Patch `omit-stale-table-saved-role-no-attempt.patch` · SHA-256 `3f28644b292f358670549f095dd537f2bd0468a5002b08ffd97553e94ecf10fb`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/saved_role_message_without_an_attempt_for_a_superseded_head`.

Eligible cases: none found.

The stand-in supplies a superseded head and no failing check. Later current-failure validation can mask this omission; historical J separately probes the executor-boundary guarantee.

Patch applies. No isolated first-failure assertion verified from the authored fixtures.

### stale-table-person-wait (partial)

Patch `omit-stale-table-person-wait.patch` · SHA-256 `8e30abdb64d55676a56d7e56cb9d610dc923322ebba5238b734ab5fbefe58ba7`.

Fixture cases: `TestAStaleRowIsDroppedByItsValidator/person_deadline_no_longer_awaited`.

Eligible cases: `TestArchitectPersonWait`.

The table checks executor entry and row removal without asserting the relevant external effect.

First-assertion expectations are in the corresponding control arm.

## Offline preflight

Bash syntax, ShellCheck, `git diff --check`, the exact launch-payload round trip, and all 59 manifest hashes passed. The launcher SHA-256 is listed separately. All 50 patch files applied and reversed individually against exact source bytes. The final stub run exercised the 40 runnable controls, both Bazel modes, real-Dispatch suite routing, and the pinned proposed-merge test, vet and compile routes. The only planned aggregate failure in the stub run was the coverage ledger. No real tests or build-service Job have run in this admission phase.

Three entries lack their independently discriminating fixture in the signed head:

- A real leased start refused by `firstArchitectAdmissionStopped`, with a paired allowed admission. The held-child tests suppress the start before a row reaches that guard.
- A `supervise` wait-time start that is invalidated and cannot resume. The separate `wait_due` test does not exercise that guard.
- A saved attempt-bound CI notice on a closed issue. The real retry test changes the pull to merged while leaving the issue open.

## SHA-256 manifest

```text
9173264aadde91fe032c8f28c504e5a0a78a75533e956759ffb944ad76474091  driver.sh
f18b6ff4100f2d1f77dcdc37a893bbf1b4ae39bcb5193019e449e9fb602a7fe9  verify.py
f8c7abc1af95c847a01654c3f49a86a985620b01d16b45cdb6e432a29c4b44dd  matrix.json
5c46ba66fc332c2ee700feb271ce67fe921c6348516287458c03447f7001622d  guard-requirements.json
0ed468ba6163e571a9126947599b9bfaea3ee424b6c803eb32529e1fe607c78a  base-comparison.json
5cec8a2259a8002d48a30c04d58c10455ca1732e21fc1143b48ee371cf37d0b5  subject.json
bd62b93b29f794adcd18c5eb28ede050df7a9fe2f11d440f76c69abd364ba6b9  saved-topic.probe
7b9c662ab1346c5dc187d96ef9265307f773741f51a8aacdc4e0ca6a5e2b3b16  architecture.probe
13dbda15bb0d1817265224f050a2f366ab47df90b7a7e9dd1d70a3ddab4e1c33  seal.py
7e24bc295cd3601adcdc7d0599c71e36f47b387faecf45095f775147f0280ea1  patches/a-empty-notice-verdict.patch
ed151c4a0d7755909a65822d55c3a6b5154d0e8e1d48c0bc41ee17c4d710f196  patches/b-last-descriptor-wins.patch
5d8af0dfda3a8ef431859b92b51c5046e9e88342c3409e9585979c7f61d555dd  patches/c-drop-core-point.patch
849c33e8af5012a1844f966dcacbeb671d480c770806d9bd103cd19f6b7f4194  patches/d-remove-resend.patch
e5114b30da0852e9593d0d857358e8fdea593ac2b9ddb5fb61bd143e3e285553  patches/e-remove-saved-topic.patch
ac27bdfa5d84d1d82f09e89ba52c356e254d1f45d9a0b19f15bf476e4ebfcabb  patches/f-remove-both-replay-protections.patch
e762980c857749865640381868257697e894a19f2f12a07da38c205f9d849cf4  patches/g-settle-any-nil-task-end.patch
3ed11cd184aa90f6a775f3a6a025299e6649ec1245617be98d763ae24298b453  patches/h-omit-outbox-component-path.patch
de939cbe468be057a7a3ef948f84ed700a44c9aaa18c8637ec435144855066d3  patches/i-supervise-drop-after-executor-entry.patch
400333b45ce5967808acfb4203c64bee155e8265fb7e304f31a2de2441a5a983  patches/j-saved-check-drop-after-executor-entry.patch
68e6a928f0c41d1cf9da9d9c0b583e9046bcbf10592c482548e7af9cd5f6b2fb  patches/omit-active-pause.patch
3bf82fa507123c1f81b086d161044c445595694b7270fbd4bd2287905c6d3b08  patches/omit-checker-start-outside-workflow.patch
66db56fa184b32f2295d4eb0cdfe792ff5be748e607ed0103c9b9ea074848019  patches/omit-closed-child-saved-nonancestor.patch
4c9153c1457c3f26096f9e941606142326db942238930668b7069dd9615d5c4a  patches/omit-core-outage-ended.patch
d482227d4170e3f935a8682eb14157413c150b23b2a075452479dd2b7434cd3d  patches/omit-core-point-in-lock-verdict.patch
59aa4d096bef388703d77fe64e14d8aa772371a39969096ba7cd01fc832c37f6  patches/omit-first-architect-admission-stopped.patch
80508aae9aaa6e38a1f6dfb9a833b7cb3076f883e0b76a9e6e0d52f306b42063  patches/omit-held-session.patch
68e83153ec5ba6a59f9dcbba841b1ffbc4df949b730ac655748b3bbd0c446a50  patches/omit-invalidated-wait-valid-resume.patch
f531a72cd3de16604e1542dff0d9951516c84db6656a38b275065700333ce136  patches/omit-invalidated-wait.patch
89d0c2e1f9e7f5063fe10cf8755bc57284bf0bdfbf313b0cebf4bb3833c5502e  patches/omit-member-of-lingering-tree.patch
68ef4b90ae1ea761965eafd735c32daa88c70f7a92e2c209d163c3e60d3cbc49  patches/omit-old-tree-machine-moved.patch
d2746e8bbc5253be6e3fa709eb10761876f36ab2198fd4e4d0a7d0d1bcc6799e  patches/omit-pod-or-turn-fenced-old-tree-stop.patch
eba49debe0b54cd6f545c7be0a85298ad1f4079081b82f55b2bbd8bdf34dde1c  patches/omit-queued-start-before-stop-fence.patch
fe108a03b593591efe644d963649a869b85f1a272bc918e59f68145d0f90fa83  patches/omit-released-acceptance-architect-inactive.patch
7c3bc83e4b50930269549b31dae7dfcd1cc23481a8950a77a634babffda7f62e  patches/omit-saved-ci-attempt-bound-successor.patch
7dc804eaddc4516c6d9459d8e1ea491ceb52cee2401cb9b496c5949ea3a31f8f  patches/omit-saved-ci-current-head-not-failing.patch
6bf4a10c5b1827186e0710da5ad3cb69867579996b87e5b6ca507a7f55f3085a  patches/omit-saved-ci-issue-closed.patch
4e16b6471dd157c510ce716335fb76bd1ce460867f7a5095c6472953fd4cbfa1  patches/omit-saved-ci-pr-closed.patch
da19b73db0dec4d7880c35da518dc6d48ae3e830aa3d256be0351b241ae2f1eb  patches/omit-saved-ci-wrong-head.patch
e546d677f033a3d146854b9e79e198009249953905f4acce1ca12e59bda0dba2  patches/omit-stale-table-basis-generation.patch
def91f13787154186a1806017bbd4de8e800554081f3320bfc0a4c07a5f38724  patches/omit-stale-table-basis-no-wait.patch
c90cea5e679a2eb0b762c3382aa6e270b5872df95eb1672baa0888525ee659c8  patches/omit-stale-table-basis-registration.patch
c9dcd2067259d31fbff78f5aa20b54e53d2a197497f865bbef356514b3ed4a8c  patches/omit-stale-table-claim-release.patch
73fde9d06fff2c798e825c459345dbf496b95436ffb06bce91c7ee0dca295aba  patches/omit-stale-table-design-news.patch
a0ac7c89bb07b270f4af61045ed0dd9c8c7f0b16780d15a9d79b4cfdc8e03d0e  patches/omit-stale-table-dispatch-comment.patch
7decbb77bf621f4020ac55c4c0027cb05ac39ddbac12539963883ecfacf51f9f  patches/omit-stale-table-gate.patch
135dcb06b06d3a331eb4f0c195318b4bc3f248a384fa754966cbad17dbfc4bb3  patches/omit-stale-table-lease.patch
8e30abdb64d55676a56d7e56cb9d610dc923322ebba5238b734ab5fbefe58ba7  patches/omit-stale-table-person-wait.patch
3f28644b292f358670549f095dd537f2bd0468a5002b08ffd97553e94ecf10fb  patches/omit-stale-table-saved-role-no-attempt.patch
97f25e49c40144a25d1593d346e994c02dd457c6186ca820ce89c1bdf02484db  patches/omit-stale-table-unsaved-role-message.patch
c3d6d26a51f6a2be1b11648c6c1c30bf2e6bb578540ddad42c6ddb47e0bda906  patches/omit-stale-table-verification-closed.patch
7e802ba6d3ec633483daa0655bb792ad437ce7b4394c761d48bde055d39b4424  patches/omit-stale-table-verification-no-checks.patch
0cdaf643e5ce0c38825008a245832b6a7306b20e860e0309e362e93d063e8fd4  patches/omit-stale-table-verification-no-report.patch
d8be5a417801c39b79c906156827e56acfeb3d8a37cecddff11734b249bb2440  patches/omit-stale-table-verification-other.patch
7970c56fa2efe97620294f3173f6175fe1f739e280a75c17159abd26ea82a6b9  patches/omit-stale-table-verification-uncovered.patch
eee9ed762e47d2e92bed308091ae5ba02a1f679a60d3a43fb5e077e878dfd682  patches/omit-stop-superseded-by-newer-start.patch
27232a339734ddbb960b3a0dce6c9e864bd27b5327783f5028f9020f1e4734b7  patches/omit-stopped-step-role.patch
19fb27eac312b466c31384fe879c97133cea0971560cda72aadd10906d914ddf  patches/omit-supervise-generation.patch
cb0c01711f220c24157a65385b5e1d09cb2ed0ab1190b9ab4f276524d38435c0  patches/omit-supervise-phase.patch
78333c5ac948038a6cb0f0c402f99ab1ab976fc89ce04431f16e9014946e7f27  patches/omit-workflow-start-outside-workflow.patch
f290989f1f5c746487a9f573c4d0561bb2496a7bbd1ded26b7428119f8b1f5cb  launch.py
```
