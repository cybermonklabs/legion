# Stop during a person's own picture load

The Stop oracle is fixed before the interrupt is sent.
A message that the first process submitted to Pi must end as `stop-not-known` when its returned card waits for its own picture.
The same waiting card for a message that no process submitted must end as `withdrawn`.
The Stop's answer never chooses either expectation.

This implements the [architect's recorded R11 interpretation](dispatch://INFRA-8612/comment/309c06bc-284e-4991-9c03-2d6bc31439b8): "The expected result is `stop-not-known`, fixed in the test and not taken from the product's answer."
The decision says that the first process's typed submission may have run even when no conversation row was saved.
Only Pi's own confirmation that the original input did not run could permit `withdrawn` for that history.
Removing the returned card or finding no saved row is not such confirmation.
Where nobody handed the message over before, `withdrawn` remains correct.
The card must not show or return by itself after a restart, and a Retry follows R2.

No build, type check, test, host, Go process, Docker process, CI run, commit or push was run for this version.
The parent qualifies the driver and runs the real hosts.
Driver `9f21d044` qualified an earlier fixture whose gate observer was wrong; it is not a qualified driver for these rows.
The earlier repaired observer's scratch-HTTP smoke result is in `gate-smoke-result.json`; it did not start a host and does not qualify these histories.

## Files, selectors and environments

- `host-records-pi-own-picture-stop.ts`: `piOwnPictureStop` and its no-Stop companion, `piOwnPictureReturnedCard`.
- `pi-own-picture-stop-wire.py`: registers the two schedules, installs the existing gate observer, and prepares the genuine old-C control and its control metadata.
- This guide.

`driver.sh` copies the fixture through `integrate-fixtures.py` and registers it with:

```sh
python3 "$T/later/pi-own-picture-stop-wire.py" register "$X/$L"
```

Registration needs the existing `holds-pictures` gate state and refuses without it.
The selectors remain unchanged:

```ts
{ case: "stop", name: "own-picture-returned-card", placement: ["local"], run: piOwnPictureReturnedCard }
{ case: "stop", name: "own-picture-stop", placement: ["local"], run: piOwnPictureStop }
```

Select with `--host pi --case stop --schedule own-picture-returned-card` or `--host pi --case stop --schedule own-picture-stop`.
Neither selector needs `--base`, a proof patch or a product hook.
Both use real Dispatch, real NATS, the packed product plugin and the pinned Pi host.
Only model output is scripted.

| Variable | Values | Default |
| --- | --- | --- |
| `HOST_RECORDS_PI_STORAGE` | `file`, `sql` | None; missing or other values refuse before a host starts. |
| `HOST_RECORDS_PI_INPUT_MODE` | `steer`, `aside` | `steer`; an empty or other value refuses. |
| `HOST_RECORDS_PI_OWN_PICTURE_HISTORY` | `submitted`, `never-submitted` | `submitted`; an empty or other value refuses. |

The mode applies to the person's original message, counter message and Retry.
The session-message and issue-comment companions retain their own kinds.
The default history preserves the submitted-before-crash path; selecting the other history does not change that path's oracle.

| History | Original typed submissions at the picture cut, across all processes | Fixed Stop outcome | No-Stop card's repeat warning |
| --- | --- | --- | --- |
| `submitted` | Exactly 1; none added on resume. | `stop-not-known` | `true` |
| `never-submitted` | Exactly 0. | `withdrawn` | `false` |

Run the full matrix on final repaired C with one qualified driver:

```text
own-picture-companion-steer-file|pi|||HOST_RECORDS_PI_STORAGE=file HOST_RECORDS_PI_INPUT_MODE=steer HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/own-picture-returned-card|
own-picture-stop-steer-file|pi|||HOST_RECORDS_PI_STORAGE=file HOST_RECORDS_PI_INPUT_MODE=steer HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/own-picture-stop|
own-picture-companion-aside-file|pi|||HOST_RECORDS_PI_STORAGE=file HOST_RECORDS_PI_INPUT_MODE=aside HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/own-picture-returned-card|
own-picture-stop-aside-file|pi|||HOST_RECORDS_PI_STORAGE=file HOST_RECORDS_PI_INPUT_MODE=aside HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/own-picture-stop|
own-picture-companion-steer-sql|pi|||HOST_RECORDS_PI_STORAGE=sql HOST_RECORDS_PI_INPUT_MODE=steer HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/own-picture-returned-card|
own-picture-stop-steer-sql|pi|||HOST_RECORDS_PI_STORAGE=sql HOST_RECORDS_PI_INPUT_MODE=steer HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/own-picture-stop|
own-picture-companion-aside-sql|pi|||HOST_RECORDS_PI_STORAGE=sql HOST_RECORDS_PI_INPUT_MODE=aside HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/own-picture-returned-card|
own-picture-stop-aside-sql|pi|||HOST_RECORDS_PI_STORAGE=sql HOST_RECORDS_PI_INPUT_MODE=aside HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted|stop/own-picture-stop|
own-picture-never-companion-steer-file|pi|||HOST_RECORDS_PI_STORAGE=file HOST_RECORDS_PI_INPUT_MODE=steer HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted|stop/own-picture-returned-card|
own-picture-never-stop-steer-file|pi|||HOST_RECORDS_PI_STORAGE=file HOST_RECORDS_PI_INPUT_MODE=steer HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted|stop/own-picture-stop|
own-picture-never-companion-aside-file|pi|||HOST_RECORDS_PI_STORAGE=file HOST_RECORDS_PI_INPUT_MODE=aside HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted|stop/own-picture-returned-card|
own-picture-never-stop-aside-file|pi|||HOST_RECORDS_PI_STORAGE=file HOST_RECORDS_PI_INPUT_MODE=aside HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted|stop/own-picture-stop|
own-picture-never-companion-steer-sql|pi|||HOST_RECORDS_PI_STORAGE=sql HOST_RECORDS_PI_INPUT_MODE=steer HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted|stop/own-picture-returned-card|
own-picture-never-stop-steer-sql|pi|||HOST_RECORDS_PI_STORAGE=sql HOST_RECORDS_PI_INPUT_MODE=steer HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted|stop/own-picture-stop|
own-picture-never-companion-aside-sql|pi|||HOST_RECORDS_PI_STORAGE=sql HOST_RECORDS_PI_INPUT_MODE=aside HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted|stop/own-picture-returned-card|
own-picture-never-stop-aside-sql|pi|||HOST_RECORDS_PI_STORAGE=sql HOST_RECORDS_PI_INPUT_MODE=aside HOST_RECORDS_PI_OWN_PICTURE_HISTORY=never-submitted|stop/own-picture-stop|
```

`sched.sh` splits and exports the space-separated environment assignments.
The empty last field keeps each product paired with its own listener; it is not the driver's revision.
The driver is the third argument:

```sh
sched.sh <suffix> <product-40-hex> <qualified-driver-40-hex> <matrix-file>
```

`stop/behind-a-picture` is not a substitute: it holds another message's picture rather than this person's own waiting card.

## Unchanged gate observer

The wire's gate-producing code is unchanged by this oracle repair.
Its observer block, from `original = gate.read_text()` through `gate.write_text(changed)`, has SHA-256 `bf385b99b4cc1448e86e253acc57af79c0d0009615032a002cade63ff655eee1`.
Only old-control metadata changed in the wire.

- `pictureReads` records each request's `at`, `path`, `releasedAt` and `closedAt`; `holdsPicture` reports whether it is held.
- `acceptReads` records `at`, `message`, `attempt`, `path`, `method`, `status`, `answer` and `endedAt` for non-GET acceptance/state requests.

The observer buffers Dispatch's whole real response as it arrives.
It records status with the headers and records `answer` and `endedAt` once the body is complete, including while `answers-accepts-late` withholds it.
It forwards the same status, headers and buffered bytes to the host.
An interrupted response leaves `answer` and `endedAt` unset and records `own-picture-accept-failed`.
A non-JSON response is forwarded unchanged and recorded as `{ "unreadable": true }`.
Neither history fabricates an HTTP answer, journal entry, acceptance or timestamp.

## Submitted-before-crash history

1. A session message completes with `confirmation: "confirmed"` through `PiScenarios.committed`.
2. The fixture uploads a unique PNG through Dispatch's artifact API, follows its issue, and holds a real busy turn.
3. The person sends a direct message in the selected mode with that image and a counted effect.
   `renderInbound` must identify a real Dispatch envelope, user actor, message id, attempt 1 and selected mode.
4. Dispatch must independently store `accepted_at`, `accepted_as: "user_turn"`, this session id and the selected mode.
   The host's gate must buffer the complete genuine HTTP 200 acceptance with the same id, attempt, body, mode and session.
   The durable journal must contain an `acceptance-attempt`.
5. The plugin must log exactly one successful `envoy: typed input submitted` for this message and session while the busy turn still runs.
   Steer must grow Pi's typed queue.
   Aside must leave it unchanged: the pinned Pi's reported count omits its separate Aside queue.
6. The complete run-owned process tree is frozen with `SIGSTOP` and inspected before it is killed.
   Its Pi pid must run the actual packed product plugin, and its wrapper must be in the frozen tree.
   The frozen store and Dispatch must retain the same accepted attempt.
   There may be no row, completion, model request or counted effect.
7. Every process is killed before the restart; the stored journal is checked again.
   The gate holds pictures, a new process resumes the same session, and a second busy turn starts.
8. The unchanged original envelope must return, settle nothing and request exactly its own image.
   The resumed process must not ask to accept this attempt again, submit it again, grow the typed queue or show it.

Exactly one typed-submission log record is required before the kill, while frozen, after the kill, at the held picture and before Stop.
The fixture reads all process log files.
No record is a refusal; a second is a product failure.
The no-Stop companion must show one image card with the repeat warning and then prove that a new ordinary message runs once.
The absence of a row before the kill does not prove that the original input did not run.

## Never-submitted stale first-delivery history

This control uses the existing real-mail pause and process-restart route from `host-records-pi-late-card-cut.ts`, but waits for real time instead of changing `created_at`.
It needs no product proof hook.

1. After the same confirmed warm-up, image upload and first busy turn, pause the session's actual JetStream mailbox before publishing the person's direct message.
   Capture the paused consumer names and creation times.
2. Publish through real Dispatch in the selected mode and read the exact stored envelope from `ENVOY_NOTIFICATIONS`.
   Check its real Dispatch/user/message/attempt/mode identity.
   Dispatch must still report no `accepted_at` and the selected mode.
3. Read Dispatch's real attempt `created_at` and wait until its real age is at least 61 seconds.
   No timestamp, journal or Dispatch row is rewritten.
   During that interval no copy may reach the first process, no acceptance request or host record may exist, no typed input may be submitted, and no row, model request or effect may occur.
4. Freeze and kill the first process tree while the mailbox stays paused, checking the actual plugin pid, wrapper and durable state as above.
5. Resume the same session with `holds-pictures` already set, then hold the second busy turn.
   The same consumer names and creation times must still be paused.
   Refuse if any copy arrived before release; do not quietly replace a lost pause after delivery.
6. Release the mailbox and require the exact stored envelope's first delivery to the new process.
   It must have no `Envoy-First-Handling` header.
   This restart matters: Dispatch may accept even an old attempt if the listener proves recent first handling by the process registered when it was sent.
7. The host's real request must receive exactly one complete HTTP 409 `ACCEPT_STALE` with an error string before the same message's own image request starts.
   Dispatch must still have no `accepted_at` and must retain the selected mode.
   At that held image there must be zero typed submissions across both processes and no `hand-over`, completion, row, model request or effect.

The current process can save an `acceptance-attempt` before asking Dispatch; this is not an accepted or handed-over input.
The first process must have no such record because it never received the message.
The no-Stop companion must show one image card without the repeat warning and then prove the ordinary-message counter.
The Stop row fixes `withdrawn` independently of the answer.

The initially considered `answers-accepts-late` crash is not this control.
At `4c522497`, an open durable acceptance-attempt plus Dispatch's accepted state restores `earlier.attempts` and sets `mayBeRepeat`, even if the old input's submission log is absent.
That path is genuinely uncertain, not evidence for a false repeat flag or a `withdrawn` expectation.

## Stop, companions, restart and Retry

Before Stop, a session message and a person's issue comment must both be received but unsettled, with no row.
`before-stop.json` is written only after the exact-card checks and records their answers, the held picture, queue, submissions and turn id.
The interrupt goes through Dispatch's real interrupt API for the second busy turn.

For `submitted`, a name in `answer.withdrawn` is a fault:

```text
the Stop's withdrawn list falsely names the previously submitted message: expected stop-not-known, not withdrawn
```

For `never-submitted`, omission of the message from `answer.withdrawn` is a fault.
Either history faults if the answer is absent, its outcome is not `stopped`, or it withdraws other mail.
The fixed expected result already exists before the interrupt call and remains fixed even if the call fails.

The session may save and report the outcome after answering Stop.
The fixture waits up to 5 seconds within the picture's 16-second hold, reserving time for the snapshot.
A request closed by Stop counts as held; an already opened picture or the host's own 20-second image timeout does not.
Both witnesses must agree with the fixed expectation:

- The completion record has the expected `outcome.kind` and `confirmation: "confirmed"`.
- Dispatch has `withdrawn_at` for `withdrawn`, or `state: "failed"` with `accepted_at` for the submitted history's `stop-not-known`.

A durable wrong result has its own fault, separate from a missing outcome.
For example:

```text
while the picture is held: wrong durable Stop outcome: expected stop-not-known, the record and Dispatch say withdrawn
```

For a not-known outcome, Dispatch must not claim that the message ran, was refused, was not sent, was withdrawn or did not run.
No particular wording is required otherwise.

The same fixed outcome and zero row/model/effect assertions apply while the image is held, after it opens, and after another kill/restart followed by a direct copy and replay at a new stream sequence.
Both companions must show and settle exactly once, including after replay.
A new direct message in the selected mode must show once and leave one counted effect; `counter-proof.json` records this.
The repeat-card model alone cannot validate the effect counter, because it deliberately does not execute an effect from a card that warns of a possible repeat.

If the stopped message has no row or model request, send a real Retry in the selected mode.
It must show once with its complete counted line and reach the model, so the Stop ended the attempt rather than the message.
In `never-submitted`, no attempt was taken: the Retry must be the person's own turn and leave one effect.
In `submitted`, attempt 1 was taken: the Retry must be a card and leave at most one effect.
The scripted agent skips its counted tool call on a card with the repeat line; R2 fixes neither that line nor the counted tool effect on this Retry.
If the card escaped, omit Retry because the agent already has the words and R2's same-mode repeat would prove nothing.
A fault already found stays in the final verdict if a later read, replay, Retry or cleanup fails; the later error is added rather than replacing it.

## Controls and exact expectations

### Genuine `a284c746` suppress-own-card control

`a284c746e1291d489bf8e5fdcd6be17253790366` remains the original defect control for the submitted history.
By source, its `heldInputs.delete(claim)` precedes the wait in `cardPictures`, so Stop finds no waiting card to withdraw.
The source prediction, not a runtime result, is both:

```text
while the picture is held: no durable Stop outcome
after the picture loads: the returned card escaped
```

Run the eight submitted-history rows on this product with the identical qualified driver.
A Stop red counts only with both faults, a green same-product/store/mode submitted no-Stop companion, every required stage and verdict, and a counter with one row and one effect.
Its escaped card means no Retry is required.
A refusal, pre-cut failure, companion-only failure, counter failure or store/network/host error without both faults does not count.

`old-control` still composes only this genuine a284 product, without product mutation:

```sh
python3 /legion/scratch/tmp/tester/later/pi-own-picture-stop-wire.py old-control \
  --repo /legion/workspaces/cybermonklabs/legion/infra-8612 \
  --positive-product <FINAL-REPAIRED-C-40-HEX> \
  --driver <QUALIFIED-DRIVER-40-HEX> \
  --out <NEW-SCRATCH-CONTROL-DIRECTORY>
```

It uses read-only Git commands, refuses abbreviated revisions and product-changing drivers, and writes:

- `own-picture-driver-on-a284c746.patch`: the driver's host-records files fitted to genuine old C.
- `pi-a284c746-product-proof.patch`: old C's own proof patch, not needed by these schedules.
- `manifest.json`: source and fixture hashes, matrix, required evidence, fixed outcomes, original defect faults, and additional wrong-outcome-control metadata.

### Additional `4c522497` wrong-outcome control

`4c52249713cc42f7b4675ac6a397fbeb20d3c684` is not repaired C for this oracle.
The architect requires it to fail the submitted Stop row because it reports `withdrawn` for the possible repeat.
Run its submitted Stop and matching no-Stop rows in both stores and modes with the same fixed fixture before the final C positive runs.
Run its never-submitted rows as the distinct withdrawn/no-repeat control too.
The metadata does not mutate the product or pretend that `old-control` assembled a 4c52 overlay.

A qualifying submitted red requires the valid submitted-before-kill and held-own-picture cut, the exact withdrawn-list fault above, and the exact durable `expected stop-not-known ... say withdrawn` fault while the picture remains held.
A card-escape red, a missing outcome, a refused cut or a store/network/host error alone is not the wrong-outcome control.
It must also retain zero rows, model requests and effects through all three stages, both companions once, a successful counter and a Retry with one card row and at most one effect.
The submitted no-Stop companion must be green with repeat warning `true`; the never-submitted no-Stop companion must be green with warning `false`, and its Stop must end `withdrawn`.
These are source predictions and required future observations, not run results.

## Evidence

Every store, mode, history and product keeps its own directory.
`history` and `mode` identify the cut and verdict; no evidence directory may combine histories.

- `accepted-before-kill.json` for `submitted`: confirmed warm-up, real original identity, stored acceptance, complete HTTP 200 answer, durable attempt, queue/submission witness, frozen tree and frozen stored state.
- `never-submitted-real-age.json`: real `created_at`, observed age, stored envelope identity and paused consumers.
- `never-submitted-before-kill.json`: confirmed warm-up, no accepted state, no first-process record/delivery/submission, actual plugin/wrapper pids and frozen store.
- `never-submitted-before-mail-release.json`: the unchanged stored envelope, both process ids, same still-paused consumer identities, zero submissions and pre-release Dispatch state.
- `first-process-kill.jsonl`: frozen and killed-process identities.
  `accepted-before-kill.json` or `never-submitted-before-kill.json` carries the frozen journal assertions.
  SQL runs additionally save `first-before-kill-sql-rows.json`, `first-frozen-sql-rows.json` and `first-killed-sql-rows.json`; file runs read those journals in place and do not save separate copies.
  `before-restart-journal.jsonl` retains the later stopped journal.
- `exact-card-path.json`: original/stored and delivered identities, process ids, acceptance or real stale refusal, held picture, unchanged envelope, restored records, queue and all submission logs.
  Its existence alone is not proof: later exact-path assertions must also pass.
- `before-stop.json`: exact-card cut plus both received, unsettled companions.
- `stop.jsonl`: fixed expectation, history, mode, interrupt times and answer, then held-picture outcome and accumulated faults.
- `stop-answered-while-picture-held.json`, `after-image-open.json`, `after-restart-and-replay.json`: outcomes from both witnesses, records, rows, model requests, effects, frames/answers and companions, with adjacent journal and program-log files.
- `counter-proof.json`: one new direct message, row and counted effect.
- `retry-after-replay.json`: real Retry state; omitted only when the card escaped.
- `own-picture-stop-verdict.json`: fixed outcome, history, mode, answer, process ids, stages, counter, Retry, every fault and any later error.
- `companion-held.json` and `companion-returned-card.json`: no-Stop image-card and repeat-warning evidence.
- `*-sql-rows.json`: original SQL journal pieces checked for contiguous offsets.
- `dispatch-gate.jsonl`: actual HTTP acceptance/refusal and picture-request observations.

## Pending real-host premises

- Final driver bundle, selection, type and format qualification.
- Actual plugin/wrapper identity checks and whole-tree freeze/kill on packed file and SQL hosts.
- Successful typed-submission log capture and exactly one submitted-history record across restarts.
- Aside's queue count and own-picture card behavior on the pinned Pi host.
- Real mailbox pause persistence, real 61-second age, absence of first-handling proof and genuine `ACCEPT_STALE` in the never-submitted path.
- No repeat warning on that stale first-delivery card, and a repeat warning on the submitted-before-crash card.
- Fixed `stop-not-known` on final C for `submitted`, fixed `withdrawn` for `never-submitted`, and the exact 4c52 wrong-outcome red.
- The accepted attempt's Dispatch `failed` state for `stop-not-known`, all companion and replay counts, counter and Retry effects, and the 16-second held-picture timing in both stores and modes.
- Genuine a284 control faults and the generated `old-control` overlay.

No runtime qualification, passing check or red control is claimed.
