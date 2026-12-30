# Real Oh My Pi proofs for task children's mail

These are source-only fixture changes.
No generator, patch application, bundle, parse, type check, lint, formatter or host run was performed for this repair.
Main owns the integrated qualification and the remote real-host runs.
This guide records no observed green or red for these sources.

## Selectors and storage

| Selector | Placement and store | Required behavior |
| --- | --- | --- |
| `--host pi --placement local --case lost-record --schedule pi-child-save` | Explicit file or exclusive SQL | No done for a message or its new copy before the target child's save is confirmed; parent and sibling mail continue; a child whose store gives no answer for a minute is told once, without a turn, and no other conversation is told |
| `--host pi --placement local --case lost-record --schedule pi-child-repeat` | Explicit file or exclusive SQL | A second copy of a saved line without an answer reaches the child once, with the line that it may be a repeat |
| `--host pi --placement local --case lost-record --schedule pi-ended-child` | Explicit file or exclusive SQL | A saved parent notice for A does not repeat after a kill; B gets one notice; both get one confirmed completion |

No selector needs `--base`.
Each requires exactly `HOST_RECORDS_PI_STORAGE=file` or `HOST_RECORDS_PI_STORAGE=sql`; a missing or different value refuses.
All three pass the chosen storage into `PiHost` and set `OMP_SESSION_EXCLUSIVE=1` for the real program.
A pod selection is refused.
The local SQL run exercises the real exclusive session database, not a replacement-pod schedule.
Verification42's definition of “on each host” requires both stores.

Matrix rows to compose, without changing a matrix in this repair:

```text
child-saves-file|pi|||HOST_RECORDS_PI_STORAGE=file|lost-record/pi-child-save lost-record/pi-ended-child|
child-saves-sql|pi|||HOST_RECORDS_PI_STORAGE=sql|lost-record/pi-child-save lost-record/pi-ended-child|
child-repeat-file|pi|||HOST_RECORDS_PI_STORAGE=file|lost-record/pi-child-repeat|
child-repeat-sql|pi|||HOST_RECORDS_PI_STORAGE=sql|lost-record/pi-child-repeat|
```

Each `child-saves` row must use the separately observed product described below because it includes `pi-ended-child`.
The `child-repeat` rows need no observer: the unchanged candidate product is enough.
The existing `c-sql-child-save.txt` has only the SQL row and is not file-storage coverage.
Positive and negative products must each run the matching selector with each explicit store.
A SQL green or red earns nothing for file storage, and a missed file cut earns neither a pass nor a behavior red.

The original authorities are [the child-save decision](dispatch://INFRA-8612/comment/1307f119-5eaf-44a9-93e2-900f98ce5f8e) and [decision 2 on saved notice identities](dispatch://INFRA-8612/comment/af5dd489-f8b3-45e8-93af-58396536ebb8).
[The subagent repeat decision](dispatch://INFRA-8612/comment/f9c2517e-3e45-4f64-835b-7f7155657cad) requires a completed model answer after the child's line before that line can justify a no-repeat expectation.
[The spec47 scope decision](dispatch://INFRA-8612/comment/de23f007-1d33-4bd3-bd48-94dc2b6213c4), relayed by Main for this repair, puts handled-after-output, `close()`, at-most-two copies, the added parent notice and worker-five-second changes after C.
It leaves Verification42 unchanged and adds no tester row or host run.
These schedules retain the completed-answer premise without judging those later behaviors.
C still requires identity-based deduplication, R10's line on the second copy and the hold while a store does not answer.
`pi-child-repeat` claims the R10 line for a copy that comes back in the same program, which is behavior of C.
It claims nothing about a child of a program that stopped, which belongs to the later change.

## Owned files and frozen bytes

Only these existing scratch files are owned by this repair:

- `host-records-pi-child-save.ts`: the three schedules and their assertions.
- `host-records-pi-child-save-hold.ts`: the existing extension that observes real managers and faults only a selected child's confirmation.
- `pi-child-save-wire.py`: registration of the first two schedules, observer generation and source-guarded negative controls.
- `pi-child-current-proof-wire.py`: registration of `pi-child-repeat`.
- `pi-child-save.md`: this guide.

The repaired source SHA-256 values, computed without executing the fixtures, are:

| File | SHA-256 |
| --- | --- |
| `host-records-pi-child-save.ts` | `96de15b04d8804ec043ec56399935fc47fb8488ab36134c1d56efc6ce18b15fa` |
| `host-records-pi-child-save-hold.ts` | `a440b4aef07c7f6495615b28f1b24b87c3051d1b48aae1cb194895d5a248cefc` |
| `pi-child-save-wire.py` | `58e0c31777d5e589772ff70d3eb7230c8f87c285c062e5264ecccdef08a462b9` |
| `pi-child-current-proof-wire.py` | `c4b0931a095c981c53f61391ffe3559313765f2a88e4c670be892f7a6751bf76` |

The guide's own hash belongs in the final handoff rather than inside the guide.
No matrix, driver, integration file, shared helper or product source was edited.

The reused cut helpers were read from the retained `compose-c-fixed.7_mfuivt/scripts/e2e/lib` and the assigned scratch helpers:

| Helper | SHA-256 |
| --- | --- |
| `host-records-pi-sql-row-watch.ts` | `deffd5b4125fca2aaafa27eba6ade3ab4f41d5359d64cb489c291e41ceeed788` |
| `host-records-pi-sql-row-freeze.ts` | `de239ea1b5049326057d05df1d400951deb2e44ce8fc401a9ce9c18cf255f2ce` |
| `host-records-kill-at-the-row.ts` | `f88d5a625f60760311587d0d5c15453b0fa54f9a12e090c46a018aa660c8b59b` |
| `host-records-row-freeze.ts` | `02c222d17b0d28ec2240155012add09feea601db3b92ea718bd8dc948c8a05c7` |

The prior reader report is `agent://ReadChildSaveFrozen`.
The child-save control and the observations about the product below are bound to `b40986ef56c578e16e561fb891a7f379b04260d6`, read from Git.
The exact final C commit is still required.
If that product moves the end of `SubagentInbox.#savePending` or another guarded boundary, the generator must refuse and be refitted from source; no guessed mutation is permitted.

## Driver registration and real journals

After copying the two TypeScript files into the composed driver's library, Main registers the schedules once, in this order:

```bash
python3 "$T/later/pi-child-save-wire.py" register "$X/scripts/e2e/lib"
python3 "$T/later/pi-child-current-proof-wire.py" register "$X/scripts/e2e/lib"
```

The first registration refuses a library that already imports the fixture, so it cannot run second.
The second one adds `piChildRepeat` to that import and `pi-child-repeat` to the table, and refuses copies of the two TypeScript files that lack this change.
Both check the existing import and table anchors and refuse a duplicate registration.
They start nothing.
The standalone extension is loaded through `extensionsBefore`, not imported by the schedule, so Main's single integrated qualification must include it.
The composed driver must retain `PiHost.extensionsBefore`, `tools`, `holdSave`, file journals, SQL journal access and the existing row watcher.

One real `task` call creates exactly two children, `SaveChild` and `OtherSaveChild`.
Their model doors script `envoy_whoami` and a subscription to separate topics; parent requests and every later child request pass through unchanged.
`task.agentIdleTtlMs: 0` keeps the idle children live for the save-fault stages; `pi-child-repeat` sets 10 seconds instead, so that its idle child parks.
Exactly two children use the pinned host's non-worker path; this fixture does not create nine children to manufacture worker coverage.
The pinned Oh My Pi source previously read was `v18.18.6-sami.20261226-233647`.
Its unchanged manager exposes `getSessionId`, `getSessionFile`, `getBranch` and `flushSyncThenConfirm`, and extensions run for task children.
Qualification must confirm those interfaces on the final pinned executable.

The child's Envoy address and session id come from that child's real `envoy_whoami` answer.
The two child session ids must differ from each other and the parent.
For SQL, the fixture finds the journal below the parent transcript's child stem and verifies its real session header.
For file storage, the extension records `getSessionFile()` with its current-pid `installed` event; the fixture reads that file and verifies the same header.
It never constructs or edits a child journal.
The current process must report installation for parent and both children, with no `no-function`, before the fault stages.
Each child first saves direct and topic mail without a fault.
Their behavior assertions sit outside the narrow child-start setup catch.

### When a child is ready

The pinned Oh My Pi gives these children no `yield` tool.
Its setting `task.structured` is `false` by default, and says that a task subagent then returns its final message as plain text.
So the fixture asks for no `yield` and does not change that setting.
A child is ready when the program itself has saved both of these:

- the parent's journal has an `async-result` entry whose `details.jobs` names this child's task with `status: "completed"`;
- the child's own journal has a completed text answer after its `envoy_subscribe` result.

The driver writes neither of them.
A task that ended with another status refuses at once, and one that does not end within 120 seconds refuses too.
The `task-finished` row of `child-save.jsonl` records the job and the answer.

## `pi-child-save`

Each stage runs once for direct mail and once for the target child's topic.
Every route has distinct words, an actual envelope, exposure evidence, a fault, a new copy during the fault, and recovery.
Only one target message is faulted at a time.

| Stage | SQL fault | File fault | Minimum interval |
| --- | --- | --- | --- |
| `refused` | A trigger rejects the exact child's writes containing these words in either real journal table | The extension rejects only that child's matching confirmation call; its ordinary line is already written | 15 seconds |
| `unanswered` | The extension delays the matching real confirmation call | The same extension delay | 5 seconds |
| `unanswered-for-long` | The same extension delay | The same extension delay | Until the child's notice, and 25 seconds more |

The file `refused` stage is a **confirmation refusal**, not a failed file write or an absent line.
It claims no refusal of the filesystem write.
SQL requires zero stored rows while its rejecting trigger is active; file refusal and all unanswered stages require one stored row.
The extension writes no journal entry and changes no other session's confirmation.
An atomic control-file rename selects `{session, words, mode}`.
It records actual intercepted calls, including an injected `refused` event for the file refusal.
After release it calls the real confirmation method and records `answered` or `confirmed` only after that method resolves.
The schedule requires this recovery evidence before scoring the released message as settled.
The SQL trigger's sequence counts attempts even when their transactions roll back.
No SQL table lock is used, since the child's fault must not block the parent's lease renewal.

Before a premature-done assertion, the fixture requires the exact child's real `message_end` exposure, at least one fault hit and the store-specific row count.
No exposure after send is a product failure.
An exposed message that never reaches the installed fault, or a missing installation, is a setup refusal.
An unanswered or file-refused confirmation that is bypassed entirely refuses rather than qualifying the control by an unobserved fault.
The hold passes a confirmation that is asked for before the line is listed, and the plugin asks again after 250 ms.
So a done without an intercepted confirmation refuses only after five seconds.
Only the SQL `refused` stage faults a write.
In every other stage PostgreSQL or the file takes the line, and only the program's confirmation of that save is refused or goes unanswered.
Once a fault is proved, an early done is a product failure.

While it holds, the parent must save and complete its own mail and make a real model request containing it.
The sibling must independently save, complete and read direct and topic mail once.
Those events are recorded before release.
The fixture then publishes the target's envelope once more, so Envoy stores the copy at a new place in its stream and delivers it itself.
It requires an answer of any kind from the running host for that copy, then observes five more seconds.
It requires no done for the message, no done for the copy, no second child exposure and no second model exposure while the fault remains.
Deliveries are told apart by their place in the stream, so a done for the copy never counts as one for the message.

The done of the copy is R2: "A copy of a message that the host is still handling waits for that handling."
A host may refuse the copy so that Envoy sends it again, or keep it waiting; both are allowed.
Its verdict comes after the last stage, beside any other failure, so one run can show both.
After the fault ends, the copy must be answered done and the child's journal must still hold one line.

After all faults recover, **before any fresh-copy no-repeat check**, each target message must have a later stored assistant entry in the child's own real journal.
That entry must be a nonempty text answer with `stopReason: "stop"`.
A model request counted by `heard()` is not an answer, and an errored, aborted or tool-only assistant entry cannot satisfy this premise.
The fixture records the actual answer in `child-save.jsonl`.
If this premise is missing, it refuses without a repeat verdict; it does not add or judge the later handled-after-output behavior.
Then fresh copies and one new direct message must leave every target's line and maximum model-input count at one, with no target mail in the parent's conversation.

### The notice after a minute

A notice is a line of the plugin's own (`details.localNotice`), of the kind `Envoy inbound unavailable` or `Envoy inbound restored`.
Each conversation's own real journal gives its stored line, and that line's `timestamp` is the time at which the plugin sent it.
The hold's `message-end` rows show a notice too, but not every delivery makes one.
In the pinned Oh My Pi, a message sent to an idle child with `deliverAs: "nextTurn"` and no turn is stored at once with no `message_end`.
One sent while the child is busy is stored only when a later prompt takes it.
So during the fault and after it the fixture judges only what it sees, and it requires the notices themselves after the child's next real turn.

These checks hold in every stage:

- no `unavailable` notice is sent 60 seconds or less after the child got the message;
- at most one is sent;
- neither kind stands in the parent's or the other child's journal, during the fault, after it and after the next turn.

Each route of each stage ends with one new direct message, which is the child's next real turn.
After its answer, one request of the child's model must hold each notice in the child's journal once.
So every route starts with all earlier notices read.

`unanswered-for-long` runs once for direct mail and once for the topic, on the store that the run names.
It does this in order:

1. The parent and the other child save and read their own mail.
2. The driver waits at most 120 seconds to see the child's notice, as a `message-end` row or as a stored line.
   Seeing none is no verdict yet.
3. The parent and the other child save and read new mail again, so the notice stopped nobody.
4. The confirmation stays unanswered for 25 seconds after the notice, or after that wait.
   The plugin gives up one confirmation after 10 seconds and asks again, so a product that tells of each failed one sends a second notice here.
5. A new copy comes, as in the other stages.
6. Still during the fault, no request of the child's model holds a notice of this route.
   The child's own turn had ended within a minute of its message, so such a request is a turn that the notice started.
   No `Envoy inbound restored` may have been seen or stored yet.
7. After the release, the message and its copy are settled with one line.
   Five seconds later, and before any new mail for the child, still no request of its model holds either notice of this route.
   Both notices may be waiting at this point.
8. The new direct message starts the child's next real turn.
   Now the child's journal must hold exactly one new `Envoy inbound unavailable` and one new `Envoy inbound restored`, and one request of its model must hold both.
   The first must have been sent more than 60 seconds after the child got the message, and before the second round of the others' mail.
   The second must have been sent no earlier than `endedAt`, which the driver takes just before it ends the fault.
   The first gives a reason, names no message, and stands after the message's line.
   The reason's words are recorded and not judged.

After the last stage, the fresh copies and the last new message must add no notice, and one request of the child's model must still hold every notice once.

Setup refusals: the store answered, refused or confirmed while the driver held it, or the message's own turn had not ended within a minute.
With the confirmation held and no notice in the journal after the next real turn, the verdict is a product failure.
The long stage adds more than a minute for each route to the time of this schedule.

A new copy that is answered done too early, and a notice that starts a turn, are noted and do not end the run.
So one run also shows whether the mail of the later stages comes once.
The row still fails at its end: a verdict that starts with "The mail came once, but:" says that nothing else was wrong.
A later failure is reported behind the noted ones, after " && ".

### No-save-wait control

```bash
python3 "$T/later/pi-child-save-wire.py" control \
  --case pi-child-save --repo "$W" --product "$PRODUCT" --driver "$DRIVER" --out "$NO_WAIT_DIR"
```

`PRODUCT` and `DRIVER` must be full immutable commits; only `scripts/e2e/` may differ between them.
The automatic mutation changes the end of `SubagentInbox.#savePending` in `packages/pi-envoy/src/subagent-inbox.ts`, whose text must occur once:

```diff
     void pending.saving.catch((error: unknown) => {
       if (!pending.ended.signal.aborted) pending.written.reject(error);
     });
+    pending.written.resolve();
```

It keeps the real save and its retries, and settles the message without waiting for the confirmation.
Keeping the save call is necessary to reach the actual file confirmation fault, so the control cannot earn its red merely by bypassing the observation seam.
The inbox's callers, its `close` and the parent's completion write stay unchanged.
An unknown source refuses.
Use paired exact `--rule` and `--without`, and `--source` if needed, only after independently reading and narrowly refitting the final product source.

Required red:

```text
Envoy was answered done for a task subagent's mail before the subagent's own save was confirmed (refused)
```

Its `child-save.jsonl` cause row must name `stage.name: "refused"`, route `direct`, `tries >= 1`, one exact child exposure, a parent completion and `modelRequests >= 1`, both sibling successes and a nonempty `early`.
SQL additionally requires `fault: "sql-write-refusal"` and `childRows: 0`.
File additionally requires `fault: "confirmation-refusal"`, `childRows: 1` and `faultEvents` containing the injected refusal for these exact words.
A setup refusal or another earlier failure does not qualify this cause.
Each store needs a green companion on the unchanged candidate.
Historical `a284c746e1291d489bf8e5fdcd6be17253790366` calls `written()` immediately; its source is recorded as history, never copied into the candidate.

### No-notice control

On the exact candidate, change only this text in `packages/pi-envoy/src/subagent-inbox.ts`, which occurs once at `b40986ef56c578e16e561fb891a7f379b04260d6` (file SHA-256 `3538ae59af1765a7191fd6d00163f99ec92da2a92fc465ad50815fc4da0b5f14`):

```diff
-    this.#outage = recordsOutage({ show: host.notice, stopping: () => !host.open() });
+    this.#outage = recordsOutage({ show: () => undefined, stopping: () => !host.open() });
```

Required red:

```text
The task child was not told exactly once that its own store had given no answer for a minute
```

Its cause row in `child-save.jsonl` must have `stage.name: "unanswered-for-long"`, route `direct`, only `asked` rows in `faultEvents`, over more than 60 seconds, an empty `notices` and an empty `newNotices.child`, an empty `early`, and the parent's and the other child's successes.
The verdict comes after the next real turn, whose `notices-at-the-next-turn` row must have an empty `told.child` and an empty `seen`.
The `refused` and `unanswered` stages before it must have passed, with `copy.isDoneEarly: false` in each of their rows.
A verdict that also names an early done of a copy has another cause in it and does not qualify this control.

To see the early check fail, change `const TOLD_AFTER_MS = 60_000;` in `packages/envoy-client/src/host/records-outage.ts` (file SHA-256 `31618e95c68a82ea070890f6294ba57224dd3f5227cd557f70a4af660b8bc399`) to `const TOLD_AFTER_MS = 6_000;` instead.
The first `refused` stage must then fail with `The task child was told of its store before that store had given no answer for a minute`.
Its evidence must show a notice that was really sent early, by one of these below 60,000 ms:

- `notices[].afterExposureMs` in the stage's row;
- the `timestamp` of a line in that row's `newNotices.child`, less `exposures[0].at`;
- `sentAfterExposureMs` in the `notices-at-the-next-turn` row.

A child that is still busy after 6 seconds can have the notice queued out of sight, and then this control may not go red.
A run with none of these three does not qualify it.

## `pi-child-repeat`

This schedule shows R10's line on the second copy of a message that the child saved and did not answer.
It uses only behavior of C: the child parks and wakes again in one program.
No program stops or starts, no journal line is written or removed by the driver, and the driver sends no second copy itself: the second copy is Envoy's own, at the same place in the stream.

1. Two real task children start with `task.agentIdleTtlMs: 10000`.
   One direct message without a fault is saved and answered.
2. The driver refuses only the confirmation of the next message's save, on both stores.
   The SQL trigger is not used here, since it would leave no line.
3. The child's model refuses each request that holds one copy of this message, with HTTP 400.
   Oh My Pi does not try that request again, and stores a failed turn (`stopReason: "error"`) after the line.
4. The idle child parks.
   The plugin's last try to save is not confirmed either, so the message stays unsettled and Envoy sends it again.
5. The second copy wakes the child.
   A request with two copies goes on to the usual model, which answers.
   The driver ends the refusal as soon as the second copy is in the conversation, so that the child does not park unsaved again.

Before any verdict on the second copy, the run must have shown all of these, or it refuses:

- at least one injected refusal for these exact words;
- the hold's `closed` row for this child after the message, in the same process;
- one stored line whose `details.subagentIdentity.eventId` is the event id that was sent;
- after that line and before any next copy, one or more stored model turns, each of them failed.

With that shown, each of these is a product failure:

- a done before the second copy;
- no second copy within 60 seconds of that premise;
- a second copy in the conversation before the hold's `closed` row;
- stored lines that do not say `[no repeat, may be a repeat]` in this order, read with the existing `saysItMayBeARepeat`;
- a second line that names another message;
- no done after the store answers again;
- the message in the parent's or the other child's conversation;
- no request of the child's model that holds the copy with the repeat line.

The hold must also have an `installed` row for this child between that `closed` row and the second copy.
Without it the run refuses, since it did not observe that the child had started again.
The order is that of the rows in the hold's own log, and `course` and `reopened` in the cause row record it.

After the second line has a completed answer, a fresh copy of the same envelope must add no third line and no third model copy.
A missing answer there refuses.

### What it does not separate

The parent and the child can each cause the line: the parent remembers that this message's save was not confirmed, and the child finds the message's line in its own journal.
In this schedule both are true, so it does not show which one caused the line.
The package test `saved child mail is compared by identity and an unanswered copy has R10` covers the child's own lookup alone.
A topic copy is not covered either: a child that parks stops following its topics, and following again needs a tool call, which counts as an answer.

### Controls

Each control changes one text of `packages/pi-envoy/src/subagent-inbox.ts` on the exact candidate.
Each text occurs once at `b409`.

Without the repeat line:

```diff
-        const words = repeat ? withRepeatNote(content) : content;
+        const words = content;
```

Required red: `The second copy of a line without an answer did not come once with the line that it may be a repeat`.
The cause row has `stage: "repeat-of-a-line-without-an-answer"`, `saysItMayBeARepeat: [false, false]`, two `exposures`, `tries >= 1`, `closed`, and only failed turns in `premise.answers`.
Removing only the child's lookup (`matchingLine(entries, identity) !== -1`) stays green here, for the reason above, and is no control for this schedule.

A saved line counts as handled:

```diff
-      if (answered(entries, identity)) this.#savePending(pending);
+      if (matchingLine(entries, identity) !== -1) this.#savePending(pending);
```

Required red: `The task child did not get a second copy of the message whose line it had saved and not answered`.
The cause row has one entry in `exposures`, `tries >= 1`, `closed`, only failed turns in `premise.answers`, and in `copies` a later delivery to the same program.

For each control and each store, the unchanged candidate must be green with the same driver.
A refusal or another failure does not qualify a control.

## `pi-ended-child`

### Required observational product recipe

Generate the observer against the **exact final product commit**, separately from the driver overlay:

```bash
python3 "$T/later/pi-child-save-wire.py" proof \
  --repo "$W" --product "$PRODUCT" --out "$OBSERVER_DIR"
```

It reads `PRODUCT:packages/pi-envoy/src/ended-subagent-mail.ts` from Git and requires exactly one unchanged production anchor:

```typescript
      stands = await this.#host.tell(notice, messages);
```

It emits `pi-child-save-group-observer.patch` and `proof-manifest.json` with the full product commit, source and patch SHA-256 values, schema and composition prerequisites.
There is no generated patch hash for this repair because the generator was not executed.
The historical `a284` ended-mail source hash `673bddae7f1eb6cb121f4509c7fbe574c858f793c01b05c960d138ccd8112405` does not bind a future candidate.

The required green product is the exact candidate with its `pi.patch`, then this separately hash-bound observer patch, on a dedicated recorded product tree, packed through the released plugin route.
The observer stays outside `driver-overlay.patch`.
Its only effect is a synchronous append, guarded by `LEGION_HOST_RECORDS_PROOF_DIR`, immediately before the unchanged real tell call.
It changes no group membership, identity, ordering, timer, branch, wait, relay answer or return value.
Observer-write errors are caught so production tell still runs; missing evidence refuses the fixture.
The proof directory must already exist and be writable.
Main must source-read and qualify the generated observer and record its final patch and product hashes.

A `child-save-groups.jsonl` row records host `Date.now()`, actual pid, `step: "tell-group"`, exact child topic and the exact `{key, identity}` set passed to production tell.
The raw event id is `identity.eventId`; `key` is the serialized identity-name list, not an event id.
A correct candidate may filter saved A before this call, so green requires the new process's group containing B and only records whether A is present.

### Course and cut qualification

1. Start real children and complete their initial no-fault mail, then kill the whole program and record both real child journals.
   Restart without a task call.
   Require a current-pid parent observer installation and no installation for either old child.
2. **SQL:** hold the insert carrying A's exact event id and `"kind":"completion"` in the real session store.
   Require one saved parent notice and no done, then kill while the completion insert is held.
   `whileHeld` releases the hold and drops its trigger before restart.
3. **File:** arm the existing `watchForPiRow` before sending A.
   It delegates to the real file watcher, which stops the actual pid when a complete saved line contains A's unique words.
   No fake file, journal rewrite or product append hold is used; an append hold could catch the earlier hand-over instead of the notice.
   Kill the stopped process and read its real durable journal.
   A qualifying cut has exactly one A parent-notice row, no A completion and no done.
   If the watcher stopped too late or before that notice, restart and finish that attempt, require its one notice and confirmed completion, then retry with fresh words.
   There are at most 12 attempts, following the existing killed-at-the-row retry pattern.
   A watcher failure or exhaustion without the required interval is a `Refusal`, never a pass or a behavior red.
   A duplicate notice or an observed done without a saved completion remains a product failure.
4. Preserve the qualifying `parent-journal-at-the-kill.jsonl` with one A notice, no A completion and no done.
   File attempts also retain `parent-journal-at-file-cut-N.jsonl`, row-watch evidence and `qualified` in `child-save.jsonl`.
5. Restart again, require a different actual pid and the same no-child-installation premise, then set the replay floor.
   Inject A's real original stream frame and require its reply subject's host `received` answer.
   Publish B to the same restored child address and require B's host receipt.
6. Require both messages to finish.
   B must have exactly one parent notice; A's total count must remain one; B's notice must not contain A.
   Each must have exactly one completion with `confirmation: "confirmed"`, outcome `kind: "passed-over"` and `shown: false`.
   Each notice must contain its message words and `mail that a subagent did not take`.
7. Require the restarted pid's real B group before B's host `message_end` notice, both receipts before the notice and B's receipt no later than the group.
   Missing B and repeated A are product failures checked before a group-ordering refusal.
   Fresh stream copies must still leave one parent notice and one confirmed passed-over completion each.
   Neither old child may report an installation, and both child journals must remain byte-identical to the post-kill snapshots.

The no-installation and unchanged-journal checks are limited liveness observations, not an inventory of every task manager or worker.
This schedule creates no worker child and does not directly query the task registry.
It asserts a consumer-visible notice label and message content, but not exact notice formatting or the completion's reason string.
It does not claim that a child ends while the parent keeps running.

### Saved-notice grouping control

```bash
python3 "$T/later/pi-child-save-wire.py" control \
  --case pi-ended-child --repo "$W" --product "$PRODUCT" --driver "$DRIVER" --out "$GROUP_CONTROL_DIR"
```

The automatic mutation removes only the pinned pre-group `records.shown(identity)` block in `deliverToSubagent` and the pinned `if (repeated.length > 0) messages = repeated;` partition in `EndedSubagentMail.#tell`.
It requires the candidate's existing SHA-256 whole-group identity and records both source hashes and mutations.
It preserves the actual callback, hand-over saves, notice confirmation, completion loop and timers.
The second removal permits a real A+B group instead of isolating the previously handed-over A.
The first permits saved A to be shown again; the fixture does not claim that identity alone performs sendCard deduplication.
The group id differs between `{A}` and `{A,B}`, so it cannot replace the per-message saved-notice lookup.
Unknown source boundaries refuse.

This control does not fit `b40986ef56c578e16e561fb891a7f379b04260d6`, and the generator refuses it there.
Its anchor expects the group id over `namesOf(identity).map(({ text }) => text)`, where that commit has `identities.map(subagentMailKey).sort()`.

The wrong product is the **same observed green product**, plus this exact candidate-bound mutation.
The observer and mutation touch `ended-subagent-mail.ts`; their composition must be independently qualified rather than assumed from two generated patches.
Both green and control require the same observer, storage selection and qualifying cut.

Required red:

```text
The parent was told again of a message whose notice was already saved
```

The cause row must have `qualified: true`, the new pid's B group, `groupContainsFirst: true`, `jointNotice: true`, at least two A rows, both receipts before B's notice, B's receipt before the group and the group before B's notice.
The kill journal must hold one A notice without A's completion.
File also needs its `qualified: true` row-watch cut; SQL needs its held completion insert.
A+B membership is required only to qualify this negative control, not the candidate green.
No real A+B group means the cause was not reached; it does not excuse a missing B or repeated A.

## Evidence and remaining prerequisites

Evidence files include `actual-storage.jsonl`, `subagent.json`, `child-save.jsonl`, `child-save-hold.jsonl`, `child-save-groups.jsonl`, child model-input logs and real journals, `ended-subagent.json`, the cut journals, row-watch evidence and `program.log`.
In `child-save.jsonl`, a stage's row has `original` and `copy`, each with its place in the stream and each delivery's answers; `copy.isDoneEarly`; `noticesBefore` and `noticesHeard`; and `newNotices`.
The row after the fault has the copy's answers and the same notice counts again.
The `notices-at-the-next-turn` row has the notices that the route added (`told`), the first one's `sentAfterExposureMs`, the `message-end` rows seen (`seen`, `seenRestored`) and the counts that the child's model had read.
The manifests bind candidate source, driver fixture, hold extension and generated patch hashes; they do not establish an observed run.

Still required before any runtime claim:

- The exact final C commit, a source read of its changed guarded boundaries and freshly generated observer and controls.
- The copied, registered driver and Main's one integrated qualification, including the standalone extension and final observer/control composition.
- The real pinned Oh My Pi executable and native dependencies on the remote host.
- Isolated PostgreSQL with both journal tables and trigger/sequence privileges for SQL, and writable real local journals for file storage.
- The listener, real NATS, Dispatch proof service and scripted model route.
- Positive companions and cause-qualified control reds on **both** explicit stores, with hashes, receipts, journals and outcome evidence retained.
- A successfully observed file cut in the required interval; the race is unresolved until an actual host supplies that evidence.

No listed prerequisite is claimed present merely because the source fixture supports it.
These schedules do not cover a program stopping during an unanswered live-child save, a child that ends for good while its parent keeps running, the child's own lookup as the only cause of R10's line, a repeated topic copy, worker behavior or the spec47 post-C additions.
Those package-test and later-change obligations gain no credit from this repair.
