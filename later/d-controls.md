# D control fixture assembly at dec5ec71

All 31 listed combinations apply in isolated Git indexes seeded from `dec5ec719e74cee2dbc16d58b82b62f3326f426a`. Rows 1–29 are ready for the parent’s live control qualification. Rows 30–31 are **invalid controls for their selected schedules** and must not be executed expecting a qualifying failure. No control is qualified by this source-only work.

## Files

- Patch directory: `/legion/scratch/tmp/tester/later/d-controls/patches/`.
- Exact command, exit code, stdout and stderr for each assembly step: `d-controls/combinations.json`.
- Patch bytes and SHA-256: `d-controls/patch-manifest.json`.
- Reproducible assembly checker: `d-controls/check-combinations.py`.
- Untouched old patches: `d-controls/originals/`. Exact candidate source snapshots used for anchors: `d-controls/source/`.

The original matrix remains `/legion/scratch/tmp/infra8612.qSP3vY/dueproofs.qNx4q0/runs/d-controls.runs`; it was not changed. No shared workspace source, branch, commit, ref, matrix, wire script or other tester file was changed. No build, host run, typecheck, lint, formatter, Go command or CI check ran.

## Preparation and semantic changes

Copied the 25 old patches into owned scratch. Ran the existing `controls-parts.py dec5ec719e74cee2dbc16d58b82b62f3326f426a /legion/scratch/tmp/tester/later/d-controls/patches codex`: exit 0; nine patches regenerated, no `MOVED`. Eight regenerated controls are selected here; the extra `loss-not-said.patch` is not selected by any row. Generator output is `d-controls/generator.log`.

The Codex-only `codex-host-records-proof.patch` omits only the old patch’s `packages/claude-envoy/src/claude-record-delivery.ts` hunks. It keeps the Codex manifest proof environment variable, the host-file-record wrapper, and the new proof module. Its three-file diff applies first in every selected proof+mutant combination. It injects test boundaries, not a negative control property.

Two old patches had stale anchors: `answer-before-record.patch` and `one-list-for-all-sessions.patch`. Both were regenerated as narrow unified diffs from exact `git show` source at the assigned head, retaining their original mutations. `answer-before-record` still changes both the coordinator and the shared host runtime; its runtime hunk is not a Claude-only proof hunk.

Three old mutations orphaned symbols while `packages/claude-envoy/tsconfig.json` requires `noUnusedLocals` and `noUnusedParameters`. Their equivalent narrow forms remove those compile confounders: `unload-is-not-seen` removes the unused markSharedCodexThreadEnded import and file binding; `unloaded-stays` removes the unused codexThreadGone import; `stops-at-a-deleted-thread` replaces the always-true predicate with missing[0] and removes its dead import/locals. No product repair was made. These final three patches were assembled again after that cleanup, with check/apply exit 0.

## Assembly commands and per-row results

`G=/legion/repos/github.com/cybermonklabs/legion/.git`, `P=/legion/scratch/tmp/tester/later/d-controls/patches`, and `I=/legion/scratch/tmp/tester/later/d-controls/row-NN.index`. Each row gets a separate index. For each patch in the table, in listed order, the checker ran:

```sh
GIT_INDEX_FILE="$I" git --git-dir="$G" read-tree dec5ec719e74cee2dbc16d58b82b62f3326f426a
GIT_INDEX_FILE="$I" git --git-dir="$G" apply --cached --check "$P/NAME.patch"
GIT_INDEX_FILE="$I" git --git-dir="$G" apply --cached "$P/NAME.patch"
```

The seed command runs once per row; each selected patch then gets its own check followed by application, so a later mutant was checked against the already-applied proof patch, not against the untouched head. **Every listed command exited 0 with empty stdout/stderr: 31 seed commands, 36 patch checks and 36 patch applications.** Index and index.lock files were removed after each row.

| Row | Label / scenario | Patch order; each `check/apply` exit | Disposition |
|---|---|---|---|
| 1 | `codex-first-refusal` / `handled/answer-waits` | `notice-at-the-first-refusal` **0/0** | Source-applicable; live rejection pending |
| 2 | `codex-later-attempts-by-id` / `handled/later-attempts` | `retry-by-message-id` **0/0** | Source-applicable; live rejection pending |
| 3 | `codex-new-session-one-list` / `follows/new-session` | `one-list-for-all-sessions` **0/0** | Source-applicable; live rejection pending |
| 4 | `codex-record-before-notice` / `handled/answer-not-taken` | `codex-host-records-proof` **0/0** → `record-before-notice` **0/0** | Source-applicable; live rejection pending |
| 5 | `codex-records-told-again` / `outage/records-damaged` | `records-told-again` **0/0** | Source-applicable; live rejection pending |
| 6 | `codex-records-told-at-once` / `outage/records-damaged` | `records-told-at-once` **0/0** | Source-applicable; live rejection pending |
| 7 | `codex-topic-own-rows-not-read` / `handled/topic-message` | `codex-host-records-proof` **0/0** → `own-rows-before-the-start-not-read` **0/0** | Source-applicable; live rejection pending |
| 8 | `codex-unseen-post-no-adopt` / `lost-record/unseen-post` | `no-adopted-follows` **0/0** | Source-applicable; live rejection pending |
| 9 | `codex-sign-in-untold` / `handled/answer-waits` | `sign-in-untold` **0/0** | Source-applicable; live rejection pending |
| 10 | `codex-kill-rows-not-read` / `handled/kill-at-the-row` | `own-rows-before-the-start-not-read` **0/0** | Source-applicable; live rejection pending |
| 11 | `codex-answer-first` / `handled/after-answer` | `answer-before-record` **0/0** | Source-applicable; live rejection pending |
| 12 | `control-thread-is-the-session` / `handled/pod-restart-and-kills` | `codex-host-records-proof` **0/0** → `thread-is-the-session` **0/0** | Source-applicable; live rejection pending |
| 13 | `control-current-thread-only` / `handled/pod-restart-and-kills` | `codex-host-records-proof` **0/0** → `current-thread-only` **0/0** | Source-applicable; live rejection pending |
| 14 | `control-own-rows-not-read` / `handled/pod-restart-and-kills` | `codex-host-records-proof` **0/0** → `own-rows-before-the-start-not-read` **0/0** | Source-applicable; live rejection pending |
| 15 | `control-new-thread-is-a-new-session` / `handled/pod-new-thread` | `new-thread-is-a-new-session` **0/0** | Source-applicable; live rejection pending |
| 16 | `control-older-thread-keeps-the-mail` / `handled/pod-new-thread` | `older-thread-keeps-the-mail` **0/0** | Source-applicable; live rejection pending |
| 17 | `control-unload-is-not-seen` / `handled/pod-thread-unloaded` | `unload-is-not-seen` **0/0** | Source-applicable; live rejection pending |
| 18 | `control-stops-at-a-deleted-thread` / `handled/pod-thread-deleted` | `stops-at-a-deleted-thread` **0/0** | Source-applicable; live rejection pending |
| 19 | `control-archived-is-deleted` / `handled/pod-thread-archived` | `archived-is-deleted` **0/0** | Source-applicable; live rejection pending |
| 20 | `control-unreadable-is-deleted` / `handled/pod-thread-unreadable` | `unreadable-is-deleted` **0/0** | Source-applicable; live rejection pending |
| 21 | `control-taken-from-loaded` / `handled/pod-new-thread-queued` | `taken-from-loaded` **0/0** | Source-applicable; live rejection pending |
| 22 | `control-interrupted-stays` / `handled/pod-new-thread-interrupted` | `interrupted-stays` **0/0** | Source-applicable; live rejection pending |
| 23 | `control-unloaded-stays` / `handled/pod-thread-unloaded-queued` | `unloaded-stays` **0/0** | Source-applicable; live rejection pending |
| 24 | `control-older-end-unmarked` / `handled/pod-thread-unloaded-queued` | `older-end-unmarked` **0/0** | Source-applicable; live rejection pending |
| 25 | `control-not-asked-own-process` / `handled/pod-thread-unloaded-own-process` | `not-asked` **0/0** | Source-applicable; live rejection pending |
| 26 | `control-not-asked-outside` / `handled/new-thread-unloaded` | `not-asked` **0/0** | Source-applicable; live rejection pending |
| 27 | `control-not-asked-outside-interrupted` / `handled/new-thread-interrupted` | `not-asked` **0/0** | Source-applicable; live rejection pending |
| 28 | `control-not-asked-outside-queued` / `handled/new-thread-unloaded-queued` | `not-asked` **0/0** | Source-applicable; live rejection pending |
| 29 | `control-not-asked-outside-shared` / `handled/new-thread-unloaded-shared` | `not-asked` **0/0** | Source-applicable; live rejection pending |
| 30 | `control-row-not-looked-for-pod` / `handled/pod-turn-interrupted` | `row-not-looked-for` **0/0** | **Invalid schedule/control pairing; do not launch** |
| 31 | `control-row-not-looked-for` / `handled/turn-interrupted` | `row-not-looked-for` **0/0** | **Invalid schedule/control pairing; do not launch** |

## Removed properties, expected failures and false-control risks

Expected failures below are **[INFERENCE] from the unchanged mutation intent and scenario source**, not results of a host run at this head. The original row matcher is repeated per row so the parent can distinguish a property rejection from a setup/compiler failure.

### `notice-at-the-first-refusal` — rows 1

- Property removed: Removes the ten-minute sign-in-refusal grace period by setting SIGN_IN_NOTICE_MS to zero.
- Expected scenario failure [INFERENCE]: A waiting-answer notice appears at the first refusal instead of after the grace period.
- False-control risk: Timing assertions need the real gate schedule; applying the patch proves no notice timing.

- Row 1 `handled/answer-waits` original failure matcher: `told of the waiting answer after`. Check/apply: exit 0/0 for each patch in its table order.

### `retry-by-message-id` — rows 2

- Property removed: Adds the person message ID as a later-attempt name even when the attempt has its own dedupe key.
- Expected scenario failure [INFERENCE]: Distinct keyed attempts collapse under one message ID; HOST-RECORDS-retry-under-its-own-key has the wrong row count.
- False-control risk: Exact target, mode and edited-word behavior remains unchanged; the row must exercise distinct keys.

- Row 2 `handled/later-attempts` original failure matcher: `2 rows for HOST-RECORDS-retry-under-its-own-key`. Check/apply: exit 0/0 for each patch in its table order.

### `one-list-for-all-sessions` — rows 3

- Property removed: Adds a HOME/handled-events file that suppresses an unseen event when another session ID has already named it.
- Expected scenario failure [INFERENCE]: The same event sent to the second session has no own row for HOST-RECORDS-one-event-to-two-sessions.
- False-control risk: Preserves the old cross-session file design, including HOME isolation and filesystem timing. A file access error is not a qualifying session-scoping failure.

- Row 3 `follows/new-session` original failure matcher: `rows for HOST-RECORDS-one-event-to-two-sessions`. Check/apply: exit 0/0 for each patch in its table order.

### `record-before-notice` — rows 4

- Property removed: Changes the final unstored-answer notice from awaited delivery to a two-second timer, allowing answer completion to advance first.
- Expected scenario failure [INFERENCE]: The answer-not-taken schedule loses the notice at a record/notice crash cut (whose message is recorded).
- False-control risk: The two-second timer must overlap the crash cut. Delayed notice alone is not proof that the intended ordering assertion rejected it.

- Row 4 `handled/answer-not-taken` original failure matcher: `whose message is recorded`. Check/apply: exit 0/0 for each patch in its table order.

### `records-told-again` — rows 5

- Property removed: Removes the outage episode isTold assignment, so every later eligible refusal can show another notice.
- Expected scenario failure [INFERENCE]: records-damaged reports that the agent was not told exactly once.
- False-control risk: Also prevents the usual restoration notice because answered() still tests isTold; classify the actual assertion, not any arbitrary nonzero exit.

- Row 5 `outage/records-damaged` original failure matcher: `not told exactly once`. Check/apply: exit 0/0 for each patch in its table order.

### `records-told-at-once` — rows 6

- Property removed: Sets the record-outage notice delay to zero instead of 60 seconds.
- Expected scenario failure [INFERENCE]: records-damaged reports that the agent was told too early (The agent was told after).
- False-control risk: The comparison still requires a positive elapsed interval. A same-millisecond first refusal may wait for the next retry.

- Row 6 `outage/records-damaged` original failure matcher: `The agent was told after`. Check/apply: exit 0/0 for each patch in its table order.

### `own-rows-before-the-start-not-read` — rows 7, 10, 14

- Property removed: Filters out current-thread transcript rows whose timestamp precedes this store opening; older named threads remain searchable.
- Expected scenario failure [INFERENCE]: A row written before the plugin restart but before its completion is handed over again or changes row counts.
- False-control risk: With only saved completions this may be masked. The matching crash schedules must reach after-confirmRow/kill-at-the-row, not merely ordinary replay.

- Row 7 `handled/topic-message` original failure matcher: `A message showed 2 times` OR `changed the rows of HOST-RECORDS-after-confirmRow`. Check/apply: exit 0/0 for each patch in its table order.

- Row 10 `handled/kill-at-the-row` original failure matcher: `showed again` OR `A message showed 2 times`. Check/apply: exit 0/0 for each patch in its table order.

- Row 14 `handled/pod-restart-and-kills` original failure matcher: `changed the rows of HOST-RECORDS-after-confirmRow` OR `A message showed 2 times, expected 1: HOST-RECORDS-after-confirmRow`. Check/apply: exit 0/0 for each patch in its table order.

### `no-adopted-follows` — rows 8

- Property removed: Deletes consumer.adoptFollows(topics), losing listener-only follow-time-zero adoption before relay subscribe.
- Expected scenario failure [INFERENCE]: lost-record/unseen-post never shows HOST-RECORDS-never-shown.
- False-control risk: The schedule requires the older release and deleted replay file (base flag 1). A missing base prerequisite is not rejection.

- Row 8 `lost-record/unseen-post` original failure matcher: `rows for HOST-RECORDS-never-shown`. Check/apply: exit 0/0 for each patch in its table order.

### `sign-in-untold` — rows 9

- Property removed: Extends the sign-in waiting-answer notice threshold from ten minutes to 600 minutes.
- Expected scenario failure [INFERENCE]: answer-waits records too few notices (not told of the waiting answer as often).
- False-control risk: The real long sign-in gate must run. No local clock or gate behavior was changed.

- Row 9 `handled/answer-waits` original failure matcher: `not told of the waiting answer as often`. Check/apply: exit 0/0 for each patch in its table order.

### `answer-before-record` — rows 11

- Property removed: Stops awaiting the shared completion append and the host runtime complete() tracker before returning their outcomes.
- Expected scenario failure [INFERENCE]: after-answer/handled asserts that the relay answered before the completion was in the file.
- False-control risk: The old patch changes both the shared coordinator and the shared host runtime (the file is named claude-record-delivery.ts but Codex uses it). No proof adapter is required for this row. The race must be observed; a completed append winning the race is not rejection.

- Row 11 `handled/after-answer` original failure matcher: `answered before the completion was in the file`. Check/apply: exit 0/0 for each patch in its table order.

### `thread-is-the-session` — rows 12

- Property removed: Matches a Codex record raw thread ID directly to the binding session ID instead of applying pod-session mapping.
- Expected scenario failure [INFERENCE]: The pod cannot register/open its bound session (Codex plugin registration for).
- False-control risk: Intentional startup rejection, not a compiler or missing-fixture failure. It specifically removes pod identity mapping.

- Row 12 `handled/pod-restart-and-kills` original failure matcher: `Codex plugin registration for`. Check/apply: exit 0/0 for each patch in its table order.

### `current-thread-only` — rows 13

- Property removed: Restricts the journal to the current thread and stops treating a still-present recorded row in an older thread as lost.
- Expected scenario failure [INFERENCE]: A message reappears in a new thread after a kill between its row and completion.
- False-control risk: Both hunks are needed: otherwise the lost-record guard can stall instead of exposing the missing older-thread recovery.

- Row 13 `handled/pod-restart-and-kills` original failure matcher: `showed again in a new thread after a kill between its line and its record`. Check/apply: exit 0/0 for each patch in its table order.

### `new-thread-is-a-new-session` — rows 15

- Property removed: Persists the first thread and applies the launcher podSession only to that thread; later threads use their own ID.
- Expected scenario failure [INFERENCE]: The pod session never shows HOST-RECORDS-waiting-at-the-new-thread.
- False-control risk: Keeps the old first-thread file behavior. Runtime state-directory reuse must remain confined to the schedule.

- Row 15 `handled/pod-new-thread` original failure matcher: `the session to show HOST-RECORDS-waiting-at-the-new-thread`. Check/apply: exit 0/0 for each patch in its table order.

### `older-thread-keeps-the-mail` — rows 16

- Property removed: Removes stopping the older pod runtime when its process record moves to a newer live thread.
- Expected scenario failure [INFERENCE]: The waiting message is not shown exactly once by the expected new thread.
- False-control risk: This mutates the legacy watchRecord path. If the chosen mode bypasses that path, the mutant can survive and is not qualified.

- Row 16 `handled/pod-new-thread` original failure matcher: `The thread that has the message did not show it once: HOST-RECORDS-waiting-at-the-new-thread`. Check/apply: exit 0/0 for each patch in its table order.

### `unload-is-not-seen` — rows 17

- Property removed: Omits marking the shared thread record ended at SessionEnd; process-own end marking remains.
- Expected scenario failure [INFERENCE]: The replacement thread never shows the queued waiting-at-the-new-thread message.
- False-control risk: Removed the now-unused import and loop file binding to avoid unused-symbol failure. This is the same property removal as the old patch.

- Row 17 `handled/pod-thread-unloaded` original failure matcher: `the session to show HOST-RECORDS-waiting-at-the-new-thread`. Check/apply: exit 0/0 for each patch in its table order.

### `stops-at-a-deleted-thread` — rows 18

- Property removed: Treats every missing recorded row as an unavailable-history failure, including rows in deleted older pod threads.
- Expected scenario failure [INFERENCE]: No new HOST-RECORDS-after-the-delete message reaches the session.
- False-control risk: Uses missing[0] instead of the old always-true predicate and removes its dead locals/import; behavior is equivalent. Must fail at delivery after deletion, not static checks.

- Row 18 `handled/pod-thread-deleted` original failure matcher: `the session to show HOST-RECORDS-after-the-delete`. Check/apply: exit 0/0 for each patch in its table order.

### `archived-is-deleted` — rows 19

- Property removed: Searches sessions only, excluding archived_sessions from Codex rollout discovery.
- Expected scenario failure [INFERENCE]: The archived uncompleted row is missed and the message shows again though an archived thread shows it.
- False-control risk: Must archive between kill and restart, before any process can retain the inode; live-held descriptors can otherwise preserve visibility.

- Row 19 `handled/pod-thread-archived` original failure matcher: `showed again though an archived thread shows it`. Check/apply: exit 0/0 for each patch in its table order.

### `unreadable-is-deleted` — rows 20

- Property removed: Treats failure discovering another thread rollout as an empty result, while retaining errors for the current thread.
- Expected scenario failure [INFERENCE]: The unreadable older-thread row is treated as absent and mail shows while records gave no answer.
- False-control risk: The existing schedule refuses root because chmod cannot hide files from root. Such refusal is not mutant rejection.

- Row 20 `handled/pod-thread-unreadable` original failure matcher: `while the records gave no answer`. Check/apply: exit 0/0 for each patch in its table order.

### `taken-from-loaded` — rows 21

- Property removed: Changes the takesOut guard from other-thread AND gone/interrupted to other-thread OR gone/interrupted.
- Expected scenario failure [INFERENCE]: The new runtime removes a still-loaded older thread queue item; the older expected thread does not show it once.
- False-control risk: It also permits removal for a current interrupted/gone thread. The named scenario must reject wrong thread ownership, not an unrelated exception.

- Row 21 `handled/pod-new-thread-queued` original failure matcher: `The thread that has the message did not show it once: HOST-RECORDS-in-the-older-threads-queue`. Check/apply: exit 0/0 for each patch in its table order.

### `interrupted-stays` — rows 22

- Property removed: Removes interrupted-turn evidence from the older-thread queue take decision.
- Expected scenario failure [INFERENCE]: A message remains in the interrupted older queue instead of showing in the new pod thread.
- False-control risk: The source retains codexThreadGone, so the scenario must keep the older process/thread alive; otherwise the other take condition masks the mutant.

- Row 22 `handled/pod-new-thread-interrupted` original failure matcher: `the session to show HOST-RECORDS-in-the-interrupted-threads-queue`. Check/apply: exit 0/0 for each patch in its table order.

### `unloaded-stays` — rows 23

- Property removed: Removes gone/unloaded-thread evidence from the queue take decision, retaining interrupted-turn evidence.
- Expected scenario failure [INFERENCE]: The unloaded older queue item never reaches the new pod thread.
- False-control risk: Removed its now-unused codexThreadGone import. The schedule must not mark the turn interrupted, which would still authorize the take.

- Row 23 `handled/pod-thread-unloaded-queued` original failure matcher: `the session to show HOST-RECORDS-in-the-unloaded-threads-queue`. Check/apply: exit 0/0 for each patch in its table order.

### `older-end-unmarked` — rows 24

- Property removed: SessionEnd ignores the process-own record when it already names the newer thread; it no longer handles the non-shared record unconditionally.
- Expected scenario failure [INFERENCE]: Queued messages remain with the unloaded older thread instead of showing in the new pod thread.
- False-control risk: The schedule must use the process-own/legacy record mode. A shared-only mode can mask this old mutation.

- Row 24 `handled/pod-thread-unloaded-queued` original failure matcher: `the session to show HOST-RECORDS-in-the-unloaded-threads-queue`. Check/apply: exit 0/0 for each patch in its table order.

### `not-asked` — rows 25, 26, 27, 28, 29

- Property removed: giftEnd returns not given on its first pass even when heldInput found a prior gift; it does not consult Codex queue/turn/row ownership first.
- Expected scenario failure [INFERENCE]: The same input is submitted again; per-thread exactly-once assertions fail in the pod and outside-pod queued/unloaded/interrupted schedules.
- False-control risk: Preserved the old mutation, including first-pass bypass in isLost. Valid rejection must be the named wrong row/thread count, not setup failure.

- Row 25 `handled/pod-thread-unloaded-own-process` original failure matcher: `The thread that has the message did not show it once`. Check/apply: exit 0/0 for each patch in its table order.

- Row 26 `handled/new-thread-unloaded` original failure matcher: `The thread that has the message did not show it once`. Check/apply: exit 0/0 for each patch in its table order.

- Row 27 `handled/new-thread-interrupted` original failure matcher: `The thread that has the message did not show it once: HOST-RECORDS-in-the-interrupted-threads-queue`. Check/apply: exit 0/0 for each patch in its table order.

- Row 28 `handled/new-thread-unloaded-queued` original failure matcher: `The thread that has the message did not show it once: HOST-RECORDS-in-the-unloaded-threads-queue`. Check/apply: exit 0/0 for each patch in its table order.

- Row 29 `handled/new-thread-unloaded-shared` original failure matcher: `The thread that has the message did not show it once: HOST-RECORDS-in-the-older-sessions-queue`. Check/apply: exit 0/0 for each patch in its table order.

### `row-not-looked-for` — rows 30, 31

- Property removed: Suppresses only the first host-file row lookup per serialized identity per process; every later lookup still executes.
- Expected scenario failure [INFERENCE]: No valid required recovery failure is established by rows 30/31; their original regex expects duplicate rows after an interrupted prompt.
- False-control risk: INVALID CONTROL for rows 30/31. Initial or later lookups, whereShown and saved completions can mask the one-shot omission. Do not launch these rows expecting a qualifying red.

- Row 30 `handled/pod-turn-interrupted` original failure matcher: `showed again after the prompt that followed the interrupt`. Check/apply: exit 0/0 for each patch in its table order.

- Row 31 `handled/turn-interrupted` original failure matcher: `showed again after the prompt that followed the interrupt`. Check/apply: exit 0/0 for each patch in its table order.

## Rows 30–31: why the current pairings do not establish row recovery

The generator mutation returns absent only the first time `host-file-records.ts` searches each JSON-serialized identity. It records the identity in a module-level set, then delegates every later search to `options.findRow`. This is not removal of later row recovery. The same search serves both findRow and findRepeat, and Codex whereShown calls records.findRow too. A pre-exposure lookup can consume the omission before a recovery lookup matters.

More importantly, both selected schedules use `waitsForThePrompt` in frozen driver `host-records-codex-pod.ts:350–366`: interrupt a running turn, send card and person input, check that neither appears before the next prompt, then prompt and call shownOnce before replay. `shownOnce` at lines 72–85 waits for the relay to settle **and for the completion record** before replay; `bringAgain` at lines 121–135 then tests duplicates. These schedules do not leave a displayed row without a completion to recover. Current saved completions and repeated whereShown calls can mask the one-shot mutation.

Historical evidence agrees only for a different old topic schedule, not this candidate: `/legion/scratch/tmp/infra8612.qSP3vY/dueproofs.qNx4q0/runs/jobs/again-1/x/codex-topic-row-not-looked-for/codex/handled/topic-message/verdict.json` says `"verdict": "pass"`; its report identifies `dfa18e33f1b7de827d33dc404ba29692ebb396eb`. This is not a dec5ec71 result and is not used as one.

Correct property removal would make every relevant recovery search for the previously shown target return no row, including host-file findRow/findRepeat and Codex whereShown/person-row recovery, while still allowing fresh handoffs to finish. Unconditionally hiding rows from initial delivery instead makes runtime.row wait forever before completion, causing a setup timeout rather than proving crash recovery. A qualifying schedule must first leave the target row with no completion (for example an existing effect-before-record kill boundary). Per the parent’s direction, no alternate mutant or schedule was added: the parent will use its existing effect-before-record recovery control and report rows 30–31 as invalid.

## Source-only gaps / handoff

- Rows 1–29 still need actual packed-host rejection at this product and frozen driver. Patch applicability is not runtime reachability, compilation, or negative-control qualification.
- Rows 30–31 remain source-applicable only and are expressly excluded from the launch set. Their invalid original patch is retained for traceability, not certified.
- Parent owns final fixture static qualification and live runs. No checks are claimed running here.

