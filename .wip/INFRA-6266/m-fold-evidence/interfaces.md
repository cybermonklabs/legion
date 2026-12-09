# Historical replay interfaces

## Source and execution status

Production source: `5dd96109c02aa298ac93eeeeada36be58cadc953`.
`replay-baseline.sh` creates a new archive under `$TMPDIR`, overlays the model, runner pins,
public replay library and these drafts, and prints the archive path. It copies no current daemon
runtime Go into the archive. The old manually prepared archive is not reused.

No Go compile or historical replay has been run by this authoring session. The parent reserved
those commands between other workers' compile batches. There are therefore no newly observed
behavioral differences or compiler-diagnosed interface gaps to report yet. Missing target
behavior is not an excuse to omit its baseline case, and an uncompiled draft is not a passing test.

`check-batch.sh` contains every check from the brief, with the corrected `--property` scope for
CI typecheck/test, seed `0x626604`, 1000 samples and 34 steps. It first regenerates `reads.txt`
with the actual Go generator, as preparation before validation. It writes `.command`,
`.stdout.log`, `.stderr.log` and `.log` files and a status ledger. It has not been run.

## Replay layout

| Draft | Baseline package and production surface |
| --- | --- |
| `prfold_model_replay_test.go` | `workflow`: direct public classify functions over real `record.PullRequest` values; then `intake.ApplyFact` with the real workflow engine and migrated PostgreSQL; real released claims/pod records through `newWakeRig`. |
| `prfold_gate_replay_test.go` | `workflow`: `intake.ApplyFact` and the real `gateRegistered` path, reconstructing the engine after off → gated, then reading the durable gate. |
| `prfold_completion_replay_test.go` | `api`: real `NewServer` completion route, grant and claim fixture, Dispatch handoff version, real workflow handler, HTTP GitHub stand-in. The handler's engine has the review-App login configured. No adapter calls the missing completion-time reader on the server's behalf. |
| `prfold_reads_replay_test.go` | `daemon`: real `readPullRequest`/`followHead`; holds the activity answer while a webhook moves the record in the same second, returns a real captured-shape push activity entry, pauses after the real rebuilt-push commit, and then lets synchronize continue. Also uses the real persistent claim store, supervisor and `treeClosable`. |
| `prfold_admission_replay_test.go` | `admit`: real `blockers.Mirror` → workflow engine → admission handler order, actual slots and blocked read path, real wait logs and production state-publication pass sequence. |
| `prfold_handout_replay_test.go` | `admit`: real mirror/engine answer recording followed by an explicit real admission reconciliation, real root handout marks, queued architect starts, and the existing fixture that consumes and confirms an actual queued task. |
| `prfold_catchup_replay_test.go` | `daemon`: actual `catchUpWindow`, `applyCatchUp` and `finishCatchUp`, using the existing Dispatch event fixtures. Commit barriers compare after each real event. A forwarding observer counts only admission calls made by the production loop; the replay never increments it or implements an admission decision. |
| `replay.qnt` | Fixed model-owned input histories, imported beside `prfold.qnt` in the archive. |

Private package entry points require separate in-package drafts. This is test placement, not a
claim that the behavior is unreachable. The final permanent workflow replay belongs to p5c;
its companion package tests must keep the real entry points where their Go visibility requires.

## Inputs and real comparisons

All input catalogs in Go are boundary inputs matching the model catalogs, not a Go port of the
fold. `foldReplayApply` calls `classify.ApplyPush`, `AdvancePullRequestHead`, `NameMove`,
`ApplyCheckSettlement` and `Reopen`. The direct comparison visits every available F/E/J/H field:

- Head, checked head, nil versus empty runs, run name/ID/head/coarse and GitHub conclusion,
  generation, snapshot, failures, cancellations and all status fields.
- Every merge-evidence field, including the nil requested-review count and both evidence clocks.
- Whole pushes and moves, their pushed marker and repeated complete pushes, in order.
- The open run's anchor, saved pushes, names/clocks, since, all steps and complete settlements.
- Both the pull request's settled-head memory and `Run.Settled` at its anchor.

The comparator deliberately uses reflection rather than a JSON-only comparison, because
`Run.Settled` is excluded from record JSON. Nil lists normalize only where the production fold
itself treats nil as empty; `CheckRuns` does not normalize. `JudgementChanged` is not the oracle.

Seventeen direct-fold cases cover both INFRA-6661 orders, the empty-head reopen, run-step aging,
nil/empty runs, mixed attempts, cancellation, status-only/equal-second status, skipped and
ambiguous tied moves, and every independent production history bound.

Workflow cases read the actual stored pull request after each event and count durable supervise
starts, not a replay-owned wake counter. The early-settlement case never redelivers its result.
The absent future pending-result field is not copied into Go state; its effect is checked at the
first later shared observation: the head's real fence and durable worker start.

The read-window case compares the entire stored pull request to the real post-webhook snapshot
after both the rebuilt push and synchronize. Its observer registers a post-commit barrier only;
it does not alter facts, apply expected state or decide whether a fact should be fenced.
The retirement observer calls through to the real fake runtime and records the actual durable
claim state at each `Release`. The live-member case seeds a member while no root issue record
exists, which distinguishes a tree-members read from the baseline's root-only predicate.

The admission cases compare a durable root slot, the real blocked judgment and actual log
lines. The no-write case observes the production admission state-block sequence with state
publication enabled: an unintended pass that reads the line becomes an observable block read.
The boot-window case is deliberately separate: it drives the daemon's real loop, not a guessed
`Admission.HoldForCatchUp` replacement for that loop.

The gate handout case separates the model's owner-answer recording from reconciliation. Inputs
are recorded through real mirror/engine transactions; only the explicit reconcile input runs
admission. The observer reads actual queued work and handout marks. Taking a turn consumes the
real queued start and confirms the delivered task through the existing admission test fixture.
It does not clear a model-owned `answered` bit or increment an expected resume count.

## Expected differences and owners

These are mappings for differences the draft may observe, not fabricated run results.

| Case | Owner if it differs |
| --- | --- |
| generation 5/A1 → generation 3/A1+B1 → generation 5/A1, push before or after | Already fixed by #6418 (`acfdfd714b8bc8be8af33b5d93c81079b952dab0`). `classify/run_fuzz_test.go`: `TestASettlementDeliveredAgainAfterARenumberedOneStandsInEveryOrder`. No second fix. |
| Reopen naming no head | #6418; `TestAReopenThatNamesNoHeadMovesNoneInEveryOrder`, plus `workflow/late_pull_request_test.go`'s `TestAReopenThatNamesNoHeadKeepsTheRecordedHead`. |
| Same-second stale followed facts; live-member/root-only retire; runtime release before persisted retirement | p4 R3, c-fence-windows. |
| Off opening lost on same-version gated registration, repeated handed-out answer or changes work | p4 INFRA-3111, its off-gate/changes/resume tests. |
| Done blockers still block/promote incorrectly, repeated wait logs, per-event boot passes | p4 INFRA-3877 R1–R4: `TestARootWhoseBlockersAreDoneIsNotBlockedWhicheverPassReadIt`, `TestTheWaitLoggedOnceForEachChangeAndOnceAtItsEnd`, `TestACatchUpRunsOnePassForItsWindow`. |
| Reviewer completion ignores a GitHub-held review; App approval moves before completion | p5a R1/R15: `TestHandoffCompleteAppliesTheReviewGitHubHoldsBeforeJudgingTheRound`, `TestAnApprovalWaitsForCompletionOfTheReviewer`. |
| Early settlement fails to apply/wake when its head arrives | p5c INFRA-5221 R3: `TestASettlementBeforeItsHeadIsAppliedWhenTheHeadArrives`. |
| Any unmapped whole-fold record difference | Report as an unassigned defect to the parent, with the first differing field/event and this red baseline replay. Do not label it a known requirement without evidence. |

## Explicit boundaries

1. INFRA-3877 R5: modeled now, but the replay omits parent-edit/reentry actions until #4596 or
   p12 supplies them after p5c. The fixing part adds those actions, as plan line 219 requires.
2. Merge-verdict publication belongs to the merge-window model, extended by INFRA-6366's
   verdict-publication rig. This replay ingests facts; it does not prove their publication.
3. INFRA-5221 R4's actual hub/bridge connection is p5d's two-pod probe; its six-second cistore wait
   is p5d's Go test. A received settlement is not evidence that the connection stayed draining.

The baseline's absence of completion-time review reading, an owner fence, pending settlements or
per-login record presentation is not a justified blanket replay gap: shared baseline entry
points expose the required behavior. No future-only method is called to pretend that behavior
already exists.

## Go negative control

`faults/code-forget-check-runs.patch` changes production `ApplySettlement`'s fence assignment to
nil. The runner first executes only
`TestPullRequestFoldModelAgreesWithTheCode/classify_nil_empty` unpatched. Only if that passes does
it patch the archived production file and rerun the same named case. A real replay assertion
failure is required; a compiler failure or a case already red unpatched is not counted as caught.
The Go fault is not a manifest model fault until the permanent replay lands with p5c.

## Evidence publication

The planned evidence branch is `legion/INFRA-6266-at-5dd96109-m-fold`; publication and its commit
are not performed by this authoring worker. There is no evidence-branch commit to cite yet.
The model README records the source commit, commands, ownership and current execution status;
actual replay logs and publication commit must accompany any later claim of baseline findings.

## Go invocation convention

Every named replay invocation uses `go test -trimpath -count=1 -v -parallel=1 -run
'^ExactTestName$'` (or the exact subtest pattern for the negative control), with
`GOWORK` set to the archive's own `go.work`. These drafts have no e2e build tag; ordinary
package build constraints remain in force. No `-c` fill is used. If a compile fill is
needed, the same command uses `-run '^$'`. This follows `tests/models/README.md:185–198`
and `tools/models/internal/runner/go.go`'s `goTestCommand`.

The authoring-only final direct Quint run reported
`[ok] No violation found (7037ms at 142 traces/second)` at seed `0x626604`,
1000 samples and 34 steps, with no missing-witness warning. The named run reported
`142 passing (51940ms)`. These results do not include the manifest fault sweep,
Go compilation, historical execution, spec-check, the no-fixes Biome check or reads comparison.
