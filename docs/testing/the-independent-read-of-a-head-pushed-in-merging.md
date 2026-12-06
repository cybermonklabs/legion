# The independent read of a head pushed in merging

`TestAForwardMergeAfterTheLastStep` is the whole-daemon forward-merge regression.
It uses the existing fake runtime, real Git histories, real PostgreSQL and NATS, real Dispatch, and a fake GitHub.
Run its thirteen cases in CI or a build Job, not in an issue pod.
The runner needs the checkout's normal Go, Bun and Git tools and its own test database server.
Never point it at a session store or a production database.

From the repository root, the required positive command is:

```sh
test ${LEGION_TEST_PG_DSN:+set}x = setx &&
  go test -count=1 -v -run '^TestAForwardMergeAfterTheLastStep$' ./packages/daemon/internal/daemon/ &&
  go test -count=1 -v -run '^TestTheReviewerPromptHasItsSubagentReadItsOwnCommit$' ./packages/daemon/internal/prompts/
```

The thirteen subtests are clean merge, preserved conflict resolution, changed check input, behavioral resolution without changed check input, unsolicited conflict, approval identity, a faulty resolution's return, a single-parent comment, a single-parent behavioral return, GitHub's cached verdict, an edit inside a clean merge, a single-parent check input, and an absent reviewer.
The last case uses `implementer checker` and registers the reviewer only after its phase-independent spawn.
Its start task carries the read, without a second request on the reviewer's role topic.
The conflict-request case waits for the real second read before it pushes the merge.
The reviewer report is a Dispatch comment and a nonapproving `COMMENTED` review.
The changed-input cases run the affected local Git check, record it through Dispatch at the new head, and carry the independent check without another run.
The behavioral-resolution case requests no tester work.
Every case checks that the read counts no review round.
Only the two fault cases return to implementation.

The independent mutations are in `scripts/forward-merge-controls.ts`.
`--list` prints each changed product path and the expected assertion.
`--check` checks each unique mutation anchor without changing files or running Go.
On the off-pod surface, with `LEGION_TEST_PG_DSN` set, run:

```sh
LEGION_FORWARD_CONTROLS_OFF_POD=1 bun scripts/forward-merge-controls.ts --run all
```

`--run daemon` selects the twelve daemon mutations without the separate reviewer-text mutation.
`--run <name>` selects one name from `--list`.
Each control runs `go test -json` without `-v`, so test output cannot forge test-result events.
The baseline must run and pass every selected named test and subtest.
The mutation must fail each selected case at its intended assertion in `forward_merge_test.go`.
The runner requires an `OutputType: "error"` event from Go's test protocol, not matching text in a log.
It rejects other assertion failures, missing cases, skips, build failures, panics, signals and incomplete runs.
The report-as-approval mutation must fail cases two, three and four independently.
The role-text mutation removes the subagent-read sentence, not its test.

Keep the complete runner output as the proof log.
For each mutation, its `finally` block restores the saved bytes, compares them byte for byte, and prints both equal SHA-256 digests.
This restore check also runs when the selected test fails unexpectedly.
After the controls, run the positive command again at the same checkout head.
Do not edit a test to make a mutation fail.

## Focused regressions

- `internal/workspace`: `TestGitProvesACleanForwardMerge` preserves the canonical Git decision.
  `TestAForwardMergeFetchTransfersSharedHistoryOnce` counts objects sent by real Git with main ahead of the merged parent.
  It preserves the main-first two-fetch method.

- `internal/workflow`: `TestAForwardReadPersistsAndFencesOldHeads` covers persistence, restart, exact-head approval and stale facts.
  `TestAForwardReadOrdersReviews` delivers newer ineligible reviews before an eligible approval.
  An outsider, another session and another head must not make that approval look old.
  Newer eligible `COMMENTED` and `CHANGES_REQUESTED` reviews must still fence older approvals.
  `TestTheDefaultStepsSendWhatTheySentWhenAReviewedHeadConflicts` applies the clean Git decision at four minutes, after the merger's ready.

- `internal/daemon`: `TestAnUnavailableReviewerGetsOneForwardReadAssignment` delivers an initial start's read once, without an approval hiding another copy.
  `TestAnEndedForwardReadRemainsVisibleAndRecoverable` covers ended kept delivery, visible refusal and delivery of the recovered exact-head assignment after restart.
  `TestAForwardReadRefusalAndRecoveryFenceHeadAndPhaseChanges` covers the fact lock and stale head, phase and approval fences.
  `TestAForwardReadRefusalWithALostLeaseQueuesNothing` covers atomic rollback after a lost lease.
  `TestARefusedStatusFinishesWhileAHandOverRefusalWaitsForFacts` distinguishes ordinary status refusal from hand-over refusal.
  Keep the existing role-delivery regressions `TestAMergeForwardMessageWaitsForItsRoleAndEndsWithItsAsk` and `TestAMergeForwardMessageQueuedBeforeARestartThatDroppedItsRoleEndsUndelivered`.

- `internal/prompts`: `TestTheReviewerPromptHasItsSubagentReadItsOwnCommit` preserves the reviewer instruction.
  `internal/textcheck`: `TestEveryReaderOfAnIssuesPullRequestNamesWhichTasksItReads` checks the reader census.

Compile and run the daemon-package tests in an external build Job or CI.
The attempted daemon-package compile in the issue pod was memory-killed.
Do not compile the daemon driver in this pod.
Run daemon-package vet on the external surface too.
The additional `TestAConflictPastTheReviewIsTheMergersLive` proof requires `-tags e2e` for compilation and vet.
Use the deployment's resource and shared-lock settings for builds, vet and the smaller-package checks.

Use throwaway product mutations for the two focused negative controls.
Move review ordering before the author, session and head checks, while keeping the approval gate intact.
`TestAForwardReadOrdersReviews` must fail because the eligible approval no longer approves the head.
Then restore the initial double-assignment path by queueing the kept read after the reviewer start.
`TestAnUnavailableReviewerGetsOneForwardReadAssignment` must fail its one-task-and-no-other-assignment assertion.
Run the daemon control in the external build Job.
Save and restore the exact original bytes for each mutation.
Do not change test assertions for either control.
