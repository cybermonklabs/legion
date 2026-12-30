# Two kills between Dispatch's refusal and the card of a late command

These files prepare two Pi schedules for INFRA-8612. They are source only.
No build, type check, test, host, Docker process, CI run, commit or push was run for them, so they have no result.
Main integrates them, qualifies the driver once and runs the real hosts on final C, whose commit is not named yet.

## What they must show

The architect's rule is in `dispatch://INFRA-8612/comment/2210f96f-e3f3-45c2-b19b-f1e616669419`:

- For an attempt that Dispatch never accepted, the host "asks to take it again, and Dispatch's answer decides".
- "Too old means the card; the command does not run."
- "One card and one completed record, also with a kill between Dispatch's answer and the saved line."

Between the answer and the card, the host saves a `hand-over` record. Each schedule covers one side of it:

| Schedule | The host is killed |
| --- | --- |
| `handled/late-command-killed-after-refusal` | after Dispatch's refusal, before the hand-over is saved |
| `handled/late-command-killed-after-handover` | after the hand-over is saved, before the card is |

`handled/late-while-dispatch-is-away` covers neither. It kills the host before an outage, and replays a command that is already settled.

## Files and selectors

- `host-records-pi-late-card-cut.ts`: `piLateCommandKilledAfterRefusal` and `piLateCommandKilledAfterHandOver`.
- `pi-late-card-cut-wire.py`: registers both schedules in the assembled driver. It changes only `host-records-pi-schedules.ts`.
- This document.

Both schedules use `--host pi --case handled` and the local placement, and need no `--base`.
Both need `HOST_RECORDS_PI_STORAGE=file` or `HOST_RECORDS_PI_STORAGE=sql`, and refuse any other value.

## Assembly

`integrate-fixtures.py` already copies the fixture, and `driver.sh` already calls the wire once, after the own-picture wire.
That one call now registers both schedules, so neither file needs a change.

The order matters. The schedules read `DispatchGate.acceptReads`, which the own-picture wire adds.
The wire refuses if that field, the fixture or an exact source anchor is missing, or if a schedule is already registered.
It changes nothing in the gate. `gate-observer-repair.md` describes the repair of that observer, which has another owner.

The product must be built with its own `scripts/e2e/controls/host-records/pi.patch`, as `c-products.sh <FINAL-C>` does.
The schedules use that patch's existing `before-hand` and `after-append` hooks, and need no new one.
On final C, `before-hand` must still stand between Dispatch's answer and the save of the `hand-over` record.

The matrix rows belong in the two held lists:

```text
late-card-cut|pi|||HOST_RECORDS_PI_STORAGE=file|handled/late-command-killed-after-refusal handled/late-command-killed-after-handover|
late-card-cut|pi|||HOST_RECORDS_PI_STORAGE=sql|handled/late-command-killed-after-refusal handled/late-command-killed-after-handover|
```

In `c-matrices.py` this is one changed entry of `held`:

```python
'late-card-cut': 'handled/late-command-killed-after-refusal handled/late-command-killed-after-handover',
```

The last field stays empty. `sched.sh` reads it as the commit to build the listener from.

## How Dispatch comes to refuse

An older time alone gives no refusal, and neither does a wait of 150 seconds with the mail held.
Dispatch accepts an attempt for one minute after it was created.
It also accepts an older one if the listener proves that the receiving process got the message for the first time within the last minute (`message_delivery.go`, `session_relay.go`).
The command would then run, which is correct.

That proof holds only for the process that was registered when the message was sent. The schedules therefore do this:

1. The first process confirms an ordinary message and runs one command within its minute.
   This shows that the shell counter, the route and the record of Dispatch's answers work.
2. The session's mail is held at the real JetStream consumer, and the person's command is sent through Dispatch.
3. The attempt's `created_at` is moved back by two minutes in the scratch Dispatch database, as `lateWhileDispatchIsAway` already does.
   No answer, transcript or completion is written.
4. An ordinary message is sent behind the command. The host is restarted while the mail is still held.
5. `before-hand` is set to hold for exactly this envelope, and the mail is let go.

The delivered frame must have the stored `event_id` and no `Envoy-First-Handling` header.
Real Dispatch must then answer the host's own request with HTTP 409, and with a body that has the code `ACCEPT_STALE` and an error text.
The request can be `POST …/accept` or `PUT …/state`. For a message, the second takes no other state than `accepted`.

## The cuts

At the stop on `before-hand`:

- the refusal is for this message and attempt 1, and its answer had ended before the stop;
- the stop has the same session, envelope, person's message and attempt.

The first schedule kills the host there.
The second changes the hold to `after-append` for the same envelope. This lets the session save the hand-over and stops it again.
The stop must name the id of a `hand-over` record of this attempt, and the store must hold that record.

At the cut, and again in the store after the kill:

- the hand-over is saved in the second schedule, and is not in the first;
- there is no row and no completion;
- Dispatch has one attempt, with `accepted_at` empty;
- the shell command has run 0 times, and the relay has no `done` or `nak`.

## What must come back

The host restarts without a hold. The message must settle, and then:

- the ordinary message behind the command shows once, so the relay and the session work;
- the command shows once, as a card;
- the attempt has one confirmed completion of kind `conversation`, which names that card's entry;
- the command has run 0 times, Dispatch does not say `ran`, and it never accepted the attempt;
- for `late-command-killed-after-refusal` (no saved hand-over), the restarted host has asked Dispatch again and got a new `ACCEPT_STALE` before it saved the completion;
- the card carries the R10 repeat warning (`saysItMayBeARepeat`) exactly when a hand-over was saved: `true` for `late-command-killed-after-handover`, `false` for `late-command-killed-after-refusal`, both after the return and after both replays. A saved hand-over needs no second take.

The retake check on `after-refusal` keeps out a build that forgets to re-ask when Dispatch never accepted the attempt and no hand-over was saved.
The R10 check keeps out a build that loses the repeat warning after a saved hand-over (`repeat-line-never.patch`) or adds it without one (`repeat-line-always.patch`).
Both checks run after the one-card assertion, so old C still ends with the red message. The new requests and `saysItMayBeARepeat` are recorded in the verdict in both cases.

Two more rounds each restart the host, send a copy from the same place in the stream and one from a new place.
Both copies must settle. The card and the completion must be the same ones, and the command must still not have run.

## Refused, failed and red

- **Refused:** the run did not reach the question. Examples are a missing hook, a hold of the mail that the restart ended, an attempt that Dispatch accepted, another answer than `ACCEPT_STALE`, or a stop at another place than the cut.
- **Failed:** the product did something wrong, but not this defect. Examples are a command that ran, a card without a new refusal, two cards, or an ordinary message that did not come.
- **Red:** the run passed the cut, and the command came back with no card. The message starts with the text of its schedule:
  - `A command that Dispatch never accepted must return as one card after a kill between Dispatch's refusal and its saved hand-over`
  - `A command that Dispatch never accepted must return as one card after a kill between its saved hand-over and its card`

## Negative control: UNREADY

No control run is asked for now. If one is needed, it is genuine `a284c746e1291d489bf8e5fdcd6be17253790366` with only its own proof patch.
`c-products.sh` has already made that commit: `79f4b32c611801805b4b56e441d1d2467eb83dd4`, also in `c-a284c746-held.commit`.

```sh
sched.sh late-card-cut-old 79f4b32c611801805b4b56e441d1d2467eb83dd4 <QUALIFIED-DRIVER> <matrix file with both rows>
```

It needs the driver that is qualified on final C, and the same one as in the positive runs.

By source, old C reaches both cuts and then loses the card.
On the restart it finds the saved attempt, no accepted turn and no queued command, and calls `refuseCommand(MOVED_COMMAND_REFUSAL)` (`envoy.ts:3792`).
The expected end of both schedules is their red message, with a completion of kind `refused` and `shown: false`. This is a prediction, not a result.

A red control counts for a schedule and a store only if all of these hold:

- the message is the red one of that schedule;
- `late-cut-verdict.json` has `refusal` with status 409 and `ACCEPT_STALE`, and the stop of that schedule's cut;
- `isAttemptSavedAtTheKill` is `true`. Old C goes wrong because of that saved attempt, so this is a premise of the control alone.
  A new build that saves the attempt later is not refused for it;
- the stages `held` and `killed` are followed by `returned`, which has no card and one `companions`;
- the same driver is green on final C.

## Evidence

Each run keeps these files in its own directory:

- `late-cut-verdict.json`: the ids, the process ids, the aged attempt, the consumers at the release, the frame, `stopBeforeTheHandOver`, `stopAfterTheHandOver` (second schedule), Dispatch's `refusal`, `isAttemptSavedAtTheKill`, `asksAfterTheKill`, each stage in short, and what ended the run early.
- `late-cut-<stage>.json` for `held`, `killed`, `returned`, `replayed-1` and `replayed-2`: rows, records, Dispatch's attempts and replies, its answers to the host, copies with their answers, and counts. `ended-before-the-cut` takes their place if the first stop was not reached.
- `late-cut-<stage>-journal.jsonl`: the journal, read from the selected store.
- `dispatch-gate.jsonl` and `actual-storage.jsonl`.

`saysItMayBeARepeat` is recorded and asserted for both cuts (R10, spec v44 line 208 / Verification v42 `c-repeat`).

## Untested

- Final C, its hooks, the repaired observer of the gate, the types, the bundle and the selection of the schedules.
- Both schedules in both stores, and the control.
- Whether the mail's hold survives the restart. By source, the server keeps the pause when a consumer is updated, and the listener keeps the consumer if no message is unanswered. If not, the run is refused before the mail is let go.

## Not driven

- A new request that Dispatch accepts. Dispatch only refuses here, so a build that asks and then ignores a yes is not found.
- A pod. The SQL row uses the real session database from a local Pi process, and does not replace a pod.
- `/compact`, and an ordinary late message at these cuts.
- The late command after a real outage of more than a minute. The parent's own fixture for that stays separate.
- Claude Code and Codex.
