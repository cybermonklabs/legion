# The window `link-wait-begun-by-a-send-back`

A recorded window of project ACME, written by hand by the conventions of `../README.md`: six hours, from 2001-03-05T09:00Z to 15:00Z, an admission cap of 1, two issues, recorded under the rule `main`.
It holds one fact: a link wait that a move into a phase where waits count begins ends at its recorded offset from that move (spec R1 and R2: an event enters at its offset from the start it depends on).
A person links ACME-1 to ACME-2, which is not `done`, at 11:05, while ACME-1 stands in accepting, where no wait on another issue counts, so no wait begins then.
ACME-1's architect sends it back to implementing at 11:55, which begins its wait, and a person closes ACME-2 at 12:55, an hour into the wait.
`expect.json` holds the scorecard of a replay under `main` on the main branch, worked by hand below; nothing is drawn, so every seed gives it.

## The issues

| issue | what it is | rank |
| --- | --- | --- |
| ACME-1 | a root handed to Legion that its architect sends back from accepting once, and that then runs every phase to `done` | `a0` |
| ACME-2 | an issue Legion does not work (no `legion` label), in `backlog` until a person closes it | `a1` |

## What happens

The record, as `log.jsonl` and `events/` hold it (the daemon's own status writes, by the session `legion-daemon:ACME`, are left out of this table):

| time (UTC) | fact | what the daemon does |
| --- | --- | --- |
| 09:00 | the daemon boots; ACME-2 filed, `backlog`, no label (`events/ACME-2.jsonl`, seq 1) | the mirror records ACME-2 |
| 09:05 | ACME-1 filed, `todo`, labelled `legion` | promotes it: slot 1 of 1, architect turn 09:05 to 09:25 |
| 09:25 | ACME-1's design registered (no gated step: the gate opens at once) | to planning by `gate_opened`; planner turn 09:25 to 09:45 |
| 09:45 | `planner_completed` | to implementing; implementer turn 09:45 to 10:15 |
| 10:15 | `implementation_ready` | to testing; tester turn 10:15 to 10:35 |
| 10:35 | `tester_passed` | to reviewing; reviewer turn 10:35 to 10:55 |
| 10:55 | `review_approved` | to accepting; its slot goes back (accepting keeps none); architect turn 10:55 to 11:55 |
| 11:05 | a person updates ACME-1: `blocked_by: [ACME-2]` (`events/ACME-1.jsonl`, seq 5) | ACME-1 stands in accepting, holds no slot and owes no start, so nothing waits on ACME-2 |
| 11:55 | the architect's turn ends and it moves ACME-1 back to implementing (`backward`) | its implementer's start is owed and needs a slot; ACME-1 now waits on ACME-2, which is not `done`, so the start does not run |
| 12:55 | a person closes ACME-2 (`done`, seq 2) | ACME-1's wait ends: `admission gives a slot back to an issue whose work came back` (implementing), slot 1 of 1; implementer turn 12:55 to 13:25 |
| 13:25 | `implementation_ready` | to testing; tester turn 13:25 to 13:45 |
| 13:45 | `tester_passed` | to reviewing; reviewer turn 13:45 to 14:05 |
| 14:05 | `review_approved` | to accepting; its slot goes back; architect turn 14:05 to 14:15 |
| 14:15 | `sign_off` | to retro; implementer turn 14:15 to 14:25 |
| 14:25 | `retro_completed` | to merging; merger turn 14:25 to 14:45 |
| 14:45 | `pull_request_merged` | done; ACME-1 leaves the workflow and its tree lingers to 16:45 |

ACME-1's segments: admitted 20, planning 20, implementing 30, testing 20, reviewing 20, accepting 60 (10:55 to 11:55, ending in the send-back); implementing again from its worker start at 12:55, when it took the slot, to 13:25, 30; then testing 20, reviewing 20, accepting 10, retro 10, merging 20 minutes.

The trace reads one link wait of ACME-1 (`linkWaits` of `trace_build.go`).
At 11:05 ACME-2 is unfinished, but ACME-1 stands in accepting, past its review, where no wait on another issue begins.
At 11:55 ACME-1 enters implementing, a phase before its review, from accepting, while its link names ACME-2, unfinished: the wait begins there, at the move, and no Dispatch event of the moment begins it.
At 12:55 ACME-2 is `done`: the wait ends, `blocker_done`, after 60 minutes.

## The replay under `main`

The recorded rule, so each pass decides as the record's did.
The link at 11:05 is a person's event at its recorded time, and the send-back at 11:55 is the recorded move that ends the architect's accepting segment, 60 minutes after its worker start at 10:55.
ACME-2's close at 12:55 is the close of an outside blocker that ends ACME-1's wait, which the main branch's `Timing = offset` places at its recorded offset from the replay's start of that wait.
The wait began at ACME-1's first move of its run from a phase where waits do not count into one where they do, so the replay's start of it is the latest of ACME-1's first slot of its run (09:05), the link's addition (11:05) and the replay's own first such move of ACME-1's run, the send-back: 11:55, as in the record.
The close came 60 minutes into the wait, so it comes at 12:55.
Every segment starts at its recorded worker start with the record's one issue in flight (n = m = 1), so each keeps its length (`AfterSendBack` runs `recorded`): ACME-1 merges at 14:45, and the replay is the record.

A replay that placed the close from the later of ACME-1's first slot and the link's addition alone, 11:05, would apply it at 12:05, 50 minutes early.
ACME-1's wait would end at 12:05, its implementer would take the free slot then, and every later segment would come 50 minutes early, `done` at 13:55 with a wait of 10 minutes: it fails against `expect.json`.

## The scorecard under `main`, worked by hand

The span is 6 hours; an average is the hours divided by 6.

**Slots.**
ACME-1 holds one from 09:05 to 10:55 (110 minutes) and from 12:55 to 14:05 (70 minutes).
Two slots are given out on 2001-03-05, at 09:05 and 12:55 (`slotsGivenByDay`), and ACME-1's first is at 09:05 (`firstSlot`).
ACME-1 took the first in the pass of its own filing and the second in the pass that ended its wait, so both waits for a slot are 0 and their median is 0 (`medianSlotWaitMinutes`).

**Slot-hours with a worker in a turn, and with none.**
09:05 to 10:55: architect, planner, implementer, tester and reviewer back to back, 110 minutes in a turn.
12:55 to 14:05: implementer, tester and reviewer back to back, 70 minutes in a turn.
So `slotHoursInTurn` is 180 minutes, 3 hours, and `slotHoursNoTurn` is 0.
The architect's turn in accepting, 10:55 to 11:55, runs with no slot and is in neither.

**In flight.**
ACME-1 from its promotion at 09:05 to its `done` at 14:45: 340 minutes, 5.666… hours, an average of 5.666…/6 = 0.944…, at most 1 (`inFlight`).
ACME-2 is never started.

**Done and work left.**
ACME-1 reaches `done` at 14:45 (`done` 1, `doneAt`); nothing is left at 15:00 (`workLeft` 0); the start state is empty (`unplaced` 0).

**Started work without a slot.**
From 11:55 to 12:55 ACME-1 is a returned member of the line, owing its implementer's start and waiting on ACME-2, holding no slot: reading (b), `startedWithoutSlot`, is 1 hour, an average of 1/6 = 0.1666…, at most 1.
`admission.blocked` names ACME-1 for all of it, and the pass that ends the wait gives it its slot, so reading (a), `waitOnlyForSlot`, is 0.
In accepting, 10:55 to 11:55, it owes no start and stands in no line.

**Past the review.**
ACME-1 stands in accepting from 10:55 to 11:55 (60 minutes), and in accepting, retro and merging from 14:05 to 14:45 (40), each with no slot: `pastReviewNotHolding` is 100 minutes, 1.666… hours, an average of 100/360 = 0.2777…, at most 1; `pastReviewHolding` is 0.

**Priority taken.**
No issue ever waits for a slot alone, so there is never a pair and `priorityTaken` is 0, and `priorityTakenBanded` with it.

**Loops.**
One round of `send_back`, from the move back at 11:55 to ACME-1's next entry into accepting at 14:05: 130 minutes, 2.1666… hours.

**Waits on another issue.**
ACME-1's wait on ACME-2, from 11:55 to 12:55, ended by ACME-2 reaching `done`: `waits` holds `blocker_done` with a count of 1 and 1 hour.
From 11:05 to 11:55 ACME-1's link names an unfinished blocker while it stands past its review, which is no wait the measures count.

**Assumptions.**
By the rules of `../README.md`: 1 (every run); 2 (ACME-1 stands past its review); 3 (the send-back keeps its count and cause); 4 (ACME-1 waits on ACME-2); 9 (the run gives out slots); 10 (the window holds a link); 13 (the send-back moves ACME-1 back).
No slot is freed and given out in one pass (11), and nothing is left at 15:00 (15).
`assumptions` is [1, 2, 3, 4, 9, 10, 13], and `scenario` is `none`, the main branch's.

## The signals, worked by hand

The window holds no record of any of R11's signals: its `window.json` names no span under `signals`, and it holds no launcher's lines, no provider's record, no merge queue file and no settings events.
So at 09:00, the window's start, the run under `main` writes each signal unrecorded (`null`) in `signalValues`.
The run limits all five signals (`limits`), and run.json echoes them; `main` admits by no signal, so the limits decide nothing.

- `idle`: no span of the idle share's record, so the replay's own holders give no recorded share.

- `queue`: no merge queue file and no span of its record, so the merge queue's model is not fitted.

- `provider`: no minute of the provider's record, so the tokens model has no minute to read.

- `kills`: no launcher's lines and no span of the kills' record, so the kill model is not fitted.

- `approvals`: no span of the approvals' record, so the replay's copy of Dispatch gives no recorded count.
