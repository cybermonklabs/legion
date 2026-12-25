# The Lean copy of classify's fold of pushes and CI results

This directory holds an exact Lean copy of the fold in `packages/daemon/internal/classify` that moves a pull request's record by its pushes, synchronizes, closes, reopens and CI settlements, and proofs of what the fold promises.
Production runs the Go.
The copy is linked into the Go test binary only, and the tests compare the two after every fact.

- `Classify/Model.lean`: one Lean definition for each Go function of the fold, by name (Go `ApplyPushDropping` is `applyPushDropping`), with the same answer on every input.
- `Classify/Glue.lean`: the workflow's use of the fold (`internal/workflow`'s handlers of a synchronize, a close, a push, a CI settlement, a reopen and a merge-verdict read), as the fold's calls each handler makes and the fields beside them it writes.
- `Classify/Proofs.lean`: the fold's promises, including the two push-order regression histories.
- `Classify/Link.lean` and `packages/envoy/leanwire/LeanWire.lean`: the JSON wire the comparison crosses, one for every Lean copy of the repository (the daemon's module imports envoy's).
- `Main.lean`: `classify-model`, the copy behind a pipe.
- `link.go`: the cgo link of the copy into the `leanlink` test build.
- `Axioms.lean` and `axioms.sh`: the theorems' axioms, held to Lean's three.

## Run it

From the repository root, the formal model runner builds the copy, checks the proofs and their axioms, runs the comparison and tests the planted faults:

```sh
go -C tools run ./models/cmd/models run classify-fold --depth ci --enforce-limit
```

Set `MODELS_LAKE` to the pinned Lake executable and use a Go environment with cgo and a C compiler.

From this directory:

```sh
lake build                  # the copy, its proofs, classify-model and .lake/build/cgo
bash axioms.sh .            # every theorem of Axioms.lean on propext, Classical.choice and Quot.sound alone
```

From `packages/daemon`:

```sh
go test -tags leanlink ./internal/classify/                    # the comparison, the copy linked in by cgo
CLASSIFY_MODEL=$PWD/internal/classify/lean/.lake/build/bin/classify-model \
  go test -run 'Copy' ./internal/classify/                     # the same, over a pipe
go test ./internal/classify/...                                # the default build: no cgo, no Lean; the comparisons skip
```

A comparison skips only where none was asked for, in the default build with `CLASSIFY_MODEL` unset.
It fails where one was asked for and cannot run: a `leanlink` build with cgo off, or a `CLASSIFY_MODEL` that names no file.

The comparison (`classify_lean_test.go`) applies each fact of a history to the Go and to the copy, from the same record, and requires the whole record after it to be the same by reflect's equality, which tells a nil slice from an empty one and a time to the nanosecond. It then requires the same JSON answer: the two answers must decode to equal values, with each number kept as its exact digits, so the order of keys and spacing do not count. The answer labels each distinct time location of the history (`clockWire`), so it tells apart two equal instants in two separate locations, which reflect's equality calls equal, and it keeps integers exact, including call results outside the record.
It also requires the same answer from every fold function the fact's handler calls and from the fold's readers of that fact (`ClassifySettlement`, `CompareAttemptSets`, `EffectiveOutcome`, `SettlementFor`, `ApplySettlement`, `Dropped`, `LateLifecycle`, `LatestClock`, `RepeatedClose`, `Reopen`, `NameMove`, and `AdvancePullRequestHead` with an arrival's `Since`), and the same predicates on the record after it (`Settled`, `HeadRuns`, `ChecksConcludedOnHead`, `CodeOnItsWay`, `ApprovalStands`, `ApprovalSetAside`, `HeadPushKnown`, `MovesBy`, `RepeatedClose` and `JudgementChanged`).
The fields the fold neither reads nor writes must stay as they were, and every history's record holds a value in each of them.

Its histories come from three places:

- `FuzzClassifyCopy`, which decodes a history from bytes (`decodeHistory`) and runs the committed seed corpus `testdata/fuzz/FuzzClassifyCopy` (written by `copySeeds`; `TestTheCommittedSeedsAreCopySeeds` holds the two together). A history's store fact is the store's round trip (`stored`), so the records after it hold what Postgres gives back: nil and empty lists as the store keeps them, and times at the microsecond in `time.Local`.
- `TestClassifyCopyAgreesOnFixedSeeds`, which runs the corpus and the byte strings fixed seeds draw (`LEGION_MODEL_SEEDS` and `LEGION_MODEL_CASES` where the model pipeline passes its manifest's), and fails unless its report shows each kind of fact, skipped and cancelled runs, commit statuses, nil lists, a CI result that arrives again, a generation that restarts lower, the store's round trip, a run whose report names another commit, a list that names a check twice, and a check name JSON must escape.
- `TestClassifyCopyAgreesOnTheFoldsHistories`, which runs the histories the fold's own tests draw (the head run's, the moves made again, the senders' clocked moves) and settlements with both current and older concluded runs, and fails on a generator whose histories hold no fact.
- `TestClassifyCopyAgreesOnCurrentRegressions` includes a skipped check with an older failed verdict, an ambiguous synchronize at the same clock, a SHA-256 branch deletion, equal instants in two separate fixed-offset locations, a check name holding NUL on the wire only (the store rejects it), and forward observations: clean, pending, pending and carried, answered without a clean result, for another head, repository, number, base or task, and with another push on its way.

`testdata/mutants` holds planted faults, each a unified diff that applies with `-p1` from the repository root: a `classify-go-*.patch` changes the Go fold and leaves the copy as it is, and the comparison must fail; a `classify-lean-*.patch` changes the copy, and `lake build` must fail in the proof it names; `classify-readme-*.patch` takes a row out of this file, and `TestTheLeanREADMENamesEveryFunction` must fail.
The model pipeline runs each from its entry in `tests/models/manifest.json`.
By hand, from the repository root of a scratch copy:

```sh
patch -p1 < packages/daemon/internal/classify/testdata/mutants/classify-go-skipped-becomes-succeeded.patch
cd packages/daemon && CLASSIFY_MODEL=<an unpatched build's classify-model> go test -run '^FuzzClassifyCopy$' ./internal/classify/
```

## What the proofs say

Each theorem is about the definitions the comparison holds to the Go, from the record the workflow opens a pull request with (`openedPR`), over every sequence of facts (`runFrom`, `step`): any push, synchronize (late or not), close, CI settlement (delivered any number of times, renumbered or not), reopen (at any head, the empty one too) and merge-verdict read, in any order, each delivered or lost.

| Promise | Theorem |
| --- | --- |
| The CI results stored for a pull request belong only to their commit: every check run and commit status of the fence carries the head the fence stands at, every fence remembered for a settled head carries that head's, and so does an open head run's anchor. | `fence_holds_only_its_heads_runs`, from `stampedRuns_head` and `mergedStatuses_head` |
| No CI result of another commit is read as the head's: the head's runs are the fence's when the fence stands at the head, and none otherwise. | `headRuns_are_the_fence_iff_settled` |
| The pushes decide no CI judgement: the head, the fence, the remembered fences, the clock and the state are a function of the facts that are no push. | `ci_is_a_function_of_the_ci_inputs` |
| Push order never changes the CI judgement, with no condition: two histories with the same facts that are no push, in the same order, end with the same CI judgement wherever their pushes fall, also with a settlement delivered twice and a reopen at the empty head. | `push_order_never_changes_the_ci_judgement`, `redelivery_judged_alike`, `empty_reopen_judged_alike` |
| A verdict cleared when the head moves: a fact that moves the head leaves GitHub's verdict unread - mergeability, merge state, review requests, head checks, null reads and the times they were read. | `a_move_clears_the_verdict`, from `advance_clears_the_verdict` |
| The conclusion of a skipped run: a run the decoder took as skipped that no list names comes into the fence skipped, never succeeded; a run a list names concludes as the list says, the failing list first. | `a_skipped_run_no_list_names_stays_skipped`, `a_listed_run_concludes_as_its_list_says` |
| While a push is on its way from the head, no approval stands and none is set aside, regardless of the forward observation. A recorded push from the head is code on its way; a deletion of the branch is not. | `no_approval_stands_while_code_is_on_its_way`, `a_push_from_the_head_is_code_on_its_way`, `a_deletion_is_no_code_on_its_way` |
| `provisional`'s answer decides nothing: an arrival that waits makes no move and spends only the pushes of moves already made, whatever pushes it was judged with. | `advance_when_waiting` |

Every theorem rests on `propext`, `Classical.choice` and `Quot.sound` alone (`axioms.sh`).

What the theorems do not cover:

- A record written before check runs carried their head (`record.AttemptRun`'s legacy rows) is not stamped, so the stamped theorems start from a record the workflow opened, not from such a record.
- Move and push attribution (`Moves`, `Pushes`) may depend on delivery order, for example a loop in a skipped gap, two moves of one clock delivered in reverse, or a missing synchronize.
- `a_push_from_the_head_is_code_on_its_way` is about a record that holds the push; whether a fact leaves it held (a move made of the push's two heads spends it, as `unspentPushes` says) is the comparison's to check.

## What the copy covers

Every function of the package's non-test files has a row: the Lean definitions that copy it, or `gap` and why it is outside the copy.
`TestTheLeanREADMENamesEveryFunction` reads every function off the Go source and the fold's call tree off the type checker, and fails on a function with no row, on a row that names a Lean definition no Lean file holds, on a gap with no reason, and on a function of the fold's call tree that this table calls a gap.

| Go function | File | Lean | Note |
| --- | --- | --- | --- |
| `CompareAttemptSets` | attempts.go | `compareAttemptSets`, `lookupId` | |
| `mergeAttemptSets` | attempts.go | `mergeAttemptSets`, `upsertRunGe`, `upsertVerdict`, `withVerdict`, `sortByName`, `insertByName` | |
| `verdictOf` | attempts.go | `verdictOf` | |
| `AdvancePullRequestHead` | decisions.go | `advancePullRequestHead` | |
| `MovesBy` | decisions.go | `movesBy` | |
| `NameMove` | decisions.go | `nameMove`, `rejectsNameMove`, `nameMoveKeepsRun` | The comparison checks the original-run identity that controls the late-synchronize write. |
| `namedAlready` | decisions.go | `namedAlready` | |
| `inAGap` | decisions.go | `inAGap` | |
| `inWindow` | decisions.go | `inWindow` | |
| `advance` | decisions.go | `advance` | |
| `madeMoves` | decisions.go | `madeMoves` | |
| `moveIndex` | decisions.go | `moveIndex` | |
| `indexOf` | decisions.go | `indexOf` | |
| `pushedMoves` | decisions.go | `pushedMoves` | |
| `arrivalPushes` | decisions.go | `arrivalPushes` | |
| `sameName` | decisions.go | `sameName` | |
| `withoutLoops` | decisions.go | `withoutLoops` | |
| `arrivalRead.chained` | decisions.go | `ArrivalRead.chained` | |
| `gapPath` | decisions.go | `gapPath`, `gapGo`, `sortByTime`, `insertByTime`, `blockEnd` | `walk` and `order`, the closures sharing `best`, `bestOptional`, `ties` and `tries`, are one function over the shared state (`GapSt`), its fuel past the recursion's depth; `sort.SliceStable` by clock is an insertion sort, stable as Go's. |
| `onlyOptional` | decisions.go | `onlyOptional` | |
| `provisional` | decisions.go | `provisional` | |
| `beforeChain` | decisions.go | `beforeChain` | |
| `pushOf` | decisions.go | `pushOf` | |
| `newestOfEachName` | decisions.go | `newestOfEachName` | |
| `oldestOfEachMove` | decisions.go | `oldestOfEachMove` | |
| `newestOfEachMove` | decisions.go | `newestOfEachMove`, `lastOfEachMove` | |
| `chainOf` | decisions.go | `chainOf`, `chainBfs`, `chainScan` | The breadth-first search, its fuel past the heads it can reach. |
| `Settled` | decisions.go | `settled` | |
| `ChecksConcludedOnHead` | decisions.go | `checksConcludedOnHead` | |
| `HeadRuns` | decisions.go | `headRuns` | |
| `SettlementFor` | decisions.go | `settlementFor`, `remembered`, `emptySettlement` | It reads and writes the head, the fence and the remembered fences alone, so the copy takes and gives back the record's `CI` part. |
| `fenceEntry` | decisions.go | `fenceEntry` | |
| `withFence` | decisions.go | `withFence` | |
| `rememberSettled` | decisions.go | `rememberSettled` | |
| `HeadPushKnown` | decisions.go | `headPushKnown` | |
| `unspentPushes` | decisions.go | `unspentPushes` | |
| `ApplyPush` | decisions.go | `applyPush` | |
| `ApplyPushDropping` | decisions.go | `applyPushDropping`, `Dropped` | |
| `cappedCopies` | decisions.go | `cappedCopies` | |
| `withoutCopies` | decisions.go | `withoutCopies` | |
| `withoutKeys` | decisions.go | `withoutKeys` | Go's set of two heads is a list of them; it is read by membership alone. |
| `newestOfKeys` | decisions.go | `newestOfKeys` | |
| `boundedPushes` | decisions.go | `boundedPushes` | |
| `ApplySettlement` | decisions.go | `applySettlement` | It reads and writes the fence alone. |
| `LateLifecycle` | decisions.go | `lateLifecycle` | |
| `SynchronizeNeedsHeadRead` | decisions.go | `synchronizeNeedsHeadRead` | |
| `RepeatedClose` | decisions.go | `repeatedClose` | |
| `LatestClock` | decisions.go | `latestClock` | |
| `pathFrom` | decisions.go | `pathFrom`, `pathLoop`, `pathPass` | Its passes, its fuel past the pushes. |
| `pushKey` | decisions.go | `pushKey` | |
| `onPathFrom` | decisions.go | `onPathFrom` | |
| `ApprovalStands` | decisions.go | `approvalStands` | |
| `ApprovalSetAside` | decisions.go | `approvalSetAside` | |
| `CodeOnItsWay` | decisions.go | `codeOnItsWay` | |
| `withoutDeletions` | decisions.go | `withoutDeletions` | |
| `RoundWaitsOnMergeState` | decisions.go | gap | The review round's wait on GitHub's merge state, which reads the issue's phase and the reviewer's decision: no part of the fold of pushes and CI results. |
| `MergeOutcome.Told` | decisions.go | gap | The merge outcome of an approved round: no part of the fold. |
| `MergeOutcome.Hold` | decisions.go | gap | The merge outcome of an approved round: no part of the fold. |
| `EvidenceStands` | decisions.go | gap | A reader of GitHub's verdict for the merge outcome: no part of the fold. |
| `NullMergeableStanding` | decisions.go | gap | A reader of GitHub's verdict for the merge outcome: no part of the fold. |
| `MergeOutcomeOf` | decisions.go | gap | The merge outcome of an approved round, which reads the verdict the fold writes and clears: no part of the fold. |
| `nullOutlived` | decisions.go | gap | The merge outcome's clock of null reads: no part of the fold. |
| `MergeAnswerIncomplete` | decisions.go | gap | A reader of GitHub's verdict: no part of the fold. |
| `SameCount` | decisions.go | gap | A reader of GitHub's verdict: no part of the fold. |
| `FirstConflictReadWaits` | decisions.go | gap | The conflict rounds: no part of the fold. |
| `ConflictRound` | decisions.go | gap | The conflict rounds: no part of the fold. |
| `MergeStateReadOnce` | decisions.go | gap | The merge phase's read policy uses the issue's phase, not the pull request fold. |
| `ApplyDesignGateEvent` | decisions.go | gap | The design gates: no part of the fold. |
| `clearChangesTold` | decisions.go | gap | The design gates: no part of the fold. |
| `LatestReview` | decisions.go | gap | The design gates: no part of the fold. |
| `StaleReview` | decisions.go | gap | The design gates: no part of the fold. |
| `ReviewAfter` | decisions.go | gap | The design gates: no part of the fold. |
| `DesignGateChangesTold` | decisions.go | gap | The design gates: no part of the fold. |
| `RecordChangesTold` | decisions.go | gap | The design gates: no part of the fold. |
| `ReviewSuperseded` | decisions.go | gap | The design gates: no part of the fold. |
| `DesignGateOpen` | decisions.go | gap | The design gates: no part of the fold. |
| `TreeSteps` | decisions.go | gap | The design gates: no part of the fold. |
| `DesignGatesOpen` | decisions.go | gap | The design gates: no part of the fold. |
| `FirstClosedStep` | decisions.go | gap | The design gates: no part of the fold. |
| `StandingGate` | decisions.go | gap | The design gates: no part of the fold. |
| `StandingGateTold` | decisions.go | gap | The design gates: no part of the fold. |
| `standingGateBy` | decisions.go | gap | The design gates: no part of the fold. |
| `KeptOlderApproval` | decisions.go | gap | The design gate reads earlier person approvals, not pull request checks. |
| `ApplyGateFact` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `SeedWanted` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `GateFact.review` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `versionModeAgain` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `enteredHashMode` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `readApplied` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `digestApplied` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `reviewApplied` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `verdictTaken` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `changesRequestStands` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `basisEnded` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `pendingAnswered` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `verdictAfterReviews` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `reviewMark` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `samePointer` | hash_gate.go | gap | The design gates' hash mode: no part of the fold. |
| `JudgementChanged` | run.go | `judgementChanged` | |
| `runStep` | run.go | `runStep` | |
| `replayRun` | run.go | `replayRun`, `replaySteps`, `replayFinish`, `holdsRead`, `Snap` | |
| `applyStep` | run.go | `applyStep`, `reopenedFence` | |
| `withStep` | run.go | `withStep` | |
| `Reopen` | run.go | `reopen`, `reopenStep`, `noArrival` | |
| `ApplyCheckSettlement` | run.go | `applyCheckSettlement`, `settlementStep` | |
| `redundantSettlement` | run.go | `redundantSettlement` | The loop's first copy and then `settle`, which reads no step, as a test for any copy and then `settle`. |
| `sameSettlement` | run.go | `sameSettlement` | |
| `settle` | run.go | `settle` | |
| `candidateOf` | run.go | `candidateOf` | |
| `judgementOf` | run.go | `judgementOf` | |
| `withJudgement` | run.go | `withJudgement` | |
| `clone` | run.go | `clone` | A Lean value is never written through a share, so the copy is the slice itself, nil kept nil. |
| `same` | run.go | `same` | |
| `sameItems` | run.go | `sameItems` | |
| `ClassifySettlement` | settlement.go | `classifySettlement` | It reads the fence alone. |
| `statusNews` | settlement.go | `statusNews`, `keptCreated` | |
| `EffectiveOutcome` | settlement.go | `effectiveOutcome`, `CiOutcome` | |
| `stampedRuns` | settlement.go | `stampedRuns`, `stampedRun`, `listedConclusion`, `olderRun`, `inheritedVerdict` | |
| `mergedStatuses` | settlement.go | `mergedStatuses`, `upsertStatus`, `sortByContext`, `insertByContext` | The map, then `sort.Slice` by context over contexts that are unique. |
| `concludedBy` | settlement.go | `concludedBy`, `concludedNames`, `decideStep`, `listedStep`, `decidedStep` | |
| `record.CommitStatus.StampedWith` | internal/record/ci_records.go | `stampedWith` | |
| `record.AttemptRun.RanNothing` | internal/record/ci_records.go | `ranNothing` | Includes the listener's skipped conclusion predicate. |
| `record.PullRequest.ReviewForward` | internal/record/forward_merge.go | `reviewForward` | Checks the observation against the repository, number, base, head and task. Reads whether an answer exists, not its contents. |
| `commitid.Zero` | packages/envoy/commitid/commitid.go | `commitZero` | |
| `cievidence.Conclusion.RanNothing` | packages/envoy/cievidence/conclusion.go | `ranNothing` | Included in the copy of `record.AttemptRun.RanNothing`. |
| hash_gate.go | The design gates' hash mode | The design gates are no part of the fold of pushes and CI results. |

## What the copy leaves out

Each part of the fold's inputs and of its callers that neither the copy nor the comparison holds, and why:

- **The workflow around the fold.**
  `Classify/Glue.lean` and the comparison's `goFact` are the fold's calls each of the workflow's handlers makes and the record fields beside them it writes, not the handlers: the record's lookup and its write, a synchronize's base, the notices, the review round they re-ask, the merge handler (`merged`), the push handler's drop of a deletion, which `step` takes as any push, and every handler's drop of a merged record are outside the copy, since none is a function of `classify`.
  A reopen retains the forward observation. The fold carries `Repo`, `Number`, `Base` and `Task` unchanged; assigning the base and task from the event and workflow scope, issuing a new read, and writing `ReviewSeen`, `BaseMoved` and `ConflictNotice` are outside the copy.
- **The database itself.**
  The comparison's round trip between facts is `stored` in `run_test.go`, which is `record.StoredPullRequest`: the store's own encoding and decoding of each column (`encodePullRequestJSON`, `decodeInto`, `fenceOfEntry`, `entryOfFence`) and pgx's own codec for each `timestamptz` column, with no database, since classify's tests start none.
  So a nil list of failing checks reads back nil, as `jsonb` keeps `null`, and a time reads back at the microsecond `timestamptz` keeps, in `time.Local`, as pgx reads it.
  `TestStoredPullRequestIsTheStoresReadBack` in `internal/record` holds that round trip to a real one through Postgres; the comparison itself runs no Postgres.
- **Monotonic clock readings.**
  Times from JSON and Postgres carry a wall-clock instant and a location, not a monotonic reading.
  The comparison carries nanoseconds and preserves each location's identity. The copy compares instants for clock ordering, and both the instant and location for Go's structural equality.
- **Strings that are not valid UTF-8.**
  A Lean `String` holds valid UTF-8 alone; every string the fold is handed comes from JSON or Postgres text, which are valid UTF-8.
- **Addresses.**
  The copy reports whether `NameMove` keeps the original run. It does not represent Go pointer addresses.
- **The rest of the package.**
  The merge outcome, the conflict rounds and the design gates (the `gap` rows above) are no part of the fold of pushes and CI results.
