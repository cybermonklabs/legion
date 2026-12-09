# The pull request's fold

This Quint model states INFRA-6266 spec v11 R3 and R9, plan v48, INFRA-3498 v25,
INFRA-5221 v4, INFRA-3111 v16, INFRA-3877 v13 and the two INFRA-6661 cases.
It describes the required behavior before the daemon changes that make it true.
It does not claim agreement with the historical daemon.

## Files and entry points

| File | Purpose |
| --- | --- |
| `fold.qnt` | The complete pure classify fold, including all record fields it reads and writes. |
| `protocol.qnt` | Four independent lanes: fold/owner reads; review/completion; gate handouts; admission/retirement. Decisions and transition monitors are separate. |
| `prfold.qnt` | Unrestricted input selection, witnesses and named regression runs. |
| `scenarios.qnt` | Reproducible input histories; rows 0–3 are unrestricted, one per lane. |
| `ci.qnt` | The shared CI simulation/exhaustive entry: production history bounds and 34 events. |
| `deep.qnt` | The same decisions and selectors with a 70-event horizon. |
| `faults/*.patch` | 51 independent decision faults and one Go negative control. No fault changes a monitor. |

At least half of simulation samples start in one of the four unrestricted rows.
Every scripted row uses inputs available to its unrestricted row; exhaustive checking is not
restricted to scripts. A lane never reads or writes another lane, so choosing a lane at init
loses no ordering of actions within that protocol.

## Complete classify fold and state

`F` is the CI fence: checked head, nil-versus-empty check runs, each run's name/ID/head/coarse
conclusion/GitHub conclusion, generation, snapshot, failures, cancellations and commit statuses.
Each status retains its context, state, creation time and stamped head.
`E` is mergeability, merge state, read time, nil-versus-zero requested-review count, check-rollup
state, null-read count/since and evidence-read time. The target also associates the read with its head.
`J` is the head, F, moves and E. `H` contains complete pushes, moves and their repeats, the open
run's J anchor, pushes, named moves and clocks, remembered fences at that anchor, all run steps,
and the pull request's remembered settled-head fences. No history is replaced with a verdict bit.

| Go functions | Model functions and fields |
| --- | --- |
| `classify.AdvancePullRequestHead`, `advance` | Same names; J/H, arrival before/sender/clock/since, monotone lifecycle clock in `applySync`; all E fields clear together on a head move. |
| `NameMove`, `inAGap`, `inWindow` | Same names; missing run/before/head/sender, self-move, outside-window and duplicate-name refusals all re-enter the decision. |
| `ApplyPushDropping`, `pushedMoves`, `madeMoves` | Same names; complete push identity, repeated pairs, oldest matching sender, independently dropped waiting pairs/repeats/copies, run replay. |
| `chainOf`, `pathFrom`, `onPathFrom`, `provisional`, `beforeChain`, `arrivalPushes` | Same names; breadth-first chain order, oldest/newest/repeat selection and senderless pushes. |
| `gapPath`, `withoutLoops`, name/copy/key helpers | Same names; whole-second ordering, optional endpoint-second moves, fewest optional moves, ambiguity, unknown-clock fallback and loop erasure. |
| `CompareAttemptSets`, `mergeAttemptSets`, `stampedRuns`, `EffectiveOutcome`, `concludedBy` | Same names; mixed attempt sets, preserved stored-only checks, complete run conclusions and failure/cancellation lists. |
| `ClassifySettlement`, `statusNews`, `mergedStatuses`, `ApplySettlement` | Same names; nil/empty, stale/duplicate/conflict, newer attempts or generation, status-only updates and equal-second status ordering. |
| `SettlementFor`, `fenceEntry`, `withFence`, `rememberSettled`, `settle` | Same names; wrong-head handling, reset fence restoration, full remembered fences, 16-head recency and trimming. |
| `ApplyCheckSettlement`, `redundantSettlement`, `sameSettlement` | Same names; complete settlement equality, redelivery that changes nothing versus a genuinely newer renumbered report. |
| `runStep`, `replayRun`, `applyStep`, `withStep`, `judgementOf`, `withJudgement`, `JudgementChanged` | Same names; anchor memory rather than later settled memory; bounded waiting suffix; merge evidence survives replay only at its read head. `JudgementChanged` is not the whole-record oracle. |
| `Reopen`, `MovesBy`, `CodeOnItsWay`, `ApprovalStands`, `ApprovalSetAside`, `ChecksConcludedOnHead` | Same names; absent-head reopen, deletion, pending pushes and per-run stamped-head evidence. |

`early`/`keepEarly`/`applyKept` is p5c's required extension, not an assertion that the baseline
has a pending-settlement field. A wrong-head settlement is retained in delivery order, identical
redelivery adds nothing, arrival drains that head's pending results through the same settlement
classifier, and the released worker wakes once. Pending results participate in the replay anchor
so a missing push cannot discard or replay them against a later unrelated fence.

## Requirement map

The property names below are the manifest's selectors. Their witnesses and faults are listed
at the end of this document.

| Requirement | Actions and stated property, or gap |
| --- | --- |
| INFRA-6266 R3: follow-head read versus concurrent webhook | `follow-begin`, `sync`, `follow-push`, `follow-sync`; `aWebhookHeadIsNotUndone`. Both read head and read clock fence each write. |
| R3: atomic closable-tree retire and release ordering | `admit-member`, `close`, `member-ends`, `release`; `aTreeWithALiveMemberIsNotRetired`. Close reads current members; release is a distinct post-retire action. |
| R9; INFRA-6661 repeated renumbered settlement | Full fold; `theSettlementThatStandsIsThePushesFirstOne`, `theHistoriesKeepTheirBounds`; generation 5 → 3 with a second check → 5, with push first and last. |
| INFRA-6661 absent-head reopen | `reopen`; `aReopenThatNamesNoHeadMovesNone`. |
| INFRA-3498 R1: read GitHub before completing | `submit`, `complete`; `aDecidingReviewIsCountedAtCompletion`. |
| R2: completion and pass share judgment | `pass`, `complete`, `reread`; `aReviewIsJudgedOneWay`, including newest accepted review and refused newer candidates. |
| R3: one event identity for the read | `deliver`, `pass`, `complete`; `aReviewActsOnce`; distinct webhook/read fact IDs share ReviewSeen's review order. |
| R4: stuck notice names reviews set aside | `complete`; `aStuckNoticeNamesTheReviewsSetAside`, newest first, at most three. |
| R5: failed read does not refuse completion | `read-fails`, `complete`; `aFailedReadKeepsTheCompletion`. Failure-kind classification and the HTTP 30-second timeout are boundary tests of p5a, not a second fault-policy model. |
| R6: late deciding review settles completed round | `submit`, failed `complete`, `deliver`; `aLateRequestForChangesEndsTheRound`, `aReviewActsOnce`, `aMoveToAcceptingTellsTheArchitect`. |
| R7: architect guidance and concepts text | Documentation gap: Quint does not execute prompt prose. p5a's k7 and `TestEveryRolePartCarriesItsGuidanceRule` check that text. |
| R8: bounded read of undecided completion | `tick`, `reread`; `anUndecidedRoundIsReadAgain`; due reads run before time advances past their bound. |
| R9: lingering member does not move | `linger`, completion and lifecycle inputs; `aLingeringMemberMovesNothing`; named refusal runs include repeated completion and readmission. |
| R10: READY records a merge found without webhook | `gh-merge`, `ready`; `aMergeTheReadFindsIsRecorded`. |
| R11: unknown mergeability climbs read ladder | handoffs, `ladder-read`; `anUnknownMergeabilityIsReadAgain`. |
| R12: GitHub confirms review and merge events | `deliver`, `gh-merge`, `merged-event`; `anUnconfirmedEventMovesNothing`; the delivered envelope itself is not treated as confirmation. |
| R13: newest review per login, state/commit/atHead | `submit`, `pass`; `theRecordShowsEachLoginsNewestReview`. Own and other review-App sessions share one login. Current/superseded heads are separate named tests. The `roundDecision` contract rename and JSON decoder compatibility are static/API gaps checked by p5b's `review-record` tests, not by a second API-schema model. No aggregate reviewDecision input exists. |
| R14: base pushes read in every conflict phase, twice, without regressing phase | `base-push`, `base-read`, `merge-read`; `aBasePushReadsTwiceInEveryConflictPhase`, including a post-review behind read. |
| R15: approval waits for reviewer completion | `deliver`, `complete`; `anApprovalEndsTheRoundOnlyAfterTheCompletion`; person/app and push-on-the-way rules remain distinct. |
| R16: only the review's own round decides | `readmit`, `deliver`; `aReviewDecidesOnlyItsRound`; entry identity and submission-time skew are not an invented generation on the review fact. |
| R17: rate-limited reads are owed after reset | `rate-limit`, `pass`, `tick`, `owed-read`; `aRateLimitedReadIsMadeAgain`. Cross-issue HTTP scheduling is a reader-boundary gap; p5b's `TestAStartReadPastOneIssuesRateLimitReadsTheOthers` exercises it. |
| R18: own changes review moved the issue before completion | `deliver`, `complete`; `aCompletionAfterItsOwnReviewIsRecorded`. |
| R19: merged round waits for no review | `gh-merge`, `merged-event`, `complete`; `aMergedRoundWaitsForNoReview`. |
| R20: unmergeable stuck notice waits for confirming read | `merge-read`, `tick`, `merge-read`; `anUnmergeableNoticeWaitsForASecondRead`. |
| R21: later clean read tells of accepting | `merge-read`; `aMoveToAcceptingTellsTheArchitect`. Log wording and the historical INFRA-2694 log investigation belong to p5b; the model states the durable notice, not a conjectured historical cause. |
| R22: merge closes only into default base, READY refuses other base | `retarget`, `gh-merge`, `ready`, `merged-event`; `onlyAMergeIntoTheDefaultBranchCloses`. |
| INFRA-5221 R3: early settlement and released-worker wake | `settle`, `push`, `sync`; `anEarlySettlementIsAppliedAtItsHead`, including retention, consumption and wake. |
| R4: hub connection and six-second CI-record wait | Explicit external-connection gap: p5d owns the two-pod NATS probe across predicted stalls and the cistore six-second-stall test. Received settlement ingestion is modeled; no adapter-owned connection bit pretends to prove draining. |
| R5: merge-state read time and head | `read`, `sync`, replay; `theMergeStateNamesItsReadAndHead`. Presentation through the `merge-state-read` contract is p5c's API test. |
| R6: push to issue branch also asks stacked PR reads | `issue-branch-push`; `aPushToAnIssueBranchIsABasePush`. |
| R7: aggregate-only settlement says so first | `settle`; `anAggregateOnlySettlementSaysSo`. |
| R8: no merge ask while CI runs; settlement reads again; two-hour backstop | `ci-start`, `conflict-read`, `settle`, `merge-read`, `tick`; `noMergeAskWhileCIRuns`; witnesses cover red settlement and no-settlement timeout. |
| INFRA-3111 acceptance: taken work is not handed again, including version-write hand-back and relaunch | `hand-back`, `answer`, `version-hand-back`, `reconcile`, `turn`, `relaunch`; `anAnswerIsToldOnce`. The unconsumed task remains queued for the next launch. |
| INFRA-3111 acceptance: later approval suppresses older changes, latest changes still delivered | `changes`, `approve`, `replay-changes`; `aSupersededChangesRequestIsNotTold`, `aChangesRequestStartsTheArchitect`. |
| R-fold: changes starts architect while waiting or working, with version/reason | `changes`; `aChangesRequestStartsTheArchitect`; two reasons and both placements are inputs. |
| R-off-gate: off opening survives same-version gated registration, newer version closes | `register`, `switch`, `register`; `anOffGateStaysOpenAtItsVersion`. |
| R-resume-once: person's answer is later than hand-back and taken once | `answer`, `hand-back`, `reconcile`, `turn`, `relaunch`; `anAnswerIsToldOnce`; earlier-answer control is a named test. |
| INFRA-3877 R1 | `child-held`, `x-done`, `y-done`; `aRootWithDoneBlockersStarts`: root blockers are loaded even when the root row was first read as a child's blocker. |
| R2 | Same witness and fault, comparing both blocked state and promotion. One SQL query per pass is a query-cost gap, checked by p4's real PostgreSQL tests rather than abstract set operations. |
| R3 | `tick`, blocker changes; `aWaitIsLoggedOncePerChange`, including wait start, unchanged passes, change and end. |
| R4 | `catch-up-begin`, repeated `catch-up-event`, `catch-up-end`; `aCatchUpRunsOnePass`; the window's events run none and its end runs one. |
| R5 | `parent-cleared`, `parent-moved`, `todo`; `aMemberDispatchMovedLeavesItsTree`. Explicit replay gap until #4596 or p12 supplies this behavior after p5c; that fixing part adds its actions to the permanent replay. Both cleared and reparented members are modeled now. |
| R6 | `fact-noop`, write facts, tick; `aFactThatWritesNothingRunsNoPass`. The `claims(tree)` index is a schema/query-plan gap checked by the part's PostgreSQL test, not Quint. |

## Bounds, clocks and smallest cases

CI uses one module for simulation and exhaustive checking. It keeps production history bounds:
32 moves, 32 named moves, 32 waiting run steps, 16 repeats per move, 17 in-flight copies per head
pair, 16 waiting head pairs and 16 remembered settled heads. The input alphabet has 18 heads to
walk forward and back past the 32-move bound; only three check names and two status contexts are
needed to distinguish attempt merging, aggregate-only checks and per-context status ordering.
CI's 34 events are necessary for a waiting head followed by a 33rd named move. Deep keeps the
same production bounds and searches 70 events, so it checks longer interleavings rather than a
scaled-down implementation. Pending settlements are bounded by the event horizon, not silently
truncated. Gate event sequences are bounded at 12; clocks stop at 9 after all due reads run;
notice/budget counters saturate only after their distinctions have been observed.
Admission pass, log and window-event counts remain exact up to the event horizon; a saturated
counter is never used to infer whether a pass ran.

The gap-path alphabet cannot generate 4096 tied path orders. The production guard at
`maxTiedOrders == 4096` is an explicit fold-domain gap, not a different tie-breaking rule.
General unbounded strings, run names and status contexts are represented by equality classes;
allocation, SQL transport, text escaping and payload truncation are boundary tests, not protocol state.

Review time is scaled while preserving order: submission skew 1, second merge read 2,
undecided reread 3. The CI postponement timeout is 3 pulses on its independent clock obligation;
production uses a 10-second answer skew, 30-second confirming merge read and two-hour postponed ask.
The tests do not assert that one pulse is one wall-clock duration for all three obligations.

Each row below names a separate case in `scenarios.qnt`. Event counts are the shortest fixed
history for that case as written; a witness can occur before the history ends. The bound rows
show the first overflow, not a smaller substitute for the shipped bounds.

| Row | Case | Events | Necessary state |
| --- | --- | ---: | --- |
| 4 | Renumbered settlement delivered again, push last | 5 | 2 heads, 2 checks, generations 5/3 |
| 5 | Empty-head reopen with settled head and pending headless push | 5 | 2 heads, settled fence |
| 6 | Early settlement, no redelivery, head/push and wake | 3 | 2 heads, released worker |
| 7 | Same-second webhook inside follow I/O window | 4 | 3 heads, separate read/apply |
| 8 | New/old/other-head evidence, then head move | 7 | 3 heads, nonzero evidence |
| 9 | Lost push ages beyond run bound | 33 | 32 retained run steps |
| 10 | Completion reads missing approval | 5 | open PR, 1 review |
| 11 | Newest deciding review wins | 4 | 2 reviews, distinct times |
| 12 | Webhook and pass copies act once | 4 | 1 review, 2 event identities |
| 13 | Refused candidates named in stuck notice | 3 | 2 refused reviews |
| 14 | Failed read still completes | 2 | read failure |
| 15 | Late changes after completed undecided round | 5 | review before completion |
| 16 | Bounded reread finds later review | 6 | due reread and review |
| 17 | Lingering completion refused | 2 | lingering tree |
| 18 | READY finds merge without webhook | 9 | merging, GitHub merged |
| 19 | Unknown handoff climbs until answer | 3 | unknown then clean |
| 20 | Forged review and merge do nothing | 2 | no confirmed GitHub objects |
| 21 | Newest of each login | 5 | 2 logins, 3 reviews |
| 22 | Retro base push takes two reads | 10 | retro, confirming read |
| 23 | Issue branch also asks stacked read | 1 | stacked PR |
| 24 | Approval first, completion second | 6 | clean head, approved row |
| 25 | Earlier entry cannot decide new round | 3 | 2 entries |
| 26 | Rate-limited read owed after reset | 5 | refused read, reset |
| 27 | Own changes moves first; completion retained | 3 | backward move |
| 28 | Merged undecided completed round ends | 3 | confirmed merge |
| 29 | Behind on two reads tells once | 8 | completed approval, 2 reads |
| 30 | Later clean read tells accepting | 8 | held approval then clean |
| 31 | Non-default merge and READY refusal | 11 | non-default base |
| 32 | Aggregate-only settlement | 1 | 3 checks, 2 skipped |
| 33 | Running CI settles red then asks read | 4 | put-off, failed required check |
| 34 | Put-off expires without settlement | 5 | 3 timeout pulses |
| 35 | Changes starts waiting architect | 3 | waiting root |
| 36 | Off → gated, same then newer version | 4 | 2 document versions |
| 37 | Answer taken once across relaunch | 8 | hand-back, answer, turn |
| 38 | Answer before hand-back resumes nothing | 4 | earlier answer |
| 39 | Later approval suppresses old changes | 6 | 2 versions |
| 40 | Root's blockers loaded beside held child | 3 | root, child, 2 blockers |
| 41 | Wait start/change/end, unchanged passes | 5 | 2 blockers, repeated pass |
| 42 | Catch-up with 2 events runs one pass | 4 | held catch-up window |
| 43 | Cleared parent leaves old tree | 2 | labelled member |
| 44 | Changed parent leaves member adoptable | 2 | unlabelled member, second tree |
| 45 | No-write fact runs no pass | 1 | no changed records |
| 46 | Live-member refusal then retire and release | 5 | live member and durable claim |
| 47 | Renumbered settlement, push first | 5 | same facts as row 4 |
| 48 | 17th waiting pair evicts oldest | 17 | 16 waiting pairs |
| 49 | 18th copy preserves first and latest 16 | 18 | 17 copies |
| 50 | First spent push plus 17 repeats | 19 | 16 repeats |
| 51 | 33rd distinct move evicts oldest | 33 | 32 moves |
| 52 | 17th settled head forgets oldest fence | 33 | 16 settled heads |
| 53 | 33rd named move trims names of open run | 34 | waiting head + 32 names |
| 54 | No-member retire commits before release | 2 | durable claim |
| 55 | Empty runs differ from never-settled nil | 5 | nil/empty runs |
| 56 | Mixed attempt set preserves newer B | 4 | A1/B2 then A2/B1 |
| 57 | Cancellation belongs to newest B run | 5 | B3 cancelled |
| 58 | Status-only update preserves run fence | 5 | newer status, older attempts |
| 59 | Equal-second status only changes with newer fence | 6 | equal status clock |
| 60 | Late skipped synchronize closes gap | 4 | 3 heads, endpoint-second move |
| 61 | Two tied paths remain ambiguous | 8 | 4 heads, 3 tied named moves |
| 62 | Late/no-run and duplicate synchronize no-ops | 4 | closed head run |
| 63 | App sessions share a login | 4 | own and other App session |
| 64 | Superseded review remains visible, not at head | 4 | 2 heads, 1 review |
| 65 | Lingering readmission is also refused | 3 | lingering round |
| 66 | Repeating completed entry changes nothing | 3 | failed read, completed row |
| 67 | Changes while architect works | 2 | working root |
| 68 | Conflict read past review keeps phase | 9 | retro and behind answer |
| 69 | Version-write hand-back taken once | 8 | 2 versions, consumed resume |
| 70 | Unchanged successful completion read still names refusals | 3 | previously persisted per-login list |
| 71 | A wait changes after nine unchanged passes | 10 | exact pass/log counters |

`nameMoveNoopsTest` additionally enters every NameMove refusal without constructing a second
transition implementation. `redundantSettlementNoopTest` re-enters settlement classification
with the real recorded fence; it is not an identity action.

## Findings at 5dd96109

The historical source is `5dd96109c02aa298ac93eeeeada36be58cadc953`. The evidence replay overlays
only this model, the pinned model runner/replay library and draft tests, never newer production Go.
The evidence directory is `m-fold-evidence/` in the batch evidence archive. Its
`replay-baseline.sh` records exact commands, statuses and the prepared tree; each Go package runs
by its draft test name. `interfaces.md` maps each input to a production call and each comparison
to real fields, durable rows or externally observed runtime calls. A compile error is an interface
gap, not a behavioral finding and not a passing replay.

Two findings are required historical cases and already have their fix in #6418
(`acfdfd714b8bc8be8af33b5d93c81079b952dab0`, merged 2026-11-30):

1. h2 settles at generation 5 with A1, then generation 3 with A1/B1, then the first report arrives
   again. Dropping that last report inside an open run makes the final fence depend on push order.
   Fix: #6418; `classify/run_fuzz_test.go`'s
   `TestASettlementDeliveredAgainAfterARenumberedOneStandsInEveryOrder`.
2. A reopen naming no head can take an empty destination when no head run is open, but replay as
   no head move inside a run. Fix: #6418;
   `TestAReopenThatNamesNoHeadMovesNoneInEveryOrder` in the same file and
   `TestAReopenThatNamesNoHeadKeepsTheRecordedHead` in `workflow/late_pull_request_test.go`.

No second fix is part of this model. These are plan-confirmed historical findings; the replay
logs, not this description, determine which trace differences the draft actually observed.

| Replay difference | Owner and required test |
| --- | --- |
| Follow overwrites same-second webhook after activity read | p4, R3; `TestFollowHeadWritesNothingWhenAWebhookMovedTheHeadInItsWindow` (c-fence-windows). |
| Root absent but live member still retired; release before durable retired state | p4, R3; c-fence-windows' tree-retire rows. |
| Missing completion-time review, incompatible read judgment, repeated review action | p5a; `TestHandoffCompleteAppliesTheReviewGitHubHoldsBeforeJudgingTheRound`, `TestHandoffCompleteJudgesAReviewAsThePassDoes`, `TestTheCompletionsReadAppliesAReviewUnderThePassEventID`. |
| App approval ends before reviewer completion | p5a R15; `TestAnApprovalWaitsForCompletionOfTheReviewer`. |
| Old round accepted; own-review move prevents recording completion | p5a R16/R18; `TestAReviewFromEarlierGenerationDecidesNoRound`, `TestAReviewerCompletesAfterOwnReviewMovedTheIssue`. |
| Missing per-login records/contract; missing merge/second-read behavior | p5b R10–R22; tests named in the requirement map and plan p5b. |
| Early settlement not retained/applied or released worker not woken | p5c R3; `TestASettlementBeforeItsHeadIsAppliedWhenTheHeadArrives`. |
| Missing aggregate-first message or CI-running merge postponement | p5c R7/R8; `TestASettlementWhereOnlyTheAggregateCheckRanSaysSoFirst`, `TestARunningCIPutsOffTheMergeAsk`, `TestAPutOffMergeAskIsAskedAfterTwoHoursWithNoSettlement`. |
| Same-version off opening lost, resume repeated, changes not delivered | p4, INFRA-3111; c-fold-infra-3111 and its off-gate/resume-once rows. |
| Done blockers still reported, repeated wait logs, per-event catch-up passes | p4, INFRA-3877 R1–R4; `TestARootWhoseBlockersAreDoneIsNotBlockedWhicheverPassReadIt`, `TestTheWaitLoggedOnceForEachChangeAndOnceAtItsEnd`, `TestACatchUpRunsOnePassForItsWindow`. |
| Parent edit/reentry | Permitted replay gap: #4596 or p12, not a false passing row at this baseline. |

The Go fault `faults/code-forget-check-runs.patch` changes production `ApplySettlement` to discard
the merged check-run fence. It is not a manifest model fault: the permanent replay lands in p5c.
The negative control runs the baseline-compatible `classify_nil_empty` replay alone; unpatched it
must pass, patched it must fail on the first settlement. A baseline trace already failing for a
required behavior is not used as the negative control.

## Protocol ownership and gaps

m-claim owns claim start/resume/failure accounting; this model observes the released worker's
start and retired claim, not a second claim lifecycle. m-delivery owns delivery after the durable
role notice/start is queued. m-pod owns the released pod's lifecycle. m-hold owns capacity holds.
The merge-window model of INFRA-6540 owns verdict publication: m-fold ingests CI and merge facts
but does not duplicate the publication protocol. INFRA-6366's ingest-fold and role-epoch rigs
extend these models; its verdict-publication rig extends the merge-window model.

The exact Lean copy of classify's fold is INFRA-6750, another layer of the same code.
This Quint model takes no definitions, results or proof claims from that Lean copy.
The manifest's fixture and airlock entries are retained unchanged.

The pure classify fold is modeled whole over the stated finite input domain. The surrounding
workflow lane states the requirements in the table, not every unrelated workflow behavior:
plan task walking, merge-forward transaction payloads, backward-pass cap task text, child-work
placement, hash-gate digest/basis bookkeeping, transport retries and full API JSON rendering are
boundary gaps. They remain production test obligations of their named parts; they are not modeled
as successful adapter fallbacks. INFRA-3877 R5, merge-verdict publication and the hub connection
have the specific ownership boundaries stated above.

## Local runs and checking

The final check batch is the evidence directory's `check-batch.sh`. It uses the manifest's fixed
seed `0x626604`, 1000 samples and 34 steps; captures each exact command/output/status separately;
checks spec selectors against every manifest property; and runs each historical draft by name.
The final batch has not been run during model authoring. Exhaustive checks and CI measurements
are not claimed here.

Development checks (not final acceptance): the initial expanded named run reported 130 passes
and two copies of a failing ambiguous-tie regression. The input had closed the run before all tied
names arrived. Moving the awaited push after those names repaired the actual ambiguity case;
the repaired tie and phase-preservation tests then reported four passes. The next focused run of
move/settled-history bounds, changes-at-work and version-hand-back reported eight passes.
A 100-sample development simulation initially missed seven witnesses. A later 1000-sample run
exposed three authoring defects: treating an unchanged successful review read as no read,
inferring a pass from a counter saturated at nine, and indexing an absent App login in a witness.
They now have `unchangedCompletionReadNamesRefusalsTest`, `lateWaitChangeTest` and
`twoNonAppLoginsTest`. After the repairs, the direct fixed-seed 1000-sample, 34-step Quint run
reported `[ok] No violation found (7037ms at 142 traces/second)` with no missing-witness warning.
The final named Quint run reported `142 passing (51940ms)` (71 runs, each also visible through
the imported module). These are development results, not the manifest runner's fault sweep:
the final acceptance batch, all 51 fault catches and exhaustive checks are not claimed yet.

CI retains the production bound even if its exhaustive run exceeds five minutes: plan rule 12
requires recording the measured CI time and notifying the architect, not reducing R9's bound or
silently making exhaustive checking scripts-only. Deep extends the horizon, not a weaker property.

## Second reader

No second reading has been recorded yet. A reviewer of another authoring model family must read
for missing, weak and vacuous properties before the pull request opens. The model was initially
written by Anthropic Claude Opus 5.5 and continued by OpenAI GPT-6.1 after a serving-model fallback;
both families authored edits. This section records no invented review or approval.

## Properties, witnesses and planted faults

Each hold below is an independent transition monitor. Additional witnesses cover the two-hour
no-settlement release, post-retire release and version-write hand-back. Their paired holds are
`noMergeAskWhileCIRuns`, `aTreeWithALiveMemberIsNotRetired` and `anAnswerIsToldOnce` respectively.

| Hold | Witness | Planted faults |
| --- | --- | --- |
| `theSettlementThatStandsIsThePushesFirstOne` | `aSettlementArrivesAgainAfterARenumberedOne` | `redundant-copy` |
| `aReopenThatNamesNoHeadMovesNone` | `anEmptyHeadReopenKeepsTheHead` | `reopen-empty-moves` |
| `anEarlySettlementIsAppliedAtItsHead` | `anEarlySettlementWakesAtItsHead` | `early-dropped`, `early-unwoken` |
| `aWebhookHeadIsNotUndone` | `aFollowDropsAfterTheWebhook` | `follow-unfenced` |
| `theMergeStateNamesItsReadAndHead` | `aMergeReadIsStamped` | `stamp-kept-over-move` |
| `theHistoriesKeepTheirBounds` | `aRunReachesItsBound` | `run-unbounded`, `repeats-unbounded`, `copies-unbounded`, `waiting-unbounded`, `moves-unbounded`, `settled-unbounded`, `names-unbounded` |
| `aDecidingReviewIsCountedAtCompletion` | `aCompletionReadsTheMissingApproval` | `no-completion-read` |
| `aReviewIsJudgedOneWay` | `aCompletionSelectsTheNewestDecision` | `completion-reads-oldest`, `list-ignores-order` |
| `aReviewActsOnce` | `aReviewDeliveredTwoWaysActsOnce` | `review-not-seen` |
| `aStuckNoticeNamesTheReviewsSetAside` | `aStuckNoticeNamesRefusedReviews` | `names-none` |
| `aFailedReadKeepsTheCompletion` | `aFailedCompletionReadCompletes` | `read-refuses` |
| `aLateRequestForChangesEndsTheRound` | `aLateChangesRequestRejects` | `late-cr-ignored` |
| `anUndecidedRoundIsReadAgain` | `anUndecidedRoundGetsItsNextRead` | `no-reread` |
| `aLingeringMemberMovesNothing` | `aLingeringCompletionIsRefused` | `linger-moves` |
| `aMergeTheReadFindsIsRecorded` | `aReadyReadRecordsAMerge` | `read-merge-unrecorded` |
| `anUnknownMergeabilityIsReadAgain` | `anUnknownHandoffClimbs` | `no-ladder` |
| `anUnconfirmedEventMovesNothing` | `aForgedReviewIsIgnored` | `unconfirmed` |
| `theRecordShowsEachLoginsNewestReview` | `theListKeepsTwoLogins` | `first-per-login` |
| `aBasePushReadsTwiceInEveryConflictPhase` | `aRetroBasePushGetsBothReads` | `one-base-read`, `conflict-regresses-phase` |
| `aPushToAnIssueBranchIsABasePush` | `anIssueBranchAsksItsStack` | `issue-branch-ignored` |
| `anApprovalEndsTheRoundOnlyAfterTheCompletion` | `anApprovalWaitsThenCompletes` | `approval-before-completion` |
| `aReviewDecidesOnlyItsRound` | `anOldEntryDecidesNothing` | `entry-ignored` |
| `aRateLimitedReadIsMadeAgain` | `aLimitedReadRunsAfterReset` | `rate-drop` |
| `aCompletionAfterItsOwnReviewIsRecorded` | `anOwnMoveKeepsItsCompletion` | `own-move-refused` |
| `aMergedRoundWaitsForNoReview` | `aMergedUndecidedRoundEnds` | `merged-waits` |
| `anUnmergeableNoticeWaitsForASecondRead` | `anUnmergeableHeadIsToldOnItsSecondRead` | `first-read-tells` |
| `aMoveToAcceptingTellsTheArchitect` | `aCleanReadTellsOfAccepting` | `accepting-untold` |
| `onlyAMergeIntoTheDefaultBranchCloses` | `aNonDefaultMergeLeavesTheIssueOpen` | `any-base-closes` |
| `anAggregateOnlySettlementSaysSo` | `anAggregateOnlySettlementIsNamedFirst` | `aggregate-unsaid` |
| `noMergeAskWhileCIRuns` | `aRunningCIHoldsThenSettlesRed` | `ask-while-ci-runs` |
| `aChangesRequestStartsTheArchitect` | `aChangesRequestReachesAWaitingArchitect` | `changes-untold` |
| `anOffGateStaysOpenAtItsVersion` | `anOffOpeningSurvivesRegistration` | `off-closes` |
| `anAnswerIsToldOnce` | `anAnswerResumesOneTurn` | `resume-repeats`, `old-answer-resumes` |
| `aSupersededChangesRequestIsNotTold` | `aLaterApprovalSuppressesOldChanges` | `superseded-told` |
| `aRootWithDoneBlockersStarts` | `aRootStartsBesideItsHeldChild` | `blockers-skipped` |
| `aWaitIsLoggedOncePerChange` | `aWaitIsLoggedAtItsChangesAndEnd` | `log-every-pass` |
| `aCatchUpRunsOnePass` | `aCatchUpEndsWithOnePass` | `pass-per-catch-up-event` |
| `aMemberDispatchMovedLeavesItsTree` | `aClearedParentLeavesTheOldTree` | `keeps-old-tree` |
| `aFactThatWritesNothingRunsNoPass` | `aNoopFactRunsNoPass` | `pass-every-fact` |
| `aTreeWithALiveMemberIsNotRetired` | `aLiveMemberRefusesRetirement` | `retire-reads-root`, `release-before-retire` |
