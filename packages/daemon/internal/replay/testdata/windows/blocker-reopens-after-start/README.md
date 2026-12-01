# The window `blocker-reopens-after-start`

A recorded window of project ACME, written by hand by the conventions of `../README.md`: six hours, from 2001-03-05T09:00Z to 15:00Z, an admission cap of 1, two issues, recorded under the rule `main`.
It holds one fact: a link wait that a blocker's reopen begins after its waiting issue started ends at its recorded offset from that reopen (spec R1 and R2: an event enters at its offset from the start it depends on).
A person links ACME-1 to ACME-2 at 09:40, while ACME-2 is `done`, so no wait begins then.
A person reopens ACME-2 at 11:00, which begins ACME-1's wait, and closes it again at 12:00, an hour into the wait.
`expect.json` holds the scorecard of a replay under `main` on the main branch, worked by hand below.
Nothing in the window is drawn (no experiment, no conflict recorded, no unstarted issue of Legion's), so every seed gives it.

## The issues

| issue | what it is | rank |
| --- | --- | --- |
| ACME-1 | a root handed to Legion that runs every phase to `done` | `a0` |
| ACME-2 | an issue Legion does not work (no `legion` label): filed in `backlog`, closed, reopened and closed again by a person | `a1` |

## What happens

The record, as `log.jsonl` and `events/` hold it (the daemon's own status writes, by the session `legion-daemon:ACME`, are left out of this table):

| time (UTC) | fact | what the daemon does |
| --- | --- | --- |
| 09:00 | the daemon boots; ACME-2 filed, `backlog`, no label (`events/ACME-2.jsonl`, seq 1) | the mirror records ACME-2 |
| 09:05 | ACME-1 filed, `todo`, labelled `legion` | promotes it: slot 1 of 1, architect turn 09:05 to 09:30 |
| 09:10 | a person closes ACME-2 (`done`, seq 2) | |
| 09:30 | ACME-1's design registered (no gated step: the gate opens at once) | to planning by `gate_opened`; planner turn 09:30 to 10:00 |
| 09:40 | a person updates ACME-1: `blocked_by: [ACME-2]` (`events/ACME-1.jsonl`, seq 3) | ACME-2 is `done`, so ACME-1 waits on nothing and keeps its slot |
| 10:00 | `planner_completed` | to implementing; implementer turn 10:00 to 11:30 |
| 11:00 | a person reopens ACME-2 (`in_progress`, seq 3) | ACME-1 stands in implementing, which keeps a slot, and now waits on ACME-2, which is not `done`: the pass gives its slot back (`admission: slot released`, 0 of 1), and the implementer's turn goes on |
| 11:30 | `implementation_ready` | to testing; the tester's start is owed, but ACME-1 holds no slot and still waits on ACME-2, so the start does not run |
| 12:00 | a person closes ACME-2 again (`done`, seq 4) | ACME-1's wait ends: `admission gives a slot back to an issue whose wait ended` (testing), slot 1 of 1; its tester starts, turn 12:00 to 12:30 |
| 12:30 | `tester_passed` | to reviewing; reviewer turn 12:30 to 13:00 |
| 13:00 | `review_approved` | to accepting; its slot goes back (accepting keeps none); architect turn 13:00 to 13:15 |
| 13:15 | `sign_off` | to retro; implementer turn 13:15 to 13:30 |
| 13:30 | `retro_completed` | to merging; merger turn 13:30 to 14:00 |
| 14:00 | `pull_request_merged` | done; ACME-1 leaves the workflow and its tree lingers to 16:00 |

The work segments, each from its worker start (the later of the phase change and the slot taken) to the move that ends it:

| phase | phase change | slot | worker start | move | length |
| --- | --- | --- | --- | --- | --- |
| admitted | 09:05 (filed) | 09:05 | 09:05 | 09:30 | 25 min |
| planning | 09:30 | held | 09:30 | 10:00 | 30 min |
| implementing | 10:00 | held | 10:00 | 11:30 | 90 min |
| testing | 11:30 | 12:00 | 12:00 | 12:30 | 30 min |
| reviewing | 12:30 | held | 12:30 | 13:00 | 30 min |
| accepting | 13:00 | none kept | 13:00 | 13:15 | 15 min |
| retro | 13:15 | none kept | 13:15 | 13:30 | 15 min |
| merging | 13:30 | none kept | 13:30 | 14:00 | 30 min |

The trace reads one link wait of ACME-1 (`linkWaits` of `trace_build.go`).
At 09:40 ACME-1's links name ACME-2, which is `done`, so nothing is unfinished.
At 11:00 ACME-2's reopen leaves it unfinished while ACME-1 is in flight and in implementing, a phase before its review: the wait begins there, on ACME-2.
At 12:00 ACME-2 is `done` while ACME-1's links still name it: the wait ends, `blocker_done`, after 60 minutes.

## The replay under `main`

The recorded rule, so each pass decides as the record's did.
The link at 09:40 and the reopen at 11:00 are a person's events at their recorded times.
ACME-2's close at 12:00 is the close of an outside blocker (Legion does not work it) that ends ACME-1's wait, which the main branch's `Timing = offset` places at its recorded offset from the replay's start of that wait.
The wait began at the reopen, so the replay's start of it is the latest of ACME-1's first slot of its run (09:05), the link's addition (09:40) and the reopen (11:00), each at its moment in the replay: 11:00, as in the record.
The close came 60 minutes into the wait, so it comes at 12:00.
Every segment starts at its recorded worker start with the record's one issue in flight (n = m = 1), so each keeps its length: ACME-1 merges at 14:00, and the replay is the record.

A replay that placed the close from the later of ACME-1's first slot and the link's addition alone, 09:40, would apply it at 10:40, before the reopen, to an ACME-2 already `done`.
The replay's copy of Dispatch keeps each field at the value of the latest event, in the record's order, that set it (`shadow.take`), so the reopen, which comes before the close in that order, would then set no status: ACME-2 would stand `done` from 10:40 on, and ACME-1 would never wait on it.
ACME-1 would keep its slot through implementing, its tester would start at 11:30 and it would be done at 13:30, with no wait on another issue (`waits` empty, no assumption 4), one slot given out and 205 minutes of slot-hours in a turn, and it fails against `expect.json`.

## The scorecard under `main`, worked by hand

The span is 6 hours; an average is the hours divided by 6.

**Slots.**
ACME-1 holds one from 09:05 to 11:00 (115 minutes) and from 12:00 to 13:00 (60 minutes).
Two slots are given out on 2001-03-05, at 09:05 and 12:00 (`slotsGivenByDay`), and ACME-1's first is at 09:05 (`firstSlot`).
ACME-1 took the first in the pass of its own filing and the second in the pass that ended its wait, so both waits for a slot are 0 and their median is 0 (`medianSlotWaitMinutes`).

**Slot-hours with a worker in a turn, and with none.**
09:05 to 11:00: architect 09:05 to 09:30, planner 09:30 to 10:00, implementer 10:00 to 11:00, 115 minutes in a turn.
12:00 to 13:00: tester 12:00 to 12:30, reviewer 12:30 to 13:00, 60 minutes in a turn.
So `slotHoursInTurn` is 175 minutes, 175/60 = 2.916666… hours, and `slotHoursNoTurn` is 0.
The implementer's turn from 11:00 to 11:30 runs with no slot and is in neither.

**In flight.**
ACME-1 from its promotion at 09:05 to its `done` at 14:00: 295 minutes, 4.916666… hours, an average of 4.916666…/6 = 0.819444…, at most 1 (`inFlight`).
ACME-2 is never started.

**Done and work left.**
ACME-1 reaches `done` at 14:00 (`done` 1, `doneAt`); nothing is left at 15:00 (`workLeft` 0); the start state is empty (`unplaced` 0).

**Started work without a slot.**
From 11:00 to 12:00 ACME-1 is a returned member of the line, given back for its wait (its release mark), holding no slot: reading (b), `startedWithoutSlot`, is 1 hour, an average of 1/6 = 0.1666…, at most 1.
`admission.blocked` names ACME-1 for all of it (it waits on ACME-2), and the pass that ends the wait gives it its slot, so reading (a), `waitOnlyForSlot`, is 0.

**Past the review.**
ACME-1 stands in accepting, retro and merging from 13:00 to 14:00 with no slot: `pastReviewNotHolding` is 1 hour, an average of 1/6 = 0.1666…, at most 1; `pastReviewHolding` is 0.

**Priority taken.**
No issue ever waits for a slot alone (ACME-1's wait holds it back until the pass that gives it one), so there is never a pair and `priorityTaken` is 0, and `priorityTakenBanded` with it.

**Loops.**
No move back (`loops` is empty).

**Waits on another issue.**
ACME-1's wait on ACME-2, from 11:00 to 12:00, ended by ACME-2 reaching `done`: `waits` holds `blocker_done` with a count of 1 and 1 hour.
From 09:40 to 11:00 ACME-1's link names a blocker that is `done`, which is no wait.

**Assumptions.**
By the rules of `../README.md`: 1 (every run); 2 (ACME-1 stands past its review); 4 (ACME-1 waits on ACME-2); 9 (the run gives out slots); 10 (the window holds a link).
No slot is freed and given out in one pass (11), ACME-2's reopen is no reopen of an issue Legion works (16), and nothing is left at 15:00 (15).
`assumptions` is [1, 2, 4, 9, 10], and `scenario` is `none`, the main branch's.

## The signals, worked by hand

The window holds no record of any of R11's signals: its `window.json` names no span under `signals`, and it holds no launcher's lines, no provider's record, no merge queue file and no settings events.
So at 09:00, the window's start, the run under `main` writes each signal unrecorded (`null`) in `signalValues`.
The run limits all five signals (`limits`), and run.json echoes them; `main` admits by no signal, so the limits decide nothing.

- `idle`: no span of the idle share's record, so the replay's own holders give no recorded share.

- `queue`: no merge queue file and no span of its record, so the merge queue's model is not fitted.

- `provider`: no minute of the provider's record, so the tokens model has no minute to read.

- `kills`: no launcher's lines and no span of the kills' record, so the kill model is not fitted.

- `approvals`: no span of the approvals' record, so the replay's copy of Dispatch gives no recorded count.
