# Notice delivery model

This model states how one notice reaches someone.
The daemon's notice core decides the notice, and the outbox executor publishes each attempt to Envoy. Envoy's listener stores the publish for the holder's live session, or keeps it for the lane's next session. When a holder loses the role before its session reads a stored frame, Envoy copies that frame to the kept lane. Envoy sends the sender a receipt when a session takes a frame or a kept copy, and a dead letter when it drops a kept copy at the keep's end. The role's and the controller's holders come and go.

It states the notice core at `origin/infra-3570/notice-core` `5e58256c` (`Cores/Notice/Step.lean` and `State.lean`, and its executor in `internal/daemon/notice_core.go`), with the two rules changed that break the exactly-one pair there (see "Where the model differs from the core"). The core's own two rules are the planted fault `core-bound-from-sent`. The model started from the delivery part of the conflict-notice model of cybermonklabs/legion#9473.

Each model behavior chooses a publish protocol.

- A publish with `keep: false` asks Envoy to keep nothing. A role with no live holder answers 404, and the executor retries.
- A timed publish sends `keep_for`. Envoy answers 202 when it keeps the notice for the next holder.

## Files

| File | What it holds |
| --- | --- |
| `notice_delivery.qnt` | The model, with its environment budget as the constant `BUDGET`. |
| `notice_delivery_checks.qnt` | The instances the checks run: `notice_delivery_ci` and `notice_delivery_deep`. |
| `notice_delivery_replay.qnt` | The listener trace drivers. |
| `notice_delivery_daemon_replay.qnt` | The daemon trace drivers for the no-keep notice path. |
| `faults/` | The planted faults, each a patch of `notice_delivery.qnt` that breaks the one property the manifest names. |

## The bounds each depth checks

The model's environment is bounded by `BUDGET`, the constant each instance sets: how often the
role's session, startability or eligibility changes, how often the controller's session or its
project's pause changes, and how many answers, forwards and dead letters are lost.

| Depth | Bounds | What it takes |
| --- | --- | --- |
| `ci` | 2 changes of the role's holder, none of the controller's, 1 loss; the stream clock one unit ahead | 168 s wall on 4 CPUs (TLC over 1,313,986 states) |
| `deep` | 3 changes of the role's holder, 2 of the controller's, 2 losses; the stream clock ahead by 0 or 1 unit; simulation only, no exhaustive check | 200,000 samples of 80 steps |

The `ci` bounds hold each planted fault's counterexample. A controller that comes and goes, a
project pause, a second loss and a stream clock level with the listener's make the state space too
large for the five-minute `ci` limit on CI's 4-CPU runner, so `deep` checks them. Every time is counted from the
raise, which comes at time 0.

## What the model states

| Model action | What it states |
| --- | --- |
| `raise` | A producer raises the notice to a role (`Rules.apply`'s raise and `publish`, `Step.lean:94-96`, `:170-173`): the core publishes it when the role's holder takes it, and moves it on at once otherwise. The core is told each holder before the raise (NT-18). |
| `settle` | The core moves a waiting notice on (`settle` and `moveOn`, `Step.lean:83-90`, `:114-115`), from the role to the controller when the controller takes it, else into the outage item; from the controller into the outage item. |
| `carry` | The executor publishes under the outbox row's key, the same for every attempt and for both targets (`record.OutboxKey(row.ID)`: `notice_core.go:740` for an escalate, `Notice.Published` for a deliver, `outbox.go:2937`). Envoy answers a repeat of a key it stored or a session took with 200, forwarding it to no one (`beforeForward`'s repeat). Otherwise it stores a new frame on a live holder's agent subject (200 `holder`) or fails the forward (504). With no live holder it keeps the publish on the kept lane (202), answering a repeat of a key whose copy is inside its window with that copy; asked to keep nothing, it keeps nothing and answers 404. An answer that does not come is given to the core as `held` (`notify.ErrAnswerLost`, `Outcome.held`). |
| `answer` | The executor gives the core the result of the current attempt (`onResult`, `Step.lean:119-123`; `Rules.apply` takes only the current attempt's result). `stored` and `held` keep the notice with its receipt owed; `failed` publishes it again, or moves it on where it must move. No answer ends a notice. |
| `ack` | The holder's live session takes a frame stored on its agent subject, inside the frame's window, and Envoy sends the sender a receipt (#10420). |
| `takeover` | The holder lost the role before its session read a stored frame. The next claim's takeover pass copies the frame to the lane's kept lane under its key, keeping the frame's own window (`runTakeoverPass`, `keepTakenRoleFrame`, `role_takeover.go`), or does not copy a frame past its window. |
| `handOver` | Envoy hands a kept copy inside its window to the lane's live session (`drainKeptRole`, `role_keep.go`) and sends the sender a receipt. |
| `drop` | A walk drops a kept copy past its window (`bus.KeptCopyExpired`, `judgeKeptRoleCopy`) and sends the sender a dead letter, which can be lost. |
| `report` | A receipt or a dead letter reaches the daemon, on time or late. A receipt ends the notice whatever its target (`takeCopy`, `Step.lean:106`: the one rule that ends a notice). A dead letter for the notice's current target moves it on once its current publish is answered: from the role to the controller, and from the controller into the outage item (`expire`, `Step.lean:101-102`). A dead letter for a target it has left changes nothing. Both match the notice and the target, not the attempt. |
| `roleChanges`, `ctrlChanges`, `tellHolder` | The role's session starts or ends, Legion's ability to start one changes, its issue's eligibility changes; the controller starts or ends, or its project is paused. The core hears each as a holder event, mapped to its holder states (`Holder`, `State.lean:80-83`; NT-17: Envoy's live session is `running`, none is `startable` or `notStartable`), any time later. |
| `tick` | One time unit passes. |

### Where the model differs from the core

The model states the core at `5e58256c` in every rule but one, and that one breaks the exactly-one pair at the core.

The core has one bound per notice at each target: its first publish there plus the keep plus Envoy's lag (`mustMove` and `Limits.bound`, `Step.lean:110-111`, `State.lean:245`). The model keeps that bound. The difference is in what each publish asks Envoy to keep:

- **The core** asks Envoy for the full keep at every publish, and after a failed answer publishes again until the bound (`onResult .failed`, `Step.lean:123`).
- **The model** asks Envoy to keep each publish only for the time left to the first publish's keep end (keep = first publish + keep − now), and publishes nothing once no time is left. Every copy then ends by the first publish plus the keep (on the stream's clock), and the core's bound, the keep plus the lag, comes after Envoy dropped it.

Under the core's rule, a publish stored or kept late in its span outlives the bound. The core then sends the notice to the controller while a session of the role can still take the copy, with no at-once move. Here is a counterexample TLC finds at skew 0:

1. A live holder's forward fails on attempts 1 and 2.
2. The session ends, and attempt 3 is kept at t=2.
3. The next session takes the copy at t=3, with its receipt due at t=4.
4. The bound passes at t=4, and the controller takes the notice.

That is the planted fault `core-bound-from-sent`.

In every other rule the model is the core: a notice whose current publish has no answer stays put (`awaiting`); `stored` and `held` keep it with its receipt owed, and only a receipt ends it; a lost answer is `held` (which NT-14 rests on, below); a dead letter or a receipt matches the notice and the target, not the attempt; and every attempt goes under the row's key.

R14's at-once move stays as the spec states it: a notice whose holder no longer takes it goes to the controller at once, held copy or not.
So Envoy's copy of it can outlive the move, and the role's next holder inside that copy's window can take it after the controller did.
That pair is the named exception of `exactlyOnePair`, and `keptCopyAfterAtOnceMove` is its witness.
Envoy's listener has no route by which a sender withdraws a kept copy, so no rule of the core alone removes the exception; holding the notice until the dead letter would remove it, at the cost of delaying the controller by the keep and Envoy's lag, which R14 does not allow.

## Properties

| Property | Kind | Claim |
| --- | --- | --- |
| `reachesSomeone` | hold | G6: each notice reaches a session of its recipient, or the controller, or the outage item, within the bound: no notice waits at its recipient longer than `BOUND` after its raise, or at the controller longer than `BOUND` after it went there, with no session there having taken it. |
| `exactlyOnePair` | hold | No role session takes a copy of the notice after a controller session took one, and no controller session takes one after a role session took one, except after R14's at-once move from the role. |
| `reachedMeansTaken` | hold | NT-12: the core ends no notice as reached that no session took: a take receipt means delivered. |
| `exactlyOnePairByTlc` | hold (`ci` alone) | `exactlyOnePair` under another name, checked at `ci` alone: its fault, `lost-answer-as-failed`, is one simulation misses, so it needs the exhaustive search that only `ci` runs. |
| `keptCopyTaken` | witness (`ci` alone) | A session took a copy Envoy kept for it: the keep path is reachable. Its fault, `keep-false-publish`, is the one check that needs an exhaustive search to pass (no trace reaches it), so both run at `ci`, whose bounds TLC decides. |
| `receiptEndedIt` | witness | A receipt ended the notice, and the controller got no copy. |
| `storedFrameTakenOver` | witness | The holder lost the role before its session read the stored frame, and the next holder took the takeover's copy (#10420's path). |
| `shortKeepTaken` | witness | A session took a copy whose publish, a publish again after a failure, asked Envoy for only the time left to the first publish's keep end: the single bound's rule is exercised. |
| `keptCopyAfterAtOnceMove` | witness | The named exception: the core moved the notice on from the role at once, the controller took it, and the role's next holder then took Envoy's copy. |
| `outageOnControllerLetter` | witness | The dead letter of the controller's own kept copy wrote the notice into the outage item. |
| `fellBackWithoutLetter` | witness | With the report missing or late, the core moved a held notice on at its own point, and the controller took it. |
| `lateLetterIgnored` | witness | A report came after the core had moved the notice on, and changed nothing. |
| `deliveredOnRepublish` | witness | Under today's publish, a role session took a later attempt: delivery rests on a failed answer and a publish again. |

## Planted faults

| Fault | Ledger row | What it plants | Property it breaks |
| --- | --- | --- | --- |
| `keep-false-publish` | NT-10 | The executor sends keep false, as `Publish` does today. | `keptCopyTaken` becomes unreachable. |
| `core-bound-from-sent` | NT-16 | The core's own rules at `5e58256c`: every publish asks Envoy for the full keep, and a failed answer is published again until the bound. | `exactlyOnePair` |
| `keeps-on-two-clocks` | NT-16 | The core keeps the notice to its own first publish plus the keep on runner time, with no wait for its current answer or for Envoy's lag, while Envoy keeps its copy to its own window on the stream's clock. | `exactlyOnePair` |
| `no-receipt` | — | Envoy sends no receipt when a session takes a frame or a kept copy, as the listener did before cybermonklabs/legion#10420 (merged 2026-12-22) added the take receipt. The core waits out its point on a notice already taken and sends the controller a second copy. | `exactlyOnePair` |
| `reached-at-stored` | NT-12 | The core ends the notice at Envoy's 200, as the daemon at `53fce86d` read it (`noticeOutcome`), before the holder's session acknowledged the frame. | `reachedMeansTaken` |
| `lost-answer-as-failed` | NT-14 | A lost answer given to the core as failed rather than held. A dead letter of an earlier attempt's copy then moves the notice on after a session took a later attempt's frame. | `exactlyOnePairByTlc` |

Each `exactlyOnePair` counterexample is a move the core makes on a timer or a result of its own while Envoy's copy stands, never R14's at-once move: the named exception does not hide one.

NT-14 (dedupe by row, not by attempt) holds only because the executor reads a lost answer as `held`. The core publishes every attempt under the row's key, and a report matches the notice and the target, not the attempt. Read a lost answer as failed (`lost-answer-as-failed`), and TLC finds counterexamples like this one, found in 17 states with two lost answers (at `ci`, with one, it finds one of the same kind):

1. Attempt 1 is kept, and its answer is lost and given as failed.
2. The core publishes attempt 2 under the same key. The role is live now, and attempt 2 stores a frame; its answer is lost too and given as failed, so the notice waits for its bound.
3. The session takes the frame, and its receipt is on its way.
4. The walk drops attempt 1's kept copy. Its dead letter reaches the core first, names the notice and the role, and moves the notice to the controller. The receipt then arrives and is ignored.
5. The controller takes the notice, with no at-once move.

Simulation misses this trace at `ci` bounds, so TLC decides the fault.

## Assumptions

### Clock

- Every time of the protocol is a parameter, not a constant of the code. The deployed keep is one hour (`Limits.default`'s keep, `roleKeepWindow`), and so is Envoy's deployed lag (`Limits.default`'s lag, `State.lean:240`).
- One time unit stands for the longest of Envoy's sweep interval, a report's delivery and the stream clock's lead, and the keep is two units, so a publish again after a failure, paced to the next unit, still has time left to ask for: the model checks the order of events around the keep's end, not its length. Its bound is `KEEP + MAX_SKEW + SWEEP + LETTER` units after the first publish at the target: the deployed hour plus the deployed lag.
- The daemon's runner clock and the listener's clock are one clock in the model: a duration the core counts from an instant on its own clock, and Envoy's window counted from the stream's store time, differ by the stream clock's lead (`skew`, one of the instance's `SKEWS`: 1 unit at `ci`, 0 or 1 at `deep`) and by when the store happened, and both are stated.
- The executor carries a publish within one unit of its ready time, and Envoy's answers take no time. A publish again after a failed one waits for the next unit (the executor paces it, NT-15).
- A receipt or a dead letter can come late by any time, and a dead letter can be lost.

### Delivery

- A 504 stores no frame: a publish that stored its frame never answers 504. Envoy's take receipt (#10420) must guarantee it, and the model assumes it.
- A live session takes a frame stored on its agent subject inside the frame's window, or loses the role and the takeover copies it. A session that holds the role and reads a frame after its window is not checked.
- A takeover's copy keeps the frame's own window, the keep its publish asked for, from the frame's store time.
- A session that registers takes every kept copy inside its window that Envoy hands it; a handover may also never come.
- Envoy sends a receipt for every frame or kept copy a session takes, and a dead letter for every kept copy it drops (#10420).

### Recovery

- The core's state, the outbox rows and Envoy's copies survive a restart of either process; the model has no restart beyond the lost answers and lost reports it states.
- Holder events may lag the world by any time.

## What the model leaves out

One notice, one role and the controller; upgrade notices, the issue write and the alert (R42's exception), which the Lean core proves; refusals (403), which keep nothing; a project pause as one event (NT-19); the outage item's own write.

## Replay against the listener and daemon

Quint generates five timed-publish traces for the listener.
The replay drives the listener's publish and role-claim routes, reads the stored frame and its deadline from JetStream, and exercises delivery to the current or next holder.
When an HTTP reply is lost, retrying the same key leaves exactly one frame with the original event ID.
The replay checks that the listener stores one sender receipt for the event after the session answers `done` and before it acknowledges the JetStream message.
At expiry, the listener advances the kept-lane cursor and writes the sender a dead letter for the original notice.

The daemon replay starts an outbox notice in PostgreSQL and runs the current executor and HTTP publisher.
A test endpoint returns Envoy's publish responses for the role state in the trace or closes the connection without a response.
The replay reads the first publish from PostgreSQL when the HTTP request arrives, checks the pending row through retry backoff, and checks that HTTP 200 settles it.
The daemon sends `keep: false`. A definite refusal because no worker holds the role leaves the row pending and clears the saved send. The retry after the first refusal uses a new key ending in `:r1` and the current notice. If storage is uncertain or the reply is lost, the daemon keeps the row pending and retries with the original key and request bytes.
Quint models the historical daemon's timed retries, fallback to the controller on an expired copy, and receipt-driven completion.
Issue comments use a separate outbox handler.

## Run it

From the repository root, with the pinned tools on `PATH` (see [Tools](../README.md#tools)):

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run notice-delivery --depth ci --leg quint --enforce-limit
go -C tools run ./models/cmd/models run notice-delivery --depth deep
```

The full `ci` model leg checks the two faults that need exhaustive search.
The `deep` profile samples the wider bounds.
Affected CI runs typecheck, simulation and the four simulation faults through `//tests/models:formal_model_notice_delivery`.
The replay targets are `//packages/envoy/cmd/listener:notice_delivery_replay_test` and `//packages/daemon/internal/daemon:notice_delivery_replay_test`.
Changing either Go replay driver selects the model and both replay targets in affected CI.

## Results

`models run notice-delivery --depth ci --enforce-limit --jobs 4` with `MODELS_JAVA=1`, pinned to 4
CPUs (`taskset -c 0-3`, as CI's 4-vCPU runner has): 168.1 s of wall time against the five-minute
limit, all 24 checks passing. TLC decides the four holds over 1,313,986 states in 106.8 s;
simulation reaches each of the nine witnesses; TLC finds no trace reaching `keptCopyTaken` under
`keep-false-publish` (1,106,610 states) and catches `lost-answer-as-failed` (545,365 states,
23.5 s), which simulation misses; and simulation catches each of the other four faults within 1,293
samples.

`models run notice-delivery --depth deep` with `MODELS_JAVA=1`: all 16 checks pass in 413.4 s.
Simulation of 200,000 samples finds no violation of the three holds, reaches each of its eight
witnesses, and catches each of the four faults it checks. The `deep` depth runs no exhaustive
check: TLC over its bounds does not decide within a 30-minute bound, and a check that does not
finish proves nothing. The holds, `exactlyOnePairByTlc` and the two faults only an exhaustive
search decides (`keep-false-publish`, `lost-answer-as-failed`) are decided at `ci`.
