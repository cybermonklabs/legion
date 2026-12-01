# The window `drawn-work-conflict`

A recorded window of project ACME, written by hand by the conventions of `../README.md`:
five hours, from 2001-03-05T09:00Z to 14:00Z, an admission cap of 1, three issues, recorded under the rule `legion-v20.42.5` (a conflicting head moves back to implementing by `conflict`).
It holds one fact of check k1: work that the record never ran, drawn from a recorded issue that holds a conflict, keeps its source's recorded conflict on the main branch and draws it by its source's profile on the branch that draws, so it goes away where the drawn work's stretch takes no touching merge (spec R2).
`expect.json` uses `branches` to run `main` on two branches: `main+neverStarted=drawn` (the main branch with drawn work) and `main+conflicts=drawn+neverStarted=drawn` (the branch that draws conflicts too).
Each draw is certain, so every seed gives the same values.

## The issues, the base and git's reading

| issue | what it is | rank | priority | pull request |
| --- | --- | --- | --- | --- |
| ACME-1 | a root started first, whose review ends in a conflict at 10:15 | `a0` | 2 (P2) | acme/widgets#11 |
| ACME-2 | a root filed at 09:05, which takes the slot at 11:00 and designs to the window's end | `a1` | none | none |
| ACME-3 | a root filed at 09:10, which never starts in the record | `a2` | 2 (P2) | none |

| commit of `main` | pull request | `at` | paths |
| --- | --- | --- | --- |
| `bda92ac4…` | #20, of no issue of the window | 10:05 | `shelf/stock.go` |
| `1141fccb…` | #11, ACME-1's own | 11:15 | `shelf/stock.go` |
| `3cfafb9e…` | #30, of no issue of the window | 11:40 | `billing/invoice.go` |

| head of #11 | stands from | merge base | paths (the profile) | git's verdicts |
| --- | --- | --- | --- | --- |
| `5a1daa53…` | 09:45 | a commit before the window | `shelf/stock.go` | a conflict at #20's commit |
| `9f640d9e…` | 10:30 | #20's commit | `shelf/stock.go` | none |

## What happens (the record, under `legion-v20.42.5`)

`legion-v20.42.5` orders the line by rank alone, so ACME-2 takes the slot at 11:00 ahead of ACME-3, and ACME-3 never starts.

| time (UTC) | fact |
| --- | --- |
| 09:00 | the daemon boots; ACME-1 filed and promoted, slot 1 of 1; 15 minutes in each phase: planning 09:15, implementing 09:30, testing 09:45 (stretch 1 begins), reviewing 10:00 |
| 09:05, 09:10 | ACME-2, then ACME-3, filed: both wait |
| 10:05 | #20 lands on `main`, changing `shelf/stock.go` |
| 10:15 | ACME-1 `conflict`: reviewing to implementing, on its slot (stretch 1 ends in a conflict); turn to 10:30 |
| 10:30 | ACME-1 testing (stretch 2 begins); 10:45 reviewing (the loop is back in the phase it left) |
| 11:00 | ACME-1 accepting, its slot back; ACME-2 promoted in the same pass, its architect's turn open at 14:00 |
| 11:05, 11:10, 11:15 | ACME-1 retro (5 minutes), merging (5), merged (5): its merge lands `1141fccb…` at 11:15 |
| 11:40 | #30 lands on `main`, changing `billing/invoice.go` |

ACME-1's conflict loop is implementing 10:15 to 10:30 and testing 10:30 to 10:45; its implementing round is 15 minutes.
ACME-3 has no event after its filing.

## The fit

With git input held for acme/widgets, M counts each stretch's touching merges (`../README.md`, "The branch that asks git, and the generator's profile"):

- ACME-1's first stretch, 09:45 to 10:15, head `5a1daa53…`: #20 at 10:05 changes `shelf/stock.go`, M = 1, conflicted.

- ACME-1's second stretch, 10:30 to 11:15, head `9f640d9e…`: merge base is #20, no commit after it before 11:15, M = 0, left out of the fit.

The one stretch in the fit conflicted: a stretch with a touching merge draws a chance of 1, and a stretch with none draws a chance of 0.

## The replay under `main`, on `main+neverStarted=drawn`

Under `main` a conflicting head in reviewing keeps its phase and its review goes on at that head: since cybermonklabs/legion#6233 the daemon asks nobody to merge the base forward there, and the conflict waits for merging, where the merger merges the base forward for the implementing round of the conflict's loop, 15 minutes (assumption 37).
The line orders by priority first.

- 09:00: ACME-1 is promoted and runs as recorded to 10:15.
  On the main branch every recorded conflict is kept as recorded, so ACME-1 conflicts at 10:15 in reviewing; the daemon asks nobody, and ACME-1 goes on past its recorded loop: the reviewing segment after the loop opens at once, 10:15 to 10:30.

- 10:30: `review_approved`: ACME-1 reaches accepting and gives its slot back; accepting 10:30, retro 10:35, merging 10:40.
  The move into merging asks the merger to merge the base forward, for the round of ACME-1's own loop, 15 minutes: 10:40 to 10:55.
  ACME-1's merging segment of five minutes runs after it, 10:55 to 11:00, and ACME-1 merges at 11:00, where #11's commit enters the replay's base.

- 10:30: with ACME-2 (no priority) and ACME-3 (P2) waiting, ACME-3 takes the slot in the same pass.
  ACME-3 never started in the record; its scenario `drawn` draws its work from the started issues of its priority and repository first, which is ACME-1 alone.
  Its cloned segments run from 10:30: planning 10:45, implementing 11:00, testing 11:15, reviewing 11:30.

- 11:45: the reviewing segment ends where ACME-1's record ended the stretch in a conflict.
  On the main branch drawn work keeps its source's recorded conflict, so ACME-3 conflicts at 11:45 in reviewing; the daemon asks nobody, and ACME-3's reviewing segment after the cloned loop runs 11:45 to 12:00.

- 12:00: `review_approved`: ACME-3 reaches accepting and gives its slot back; ACME-2 takes it in the same pass, its architect's turn open to 14:00.
  ACME-3's retro begins at 12:05 and its merging at 12:10, where its merger merges the base forward for the cloned loop's round, 15 minutes (12:10 to 12:25); ACME-3 merges at 12:30.

## The replay under `main`, on `main+conflicts=drawn+neverStarted=drawn`

Up to 11:45 nothing differs: ACME-1's first stretch draws at 10:15 with M = 1 (#20 at 10:05 changes `shelf/stock.go`), chance 1, a conflict in reviewing, which waits for merging; its slot goes to ACME-3 at 10:30, its merger's merge forward runs 10:40 to 10:55, and ACME-1 merges at 11:00 (#11 enters the replay's base at 11:00).

- 11:45: ACME-3's drawn stretch ends, where ACME-1's record ended in a conflict, and draws from the generator.
  Work that the record never ran has no head of its own; it takes the profile of the issue that its scenario drew its work from (ACME-1's `shelf/stock.go`), and its touching merges count the commits that the replay's base took after the later of the replay's start of its first implementing segment (11:00) and the landing of its last merge forward (none).
  After 11:00 and up to 11:45 the replay's base took #30 at 11:40 alone (#20 landed at 10:05, and #11 entered at ACME-1's replay merge at 11:00, not after it).
  #30 changes `billing/invoice.go` alone, not `shelf/stock.go`: M = 0, chance 0, clean.
  The conflict goes away.
  ACME-3 goes on past the cloned loop: its reviewing segment runs 11:45 to 12:00.

- 12:00: `review_approved`: ACME-3 gives its slot back to ACME-2, whose architect's turn is open from 12:00 to 14:00.
  ACME-3's retro begins at 12:05 and its merging at 12:10, with no merge forward; ACME-3 merges at 12:15 (the live stretch drew at 11:45 and draws no more).

A tool that counted every commit without reading profiles counts #30 at 11:40 in ACME-3's stretch (M = 1), draws a conflict at 11:45, and merges ACME-3 at 12:30 with two conflict rounds.

## The scorecard on `main+neverStarted=drawn`, worked by hand

The span is 5 hours, 300 minutes.

**Slots.**
ACME-1 09:00 to 10:30 (90 minutes), ACME-3 10:30 to 12:00 (90), ACME-2 12:00 to 14:00 (120): 3 slots on 2001-03-05; `firstSlot` ACME-1 09:00, ACME-3 10:30, ACME-2 12:00.
The waits run from each filing: ACME-1 0, ACME-3 from 09:10 to 10:30 (80), ACME-2 from 09:05 to 12:00 (175).
Sorted 0, 80, 175: the median is 80.

**Slot-hours.**
Every slot is held in a turn (each issue's segments follow one another while it holds its slot, and ACME-2's architect turn stays open to 14:00): 300 minutes, `slotHoursInTurn` 5 hours, `slotHoursNoTurn` 0.

**In flight.**
ACME-1 09:00 to 11:00 (120 minutes), ACME-3 10:30 to 12:30 (120), ACME-2 12:00 to 14:00 (120): 360 minutes, 6 hours, an average of 360/300 = 1.2, and 2 at once from 10:30 to 11:00 and from 12:00 to 12:30.

**Done and work left.**
ACME-1 at 11:00, ACME-3 at 12:30 (`done` 2); ACME-2 is in flight at 14:00 (`workLeft` 1).

**Started work without a slot.**
0 in both readings.

**Past the review.**
ACME-1 10:30 to 11:00 (30 minutes) and ACME-3 12:00 to 12:30 (30), never at once, with no slot: `pastReviewNotHolding` 60 minutes, 1 hour, an average of 0.2, at most 1; `pastReviewHolding` 0.

**Priority taken.**
By rank (`priorityTaken`): from 09:05 to 10:30 ACME-1 (`a0`) holds above both waiters, 0; from 10:30 to 12:00 ACME-3 (`a2`) holds while ACME-2 (`a1`) waits, the one pair, taken: 90 minutes of a share of 1, 90/300 = 0.3; from 12:00 no issue waits.
By priority first (`priorityTakenBanded`): ACME-1 (P2, `a0`) holds above ACME-2 (none) and ACME-3 (P2, `a2`), and ACME-3 (P2) holds above ACME-2 (none): 0.

**Loops.**
Two rounds of `conflict`, the merger's merge forward of ACME-1, 10:40 to 10:55, and of ACME-3, 12:10 to 12:25: 2 rounds, 0.5 hours.

**Waits.**
None.

**Assumptions.**
1; 2 (past the review); 3 (conflicts); 8 (ACME-3 never started in the record); 9; 11 (a slot given out in the same pass at 10:30 and 12:00); 15 (ACME-2 still in flight at 14:00); 18 (the window records a conflict); 23 (merge forward).
Nothing moves back, so not 13; each conflict also rests on assumption 37, which comes after the assumptions that a scorecard names.
`assumptions` is [1, 2, 3, 8, 9, 11, 15, 18, 23]; `scenario` is `drawn`.

## The scorecard on `main+conflicts=drawn+neverStarted=drawn`, worked by hand

ACME-3 has no merge forward, so it merges 15 minutes sooner, at 12:15; its slot still goes back at 12:00, its move into accepting.
The measures that move:

- **In flight.**
  ACME-1 120 minutes, ACME-3 10:30 to 12:15 (105), ACME-2 12:00 to 14:00 (120): 345 minutes, 5.75 hours, an average of 345/300 = 1.15, at most 2 (10:30 to 11:00 and 12:00 to 12:15).

- **Done.**
  ACME-1 at 11:00, ACME-3 at 12:15 (`done` 2, `workLeft` 1).

- **Past the review.**
  ACME-1 10:30 to 11:00 (30 minutes) and ACME-3 12:00 to 12:15 (15): 45 minutes, 0.75 hours, an average of 0.15, at most 1.

- **Loops.**
  One round of `conflict`, the merger's merge forward of ACME-1, 10:40 to 10:55: 1 round, 0.25 hours.

Every other measure is as on `main+neverStarted=drawn`: the slots, their waits and median, the slot-hours and `priorityTaken` 0.3.

## What moved with cybermonklabs/legion#6233

Before cybermonklabs/legion#6233, `main` asked the implementer to merge the base forward at a conflict in reviewing, and each issue stayed in reviewing for that merge forward, 15 minutes, before its reviewing segment after the loop.
Since it, the daemon defers a conflict in testing and reviewing for the round (`record.SlotRule.ConflictDefersForRound`, on in `main`): the review goes on at once, and the merge forward is the merger's, in merging, where it holds no slot.
So each issue reaches accepting, and gives its slot back, 15 minutes sooner, and its merge forward runs past the review, as above.
The rules of the recorded windows defer no conflict for the round, and no run under one of them is in `expect.json`.

| value under `main` | branch | before | after | why |
| --- | --- | --- | --- | --- |
| `firstSlot` ACME-3 | both | 10:45 | 10:30 | ACME-1 gives its slot back at 10:30, not 10:45 |
| `firstSlot` ACME-2 | `main+neverStarted=drawn` | 12:30 | 12:00 | ACME-3 gives its slot back at 12:00, 15 minutes sooner for its own conflict and 15 for its earlier start |
| `firstSlot` ACME-2 | `main+conflicts=drawn+neverStarted=drawn` | 12:15 | 12:00 | ACME-3 starts 15 minutes sooner |
| `medianSlotWaitMinutes` | both | 95 | 80 | the waits are 0, 80 and 175 (175 on both branches now) |
| `doneAt` ACME-3 | `main+neverStarted=drawn` | 12:45 | 12:30 | it starts 15 minutes sooner; its merger's merge forward takes the 15 minutes its implementer's did |
| `doneAt` ACME-3 | `main+conflicts=drawn+neverStarted=drawn` | 12:30 | 12:15 | it starts 15 minutes sooner and draws no conflict |
| `inFlight` | `main+neverStarted=drawn` | 5.5 hours, average 1.1 | 6 hours, average 1.2 | ACME-2 is in flight from 12:00, not 12:30 |
| `inFlight` | `main+conflicts=drawn+neverStarted=drawn` | 5.5 hours, average 1.1 | 5.75 hours, average 1.15 | ACME-2 is in flight from 12:00, not 12:15 |
| `pastReviewNotHolding` | `main+neverStarted=drawn` | 0.5 hours, average 0.1 | 1 hour, average 0.2 | each issue's merge forward runs past the review, with no slot |
| `pastReviewNotHolding` | `main+conflicts=drawn+neverStarted=drawn` | 0.5 hours, average 0.1 | 0.75 hours, average 0.15 | ACME-1's merge forward runs past the review |
| `priorityTaken` | `main+neverStarted=drawn` | 0.35 | 0.3 | ACME-3 holds above ACME-2 from 10:30 to 12:00, 90 minutes, not 105 |

The loops keep their rounds and hours: a merge forward of the same round runs, the merger's in place of the implementer's.

## The signals, worked by hand

The window holds no record of any of R11's signals: its `window.json` names no span under `signals`, and it holds no launcher's lines, no provider's record, no merge queue file and no settings events.
So at 09:00, the window's start, the run under `main` on each branch that `expect.json` names writes each signal unrecorded (`null`) in `signalValues`.
Each run limits all five signals (`limits`), and run.json echoes them; `main` admits by no signal, so the limits decide nothing.

- `idle`: no span of the idle share's record, so the replay's own holders give no recorded share.
- `queue`: no merge queue file and no span of its record, so the merge queue's model is not fitted.
- `provider`: no minute of the provider's record, so the tokens model has no minute to read.
- `kills`: no launcher's lines and no span of the kills' record, so the kill model is not fitted, and the drawn work's kills have no rate.
- `approvals`: no span of the approvals' record, so the replay's copy of Dispatch gives no recorded count.
