# Pi command deadline at the first unanswered save

Prepared sources only. No build, type check, test, host, Docker command, remote run, commit, or push was performed for this addition. The parent must independently reread the composed driver, qualify it, and run the schedules and controls. `handled/command-delay-store` remains unchanged.

## Required behavior and schedules

The selectors use the existing local real-Pi harness:

- `--host pi --case handled --schedule command-deadline-hung`
- `--host pi --case handled --schedule command-deadline-slow-refusal`

Run each with `HOST_RECORDS_PI_STORAGE=file`, then `HOST_RECORDS_PI_STORAGE=sql`. An unset or misspelt value is a refusal. Each host receives the selected storage explicitly. The fixture checks both `host.storage` and the single constructor record in `actual-storage.jsonl`. `PiHost.journal()` reads the selected backend: the session file for file mode, or the single session transcript and its parts from PostgreSQL for SQL mode.

`PiScenarios.pi()` launches the `.omp-pin` executable and packed plugin against real NATS, relay, listener and Dispatch fixtures. The scripted model provides ordinary model responses only. The command launches a real child process that invokes the counted `/shell/<uuid>` endpoint. `PiModelDoor.ran()` reads that effect count.

Before its long case, each selector runs companions, each in a fresh session, whose store answers in time. A companion must launch the shell exactly once, return its actual `HOST-RECORDS-SHELL-RAN <uuid>` output to Dispatch with `command_outcome=ran`, and show no outage warning. The two-second companion proves that the command can run. The 57-second companion, on hung alone, also proves that the deadline is not much shorter than 60 seconds. No companion exercises a refusal by the store.

| Selector | Case (evidence directory) | First refusal | Proof control cleared, after proof entry into the first queued save | Shell count |
| --- | --- | --- | --- | --- |
| `command-deadline-hung` | `within-minute` | None | 2.0–2.5 seconds | 1 |
| `command-deadline-hung` | `near-under-minute` | None | 57.0–57.5 seconds | 1 |
| `command-deadline-hung` | `hung` | None | 61.25–61.75 seconds | 0 |
| `command-deadline-slow-refusal` | `within-minute` | None | 2.0–2.5 seconds | 1 |
| `command-deadline-slow-refusal` | `slow-refusal` | 4.0–4.5 seconds after entry, before the first five-second silence check; later retries return unavailable too | 62.25–62.75 seconds after the first call, not after the refusal | 0 |

In every case the first unanswered save is the accepted command's actual `command-state` / `queued` append.

Clearing the control alone does not satisfy the schedule. An `after-append` event must show that the real store finished saving the same `recordIds`, with the same event id and session binding. It must occur after control clearing and before:

- Hung: `openedAt + 65_000`, where `openedAt` is recorded immediately before the held Dispatch acceptance answer is released. This is no later than 65 seconds after the first queued-save entry.
- Slow refusal: both `openedAt + 64_000` and `firstRefusal.at + 60_000`.
- Every companion: `storedAt + 59_500`, which is `LIMIT_MS - RELEASE_DRIFT_MS` after Envoy stored the command. `storedAt` is the `Envoy-Stored-At` header of the command's relay frame, or the driver's receipt of that frame if that is earlier.

The controller must also observe that event before the same bound. The product cannot ask for the queued save before `openedAt`, so the two long bounds also cover the time from the product's question to the proof entry `first.at`, which must be under two seconds.

### Why a companion counts from `storedAt`

A companion may fail a product for `not_sent` only where a correct product cannot have counted 60 seconds of silence. The candidate counts silence from `input.silentSince`, which it sets just before its `acceptance-attempt` save, so a slow or refusing store there counts too, before `openedAt`. The product handles the command only after its relay frame arrives, and the frame arrives only after Envoy stored the command. `silentMs` counts no time before `silentSince`, and it joins silences that overlap, so its sum is never more than the time since `storedAt`.

Two checks use this:

- The queued save must finish before `storedAt + 59_500`, or the run is refused. In the 57-second companion, 2.0–2.5 seconds remain for all other steps together: the relay, the `acceptance-attempt` save, Dispatch's acceptance, the opening of the gate, the entry delay and the real save.
- The store can also be silent after that save, before the command starts. So if the shell did not run, no card showed, Dispatch has `not_sent` and the first deadline reply left Pi at `storedAt + 60_000` or later, the run is refused. The same reply before that moment is a wrong refusal and fails.

### What both long cases require

Both long cases require shell count `0`, Dispatch `command_outcome=not_sent`, exactly one reply with the deadline explanation below, no running or successful-shell reply, no command card, and exactly one actual queued record for that Dispatch attempt. The actual reply POST must carry this body, `command_outcome: "not_sent"`, the session actor and attempt `1`:

```text
The command was not run: this session could not start it within 60 seconds. Send it as a new message to run it.
```

An arbitrary “not run” reason cannot pass. The fixture restarts Pi and replays the captured real relay envelope. Shell count, card absence, and exact Dispatch reply ids and bodies must remain unchanged.

## Refused and failed runs

The driver records `refused` for a `Refusal` and `fail` for every other error. Neither is a pass, and neither a refusal nor an unrelated failure is a qualifying negative control.

**Refused:** the run did not reach or keep its boundary, so it says nothing about the product.

- The storage selection, the Dispatch gate, the start of Pi, sending the command, or its acceptance by Dispatch failed or came too late.
- A proof read or a proof control failed, up to and including the clearing of the control.
- The observation patch is absent, no queued save was held in time, or the hold took a save of another kind or state.
- The proof refused the save in a hung case. Only the harness can do that.
- The hold, the first refusal, the release or the answered save fell outside its time.
- In a companion, the deadline reply left Pi 60 seconds or more after Envoy stored the command, with no shell run and no card.

**Failed:** the product broke a requirement.

- The shell ran while the acceptance reply or the queued save was held, a card showed, or the relay settled.
- The held save carried another command text, message, attempt, person target or session.
- After the release, the product did not ask the store again (slow refusal), or the held save did not go on (hung), within 30 seconds.
- After that, the same `recordIds` did not finish their real append within 30 seconds.
- A shell count, outcome, reply, record, replay or warning assertion did not hold.

The two waits after the release use plain `until`, so a product that never retries or never saves fails. A companion that neither runs its command nor answers it also fails, in the wait for its relay settlement. Only once the save has finished do the time bounds decide whether the run still counts: a save that finished too late is refused. A proof read that fails after the release also counts as a failure, because the control endpoint ends when Pi ends. The first wait also accepts the finished save itself, since a retry can enter just before the control is cleared and read it just after.

The shell-count assertion runs before reply, record and warning assertions, so a control that launches the shell fails on the required behavior.

## Warning cause is a separate finding

Spec47 line 106 says the host tells its agent once a message has waited **more than** 60 seconds while the store does not answer. It does not require a warning exactly at the 60-second tick.

Warning assertions run after the shell outcome and use the `Pi warning cause:` prefix. Their evidence is recorded under `warning-cause`; a failure there is not a command-deadline failure. The fixture checks the notice's journal timestamp against the observed relay arrival of the actual command, requires no early warning and at most one warning, then requires the actual conversation to retain that number of warnings and recovery notices after restart/replay and a real prompt.

For a hung question, the five-second checks can put the first eligible warning at 65 seconds when the 60-second check evaluates `<= 60_000`. Recovery here precedes 65 seconds. This schedule therefore permits zero or one warning and does not claim to discriminate the hung warning's origin.

The slow-refusal schedule retries about every 250 ms. It requires one warning both timestamped and observed by 62 seconds from the first unanswered save. This distinguishes the first question from the first refusal at 4.0–4.5 seconds. A product that repairs only the command clock can record shell count `0` and still fail this warning check. The 62-second bound is this schedule's discrimination guard, not a replacement for the approved “more than 60 seconds” rule. Real notice-writing cadence and timing tolerance still need qualification.

The fixture reads shown Pi notice rows and held replay-notice entries. Where the same notice was held before it was shown, it keeps the earlier journal timestamp. A final pre-outcome journal read includes notices written near recovery. Notice count is checked again in the actual conversation so repeated warning rows cannot disappear through the observation map.

## Actual boundary and identity

`openDispatchGate()` exposes `answers-accepts-late`: it forwards the real acceptance to Dispatch and holds only its answer back from Pi. The fixture observes `accepted_at` in `Relay.messageThread()`, requires one attempt and shell count zero, then arms `PiHost.control("append", "hold", eventId)` before opening the gate. It manufactures no Dispatch record, transcript, delivery id or command result.

Pi's `acceptForHandoff()` then calls:

```ts
owner.records.save("command-state", { identity, command: turn.body, state: "queued" })
```

The proof wrapper is inside the promise passed to the product's `createStoreHold()`. Holding it leaves that actual product question unanswered; it does not pause the driver or advance a fake clock. The fixture requires `entered` and `held` events for the same batch. It checks the relay event, Dispatch message, attempt, source, person resource/target/mode, session binding, record ids, record kind, queued state and command text. It rejects an acceptance-to-entry delay of two seconds and an entry-to-hold delay over 100 ms.

While the question waits, every captured relay copy since the command's delivery floor must remain held. The fixture checks them again immediately before recovery. No command card or shell effect may appear then.

The hung schedule leaves that promise unanswered until release. The slow-refusal schedule changes only the existing proof action from `hold` to `unavailable` at four seconds. The actual queued-save promise returns the existing `ProofUnavailable` result, and the ordinary product retry policy handles every later refusal. The fixture requires a later retry but does not squeeze its roughly 250 ms pause into the control-clearing drift allowance. The bounded real `after-append` event remains the discriminator.

On release the original store saves its actual queued record. The final journal check requires exactly one queued record for the message and attempt, the exact command, record id, session and journal, and the identity fields emitted by `provenIdentity()`: `sessionId`, `source`, `eventId`, `sourceEventId`, `dedupeKey`, and `person.{resource,id,target,mode,attempt}`. Other fields retained in the full journal identity do not cause a false mismatch.

## Append-lane limits

The assigned proof patch serializes **entry into append** through `appending`. A held entry blocks every later append until refusal or release. Once entry returns, the actual append confirmation is awaited outside that lane and can run concurrently. The observation supplement adds no second queue, but the held lane still serializes later save entry throughout the hung hold. This run cannot establish that other saves remain unaffected or that one answering save does not wrongly reset another unanswered question's clock. Reads are not held.

The silence is injected above storage. The real Pi save implementation has a ten-second save limit, so a 61-second unanswered append exists only at this permitted proof boundary. File and SQL runs prove real commit, journal reading and replay on each backend; they do not prove 61 seconds of silence inside that backend.

## Driver registration

After composing the candidate's own driver with the tester overlay:

```sh
T=/legion/scratch/tmp/tester
cp "$T/later/host-records-pi-deadline-edge.ts" "$QUALIFIED_TREE/scripts/e2e/lib/"
python3 "$T/later/pi-deadline-edge-wire.py" register "$QUALIFIED_TREE/scripts/e2e/lib"
```

Registration checks exact import/table anchors, the accepted-before-save gate and its `triesOf(message: string)` API, explicit storage selection, `actual-storage.jsonl`, the Pi proof-control interface, the frame headers that `Relay` keeps, and `premise`, `asSetup` and `reached` in `host-records-codex-code-mode.ts` before editing the schedule table. The fixture imports those three helpers. Neither the candidate commit nor a284 has that file, so every composed driver, the a284 one included, must bring it. It refuses a second registration. Do not overwrite repository-driver repairs with older frozen files. Include these three sources in the parent's immutable scratch artifact.

The parent adds both selectors to its single serialized bounded bundle/type/matrix qualification. This worker ran none of those checks and did not execute the wire.

## Candidate and authentic faulty-origin control

For the repaired candidate, compose and record a full immutable product-matched driver SHA, then prepare patches in a new directory:

```sh
python3 "$T/later/pi-deadline-edge-wire.py" prepare \
  --mode candidate \
  --repo /legion/workspaces/cybermonklabs/legion/infra-8612 \
  --product "$FINAL_C_SHA" --driver "$QUALIFIED_DRIVER_SHA" \
  --out "$NEW_DEADLINE_CANDIDATE_DIR"
```

The default proof input remains `scripts/e2e/controls/host-records/pi.patch` at the candidate product, not a scratch driver patch. Candidate mode requires SHA-256 `8db75c8ce2f0306e610fcc9f973a622b9437f0366068ca367afdef7cff13d00d`, Git blob `6e6d5955cfb81f76a7819090dc89082564fd2f8d`. Candidate `4c52249713cc42f7b4675ac6a397fbeb20d3c684` has committed exactly those bytes, so it needs no `--proof`. A different hash refuses preparation and needs another independent refit; `--proof` does not waive the hash check.

Generation reads Git objects and writes patch files plus `manifest.json`, without editing the checkout. Product and driver must differ only under `scripts/e2e`. Exact queued-save, runtime append, deadline-reply and proof-helper anchors must match. So must the sources that the companions' bound rests on: where the product starts its count (`silentSince` and `silentMs` on the candidate, `silentAtTake` on a284), and where the listener writes `Envoy-Stored-At`. Drift is a refusal requiring independent refitting.

The candidate deadline binding is `checkCommandTime` in `packages/pi-envoy/extensions/envoy.ts`, lines 2598–2602 of commit `4c52249713cc42f7b4675ac6a397fbeb20d3c684`. The candidate requires exactly one whole `checkCommandTime` function with this condition:

```ts
if (owner.records.silentMs(input.silentSince) + input.silentBefore >= COMMAND_START_LIMIT_MS)
```

The a284 control instead requires the old `owner.records.silentMs() - input.silentAtTake` condition in that same function. Neither mode falls back to the other expression. The generated manifest records the matched expression and condition, occurrence counts, extension SHA-256, proof source, expected and actual proof SHA-256, and proof Git blob. This records an immutable source match, not a runtime clock observation.

Apply `pi-product-proof.patch`, then `pi-deadline-proof-observation.patch`. The supplement changes only `packages/pi-envoy/src/host-records-proof.ts`. It emits `recordKinds`, `commandStates`, `commands` and the `entered` / `held` / `refused` / `released` phases at the actual proof branches. It retains `after-append` after real store completion. Small evidence writes occur in that boundary; no product clock, warning policy or acceptance logic is replaced.

The **origin control** is the authentic faulty product `a284c746e1291d489bf8e5fdcd6be17253790366`, not a deadline-limit mutation. Compose an a284 product-matched driver containing the **identical fixture bytes**, then prepare it with:

```sh
python3 "$T/later/pi-deadline-edge-wire.py" prepare \
  --mode faulty-origin \
  --repo /legion/workspaces/cybermonklabs/legion/infra-8612 \
  --product a284c746e1291d489bf8e5fdcd6be17253790366 \
  --driver "$A284_DRIVER_SHA" --positive-driver "$QUALIFIED_DRIVER_SHA" \
  --proof /legion/scratch/tmp/tester/later/compose-driver.y5p2csr3/scripts/e2e/controls/host-records/pi.patch \
  --out "$NEW_DEADLINE_ORIGIN_CONTROL_DIR"
```

This mode permits only a284, checks its first-refusal runtime origin, five-second silence check and separate warning origin, and requires proof SHA-256 `88be0d234cf07f42a5855b5a2ce3a21764c531921ac21ba5dab02e9f32bde0d9`, Git blob `d5233478459d1ce5ac877d52979d130cbf168999`. The explicit control path above was hashed during this source refit. The files at `/legion/scratch/tmp/tester/later/merged-driver.f6hwlp6j/scripts/e2e/controls/host-records/pi.patch` and `/legion/scratch/tmp/infra8612.qSP3vY/dueproofs.qNx4q0/driver-patches/pi.patch` also had those bytes at that read, but these are mutable paths. Do not assume the shared DueProofs path still contains the control patch: its contents can change when the repaired driver is assembled. The hash check must pass. Candidate repair 3's `8db75c8c…` patch does not fit this a284 control and is refused.

The proof committed in a284 has SHA-256 `ff79f48612807aa176edc6d8faaa63560c76bc3e24337070c319aab4b931fd1f` and the older serializing-confirmation queue; it is not accepted here. The mode compares the two immutable fixture blobs and records their hash. It emits proof and observation patches, with **no product mutation**.

For each selector and each store, a qualifying origin control has every companion green (two and 57 seconds on hung, two seconds on slow refusal), reaches the held identity and bounded real save in its long case, then fails:

```text
Pi deadline edge: an accepted command whose store question exceeded one minute must have shell count 0
```

Its recorded `behavior` row must show shell count `1` and the actual shell-output reply. A refusal, timeout, warning-only failure, unrelated red, no verdict or missed timing guard does not qualify. The candidate must pass on the paired selector/store using the same fixture bytes. Hung and slow-refusal controls count separately, as do file and SQL.

By its source, a284 starts its clock at the first refusal, which for a hung save is the five-second silence check. It therefore counts about 52–54.5 seconds plus the save in the 57-second companion and must run that command. In the long cases it counts under 60 seconds and wrongly runs the command after more than 61 seconds of silence. The companion bound holds for a284 too, since it counts only silence after the start of its own `acceptance-attempt` save. The two checks from `storedAt` apply to companions only, so they cannot refuse the long case in which a284 must fail. Silence in the `acceptance-attempt` save of a long case could add enough to a284's count that it does not run the command. That control run then does not fail as required, so it does not qualify.

## Counter-only mutation

Candidate mode also emits `pi-deadline-disabled.patch`, which replaces only:

```ts
if (owner.records.silentMs(input.silentSince) + input.silentBefore >= COMMAND_START_LIMIT_MS)
```

with only the right-hand limit changed:

```ts
if (owner.records.silentMs(input.silentSince) + input.silentBefore >= Number.POSITIVE_INFINITY)
```

Apply it after the two proof patches. The whole function and the exact condition must each occur once in the immutable candidate source. The mutation changes no part of the new elapsed-time expression and leaves the genuine a284 origin control separate. It tests shell-counter sensitivity to that enforcement condition, **not** the deadline's origin: a two-minute schedule would also go red. If the repaired product changes this exact function, preparation refuses until the parent independently refits it. A second enforcement point could leave this control green and must be checked in the repaired source.

## Remaining qualification and source limits

The prepared files have not established strict types, bundle output, patch application, real four-second refusal timing, notice cadence, file/SQL jitter, clean restart/replay or control sensitivity. The wire does not check that generated patches apply. The parent must check the candidate proof order, the a284 proof order and any counter-only order against their exact products before running hosts.

The repaired source also needs independent review for two cases outside this schedule: a healthy answer must clear that question's clock, and an answer to one question must not clear another still-unanswered question. This source refit makes no claim that those cases work. The separate warning origin also needs review. The hung schedule does not discriminate that warning origin; the slow-refusal warning assertion does.

The release guards reject over 500 ms of drift rather than allowing a later hold to hide the four- or five-second origin defect. A real wall wait beyond one minute is intrinsic to this proof; a shorter run cannot establish it without replacing the clock or host behavior. The 57-second companion adds about one more minute to each hung run.

Four limits of the verdicts remain:

- The 57-second companion leaves 2.0–2.5 seconds for every other step since `storedAt`. A slow machine or store therefore gets `refused` rather than a verdict. The real time of those steps has not been measured, on file or on SQL.
- A Pi that ends during the hold takes the control endpoint with it. The run then stops at its next proof read or control, at the latest the clearing of the control, and records `refused`. The `launch-*` evidence shows the exit.
- A product that never saves the accepted command as queued is refused, not failed, unless its shell ran first.
- A journal read that fails during the hold still records `fail`.
