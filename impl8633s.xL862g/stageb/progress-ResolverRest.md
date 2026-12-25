# ResolverRest progress (2026-12-25 05:45Z, waiting on Job 2)

Workspace /legion/scratch/tmp/ws-rs (jj workspace `rs`).
- 5c7d8055 (change xukwxuqw): the contract-only unknown_until commit, on 51d015a1. It is sent to Main (largest FanoutContextState 34,653 B).
- @ holds everything else, uncommitted: part (9) on the scan arm, the start's unknown state, context_lost in Step, and items 1–3.

## Job 2 (running since 05:06Z)
- /legion/scratch/tmp/rs-jobs/job2.{out,log,exit}.
- Its diff was staged at 05:06. It holds part (9) with the old seeding rule (FollowStateAt and the stand-in id); none of the work after that is in it.
- Red phase: the three new scan tests with fix9.diff reversed. Green phase: whole protocol, store, scan, router, service and replay.
- When it ends, check that the red phase FAILs all three tests. The green phase's start_heads results describe the OLD rule; test A changed since (context 2 now registers following alpha and expects u2, t2), so its green result needs Job 3 at the new head.

## Since Job 2's diff, all vet-clean (protocol, store, scan, router), gofmt-clean
- Unknown-until behaviour:
  - protocol ContextState.UnknownUntil.
  - ApplyHead takes only the awaited change's record, as for a context no head has spoken for.
  - RetainedState: the head is in force from F unless a retained record names its change; then the context is lost until that record. No stand-in id.
  - store StartState reads only the epoch and change of each record; Resume and ContextStateValue carry unknown_until.
- context_lost: Step counts every StatusLost context a source would reach (protocol route.go unknownContexts).
  - New test: protocol/context_lost_live_test.go. Run in the pod: FAIL before (all three rows show `counts context_lost for []`), ok after.
- Item 1: scan readBucketAfterHold. store.HoldMarks; a new bucket restore after a writer hold → ReadStartHeads + awaitStartLanding (rec nil: no stored since).
  - Test: TestABucketRestoreUnderAWriterHoldStopsALiveOwnersCopiesUntilItsHeadsLand.
- Item 2: scan writeWitness after Resolve in decide (rows 3/4, confirmed registration, the witness not already that pair), on the pinned HeadAttempt; on an error it holds the source.
  - Test: scan/witness_live_test.go TestAThirdRowPairOfAConfirmedRegistrationIsWrittenAsItsWitness.
- Item 3: router readAfterHold uses ReadHeadEpochs; a new bucket restore → read every head key + awaitHeads; recoverRouter → startHeads (below or bucket restore), sets the view at F through StartState and appends viewChanges at F. PartitionHeads reads every partition for RouterSlot.
  - Test: router/start_heads_live_test.go TestARestartBelowTheFirstSequenceRoutesByEachContextsHeadKey.
- Controls:
  - rs-mkctl11.sh (copies in /legion/scratch/tmp/rs-ctl11) makes: start-reads-no-head-key, head-in-force-before-its-record, unknown-until-ignores-its-record, unknown-state-not-counted, start-copies-before-landing, start-wait-restarts-at-takeover, bucket-restore-reads-no-head-key, bucket-restore-not-read-after-hold, witness-not-written, router-view-not-set-at-start. It removes start-seeds-from-current-head.
  - Remade, because my edits moved their context: family-by-follow, sender-notice-bypass-current, sender-notice-holds-source, stale-loss-as-kept (rs-refuzz.sh); owner-keeps-configured-epoch, router-keeps-checkpoint-below-first (by hand, /legion/scratch/tmp/rs-ctl12).
  - All 434 patches apply.
- Fragment: updated.

## Next
1. Job 2 ends: read it.
2. Launch Job 3a (/legion/scratch/tmp/rs-job3a-body.sh: the 7 new tests at the head, then 17 controls), then Job 3b (rs-job3b-body.sh: the new tests, then 16 controls). One at a time.
3. Commit the parts as wip once Job 3 shows them, and send Main each commit id.
