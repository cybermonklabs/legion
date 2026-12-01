# The window `link-from-before-the-window`

A recorded window of project ACME, written by hand by the conventions of `../README.md`: the record of `../blocker-reopens-after-start`, with one more event of a person's, measured from 09:50 instead of 09:00.
The daemon boots at 09:00, and the measured span runs from 09:50 to 15:00, five hours and ten minutes, with an admission cap of 1, two issues, recorded under the rule `main`.
It holds one fact: a link wait that begins inside the window on a link added before the window's start ends at its recorded offset from the wait's start, the link's addition counting at its recorded time, since the replay's course before the start is the record's (spec R1 and R2).
A person links ACME-1 to ACME-2 at 09:40, before the start, while ACME-2 is `done`; a person reopens ACME-2 at 11:00, which begins ACME-1's wait, and closes it again at 12:00, an hour into the wait.
`expect.json` holds the scorecard of a replay under `main` on the main branch, worked by hand below; nothing is drawn, so every seed gives it.

## The issues

| issue | what it is | rank |
| --- | --- | --- |
| ACME-1 | a root handed to Legion that runs every phase to `done` | `a0` |
| ACME-2 | an issue Legion does not work (no `legion` label): filed in `backlog`, closed, reopened and closed again by a person | `a1` |

## What happens

The record is `../blocker-reopens-after-start`'s, its log byte for byte, and its events with one more: at 10:30 a person retitles ACME-1 (`events/ACME-1.jsonl`, seq 4), its link to ACME-2 still named, which the daemon applies with no line, so that an event the replay applies in the span shows the link.
Before the start, ACME-2 is filed at 09:00 and closed at 09:10, ACME-1 is filed and promoted at 09:05 and plans from 09:30, its planner in a turn, and the person links it to ACME-2 at 09:40, which begins no wait.

| time (UTC) | fact | what the daemon does |
| --- | --- | --- |
| 09:50 | the window's start | ACME-1 stands in planning holding slot 1 of 1, its planner in its turn of 09:30 to 10:00, linked to ACME-2, which is `done` |
| 10:00 | `planner_completed` | to implementing; implementer turn 10:00 to 11:30 |
| 10:30 | a person retitles ACME-1 | nothing |
| 11:00 | a person reopens ACME-2 (`in_progress`) | ACME-1 now waits on ACME-2: its slot goes back (0 of 1), and the implementer's turn goes on |
| 11:30 | `implementation_ready` | to testing; the tester's start is owed, but ACME-1 holds no slot and still waits on ACME-2 |
| 12:00 | a person closes ACME-2 (`done`) | ACME-1's wait ends: `admission gives a slot back to an issue whose wait ended` (testing), slot 1 of 1; tester turn 12:00 to 12:30 |
| 12:30 | `tester_passed` | to reviewing; reviewer turn 12:30 to 13:00 |
| 13:00 | `review_approved` | to accepting; its slot goes back; architect turn 13:00 to 13:15 |
| 13:15 | `sign_off` | to retro; implementer turn 13:15 to 13:30 |
| 13:30 | `retro_completed` | to merging; merger turn 13:30 to 14:00 |
| 14:00 | `pull_request_merged` | done; ACME-1 leaves the workflow |

The trace reads ACME-1's one link wait as `../blocker-reopens-after-start` reads it: from the reopen at 11:00 to the close at 12:00, `blocker_done`, on a link the event of 09:40 added.

## The replay under `main`

The recorded rule, so each pass decides as the record's did.
The start state is the record's at 09:50 (assumption 6): ACME-1 in planning on its slot, its planner in its turn, its first slot of the run at 09:05, and the copy of Dispatch with every event before the start, the link's addition among them.
The retitle and the reopen are a person's events at their recorded times.
ACME-2's close ends ACME-1's wait, which the main branch's `Timing = offset` places at its recorded offset from the replay's start of that wait: the latest of ACME-1's first slot of its run (09:05), the link's addition (09:40, before the start, so at its recorded time) and the reopen that began the wait (11:00), so 11:00, as in the record.
The close came 60 minutes into the wait, so it comes at 12:00, and the replay is the record.

A replay that waited for the link's addition to take a place in it would wait for ever, since an event before the start is in the copy of Dispatch from the start and takes no place: it would never place the close, and the run would count it unanchored (`divergence.unanchored`).
ACME-2 would stand reopened to the window's end, and ACME-1 would wait on it from 11:00 to 15:00, never take its tester's slot and never be done: `done` 0, no `doneAt`, `workLeft` 1 and an open wait of 4 hours, and it fails against `expect.json`.

## The scorecard under `main`, worked by hand

The span is 310 minutes, 5.1666… hours; an average is the hours divided by 5.1666….

**Slots.**
ACME-1 holds its slot of 09:05 from the start to 11:00 (70 minutes), and one from 12:00 to 13:00 (60 minutes).
The one slot given out in the span is at 12:00 (`slotsGivenByDay` 1), which is ACME-1's first in the span (`firstSlot`); ACME-1 took it in the pass that ended its wait, so its wait for it is 0 and the median is 0.

**Slot-hours with a worker in a turn, and with none.**
09:50 to 11:00: planner to 10:00 and implementer from 10:00, 70 minutes in a turn; 12:00 to 13:00: tester and reviewer, 60 minutes in a turn.
`slotHoursInTurn` is 130 minutes, 2.1666… hours, and `slotHoursNoTurn` is 0.

**In flight.**
ACME-1 from the start to its `done` at 14:00: 250 minutes, 4.1666… hours, an average of 250/310 = 0.806451…, at most 1.

**Done and work left.**
ACME-1 reaches `done` at 14:00 (`done` 1, `doneAt`); nothing is left at 15:00 (`workLeft` 0); the start state places ACME-1 (`unplaced` 0).

**Started work without a slot.**
From 11:00 to 12:00 ACME-1 is a returned member of the line, given back for its wait, holding no slot: reading (b) is 1 hour, an average of 60/310 = 0.193548…, at most 1; `admission.blocked` names it for all of it, so reading (a) is 0.

**Past the review.**
ACME-1 stands in accepting, retro and merging from 13:00 to 14:00 with no slot: `pastReviewNotHolding` 1 hour, an average of 0.193548…, at most 1; `pastReviewHolding` 0.

**Priority taken.**
No issue ever waits for a slot alone: `priorityTaken` 0, and `priorityTakenBanded` with it.

**Loops.**
None.

**Waits on another issue.**
ACME-1's wait on ACME-2, 11:00 to 12:00, ended by ACME-2's `done`: `blocker_done`, a count of 1 and 1 hour.

**Assumptions.**
1; 2 (ACME-1 stands past its review); 4 (its link wait); 6 (the start state places ACME-1); 9 (the run gives out a slot); 10 (the retitle the replay applies at 10:30 shows ACME-1's link).
No slot is freed and given out in one pass (11), and nothing is left at 15:00 (15).
`assumptions` is [1, 2, 4, 6, 9, 10]; `scenario` is `none`.

## The signals, worked by hand

The window holds no record of any of R11's signals: its `window.json` names no span under `signals`, and it holds no launcher's lines, no provider's record, no merge queue file and no settings events.
So at 09:50, the window's start, the run under `main` writes each signal unrecorded (`null`) in `signalValues`.
The run limits all five signals (`limits`), and run.json echoes them; `main` admits by no signal, so the limits decide nothing.

- `idle`: no span of the idle share's record, so the replay's own holders give no recorded share.

- `queue`: no merge queue file and no span of its record, so the merge queue's model is not fitted.

- `provider`: no minute of the provider's record, so the tokens model has no minute to read.

- `kills`: no launcher's lines and no span of the kills' record, so the kill model is not fitted.

- `approvals`: no span of the approvals' record, so the replay's copy of Dispatch gives no recorded count.
