# m-delivery replay interfaces

Baseline: `5dd96109c02aa298ac93eeeeada36be58cadc953`. All source paths below are relative to `packages/daemon/internal/` in that archive unless a different tree is named.

## Execution status

The one authorized compile command was run once:

```text
bash /legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence/compile-baseline.sh
cgroup memory before compile: 4425207808
[Command timed out after 600 seconds]
Wall time: 600.01 seconds
```

The tool supplied no numeric process exit status and no compiler diagnostics. The compile slot was released to Main immediately. This attempt used the earlier, untrimmed `go test -c` command and predates the additional shared-path file. It establishes neither compilation nor a behavioral finding. It has not been rerun.

The final batch remains unrun by this worker. `replay-baseline.sh` now uses the archive's own `GOWORK`, `go test -trimpath -count=1`, the exact test name and no added build tags, matching `tools/models/internal/runner/go.go:327-335`. Both Go evidence files are copied into the archive. The historical compile script is retained only to identify the attempted command, not as the current build procedure.

## Real paths in the draft

`TestRoleDeliveryModelAgreesWithTheCode` contains 30 deterministic model traces and three independent production-interface controls. Each trace must contain all its requested input states; a disabled input cannot silently turn a short trace into a pass. After each input, comparisons read actual PostgreSQL rows, attempts, workflow records, publisher observations or machine state. Adapter state consists of generated row/pause identities and the external store-failure switch, not expected outcomes.

| Cases | Production inputs and observations |
| --- | --- |
| `role_no_wake`, `role_publish`, `role_wake`, `hook_line`, `status_retry`, `status_bound`, `controller_bound`, `controller_identity`, `leave`, `review_ci`, `check_message`, `gate` | The original shared-store `newPriorityWakeRig`, actual outbox enqueue/claim/execute/settle, `RunOnce`, controlled clock, workflow facts and `notify.New` against the existing HTTP listener rig. |
| `gate_open`, `gate_open_active`, `gate_latest`, `gate_new_approval`, `gate_generation`, `gate_two_steps`, `gate_other_approval` | `newNewsPathRig`, two real `DesignGate` records, `intake.ApplyFact` through engine/admission, `TreeTold` and `GatesOf`, actual issue generation, leased `runRow` and HTTP publications. Both steps' open/version values, the holder's baseline versions and its aggregate `Opening`/`OpeningOwed` are read after each event. The generation input reuses `reopenTheIssue` (`daemon/close_scratch_dispatch_test.go:178-189`), the existing fixture for the stored result of re-admission, and preserves testing to isolate generation from phase. It does not claim to test admission's generation increment algorithm. |
| `held_callback`, `held_callback_retry`, `held_unnamed`, `held_elsewhere`, `held_noholder`, `held_sent_launch` | `mergeForwardRunner`, production spawn/register/ready events, real merge-forward rows and `deliverHeld` -> `endMergeForwardAsk` -> `workflow.MergeForwardAskEnded`. The callback-failure input refuses `FinishLeasedOutbox` through an embedding store wrapper; the production transaction rolls back. Comparisons read the original leased row, actual publication attempts/keys, PostgreSQL `merge_forward.sentLaunch` and any real requeued ask's `sentLaunch`. The existing `holderPublisher` is an observation rig, not a stream: distinct keys are checked, not claimed to prove stream deduplication. |
| `pause_ready`, `pause_second`, `pause_release_before`, `pause_release_after`, `pause_takeover` | The synchronous `newPauseRig` uses real `Store.Pause`, the pause service's resume, `RequestSuspend.Pause`, `projectPause.stopped`, actual `MarkPauseHeldRows`, production resume/register/ready/turn events, `RecordPodRelease`, `StoppedByAPause` and leased role-message attempts. These cover ready before topic ownership, a second pause replacing the row mark without replacing its successful stop, release before a pause, a later release ending the debt and takeover. Comparisons read `held_by_pause`, attempts, the successful stop's history and actual HTTP publications. |
| `existing_architect_notice_publication` | A supported `record.Notice{Kind:"phase-finished"}` goes through the real notice executor and HTTP publisher while an older Dispatch status row retries. The control reads both rows, status attempts, topic, row dedupe key and keep mode. It creates no `wait_bound` notice. |
| `existing_activity_report` | Real `api.NewServer` -> POST `/legion/v1/claims/activity` with a valid test capability -> `Store.PutClaimActivity`; a busy report and then a clear report are read back from the four actual activity columns. This control sends only the baseline's declared JSON fields. |
| `existing_delivery_wake_repair` | Commits the real `Store.TakeDeliveryWake` without resuming the claim, then runs a real hook row. The control reads the original open-resume identity before and after, the actual claim leaving released, zero early publications and the hook's retained first attempt. The delivery executor, not the adapter, repairs the stranded take. |

The aggregate gate rule follows `workflow.putGateTold`, `workflow/gate.go:1982-2018`: each step is persisted and its news computed, but `stands == stood` returns before `tellGateMoved`. A second step closing an already-closed aggregate gate writes no second close message. Reopening only one of two closed steps writes no opening message; the last reopening does. Either step's next aggregate move supersedes the preceding consumer-visible message. The model and named tests were corrected to this rule, and a fault now restores the rejected every-step notification behavior.

## Expected baseline differences, not observed failures

| Case | Owner if the run observes the expected difference |
| --- | --- |
| `role_wake` | p7b, INFRA-4480 R2; `TestARoleMessageToAReleasedRoleWaitsForTheWakeUnderWay`. |
| `hook_line` | p7b, INFRA-4480 R1; `TestAHookPromptOfAMoveBackFromAcceptingWaitsForTheIssuesSlot`. |
| `gate`, `gate_open` | p7b, INFRA-4480 R4; released gate messages must wait without waking. |
| `gate_latest`, `gate_two_steps` | p7b, INFRA-4480 R4; `TestOnlyTheNewestGateMoveToAReleasedHolderIsPublished`. |
| `gate_new_approval`, `gate_other_approval` | p7b round-2; `TestAnOpeningOutrunByANewerApprovedVersionIsNotPublished`. |
| `gate_generation` | p7b round-2; `TestAGateMoveOfAnEarlierGenerationMatchesNoRow`. |
| `status_bound`, `controller_bound` | p7a, R4; `TestAWaitingRowTellsItsRecipientOnceAtItsBoundAndGoesOn`, including the controller's log-only case. |
| `leave` | p7c, INFRA-3433; `TestEveryLeaveTellsTheRoleInATurnToStop`. |
| `review_ci` | p7c, INFRA-3128; `TestAReviewByAnyIdentityReachesTheBranchsRoleHolder`. |
| `check_message` | p7b, INFRA-3493; `TestAPendingLookRoleIsWokenByAMessageAndKeepsItsLooks`. |
| `held_sent_launch` | Already fixed by #6334, commit `a25d8e2f294e62f430eea723df54804ddc0bedff` (INFRA-6219). The baseline payload already has `MergeForwardMessage.SentLaunch` (`record/outbox.go:2835`), but baseline `deliverHeld` has no minimum-launch check (`daemon/merge_queue_removal.go:234-295`). This is executable, not an interface gap. |

All remaining cases are controls of existing behavior. A compile error, short trace or fixture failure is not a behavioral finding. No expected difference above has been observed by running this draft.

## Exact operations absent at the baseline

These are missing production interfaces, not sequences left for an adapter extension.

| Model operation | Missing symbol or representation; source evidence | Consequence and owner |
| --- | --- | --- |
| Generic keyed wait, persisted bound/action/told state, bound notice writer and controller log/state bound | `record.waitPolicies` does not exist. `record.OutboxRow` (`record/record.go:2461-2491`) contains attempts, due time, error, lease, pause mark and state-event identity, but no wait key/bound/action/told record. `outbox.settle` (`daemon/outbox.go:472-519`) logs, finishes or calls `retry`; it never writes a `wait_bound` notice or a controller-bound state effect. | p7a/R4 adds the missing producer and durable representation. `status_bound`/`controller_bound` compare the absence as the requirement's baseline difference. The separate existing-notice control exercises the publication path without inventing the missing producer. A missing wait row cannot be made to publish by fabricating it in the adapter. |
| Gate-message metadata fence | Baseline `record.RoleMessage` (`record/outbox.go:1945-1948`) has only `Role` and `Body`; it has no `Gate` metadata for step, move, version or holder generation. `tellGateMoved` writes those plain messages (`workflow/gate.go:1678-1684,1714-1716`). | p7b adds the fence. Shared gate and told records are replayed; the draft compares their consumer-visible delivery outcomes, not invented row metadata. |
| Released-message read/queued-start/read race | Baseline has no `wakeUnderWay`, `roleMessageWay` or `record.Store.MoveStartQueued` operation. `roleMessage` makes one claim read (`daemon/outbox.go:2349`) and returns at its released branch (`2359-2362`) before any ordinary-message wake/start reread. `wakeComing` exists (`daemon/wake.go:423-431`), but this ordinary-message branch does not call it. | p7b introduces the missing ordinary-message read path and its race test `TestARoleMessageWhoseWakeLandsBetweenItsReadsWaitsForIt`. `role_wake` drives the existing queued listener-wake input; the missing second read cannot be paused or interleaved as a nonexistent baseline operation. The existing committed-take repair is covered separately below. |
| Reviewer delivery contract-floor read | `supervise.Deps.DeliveryWaits` is absent from baseline `Deps` (`supervise/machine.go:1158`); `deliverHeld` has no floor callback between its failed-claim and released-gate checks (`daemon/merge_queue_removal.go:234-254`). | Already added by #6377, commit `634db057dd618f0b70e4d262db3a60db2ebabbfd`. There is no floor answer input to inject into baseline `deliverHeld`. |
| Reviewer's recorded-head/busy/read-error delivery gate | Baseline has neither `outbox.reviewerAtRecordedHead` nor `supervise.Machine.ReviewHeadHolds`; after registration checks, `deliverHeld` publishes immediately (`daemon/merge_queue_removal.go:266-275`). | Already added by #6377, same commit. The model's head-current/old/busy/read-error inputs target those absent operations; they are not simulated by changing an unrelated baseline field. |
| Explicit credit for an unnamed holder in the delivery callback | Baseline `heldMessage` (`daemon/merge_queue_removal.go:176-186`) has no `creditUnnamedHolder` option, and `deliverHeld` credits only a nonempty matching holder (`282-287`). | Added by #6334. The default unnamed-holder callback and its real follow-up ask are replayed. The explicit delivery-time option cannot be passed to the older struct. Baseline workflow credit from a payload's nonzero `SentLaunch` is a different, existing operation (`workflow/merge_forward.go:500-518`), not a replacement for that missing option. |
| Persistence-failure report, start/error storage, API claim/state projection and its minute/hour/burst notification sweep | `claim.SessionActivity` (`claim/wire.go:256-260`) declares only `At`, `BackgroundWork`, `Phase`: no `PersistenceFailure` member or failure-start/error type exists. `api.server.activity` (`api/claims.go:425-459`) accepts that exact type and calls `PutClaimActivity`. The latter writes only `activity_at`, `activity_background`, `activity_kinds`, `activity_next_reminder_at` (`store/claims.go:145-175`), with no failure record or notification sweep. | p2, INFRA-5660 R2 supplies the new operation. No future nested JSON layout is invented. The existing route control proves storage/clear of the actual four activity columns only; it cannot create a failure start, read a nonexistent failure state, or trigger the absent sweep. |

## Committed delivery-wake repair control

`existing_delivery_wake_repair` covers the existing repair in `outbox.deliveryWake` (`daemon/wake.go:435-497`), including the refused-open-resume branch (`473-495`). It uses the real `Store.TakeDeliveryWake` commit and deliberately omits only the following in-process resume, the state a crash between the two leaves. A subsequent real hook attempt resumes the released claim, retains the same open-resume ID and waits for registration without publishing. This control is distinct from p7b's new two-read ordinary-message race.

## Approved TypeScript exclusions

- INFRA-3551 refusal-answer parsing, heartbeat latch and `envoy_role_set` result stay with its approved bun tests. The production listener does not refuse hard role claims; the approved stand-in is necessary to reach that client branch.
- INFRA-5660 R1 message_end/flush/settle, progress, successor replay and real transcript/stream ledger stay with the five approved bun tests, including the actual Oh My Pi host refusing its store writes. An HTTP publisher or dedupe-key observation is not a session-store durability proof.

## Negative control and timing decision

`faults/code-controller-identity-unchecked.patch` removes the real `controllerHolds` holder/session/liveness guard. The final script runs the unchanged `controller_identity` control before the patch, then the same named subtest after it; the latter must fail on the live but unregistered holder.

The architect settled INFRA-5660's late-sixth-failure interpretation at dispatch://INFRA-6266/comment/e132f608-e38d-4bc3-97e6-52cd0995befb. Five failures at minute 0 produce five architect notices at minute 1; a sixth at minute 2 produces one controller notice naming all six, suppresses the sixth claim's unsent notice and retains all five earlier notices. The named model test retains that history.

`trace-probe/` preserves twelve earlier replay-input probes. They predate the aggregate-gate correction and expanded draft. They are historical development evidence, not verification of the current files.
