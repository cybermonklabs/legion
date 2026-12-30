# D controls: live classification

## Reading plan

This is an exploratory classification of all 29 control rows executed in run 52490447544, at product dec5ec719e74cee2dbc16d58b82b62f3326f426a. The parent reported the run finished and warned that some controls might remain green; no individual outcomes were read before this plan. Each observed report/verdict and error is compared with the exact mutation property in d-controls.md. A negative exit qualifies only when the reached assertion or timeout demonstrates the removed property. A completed pass is wrongly green. A failure before that property is exercised is setup-unqualified. Missing or conflicting result evidence is also setup-unqualified, never a qualifying rejection. All 29 rows remain in the report; rows 30–31 were excluded before execution and are not counted here. No statistical extrapolation, rerun, CI query, test, build, or product edit is part of this classification. Results apply only to this product/run and are not carried to the next D candidate.

## Result

Run **52490447544** has **22 qualified rejections, 2 wrongly green controls, and 5 setup-unqualified controls** across all 29 executed rows. These are exact classifications of this finite run, not an estimated pass rate. None carries to the next D candidate.

The 29 reports all say complete, each has one result, none lists notRun, and each report/result/verdict/source commit agrees. Raw verdicts are 25 fail, 2 pass, 2 refused; three of the failures are proof-boundary setup failures and are not qualified. Rows 30–31 were excluded before execution as invalid control/schedule pairings.

Parent identifies product `dec5ec719e74cee2dbc16d58b82b62f3326f426a`. Each report records a different frozen driver-plus-mutant tested commit, retained in the JSON. Runtime pins are read from the per-row verdicts (Codex 0.171.0; Bun 1.4.4). No tests, builds, CI reads, reruns, or program changes were made for this review.

## Every executed row

All evidence links below point to downloaded files. Exact report reasons, source commit, proof patch combination, host pins, and evidence hashes are in [the machine-readable classification](d-controls-live.json).

| Row | Control / scenario | Classification | Exact observed failure or pass |
|---|---|---|---|
| 1 | `codex-first-refusal` / `handled/answer-waits` | **qualified rejection** | [The agent was told of the waiting answer after 68149 ms: envoy:](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-first-refusal/handled-answer-waits.log) |
| 2 | `codex-later-attempts-by-id` / `handled/later-attempts` | **qualified rejection** | [Timed out waiting for 2 rows for HOST-RECORDS-retry-under-its-own-key-ff5a0bb4-f6cc-4706-a81f-fba0a580902f (120000 ms); last observed: 2362 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-later-attempts-by-id/handled-later-attempts.log) |
| 3 | `codex-new-session-one-list` / `follows/new-session` | **qualified rejection** | [Timed out waiting for 1 rows for HOST-RECORDS-one-event-to-two-sessions-684b95e1-727f-455a-b8b2-78b29f289290 (120000 ms); last observed: 2375 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-new-session-one-list/follows-new-session.log) |
| 4 | `codex-record-before-notice` / `handled/answer-not-taken` | **qualified rejection** | [AssertionError [ERR_ASSERTION]: Dispatch holds another answer: HOST-RECORDS-SIDE-ANSWER-5ffc0c2f-ffd7-40e3-9db0-106d1368d47c-run-11](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-record-before-notice/handled-answer-not-taken.log) |
| 5 | `codex-records-told-again` / `outage/records-damaged` | **qualified rejection** | [The agent was not told exactly once that its records give no answer](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-records-told-again/outage-records-damaged.log) |
| 6 | `codex-records-told-at-once` / `outage/records-damaged` | **qualified rejection** | [The agent was told after 305 ms that its records give no answer](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-records-told-at-once/outage-records-damaged.log) |
| 7 | `codex-topic-own-rows-not-read` / `handled/topic-message` | **setup-unqualified** | [Timed out waiting for the host's findRow boundary (120000 ms); last observed: 2380 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-topic-own-rows-not-read/handled-topic-message.log) |
| 8 | `codex-unseen-post-no-adopt` / `lost-record/unseen-post` | **qualified rejection** | [Timed out waiting for 1 rows for HOST-RECORDS-never-shown-25db44e7-32aa-43ae-a410-0f356e122222 (120000 ms); last observed: 2368 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-unseen-post-no-adopt/lost-record-unseen-post.log) |
| 9 | `codex-sign-in-untold` / `handled/answer-waits` | **qualified rejection** | [The agent was not told of the waiting answer as often as it must be](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-sign-in-untold/handled-answer-waits.log) |
| 10 | `codex-kill-rows-not-read` / `handled/kill-at-the-row` | **qualified rejection** | [A message that was cut off at its row showed again](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-kill-rows-not-read/handled-kill-at-the-row.log) |
| 11 | `codex-answer-first` / `handled/after-answer` | **qualified rejection** | [The relay was answered before the completion was in the file: it ended at 3502, and the file had 1705 bytes](/legion/scratch/tmp/tester/ev-d-final-controls/tester-codex-answer-first/handled-after-answer.log) |
| 12 | `control-thread-is-the-session` / `handled/pod-restart-and-kills` | **qualified rejection** | [Timed out waiting for Codex plugin registration for 01a2c124-83dd-703f-bcf9-a7a82c7e9405 (90000 ms); last observed: 1734 reads found nothing; {"status":404}](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-thread-is-the-session/handled-pod-restart-and-kills.log) |
| 13 | `control-current-thread-only` / `handled/pod-restart-and-kills` | **setup-unqualified** | [Timed out waiting for the host's after-confirmRow boundary (120000 ms); last observed: 2355 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-current-thread-only/handled-pod-restart-and-kills.log) |
| 14 | `control-own-rows-not-read` / `handled/pod-restart-and-kills` | **setup-unqualified** | [Timed out waiting for the host's after-confirmRow boundary (120000 ms); last observed: 2360 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-own-rows-not-read/handled-pod-restart-and-kills.log) |
| 15 | `control-new-thread-is-a-new-session` / `handled/pod-new-thread` | **qualified rejection** | [Timed out waiting for the session to show HOST-RECORDS-waiting-at-the-new-thread-041b41c9-c0de-4b03-be67-4f831801c2bd (180000 ms); last observed: 3532 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-new-thread-is-a-new-session/handled-pod-new-thread.log) |
| 16 | `control-older-thread-keeps-the-mail` / `handled/pod-new-thread` | **qualified rejection** | [The thread that has the message did not show it once: HOST-RECORDS-waiting-at-the-new-thread-5bb82ed3-2f10-4289-9543-0467480d0b41](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-older-thread-keeps-the-mail/handled-pod-new-thread.log) |
| 17 | `control-unload-is-not-seen` / `handled/pod-thread-unloaded` | **qualified rejection** | [Timed out waiting for the session to show HOST-RECORDS-waiting-at-the-new-thread-e4a4cbc0-9063-46b2-ab97-9223f32a969a (180000 ms); last observed: 3535 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-unload-is-not-seen/handled-pod-thread-unloaded.log) |
| 18 | `control-stops-at-a-deleted-thread` / `handled/pod-thread-deleted` | **qualified rejection** | [Timed out waiting for the session to show HOST-RECORDS-after-the-delete-direct-fd051317-198b-4e09-9988-bc1984471188 (180000 ms); last observed: 3558 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-stops-at-a-deleted-thread/handled-pod-thread-deleted.log) |
| 19 | `control-archived-is-deleted` / `handled/pod-thread-archived` | **setup-unqualified** | [The packed plugin holds and refuses no step; apply the patch of its host in scripts/e2e/controls/host-records first](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-archived-is-deleted/handled-pod-thread-archived.log) |
| 20 | `control-unreadable-is-deleted` / `handled/pod-thread-unreadable` | **setup-unqualified** | [The packed plugin holds and refuses no step; apply the patch of its host in scripts/e2e/controls/host-records first](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-unreadable-is-deleted/handled-pod-thread-unreadable.log) |
| 21 | `control-taken-from-loaded` / `handled/pod-new-thread-queued` | **qualified rejection** | [The thread that has the message did not show it once: HOST-RECORDS-in-the-older-threads-queue-ff6bad02-119e-4168-a03b-3720764365ee](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-taken-from-loaded/handled-pod-new-thread-queued.log) |
| 22 | `control-interrupted-stays` / `handled/pod-new-thread-interrupted` | **wrongly green** | [PASS codex/local/handled/pod-new-thread-interrupted](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-interrupted-stays/handled-pod-new-thread-interrupted.log) |
| 23 | `control-unloaded-stays` / `handled/pod-thread-unloaded-queued` | **qualified rejection** | [Timed out waiting for the session to show HOST-RECORDS-in-the-unloaded-threads-queue-direct-a1545252-7841-4cfd-bb98-f9f70c8b2de7 (180000 ms); last observed: 3504 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-unloaded-stays/handled-pod-thread-unloaded-queued.log) |
| 24 | `control-older-end-unmarked` / `handled/pod-thread-unloaded-queued` | **qualified rejection** | [Timed out waiting for the session to show HOST-RECORDS-in-the-unloaded-threads-queue-direct-87717b5b-6492-4165-88bc-5688fbfacdf2 (180000 ms); last observed: 3513 reads found nothing](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-older-end-unmarked/handled-pod-thread-unloaded-queued.log) |
| 25 | `control-not-asked-own-process` / `handled/pod-thread-unloaded-own-process` | **qualified rejection** | [The thread that has the message did not show it once: HOST-RECORDS-during-the-new-thread-direct-95171fb4-4bb1-4359-b121-494c422bd3b7](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-not-asked-own-process/handled-pod-thread-unloaded-own-process.log) |
| 26 | `control-not-asked-outside` / `handled/new-thread-unloaded` | **qualified rejection** | [The thread that has the message did not show it once: HOST-RECORDS-at-the-unload-0-f78ff386-0eda-49ed-83f3-3229aa552fd6](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-not-asked-outside/handled-new-thread-unloaded.log) |
| 27 | `control-not-asked-outside-interrupted` / `handled/new-thread-interrupted` | **wrongly green** | [PASS codex/local/handled/new-thread-interrupted](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-not-asked-outside-interrupted/handled-new-thread-interrupted.log) |
| 28 | `control-not-asked-outside-queued` / `handled/new-thread-unloaded-queued` | **qualified rejection** | [The thread that has the message did not show it once: HOST-RECORDS-at-the-unload-2-d6f0a890-31d2-4011-b2ca-de231225a63b](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-not-asked-outside-queued/handled-new-thread-unloaded-queued.log) |
| 29 | `control-not-asked-outside-shared` / `handled/new-thread-unloaded-shared` | **qualified rejection** | [The thread that has the message did not show it once: HOST-RECORDS-in-the-older-sessions-queue-fa339c06-bcfd-4124-b560-1a33cf68fcd1](/legion/scratch/tmp/tester/ev-d-final-controls/tester-control-not-asked-outside-shared/handled-new-thread-unloaded-shared.log) |

## Setup-unqualified: exact prerequisites and next-candidate corrections

### Rows 7, 13, 14 — proof identity cannot satisfy the existing matcher

Row 7 times out at findRow; rows 13 and 14 time out at after-confirmRow. These are not counted as duplicate/lost-row recovery failures. Their final proof event files contain the matching operation and event ID, while omitting identity.wordsDigest. The frozen driver’s `names()` (`host-records-codex-scenarios.ts:68–82`) requires that digest for source agent; its boundary wait at lines 232–242 cannot recognize these events. The proof adapter’s identity projection keeps source/event IDs but not sender/wordsDigest.

- Row 7: final/events.jsonl last event is `findRow`, event ID `409cf2d3-b55b-4e6a-8ff9-13301a87cc94`; relay published `HOST-RECORDS-findRow-card-queue-03e77982-b54b-494c-a55c-d2e79f0adef9`.
- Row 13: final/events.jsonl line 337 is `after-confirmRow`, event ID `b09df9b0-e0a9-45cb-8e28-1457d56000e8`; the schedule never reached its new-thread duplicate assertion.
- Row 14: final/events.jsonl line 323 is `after-confirmRow`, event ID `0c5bdcd4-9693-44d6-b485-bac966e1371b`; the schedule never reached its recovered-row-count assertion.

**New D only:** include sender and wordsDigest in proof-event identity projection. Keep the exact matcher and final assertions. Existing evidence proves the missing-boundary recognition defect, not whether either mutant would be rejected after that fixture correction.

### Rows 19, 20 — missing proof adapter

Both verdicts are refused: “The packed plugin holds and refuses no step; apply the patch of its host in scripts/e2e/controls/host-records first”. Their reasons place the refusal in `requireProofHook → control → killedBeforeTheRecord`, before archivedThread/unreadableThread exercises the removed property. The original combinations contain only archived-is-deleted/unreadable-is-deleted, not the proof patch.

**New D only:** apply the Codex-only proof adapter before each mutant, and also retain the row-identity correction above. No old-D rerun is proposed.

## Wrongly green: what the surviving executions establish

### Row 22 — interrupted-stays

The complete pod-new-thread-interrupted schedule reports PASS. Captured queued-input records show target event `35971a4d-1389-4d09-b975-211d2e8774d7` owned first by thread `01a2c122-afca-71c1-980e-8d58887b195d` at 1798536618291, then by new thread `01a2c122-dd4f-73d3-bc04-a4d8cc1fff9a` at 1798536679129. The queue-run log likewise submits it at 1798536618296 and 1798536679134, about 60.8 seconds apart. The new rollout has its user row at 2026-12-29T09:31:25.727Z, followed by completion.

This is not evidence that the mutated function was never used: the old/new held-input transfer is visible. The mutation removes only interrupted-turn evidence; `codexTakes.look` still permits a take when codexThreadGone is true. **[INFERENCE]** eventual unload/gone evidence masks removal of the interrupted alternative. The downloaded evidence has no branch trace proving which condition settled it, so no stronger causal claim is made. The scenario waits long enough for an alternative route and does not establish that the older thread remained loaded throughout. For a new D, isolate interruption while positively retaining the old thread and queue ownership, without weakening the row/thread assertion.

### Row 27 — not-asked outside interrupted session

The complete new-thread-interrupted schedule reports PASS. Target event `3b01a0be-3855-4d87-8a7f-9ef7629a428b` has one queue submission (1798536756925), one queued-input record in old thread/session `01a2c124-cd1d-7f03-973b-6078a75d0798`, and one completion after the old session resumes. Its user row appears only in that old rollout at 2026-12-29T09:33:06.093Z; it never appears in the new session.

The scenario checks isolation across distinct sessions and then resume. It never forces a duplicate/returned delivery while that old session still has an unresolved owned input. Thus the mutant’s first-pass held-input bypass need not cause a second submit here; absence of a duplicate is observed, not proof the bypass was unreachable. For a new D, use a same-session unresolved replay/return control schedule, retaining the exact-once and owning-thread assertions.

## Qualification cautions

- Row 4 has an AggregateError: one branch reports an unexpected stored Dispatch answer; the other reports the exact missing unstored-answer notice. It qualifies on the latter, not arbitrary aggregate failure. In may-have-stored/final/records.jsonl the affected third completion for message b7560e6c-7aae-4a99-b312-dff5b1651a41 is recorded at 1798536635465, while the final log times out waiting for its notice.
- Row 12 is an intended startup rejection: deleting pod-session mapping prevents registration under the launcher’s session. Its first Codex prompt ran and the observed registry answer was 404. This does not qualify any later crash/dedupe assertion.
- Rows 15, 17, 18, 23 and 24 qualify on target-message delivery timeouts after the relevant transition, not proof-hook waits.
- Row 28 failed on an earlier at-the-unload duplicate rather than the queued target named in the old matcher. It still directly rejects the same removed per-message ownership/exact-once property; no broader claim about that later target follows.

## Retained evidence

Input root: `/legion/scratch/tmp/tester/ev-d-final-controls/`. Every row includes exact log/report/verdict paths, full error reason, tested commit, mutation property, classification reason and SHA-256 evidence digests in `d-controls-live.json`. No result is described as running.

