# The fixture windows of `legion-sim`

Each file here is one small recorded window of the project ACME, written by hand around one fact in `k1Rows` (`../../windows_test.go`).
`legion-sim expect <file>...` runs each window under every rule and seed its own `expect` section names, twice with each named seed and once with a seed it does not name, reads its scorecard from its record with no run, and prints one line for each measure of the spec's R4 whose value differs from the one this file works out.
`TestTheWindowsOfK1` (`../../windows_test.go`) runs that same check over this directory, and `TestTheWindowsOfK1CoverEveryRow` holds k1's list of facts and fails for a row with no window here and for a rule of the simulator that no window picks by its name.
This file works every value out, window by window and event by event, from the window's own events.

## How a window is written

Every window stands on 2001-03-05 and runs from 10:00 to 14:00, four hours, with a cap of one to three slots and a tick every hour.
Issue keys are `ACME-<n>`, another project's are `OTHERA-<n>`, repositories are `acme/repo-<n>` and people are `person-<n>`.
An issue reaches the line at the moment its `status` says `todo` with the project's `legion` label, and an issue whose status says anything else never reaches it.
`timeline` is what the daemon recorded of the issue: the slots it held, its work segments, its workers' turns, its waits on another issue, its phase moves, its pod and the moment it left the workflow.
A window names the rule its record was written under in `parts`, so that a run under another rule knows which choices the record already holds.
`gates` is what the record holds of an issue's design gate.
A tree's architect must register a row for every step its deployment gates.
Where the deployment gates no step, the spec row is still required.
The tree's first worker phases start only once every required row stands open.
So every window whose tree has members registers its root's spec open (`registered` with `open`) before the members start.
`paths` holds each repository file path of the window once, and `pathSets` each set of those paths once.
A set starts with its first path index, followed by the difference between each later index and its predecessor.
The window file has used this encoding since format 2.
A base commit or a pull request head names a set by its place in `pathSets`.
A repository's `baseBranch` is its default branch, the branch of its merge queue and of that queue's `queueSettings`, and a pull request's base in force is read on its own `base`.
A base commit that names no `branch`, as every base commit here, is a commit of every branch.
A review holds the `state` it was given in, and a review dismissed later holds the time of its dismissal in `dismissed`, so an approval stands on its head from its `at` until then; no window here holds a dismissed review.
`expect.seeds` are the seeds the check runs; `expect.runs` is one rule of each kind with the measures that run must give; `expect.record` is the scorecard the window's own record gives with no run.
A measure a `measures` or `record` map does not name stands at 0, and each window below says which facts leave the others at none.

## How the values are worked out

A run plays each issue's recorded work from the moment the rules let it start: the pieces keep their recorded lengths and their offsets from the start of the work, so a rule that moves a start moves every later piece and every fact of that work with it.
An occupancy measure gives `hours`, the integral of a count over the window's four hours, `max`, the largest the count reaches at any instant, and `average`, the hours over four.
`inFlight` counts issues whose first phase has started and that have neither reached done nor left the workflow.
A run keeps exhausted unfinished work in flight.
Only a recorded close or park ends a stage.
That end comes after the work and the queue stays of the stage end, and after the recorded time from the last of them to the close.
`slotHours.inTurn` is the hours a slot is held while a worker of its issue is in a turn, and `slotHours.noTurn` the hours it is held while none is.
`waitOnlyForSlot` counts a started issue not past its review that runs no turn, holds no slot, waits on nothing else and is not proven slot-exempt.
`startedWithoutSlot` still counts every started issue before its review that holds no slot.
`waitingPods.hours` counts the pod-hours of slotless waiting work only where its rule does not prove an exemption; a wait on another issue alone is not an exemption.
Under `main`, merging work with no simulated approval binding needs no slot.
Under `main`, a started parent stopped for its actual children wait is slot-exempt in `awaiting_children`.
A parent still at `admitted` gets no exemption from its children wait alone.
The record does not hold binding or owed-start state, so a slotless past-review waiter recorded under `main` remains conservatively counted unless another recorded fact proves an exemption, with its unknown-binding issue-hours given as R3 metadata (assumption 33).
Under a known recorded rule, a stopped tree exempts its members from slot demand until a real entry readmits the root.
Ownership and root rank follow their recorded changes; flight, `startedWithoutSlot` and past-review occupancy keep their own definitions.
In a run an issue in flight has a pod while a worker of it is in a turn and for the ten minutes of the idle release after its last turn ends, so a wait for a slot counts pod-hours only for its first ten minutes after a turn (assumption 11).
These ten minutes are the default idle period of `runtime.kubernetes.idle_release` at every recorded release, and no window records another.
Before the run released an idle pod, a run gave every issue in flight a pod to its done, and the values of `waitingPods.hours` that changed with it say below what they were.
In a record an issue has a pod while the file's `pods` give it one, and a record gives no `waitingPods.hours` for a span in which an issue waits for a slot and before whose end it shows no pod; every window here shows one by 11:00.
`pastReview` counts the issues standing in accepting, retro or merging, those holding a slot apart from those holding none.
`lineWait.firstStart` is the time each first start waited in the line and `lineWait.return` the time each later start waited, both as a median and a 90th percentile by nearest rank, over every start of the run.
`loops[<cause>]` counts the rounds of the send-back loops of that cause and their hours, from the move back to the issue's return into the phase it left.
`waits[<ended by>]` counts link waits in flight and eligible children waits independently, including a parent's children wait before its first worker starts.
A design gate, a hold and an ask are not themselves waits on another issue.
Each reopened course starts when it becomes eligible again, without reusing earlier hours.
`urgent.P0` and `urgent.P1` count the issues that reached the line at that priority and the minutes from that moment to the first slot and to done.
`priorityTaken` is the share of the pairs of a slot holder and an issue that waits for a slot in which the waiting issue stands above the holder in the line's order, averaged over the window's four hours, read in the run's own order, in the recorded releases' order (`rank`) and in today's banded order (`priorityFirst`).
`queue[<repository>]` gives the minutes from a pull request's entry into the merge queue to its merge and to its removal, the groups the queue built again and the removals by cause.
GitHub's queue takes its own lengths: ten seconds from an enqueue or a freed build slot to the start of a group's run, thirteen and a half seconds from a group's checks passing to its merge, and twenty seconds to build again what a removal took back.

## arrival-at-once-and-waiting

ACME-1 and ACME-2 both reach the line at 10:00 and the cap gives one slot.
ACME-1 starts at 10:00, works its recorded hour of implementing and is done at 11:00, when its slot comes back.
ACME-2 waits for that slot, starts at 11:00, works its recorded hour and is done at 12:00.
Two issues reach done, so `done` is 2.
One issue is in flight from 10:00 to 11:00 and one from 11:00 to 12:00, so `inFlight.hours` is 2, `inFlight.max` is 1 and the average is 2/4 = 0.5.
Each holds its slot with its worker in a turn for the whole of its hour, so `slotHours.inTurn` is 2.
ACME-1 waited no time for its first start and ACME-2 waited the hour from 10:00 to 11:00, so `lineWait.firstStart` is the median of 0 and 60, which is 30, and its 90th percentile is 60.
The record shows the same two starts, so the record's scorecard is the run's.
Under `legion-v20.42.5` nothing differs: both rules keep a slot in implementing and neither issue waits on anything.

## p0-child-inherits-p0

ACME-1 reaches the line at 10:00 and takes the window's one slot for two hours of implementing.
ACME-2 is a P0 parent the record never started, so it counts in `neverStarted` and nothing else.
ACME-3 is filed under ACME-2 at 10:30 with no priority of its own, and the window records the priority Dispatch resolved for it, P0.
The daemon's own rule starts a P0 issue outside the cap, so ACME-3 starts at 10:30 although ACME-1 holds the only slot, and works its recorded hour to 11:30.
Two issues reach done, at 11:30 and at 12:00, and one issue the record never started leaves `neverStarted` at 1.
ACME-1 is in flight for two hours and ACME-3 for one, so `inFlight.hours` is 3, the average is 0.75, and both stand in flight between 10:30 and 11:30, so the maximum is 2.
Both hold a slot with a worker in a turn throughout, so `slotHours.inTurn` is 3.
ACME-3 reached the line at 10:30 at P0 and took a slot at once, so `urgent.P0.issues` is 1, its wait for a slot is 0 and its wait to done is the hour to 11:30, 60 minutes.
The record shows the same two starts, so the record's scorecard is the run's.

## p0-bound

The rule is `main+p0bound=1`: at most one P0 issue may hold a slot outside the cap of one.
ACME-1, with no priority, and the two P0 issues ACME-2 and ACME-3 all reach the line at 10:00.
The pass puts the P0 issues first: ACME-2 starts outside the cap and fills the bound, ACME-3 is refused by the bound and waits first in the line, and ACME-1 takes the cap's one slot.
ACME-2 is done at 11:00, which frees the bound, so ACME-3 starts then and is done at 12:00; ACME-1 works its three hours to 13:00.
Three issues reach done, so `done` is 3.
The hours in flight are 3 for ACME-1, 1 for ACME-2 and 1 for ACME-3, so `inFlight.hours` is 5 and the average is 1.25; two issues stand in flight at once throughout, so the maximum is 2.
Every slot is held with a worker in a turn, so `slotHours.inTurn` is 5.
Two starts waited no time and ACME-3 waited the hour from 10:00 to 11:00, so the median of the first starts is 0 and the 90th percentile of the three values 0, 0 and 60 is 60.
Both P0 issues count in `urgent.P0`: their waits for a slot are 0 and 60 minutes, whose median is 30 and whose 90th percentile is 60, and their waits to done are 60 and 120 minutes, whose median is 90 and whose 90th percentile is 120.
The record shows the same three starts, so the record's scorecard is the run's.

## phase-goes-on-while-waiting

ACME-1 reaches the line at 10:00; the record shows an hour of planning from 10:00, a `blocked_by` link on ACME-9 from 10:30 to 11:30, and an hour of implementing from 11:30.
ACME-9 is an issue Legion does not work: it stands at `in_progress` and the record shows no work of it, so it counts in `neverStarted`.
Under `legion-v20.42.5` the link wait gives the slot back and leaves the phase running: ACME-1 keeps planning to 11:00, holds no slot from 10:30, and starts implementing when the link comes off at 11:30, ending at 12:30.
It is in flight from 10:00 to 12:30, two and a half hours, holding a slot in a turn from 10:00 to 10:30 and from 11:30 to 12:30, which is 1.5 slot-hours in a turn.
It holds no slot from 10:30 to 11:30 and stands before its review, so `startedWithoutSlot.hours` is 1, and of that hour it runs no turn only from 11:00.
Its pod stands for the ten minutes of the idle release after that turn ends, to 11:10, so `waitingPods.hours` is 10/60 = 0.16666666666666666; it was 0.5 while a run gave every issue in flight a pod.
Its wait on another issue ran from 10:30 to 11:30 and the link's removal ended it, so `waits[link_removed]` is one wait of one hour.
Its second start waited from the end of the planning work at 11:00 to 11:30, half an hour, so `lineWait.return` is 30 minutes.
Under `main` the link wait gives the slot back and leaves the phase running too: no rule stops a phase for a link, since the daemon's own release leaves the issue working (admit's `releaseSlotsForWaits`), so `main` runs this window exactly as `legion-v20.42.5` does.
The record is the run of `legion-v20.42.5`, the rule the window's part names, so the record's scorecard is that run's, but for its pod: the record's pod stands from 10:00 to 12:30, so the record's `waitingPods.hours` is the whole half hour, 0.5.

## wait-stops-the-phase

ACME-1 reaches the line at 10:00 and plans.
The record, written under `legion-v20.42.5`, shows one hour of planning, through which ACME-1 holds its slot.
Its child ACME-2 is filed at 10:30.
Under `main` the wait stops the phase: at 10:30 ACME-1's planning is cut with half an hour left, its slot comes back, and ACME-2 takes a slot and works its recorded half hour to 11:00.
ACME-1 comes back when its last child closes at 11:00 and runs its remaining half hour to 11:30.
Two issues reach done; ACME-1 is in flight for an hour and a half and ACME-2 for half an hour, so `inFlight.hours` is 2 and the average is 0.5, and both stand in flight from 10:30 to 11:00, so the maximum is 2.
Slots are held in a turn for half an hour by ACME-1 before the cut, half an hour by ACME-2 and half an hour by ACME-1 after it, 1.5 in all.
ACME-1 holds no slot from 10:30 to 11:00, so `startedWithoutSlot.hours` is 0.5.
Its turn ended at the cut, so its pod stands to 10:40, but `awaiting_children` needs no slot and `waitingPods.hours` is 0.
Its children wait ran from 10:30 to 11:00 and the child's close ended it, so `waits[children_closed]` is one wait of half an hour.
Its second start waited from 10:30 to 11:00, so `lineWait.return` is 30 minutes.
From 10:30 to 11:00 the child holds the slot, but the stopped parent needs none, so no holder/waiter pair stands and `priorityTaken` is 0 in all three orders.
The record is the run under the rule its part names, `legion-v20.42.5`.
Under that rule an open child holds only the first worker phase of a parent standing at admitted (`record.ChildrenFirstCandidates` at that tag).
So the child holds nothing of ACME-1, which plans already.
ACME-1 keeps its slot and plans its whole hour to 11:00, and ACME-2 takes the second slot at 10:30.
ACME-1 is then in flight for one hour and ACME-2 for half an hour.
Thus `inFlight.hours` is 1.5, the average 0.375 and the maximum 2.
Every slot is held in a turn: an hour by ACME-1 and half an hour by ACME-2.
Thus `slotHours.inTurn` is 1.5.
No started issue is without a slot, no pod waits for one, no pair stands, and no wait on children is counted.

## design-gate-holds-a-start

ACME-1 is the root of the tree; its design gate is registered closed at 10:00 and opened at 11:00, and the record shows no work of it, so it counts in `neverStarted`.
ACME-2 is its child, reaches the line at 10:00, and cannot start while the gate of its tree stands closed.
The gate opens at 11:00 and ACME-2 starts then, works its recorded hour and is done at 12:00.
One issue reaches done; it is in flight for one hour, so `inFlight.hours` is 1, the maximum is 1 and the average is 0.25, and it holds its slot in a turn for that hour.
Its first start waited the hour from 10:00 to 11:00, so `lineWait.firstStart` is 60 minutes in both the median and the 90th percentile.
The record shows the same start, so the record's scorecard is the run's.

## ancestor-hold

ACME-1 is a parent the record never started, held by a person from 10:00 to 11:00.
ACME-2 is its child and reaches the line at 10:00; under `main`, an ancestor's own hold does not hold a descendant's start, so it starts at 10:00 and works its recorded hour to 11:00.
ACME-3 reaches the line at 10:00 with no parent and starts at once, working an hour and a half to 11:30, which shows that the cap of two held nothing.
Two issues reach done and ACME-1 leaves `neverStarted` at 1.
The hours in flight are 1.5 for ACME-3 and 1 for ACME-2, so `inFlight.hours` is 2.5 and the average is 0.625; both stand in flight from 10:00 to 11:00, so the maximum is 2.
Every slot is held in a turn, so `slotHours.inTurn` is 2.5.
Both first starts have no wait, so their median and 90th percentile are 0 minutes.
The record deliberately differs: it still shows ACME-2 starting at 11:00 and finishing at 12:00, with first-start waits of 0 and 60 minutes, whose median is 30 and whose 90th percentile is 60.
Its recorded facts and expectations stay unchanged; only the native `main` run's first-start expectations change.
The record's hours and maximum stay the same, with its overlap instead from 11:00 to 11:30.

## link-added-and-removed

ACME-1 reaches the line at 10:00 and the record, written under `legion-v19.57.3`, shows two hours of implementing with a `blocked_by` link on ACME-9 from 10:30 to 11:30.
ACME-9 stands at `in_progress` with no recorded work, so it counts in `neverStarted`.
Under `legion-v19.57.3` no wait gives a slot back and no wait stops the phase: ACME-1 keeps its slot and its turn through the link, ends at 12:00 and is done then.
It is in flight for two hours and holds its slot in a turn for the same two, and its wait on another issue, which the link's removal ended, is one wait of one hour.
Under `main` the link wait gives the slot back and leaves the phase running: the implementing runs its two hours to 12:00 as it does under `legion-v19.57.3`, and ACME-1 holds no slot from 10:30 to 11:30.
It is in flight for two hours, holds a slot in a turn for half an hour and then another half hour, one in all, and runs its turn through the whole wait, so no pod of it waits for a slot.
The slot it took again at 11:30, when the link came off, ended a wait of the hour from 10:30, so `lineWait.return` is 60 minutes; it started nothing there, since its work was already running.
These values were worked out again when that defect of the simulator's reading of `main` was fixed: before it, `main` cut the work at 10:30, and the window gave three hours in flight, two slot-hours in a turn and an hour of waiting pods.
The record is the run of the rule its part names, so the record's scorecard is the `legion-v19.57.3` run's.

## child-filed-after-parent-start

The record was written under a cap of two: ACME-1 implements for an hour from 10:00, ACME-2 plans from 10:00, files its child ACME-3 a quarter of an hour in, waits for that child and finishes its planning at 11:30.
The run takes `main+cap=1`, so only one issue holds a slot at a time.
ACME-1 takes the slot at 10:00 and is done at 11:00; ACME-2 starts then, and the filing, a quarter of an hour into its planning, falls at 11:15 with it.
ACME-3 comes into being at 11:15; ACME-2's phase stops there, its slot comes back, and ACME-3 takes it and works its recorded hour to 12:15.
ACME-2 comes back when its child closes and runs its last quarter of an hour to 12:30.
Three issues reach done; the hours in flight are 1 for ACME-1, 1.5 for ACME-2 and 1 for ACME-3, so `inFlight.hours` is 3.5 and the average is 0.875, and two stand in flight from 11:15 to 12:15, so the maximum is 2.
Slots are held in a turn for one hour by ACME-1, a quarter and a quarter by ACME-2 and one hour by ACME-3, 2.5 in all.
ACME-2 holds no slot from 11:15 to 12:15, so `startedWithoutSlot.hours` is 1, and its children wait of that hour ends when the child closes.
Its turn ended at 11:15 when its phase stopped, so its pod stands to 11:25, but `awaiting_children` needs no slot and `waitingPods.hours` is 0.
Through that hour the child holds the slot, but the stopped parent needs none, so `priorityTaken` is 0 in all three orders.
The first starts waited 0, 60 and 0 minutes, whose median is 0 and whose 90th percentile is 60, and the one return waited the hour from 11:15 to 12:15.
In the record all three ran under the cap of two: the hours in flight are the same 3.5, but all three stand in flight from 10:15 to 11:00, so the record's maximum is 3, and its one return, the parent's second planning at 11:15 after its first ended at 10:15, waited 60 minutes.

## reopened-issue

ACME-1 reaches the line at 10:00, works an hour of implementing, leaves the workflow at 11:00, is entered again at 12:00 and works half an hour more.
The run plays both stretches: it starts at 10:00, is done at 11:00, comes back at the reopen and is done again at 12:30.
One issue reaches done, since the measure counts issues and not the times they finish.
It is in flight for the hour and the half hour, so `inFlight.hours` is 1.5, the maximum is 1 and the average is 0.375, and it holds a slot in a turn throughout, 1.5 slot-hours.
The hour it stood outside the workflow is no wait in the line: its second start came at the reopen itself, so both line waits are 0.
The record holds the same two stretches, so the record's scorecard is the run's.
The record and the run read the exit of each stretch separately: a daemon leave or move to done supplies it, with Dispatch's exit used only where that stretch has neither.
An exit logged for one stretch does not hide a Dispatch-only exit of another.
Both exits in this fixture have daemon leaves, so these values stay unchanged.

## turns-working-and-idle

ACME-1 reaches the line at 10:00, implements for an hour, and the record shows its testing from 12:00 to 12:30.
The run starts the implementing at 10:00 and the testing at its recorded offset of two hours, so the issue holds its slot from 10:00 to 12:30 and is done then.
It is in flight for two and a half hours, so `inFlight.hours` is 2.5, the maximum is 1 and the average is 0.625.
Its workers are in a turn for the hour of implementing and the half hour of testing, so `slotHours.inTurn` is 1.5, and the hour between them is a slot held with no worker in a turn, so `slotHours.noTurn` is 1.
Its second start waited the hour from the end of the implementing to 12:00, so `lineWait.return` is 60 minutes.
The record shows the same slot and the same two turns, so the record's scorecard is the run's.

## review-send-back-and-failed-test

ACME-1 reaches the line at 10:00 and the record shows seven half-hour segments back to back: implementing, testing, implementing, testing, reviewing, implementing and reviewing, to 13:30.
Two moves back carry a cause: the testing failed at 11:00, which sends the work back to implementing, and the review asked for changes at 12:30.
The run plays the work at its recorded times and the issue is done at 13:30.
It is in flight for three and a half hours, holding a slot in a turn throughout, so `inFlight.hours` and `slotHours.inTurn` are both 3.5 and the average in flight is 0.875.
The failed test's round runs from the move at 11:00 to the issue's return into testing at 11:30, so `loops[test_failed]` is one round of half an hour.
The review's round runs from the move at 12:30 to the return into reviewing at 13:00, so `loops[review_changes]` is one round of half an hour.
The record shows the same moves, so the record's scorecard is the run's.

## merge-queue

ACME-1 and ACME-2 each implement for half an hour from 10:00 and then merge for half an hour; the record shows the pull request 10 entering the queue at 10:40 and 20 entering at 10:45, and the pull request 30 of another project entering at 11:30 and merging at 11:45.
The record's merge groups give each group's length: ten minutes for 10, which failed, and ten minutes for each of the two groups of 20, which passed.
Under `github-queue` the queue builds 10's group ten seconds after it enters, at 10:40:10, and 20's ten seconds after it enters, at 10:45:10, on the group of 10 ahead of it.
10's group ends at 10:50:10 and failed, so 10 leaves the queue there with the cause `failed-checks`, which is a removal of 10 minutes and 10 seconds, and the group of 20, built on it, is taken back.
The queue builds 20's group again twenty seconds later, at 10:50:30; it is a group the queue built again, so `queue[acme/repo-1].rebuiltGroups` is 1.
That group ends at 11:00:30 and passes, and 20 merges thirteen and a half seconds later, at 11:00:43.5, a stay of 15 minutes and 43.5 seconds.
The other project's entry stays as the record gives it, from 11:30 to 11:45, fifteen minutes, so the two merges give a median of 15.3625 minutes and a 90th percentile of 15.725.
ACME-1's merging work ends at 11:00 and its pull request has left, but no event closes or parks the issue.
So ACME-1 stays unfinished through 14:00.
ACME-2's work ends at 11:00, and its pull request merges at 11:00:43.5.
That merge is the last obligation of ACME-2, and the record shows no time between its merge and its close, so the merge closes it.
Thus `done` is 1 and `workLeft` is 1.
The hours in flight are 4 for ACME-1 and 1 hour 43.5 seconds for ACME-2.
That is 5.012083333333334 hours, with an average of 1.2530208333333334 and a maximum of 2.
Each holds a slot in a turn for its half hour of implementing, so `slotHours.inTurn` is 1.
ACME-1 stands past its review without a slot for 3.5 hours, and ACME-2 for half an hour and 43.5 seconds.
That is 4.012083333333333 hours, with an average of 1.0030208333333333 and a maximum of 2.
After their work ends at 11:00, both wait without a turn or a slot until ACME-2 merges at 11:00:43.5; ACME-1 then waits alone to 14:00.
Both remain in merging, past their review, so reading (a) counts those stretches apart: `waitOnlyForSlot` has an average, a maximum and total hours of 0.
Neither issue has an approving-review binding in the simulated `main` run, so neither requires a slot in merging: `waitingPods.hours` changes from 643.5/3600 = 0.17875 to 0.
The excluded pod-bearing stints are ACME-1 from 11:00 to 11:10 and ACME-2 from 11:00 to 11:00:43.5.
Under `github-queue+build=1+merge=1` the queue builds one group at a time: 20 gets no group while 10's runs, and when 10 fails at 10:50:10 there is no group of 20 to take back, so the queue builds its first group ten seconds later, at 10:50:20, and no group is built again.
That group ends at 11:00:20 and 20 merges at 11:00:33.5, a stay of 15 minutes and 33.5 seconds, so the median of the two merges is 15.279166666666667 and the 90th percentile 15.558333333333334.
ACME-2 is done ten seconds earlier.
ACME-1 stays unfinished.
The hours in flight are 4 + 1 + 33.5/3600 = 5.009305555555556.
The hours past review without a slot are 3.5 + 0.5 + 33.5/3600 = 4.009305555555556.
With one build slot the excluded pod-bearing stints are ACME-1 from 11:00 to 11:10 and ACME-2 from 11:00 to 11:00:33.5.
Both remain unbound in merging, so `waitingPods.hours` changes from 633.5/3600 = 0.17597222222222222 to 0.
ACME-1's slotless stretch from 11:00 to 14:00 and ACME-2's from 11:00 to 11:00:33.5 remain in merging, so reading (a) counts them apart and `waitOnlyForSlot` is 0 in all three numbers.
Each average is the hours divided by four.
The terminal-state repair changed these run values.
Before it, finite observed work and a failed queue removal counted as a successful close.
No queue event and no value of the record changed.
The record's own stays are 10 minutes for 10, which was removed, and 20 and 15 minutes for the two merges, so its medians are 10 and 17.5 minutes; the record shows ACME-1 still in flight at the window's end, which is one issue of work left, and ACME-2 done at 11:05.
ACME-1's slotless stretch from 11:00 to 14:00 and ACME-2's from 11:00 to 11:05 remain past their review in merging, so the record's `waitOnlyForSlot` is 0 in all three numbers too.

## conflict-kept-as-recorded

ACME-1 reaches the line at 10:00 and the record shows four half-hour segments: implementing, testing, implementing and testing, with a conflict at 11:00 that sends the testing back to implementing.
The daemon's read of the pull request's merge state falls at 10:50, inside the testing, and GitHub answered that the head conflicts.
The run plays the work at its recorded times, so the read falls at 10:50 again, on the same head and against the same commit of the base branch, and the run keeps the record's own answer.
The work the issue stands to run already holds that conflict's loop, so nothing is added and the issue is done at 12:00 as the record shows.
It is in flight for two hours, holding a slot in a turn throughout, so `inFlight.hours` and `slotHours.inTurn` are both 2 and the average in flight is 0.5.
The conflict's round runs from the move at 11:00 to the return into testing at 11:30, so `loops[conflict]` is one round of half an hour.
The record shows the same work, so the record's scorecard is the run's.

## conflict-git-decides

ACME-1 holds the cap's one slot with an hour of implementing from 10:00, and ACME-2's record is the four half-hour segments of a conflict loop from 10:00, with a read at 10:50 that GitHub answered conflicting.
The run takes `main+cap=1`, so ACME-2 starts only at 11:00, and its read moves with its work to 11:50.
By then the base branch has taken the commit `b0000002`, at 11:30, which is not the commit the record's read was against, so the run asks git rather than keeping the record's answer.
That commit changes `b.go` and the head changes `a.go`, so no commit of the base branch since the head's merge base touches it and git's answer is a clean merge.
A clean answer drops the loop the record held: the send-back, the rework and the segment the issue returned in are no work of the run, so `loops[conflict]` is 0.
ACME-2 runs its implementing and its testing back to back from 11:00 and is done at 12:00.
Each issue is in flight for an hour, so `inFlight.hours` is 2, the maximum is 1 and the average is 0.5, and both hold their slots in a turn throughout.
The first starts waited 0 and 60 minutes, whose median is 30 and whose 90th percentile is 60.
The record ran under the cap of two: both issues started at 10:00, so its hours in flight are 3 with a maximum of 2, its slot-hours in a turn are 3, and its conflict loop is one round of half an hour.

## conflict-model-decides

ACME-1's record holds a conflict loop of four quarter-hour segments from 10:00: implementing, testing, a conflict back to implementing at 10:30, and testing again from 10:45.
That is the window's one recorded stretch and it conflicted, so the model fitted on the window's own record gives a chance of one, and it is the one loop a decision can draw the work it adds from.
ACME-2's record holds half an hour of implementing and half an hour of testing from 10:00, with a read of its pull request's merge state at 10:50 that GitHub answered clean, against the commit `b0000001`.
The window holds no reading of that pull request's head and no commit of the base branch, so git can answer nothing, and the recorded base is not the base the run stands at, so the record's own answer is not kept: the window's model decides, and its chance of one makes it a conflict.
The run takes `main+cap=1`: ACME-1 holds the slot from 10:00, runs its four quarter hours and is done at 11:00, and ACME-2 starts then.
ACME-2's read falls twenty minutes into its testing, at 11:50; the daemon's own rule lets the round in testing go on, so the loop waits for the end of that round at 12:00.
The loop drawn is ACME-1's: a quarter of an hour of rework and a quarter of an hour to come back, both in the phase the issue stands in, since the daemon merges the base forward rather than moving the issue back, so no round of a send-back loop opens for it.
ACME-2 works 11:00 to 12:00, then the rework to 12:15 and the return to 12:30, and is done there.
Two issues reach done; the hours in flight are 1 and 1.5, so `inFlight.hours` is 2.5 and the average is 0.625, and they never stand in flight together, so the maximum is 1.
Both hold a slot with a worker in a turn throughout, so `slotHours.inTurn` is 2.5.
The first starts waited 0 and 60 minutes, whose median is 30 and whose 90th percentile is 60.
ACME-1's own recorded loop is one round of a quarter of an hour, from the move at 10:30 to its return into testing at 10:45.
ACME-1 now has an explicit successful leave at 11:00.
A run needs that close to count ACME-1 as done.
In the record each of the two issues is in flight for one hour.
So `done` is 2, `workLeft` is 0, and `inFlight.hours` is 2, with an average of 0.5 and a maximum of 2.
The fixture still shows ACME-1's slot open after its leave.
The record counts each slot over its own span, so the two slot-hours in a turn and the three with none do not change.
Before the fixture had that close, the record kept ACME-1 in flight through 14:00.
That gave five hours in flight, an average of 1.25, one issue done and one issue of work left.

## conflict-moved-past-a-push

ACME-1 holds the cap's one slot with an hour of implementing from 10:00, and ACME-2's record is the four half-hour segments of a conflict loop from 10:00, with a read at 10:50 that GitHub answered conflicting against the commit `b0000001`.
ACME-2's pull request stands on the head `h0000002` from 10:00, and its implementer pushes `h0000003` at 11:20, inside the rework the conflict caused; the base branch takes the commit `b0000002` at 11:30, which changes a path both heads change.
git's verdict of `h0000002` against `b0000002` is a conflict, and of `h0000003` against it a clean merge, which is why the record's own work ends at 12:00.
The run takes `main+cap=1`, so ACME-2 starts only at 11:00, and its read moves with its work to 11:50, past the push at 11:20.
By then the base branch stands at `b0000002`, which is not the commit the record's read was against, so the run asks git rather than keeping the record's answer.
The head it asks of is the read's own, `h0000002`, and not `h0000003`, which is the head the record shows at 11:50: only the base follows the run's clock.
git's answer is a conflict, and the work the issue stands to run already holds that conflict's loop, so nothing is added: ACME-2 reworks from 12:00 to 12:30, returns into testing to 13:00 and is done there.
Had the run read the head the record shows at its own moment, git's verdict of `h0000003` would have been clean, the loop would have been dropped and ACME-2 would have been done at 12:00 with no round.
Two issues reach done; the hours in flight are 1 for ACME-1 and 2 for ACME-2, so `inFlight.hours` is 3 and the average is 0.75, and they never stand in flight together, so the maximum is 1.
Both hold a slot with a worker in a turn throughout, so `slotHours.inTurn` is 3.
The first starts waited 0 and 60 minutes, whose median is 30 and whose 90th percentile is 60.
The conflict's round runs from the move at 12:00 to the return into testing at 12:30, so `loops[conflict]` is one round of half an hour.
The record ran under the cap of two: both issues started at 10:00, so its hours in flight are the same 3 with a maximum of 2, its slot-hours in a turn are 3, and its own conflict round, from 11:00 to 11:30, is one round of half an hour.

## conflict-reads-built

The log of this window holds no read of a pull request's merge state, as the log of every window recorded before the daemon's line for it does, so its reader built one read at the end of each stretch of work in which a head could conflict with its base.
ACME-1 holds the cap's one slot with an hour of implementing from 10:00.
ACME-2 implements from 10:00 to 10:30 and tests to 11:00, where a conflict sends it back to implementing; its implementer's turn starts a quarter of an hour later, implementing from 11:15 to 11:45, and it tests again to 12:15 and leaves there.
Its pull request 20 stands on the head `h0000002` from 10:00; the base branch holds `b0000001`, the head's merge base, and takes `b0000002` at 11:30, which changes a path the head does not.
ACME-2 works two stretches past implementing: the first opened when it entered testing at 10:30 and the conflict ended it at 11:00, and the second opened at 11:45 and the move to done ended it at 12:15.
So the reader built two reads of 20's head, each marked as one it built: at 11:00 against `b0000001`, answered conflicting, since that stretch ended in a conflict, and at 12:15 against `b0000002`, answered mergeable.
The run takes `main+cap=1`, so ACME-2 starts at 11:00 and its work moves an hour: implementing 11:00 to 11:30 and testing 11:30 to 12:00.
The first built read stands at the move that ended its stretch, so it falls at 12:00, between two pieces of the issue's work, and the base stands at `b0000002` there, which the record's read was not against, so git decides.
The head changes `a.go` and `b0000002` changes `b.go`, so no commit the base took since the head's merge base touches the head and git's merge is clean.
A clean answer drops the loop the record held: the send-back, the rework and the segment the issue returned in are no work of the run, so `loops[conflict]` is 0 and ACME-2 is done at 12:00.
The second built read stands inside the work that drop took away, so the run never reaches it: of the two reads the reader built, the run answers one, and it counts that one apart from the reads the daemon's log holds, of which this window has none.
Two issues reach done; each is in flight for an hour, so `inFlight.hours` is 2, the maximum is 1 and the average is 0.5, and both hold their slots in a turn throughout.
The first starts waited 0 and 60 minutes, whose median is 30 and whose 90th percentile is 60.
The record ran under the cap of two: ACME-1 is in flight for an hour and ACME-2 from 10:00 to 12:15, so its hours in flight are 3.25 with a maximum of 2 and an average of 0.8125.
ACME-2 holds its slot through the whole of that stretch and runs a turn for two hours of it, so the record's slot-hours are 3 in a turn and the quarter hour from 11:00 to 11:15 is a slot held with no turn.
Its conflict round runs from the move at 11:00 to its return into testing at 11:45, so the record's `loops[conflict]` is one round of three quarters of an hour, and the start at 11:15 waited the quarter hour the turn took to begin, so the record's later starts of 0, 15 and 0 minutes give a median of 0 and a 90th percentile of 15.

## conflict-two-heads

ACME-1 and ACME-2 each implement for half an hour from 10:00 and merge for twenty minutes; their pull requests 10 and 20 enter the queue at 10:40 and 10:45, and git's verdict of merging their two heads is a conflict.
Under `github-queue+build=2` GitHub's queue asks no such question: it builds a group of 20 on the group of 10 ahead of it and the groups' checks answer for it.
10's group runs from 10:40:10 for the recorded ten minutes, passes at 10:50:10 and merges at 10:50:23.5; 20's runs from 10:45:10, passes at 10:55:10 and merges at 10:55:23.5.
Each stay is ten minutes and 23.5 seconds, so the merges' median and 90th percentile are both 10.391666666666667 minutes.
Each issue's merging work ends at 10:50 and each waits for its pull request, so ACME-1 is done at 10:50:23.5 and ACME-2 at 10:55:23.5.
Their hours in flight are 50 minutes 23.5 seconds and 55 minutes 23.5 seconds, so `inFlight.hours` is 1.7630555555555554; both stand in flight throughout, so the maximum is 2.
Each holds a slot in a turn for its half hour of implementing, so `slotHours.inTurn` is 1, and each stands past its review with no slot from 10:30 to its done, 0.7630555555555556 hours in all.
Each runs no turn and holds no slot from 10:50 to its done, still in merging and past its review, so reading (a) counts those stretches apart and `waitOnlyForSlot` is 0 in all three numbers.
Neither issue has a simulated approval binding, so both are slot-exempt in merging.
The pod-bearing stints from 10:50 to 10:50:23.5 and to 10:55:23.5 contribute no admission demand, changing `waitingPods.hours` from (23.5 + 323.5)/3600 = 0.09638888888888889 to 0.
Under `merge-window+build=2` the window asks git's verdict before it lets a pull request in: at 10:45, 10 stands in the queue, which makes it ready, and it ranks above 20, so 20 is held out.
20 enters when 10 merges, at 10:50:23.5, its group runs from 10:50:33.5 to 11:00:33.5 and it merges at 11:00:47, so ACME-2 is done then.
Its stay is again ten minutes and 23.5 seconds, measured from the entry the window delayed, so the queue's medians do not move; what moves is ACME-2's time in flight, 1 hour 47 seconds, which takes `inFlight.hours` to 1.8529166666666668.
ACME-1's slotless stretch from 10:50 to 10:50:23.5 and ACME-2's from 10:50 to 11:00:47 remain in merging, so reading (a) counts them apart and all three `waitOnlyForSlot` numbers stay at 0.
With the merge window, ACME-2's pod stands only to 11:00, ten minutes after its merger's turn ends.
ACME-1's 23.5 seconds and ACME-2's ten minutes are still unbound merging work, so `waitingPods.hours` changes from 623.5/3600 = 0.17319444444444443 to 0.
The record shows each stay as ten minutes and each issue done when its own pull request merged, so its hours in flight are 1.75.
ACME-2's five minutes without a turn from 10:50 to 10:55 are in merging, so reading (a) counts them apart and the record's three `waitOnlyForSlot` numbers are 0; `waitingPods.hours` stays at 5/60 = 0.08333333333333333.
The record's 5/60 waiting-pod hours stay unchanged: it names `main` but records no binding or owed-start state, so the five-minute stint is conservatively counted and exposed under R3.

## conflict-no-path-in-common

ACME-1 and ACME-2 each implement for half an hour from 10:00 and merge for twenty minutes; their pull requests 10 and 20 enter the queue at 10:40 and 10:45, as in `conflict-two-heads`, and 10's head changes `a.go` while 20's changes `b.go`.
The window holds no verdict of that pair: the collection merges two heads that share a path and reads the paths of the rest, so a pair with no path in common is one git never had to merge.
ACME-3 holds a third slot with four ten-minute segments from 10:00 — implementing, testing, a conflict back to implementing at 10:20, and testing again from 10:30 — and is done at 10:40; it has no pull request of its own.
That is the window's one recorded stretch and it conflicted, so the model fitted on the window's own record gives a chance of one: a question sent to the model would be answered a conflict.
Under `github-queue+build=2` the queue asks no question of the pair: 10's group runs from 10:40:10 to 10:50:10 and it merges at 10:50:23.5, and 20's runs from 10:45:10 on the group of 10 ahead of it, passes at 10:55:10 and merges at 10:55:23.5.
Under `merge-window+build=2` the window does ask, at 10:45, where 10 stands in the queue, which makes it ready, and ranks above 20: git read the paths of both heads and they change no path in common, so merging the one adds no conflict to the other and 20 goes in at its own moment.
The two runs therefore give the same measures, which is the window's point: had the question fallen to the model, its chance of one would have held 20 out until 10 merged, as in `conflict-two-heads`.
Three issues reach done: ACME-1 at 10:50:23.5, ACME-2 at 10:55:23.5 and ACME-3 at 10:40.
The hours in flight are 50 minutes 23.5 seconds, 55 minutes 23.5 seconds and 40 minutes, so `inFlight.hours` is 2.4297222222222224 and the average is 0.6074305555555556; all three stand in flight from 10:00 to 10:40, so the maximum is 3.
ACME-1 and ACME-2 each hold a slot in a turn for their half hour of implementing and ACME-3 for its forty minutes, so `slotHours.inTurn` is 1.6666666666666665.
ACME-1 and ACME-2 each stand past their review with no slot from 10:30 to their done, 0.7630555555555556 hours in all.
Their slotless stretches with no turn from 10:50 to 10:50:23.5 and 10:55:23.5 remain in merging, so reading (a) counts them apart and `waitOnlyForSlot` is 0 in all three numbers.
Neither has a simulated approval binding, so both are slot-exempt and `waitingPods.hours` changes from (23.5 + 323.5)/3600 = 0.09638888888888889 to 0 under both merge rules.
ACME-3's slot comes back at 10:40, before either of the others begins to wait, so no pair of a holder and a waiter ever stands and `priorityTaken` is 0 in every order.
ACME-3's conflict round runs from the move at 10:20 to its return into testing at 10:30, so `loops[conflict]` is one round of 0.16666666666666666 hours.
The record shows each stay as ten minutes and each issue done when its own pull request merged: 2.4166666666666665 hours in flight with a maximum of 3, the same slot-hours in a turn, and 0.75 hours past the review with no slot.
ACME-2's five minutes without a turn from 10:50 to 10:55 remain in merging, so reading (a) counts them apart and the record's three `waitOnlyForSlot` numbers are 0; `waitingPods.hours` stays at 5/60 = 0.08333333333333333.

## merge-window

The record of this window ran under a cap of one.
ACME-1, at P1 and board rank `a0`, takes that slot at 10:00, implements for half an hour and merges to 11:20; a person approved its head `h0000001` at 10:35, and its pull request 10 enters the queue at 11:10 and merges at 11:20.
ACME-2, at P1 and board rank `a1`, reaches the line at 10:00 and waits for the slot ACME-1 gives back at 10:30, when its merging begins; it implements 10:30 to 11:00 and merges to 11:20.
Its pull request 20 is opened at 10:35 on the head `h0000002`, its implementer pushes `h0000004` at 11:10, and 20 asks to enter the queue at 11:15 and merges at 11:25.
git's verdict of merging 10's head with 20's later head `h0000004` is a conflict, and with its earlier head `h0000002` a clean merge.
The run takes `main+cap=2`, so both start at 10:00 and ACME-2's work moves half an hour earlier than the record: implementing 10:00 to 10:30 and merging 10:30 to 10:50, with ACME-1's work the record's own.
20 asks to enter a quarter of an hour into its merging, where the record put it a quarter of an hour into its own, so its entry falls at 10:45.
At 10:45 the merge window reads 10 as ready, since an approval stands on its head, and above 20 in the delivery order, so it asks git's verdict of the two heads although 10 stands in no queue yet.
Each head is the one that pull request's own work has reached: ACME-2's work stands at 11:15 of the record, which is past the push of `h0000004` at 11:10, so 20's head is `h0000004` and not `h0000002`, the head the record shows at the run's own moment of 10:45.
That pair is a conflict, so 20 is held out; had the run read the head of the run's own moment, git's merge of `h0000001` with `h0000002` is clean and 20 would have gone in at 10:45.
10 enters at 11:10, its group runs from 11:10:10 to 11:20:10 and it merges at 11:20:23.5, which ends ACME-1 and lets 20 in.
20's group runs from 11:20:33.5 to 11:30:33.5 and it merges at 11:30:47, which ends ACME-2.
Each stay is ten minutes and 23.5 seconds, so the merges' median and 90th percentile are 10.391666666666667 minutes.
The hours in flight are 1 hour 20 minutes 23.5 seconds and 1 hour 30 minutes 47 seconds, so `inFlight.hours` is 2.8529166666666668 and both stand in flight throughout, a maximum of 2.
Each holds a slot in a turn for its half hour of implementing, so `slotHours.inTurn` is 1, and each stands past its review with no slot from 10:30 to its done, 1.8529166666666668 hours in all.
ACME-1 runs no turn from 11:20 to 11:20:23.5 and ACME-2 from 10:50 to 11:30:47, each still in merging past its review, so reading (a) counts those stretches apart and `waitOnlyForSlot` is 0 in all three numbers.
Neither issue has a simulated approving-review binding: a person's head approval makes a pull request ready for the merge window, not bound by a reviewer-completed segment.
The pod-bearing stints, ACME-1 from 11:20 to 11:20:23.5 and ACME-2 from 10:50 to 11:00, are both unbound merging work.
Thus `waitingPods.hours` changes from (23.5 + 600)/3600 = 0.17319444444444443 to 0.
Both issues are P1 and reached the line at 10:00, so `urgent.P1.issues` is 2 and their times to done, 80.39166666666667 and 90.78333333333333 minutes, give a median of 85.5875 and a 90th percentile of 90.78333333333333.
In the record ACME-1 is in flight from 10:00 to 11:20 and ACME-2 from 10:30 to 11:25, so its hours in flight are 2.25 with a maximum of 2; each holds a slot in a turn for its half hour of implementing, so its slot-hours in a turn are 1.
ACME-1 stands past its review with no slot from 10:30 to 11:20 and ACME-2 from 11:00 to 11:25, 1.25 hours in all, and ACME-2 runs no turn and holds no slot for the five minutes from 11:20 to its leave, all of it with a pod.
Those five minutes remain in merging past the review, so reading (a) counts them apart and the record's three `waitOnlyForSlot` numbers are 0; `waitingPods.hours` stays at 5/60 = 0.08333333333333333.
The record's stays are ten minutes each; ACME-2 waited half an hour in the line for its first start, so the record's first starts of 0 and 30 minutes give a median of 15 and a 90th percentile of 30, which are the waits for a slot of its two P1 issues too, and their times to done, 80 and 85 minutes, give a median of 82.5 and a 90th percentile of 85.

## board-rank-alone

ACME-1, at P3 and board rank `a0`, holds the cap's one slot with an hour of implementing from 10:00.
ACME-2, at P1 and board rank `c0`, and ACME-3, at P2 and board rank `b0`, both reach the line at 10:30 and wait for that slot.
Under `priority-first` the band decides and ACME-2 goes first: it starts at 11:00 and is done at 11:30, and ACME-3 follows to 12:00.
Under `board-rank-alone` the board's place decides apart from priority and ACME-3 goes first, at 11:00, with ACME-2 following at 11:30.
Either way three issues reach done, two hours of work are in flight one at a time, so `inFlight.hours` is 2 with a maximum of 1 and an average of 0.5, and every slot is held in a turn.
The three first starts waited 0, 30 and 60 minutes under either order, so their median is 30 and their 90th percentile is 60.
What the order moves is the wait of the P1 issue: under `priority-first` ACME-2 waits 30 minutes for its slot and 60 to done, and under `board-rank-alone` it waits 60 and 90.
The record is the run under `priority-first`, the order the daemon's line ran, so the record's scorecard is that run's.

## both-orders

ACME-1, at P2 and board rank `a0`, implements for half an hour from 10:00, is accepted from 10:30, is sent back at 11:00, implements again from 11:30 and is accepted again from 12:00.
ACME-2, at P0 and board rank `b0`, reaches the line at 11:00 and implements for an hour.
The window was recorded under `legion-v20.42.5`, which keeps no slot past the review: ACME-1 gives its slot back at 10:30 when its acceptance begins and takes one again for each implementing round.
The run under that rule and the `rank` order: ACME-1 implements 10:00 to 10:30 with a slot, is accepted 10:30 to 11:00 with none, waits from 11:00 for the slot ACME-2 took at 11:00, starts again at 12:00 and is accepted again 12:30 to 13:00.
ACME-2 is done at 12:00 and ACME-1 at 13:00.
The hours in flight are three for ACME-1 and one for ACME-2, so `inFlight.hours` is 4, the average is 1 and the maximum is 2.
Slots are held in a turn for half an hour by ACME-1 before its acceptance, half an hour after it comes back and one hour by ACME-2, two in all.
ACME-1 stands past its review with no slot for the two half hours of acceptance, so `pastReview.notHolding.hours` is 1, and it waits only for a slot from 11:00 to 12:00, an hour.
Its pod stands to 11:10, ten minutes after the turn of its first acceptance ends, so `waitingPods.hours` is 10/60 = 0.16666666666666666 in both runs; it was 1 while a run gave every issue in flight a pod.
Its later starts waited 0, 60 and 0 minutes, whose median is 0 and whose 90th percentile is 60, and the send-back's round runs from the move at 11:00 to its return into accepting at 12:30, an hour and a half.
From 11:00 to 12:00 ACME-2 holds the slot and ACME-1 waits for one: in the recorded releases' order the work that came back stands first, so the pair is inverted and `priorityTaken.rank` is 1/4 = 0.25, and in today's banded order the P0 holder stands above the P2 waiter, so `priorityTaken.priorityFirst` is 0.
The run under `priority-first` gives the same work and the same measures, but its own order is the banded one, so `priorityTaken` is 0 while `priorityTaken.rank` stays 0.25.
The record shows ACME-1 waiting only from 11:00 to 11:30 and its later work half an hour earlier: 3.5 hours in flight, half an hour waiting only for a slot, a round of one hour, and an inversion of half an hour, 0.125.

## delivery-rank

ACME-4, at P1 and board rank `d0`, holds the cap's one slot with an hour from 10:00.
ACME-1 at P1 and `c0`, ACME-3 at P1 and `b0`, and ACME-2 at P0 and `a0` all reach the line at 10:30, and ACME-2 waits on ACME-1 through a `blocked_by` link, so it is no candidate while ACME-1 is unfinished.
Under `delivery-rank` an unfinished start prerequisite takes the rank of the work it blocks: ACME-1 stands at ACME-2's P0 and goes before ACME-3, so it starts at 11:00 and is done at 11:30.
ACME-2 is then free, and as a P0 issue the daemon's rule starts it outside the cap, so it and ACME-3 both start at 11:30 and are done at 12:00.
Under `priority-first` ACME-1 keeps its own P1 and ACME-3, at the better board rank, starts at 11:00; ACME-1 follows at 11:30 and ACME-2, freed at 12:00, runs to 12:30.
Four issues reach done either way, two and a half hours of work are in flight, and every slot is held in a turn, so `inFlight.hours` and `slotHours.inTurn` are both 2.5.
Under `delivery-rank` two issues stand in flight at once from 11:30, so the maximum is 2, and the first starts waited 0, 30, 60 and 60 minutes, whose median is 45 and whose 90th percentile is 60.
Under `priority-first` nothing overlaps, so the maximum is 1, and the first starts waited 0, 30, 60 and 90 minutes, whose median is 45 and whose 90th percentile is 90.
The P0 issue waits 60 minutes for its slot and 90 to done under `delivery-rank`, and 90 and 120 under `priority-first`; the three P1 issues wait 0, 30 and 60 minutes for their slots under `delivery-rank` and 0, 30 and 60 under the other, with times to done of 60, 60 and 90 either way, save that `delivery-rank` ends ACME-3 at 12:00 and `priority-first` ends ACME-1 there.
The record is the `delivery-rank` run, so the record's scorecard is that run's.

## signal-holds-a-start

The window records the idle signal over the whole of its four hours, and the rule is `main+signals=ceiling+limit.idle=0.5`.
ACME-1 reaches the line at 10:00, implements for half an hour and holds its slot with no worker in a turn until its testing at 13:00, so it is an idle holder from 10:30 and counts as idle once it has stood so for an hour, from 11:30.
ACME-2, at P0, and ACME-3, with no priority, both reach the line at 12:00.
At that pass the one slot holder is idle, so the idle signal reads 1, which is at or above the limit of 0.5 and holds every start below P0: ACME-3 does not start.
ACME-2 is P0, which the signals never hold, and the daemon's rule starts it outside the cap, so it starts at 12:00 and is done at 12:30.
The signal keeps holding ACME-3 while ACME-1 stands idle, through the pass at 13:00 where ACME-1 takes up its testing, since the pass reads the holders as they stand before it decides.
ACME-1 is done at 13:15 and gives its slot back, which leaves no holder at all and an idle share of 0, so ACME-3 starts at 13:15 and is done at 13:45.
Three issues reach done; the hours in flight are 3.25, 0.5 and 0.5, so `inFlight.hours` is 4.25 and the average is 1.0625, and two stand in flight at once from 12:00 to 12:30, a maximum of 2.
Slots are held in a turn for half an hour and a quarter by ACME-1 and half an hour by each of the others, 1.75 in all, and ACME-1's idle stretch from 10:30 to 13:00 is 2.5 slot-hours with no turn.
The first starts waited 0, 0 and 75 minutes, whose 90th percentile is 75, and ACME-1's second start waited the 150 minutes from the end of its implementing to 13:00.
The P0 issue took its slot at once and was done half an hour later, so `urgent.P0` counts one issue with 30 minutes to done.
The record shows the same three starts, so the record's scorecard is the run's.

## forty-two-more-in-flight

The slowdown factor of R3 is the factor a segment's time takes for 42 more issues in flight than the record had, so one more in flight takes the forty-second root of it.
ACME-1 implements for an hour from 10:00 and ACME-2 for two hours from 11:00, so the record never has more than one issue in flight.
The run under the cap of two starts both at 10:00: ACME-1 begins with one issue in flight, as the record did, and keeps its hour, and ACME-2 begins with two where the record had one.
Its two hours therefore take 2 × 1.6^(1/42) hours, which is 7281024560387 nanoseconds, two hours one minute and 21.024560387 seconds, and it is done at 12:01:21.024560387.
The hours in flight are 1 and 2.0225068223297222, so `inFlight.hours` is 3.0225068223297225, the average is 0.7556267055824306 and the maximum is 2.
Both hold their slots in a turn throughout, so `slotHours.inTurn` is the same 3.0225068223297225.
The same run with no factor keeps ACME-2's two recorded hours, so its hours in flight are 3 and its slot-hours 3, which is the window's second run.
The record ran the two issues one after the other: three hours in flight with a maximum of 1, and first starts of 0 and 60 minutes, whose median is 30 and whose 90th percentile is 60.

## down-span

The daemon is down from 10:00 to 11:00 and comes up then.
ACME-1 and ACME-2 reach the line at 10:00, and the pass of every fact inside the down span holds every start.
Both start at the boot at 11:00 under the cap of two: ACME-1 works its recorded hour to 12:00 and ACME-2 its half hour to 11:30.
Two issues reach done; the hours in flight are 1 and 0.5, so `inFlight.hours` is 1.5, the average is 0.375 and the maximum is 2.
Both hold their slots in a turn throughout, so `slotHours.inTurn` is 1.5.
Each first start waited the hour from 10:00 to 11:00, so the median and the 90th percentile of the first starts are both 60 minutes.
The record shows the same two starts, so the record's scorecard is the run's.

## never-started-work

ACME-1 and ACME-2 each work a recorded hour from 10:00 and are done at 11:00; ACME-3 reaches the line at 10:30 and the record shows no work of it, so it counts in `neverStarted` under every scenario.
Under the scenario `none` ACME-3 keeps no work and never starts: two issues reach done, two hours are in flight with a maximum of two, and two slot-hours are held in a turn.
Under `drawn` ACME-3 takes the recorded work of an issue the record started, drawn by the seed; both candidates ran the same hour of implementing, so the draw gives the same hour whichever it takes and no seed changes a measure.
It starts at its own arrival at 10:30 under the cap of three and is done at 11:30, so three issues reach done, `inFlight.hours` is 3 with a maximum of three between 10:30 and 11:00, and the slot-hours in a turn are 3.
Under `drawn-done` the work is drawn from the issues the record shows finishing, which here are the same two, so the values are the same.
The record itself shows the two issues alone, so its scorecard is the scenario `none`'s.

## scorecard-from-record

This window runs under no rule: `legion-sim score` reads every measure of R4 from the record alone, and the file gives those values.
ACME-1, at P0, implements from 10:00 to 11:00 with a slot and merges from 11:00 to 11:30 with none, its pull request 10 entering the queue at 11:00 and merging at 11:30, and it leaves the workflow at 11:30.
ACME-2, at P1, implements from 10:00 to 10:30 with a slot, waits on ACME-9 from 10:30 to 11:00, waits for a slot from 11:00 to 11:30, tests from 11:30 to 12:00 and leaves then.
ACME-3, at P2, implements from 10:30 to 12:00 with a slot and merges from 12:00 to 12:20; its pull request 11 enters the queue at 12:00 and is removed at 12:20 for a conflict, and the record shows no leave, so it is in flight at the window's end.
ACME-4 and ACME-9 have no recorded work, so `neverStarted` is 2.
ACME-9's Dispatch status moves from `in_progress` to `done` at 11:00, inside the window, and no daemon line shows it.
ACME-9's status never says `todo` and it carries no `legion` label, so it never stands in Legion's line: the window holds it as ACME-2's blocker, and `done` counts only the project's issues that stood in the line.
Two issues reach done: ACME-1 leaves at done at 11:30 and ACME-2 at 12:00, so `done` is 2.
Both stand in flight before they finish, so no issue done did no work in the window, and `doneWithoutWork` is 0.
This file gave `done` as 3 and `doneWithoutWork` as 1 while the record counted every close Dispatch's status history shows: it counted ACME-9's close at 11:00, of an issue that never stood in the line, which no rule can move.
The hours in flight are 1.5, 2 and 3.5, so `inFlight.hours` is 7 and the average is 1.75, and all three stand in flight from 10:30 to 11:30, a maximum of 3.
Slots are held in a turn for one hour by ACME-1, half an hour and half an hour by ACME-2 and an hour and a half by ACME-3, so `slotHours.inTurn` is 3.5 and no slot is held outside a turn.
ACME-2 holds no slot from 10:30 to 11:30 and stands before its review, so `startedWithoutSlot.hours` is 1.
ACME-2 waits only for a slot from 11:00 to 11:30, so `waitOnlyForSlot.hours` is 0.5, its average is 0.125 and its maximum is 1.
ACME-3's slotless stretch without a turn from 12:20 to 14:00 is past its review in merging, so reading (a) counts it apart in `pastReview.notHolding`.
ACME-2 has a pod throughout its half hour of slot-only waiting and its blocked half hour from 10:30, so `waitingPods.hours` stays at 1; ACME-3's pod ended at 12:20.
ACME-1 stands past its review with no slot for half an hour and ACME-3 for the two hours from 12:00, so `pastReview.notHolding.hours` is 2.5.
ACME-2's wait on ACME-9 ended when the blocker finished, so `waits[blocker_done]` is one wait of half an hour.
The pairs of a holder and a waiter stand from 10:30 to 11:30: ACME-2 waits while ACME-1 and ACME-3 hold slots until 11:00 and ACME-3 alone until 11:30.
In the recorded releases' order ACME-2's returned work stands above both, so the share is 1 throughout and `priorityTaken.rank` is 1/4 = 0.25; in today's banded order ACME-2, at P1, stands below the P0 holder and above the P2 one, so the share is 0.5 for the first half hour and 1 for the second, and `priorityTaken.priorityFirst` is 0.75/4 = 0.1875.
The first starts waited 0, 0 and 30 minutes and the later starts 0, 60 and 0, so the 90th percentiles are 30 and 60 minutes.
ACME-1 reached the line at P0 and took a slot at once, and was done 90 minutes later; ACME-2 reached it at P1 and took a slot at once, and was done 120 minutes later.
The queue of `acme/repo-1` shows one merge of 30 minutes and one removal of 20 minutes for a conflict, and the two groups the record holds of the pull request 11 are one group built again.

## rule-judge

This window names no rule in its `expect` section: `recorded-window` reads it in `internal/windowjudge`, whose tests and `legion-sim run --merge recorded-window` judge the canonical evaluator's verdicts at every moment of its replay and find no rule break.
ACME-1 to ACME-3 stand at `in_progress` from 10:00 and never at `todo`, so none reaches Legion's line and no work of theirs runs: the record shows none, and `neverStarted` is 3.
Their board ranks are `a0`, `a1` and `a2`, and the start of ACME-3 waits on ACME-1, which is not done (`blockedBy`).
The fixture records immutable issue creation at `2001-03-04T10:00:00Z` and explicitly records the empty prerequisite sets of ACME-1 and ACME-2.
The replay resolves these raw facts with the live delivery-rank kernel; the rule judge derives its expected ranks independently.
The pull request 10 of ACME-1 enters the queue at 11:00 and merges at 11:10, and 30 of ACME-2 enters at 12:00 and merges at 12:10, each a stay of ten minutes, so the queue's median and 90th percentile to a merge are 10 minutes.
The pull request 11 of ACME-3 stands at 10's head, which it shares with a queued entry from 11:00, and 20, of no issue, stands at a head that git's verdict puts in conflict with 10's.
The record holds no complete read of the repository, so the rule judge names R8's give-way unjudged.
No other measure has a fact, so each stands at 0.

## give-way

This window, like `rule-judge`, names no rule of its own and is read by `recorded-window` in `internal/windowjudge`.
ACME-1 to ACME-3 stand at `in_progress` throughout, so `neverStarted` is 3.
Each issue has a recorded immutable creation time of `2001-03-04T10:00:00Z` and an explicit known-empty prerequisite set.
Their pull requests 10, 20 and 30 enter the queue at 10:20, 10:50 and 11:10 and each merges ten minutes later, so the queue's median and 90th percentile to a merge are 10 minutes.
The repository's `completeReads` fall every ten minutes from 10:00 to 14:00, but for a gap from 10:30 to 11:00.
From the first instant past 10:45 the window has read nothing of the queue and approvals for more than 15 minutes, so it gives way, and 20 asks to enter the queue at 10:50, inside the gap.
The read at 11:00 ends the gap, and the window judges every head again.
No other measure has a fact, so each stands at 0.

## rule-judge-rank

This window, like `rule-judge`, names no rule of its own and is read by `recorded-window` in `internal/windowjudge`.
ACME-1 to ACME-4, all of the project ACME at P1, stand at `in_progress` from 10:00 and never at `todo`, so none reaches Legion's line and no work of theirs runs: the record shows none, and `neverStarted` is 4.
Their board ranks are `a1`, `a2`, `a3` and `a0`, so ACME-4 ranks first, then ACME-1, ACME-2 and ACME-3.
Each issue records creation at `2001-03-04T10:00:00Z` and a known-empty prerequisite set; tests that need missing creation remove that fact explicitly.
The pull requests 10 and 11 of ACME-1 and 20 of ACME-2 stand open at their own heads throughout, and 40 of ACME-4 stands open at its own head from 10:00 and closes unmerged at 10:30.
The pull request 30 of ACME-3 enters the queue at 11:00 and merges at 11:10 by its squash commit `b0000002`, a stay of ten minutes, so the queue's median and 90th percentile to a merge are 10 minutes; its stay is the queue step that has the rule judge judge 10:00 and 10:30 first.
The base commit before `b0000002` on `main` is `b0000001`, so the merge lister reads 30's merge with the parent `b0000001`: at its entry 10, 11 and 20 stand open beside it, three pairs, and the rule judge reads none of them ready, since the record holds no state of a pull request at its head, so each pair stays unjudged and the list is not complete.
The record holds no draft, branch or stack course, so no pull request is known to land alone, and any of them may inherit the rank of an upper layer of its stack (R7); the rule judge bounds that rank by the ranks of the open pull requests.
From 10:30 no open pull request ranks above 10, so a hold of 10 by 11, of its own issue, or by 20, below it on the board of one project and one priority, breaks R3, as the tests of `internal/windowjudge` plant them; at 10:00, while 40 is open, either hold stays unjudged.
The record holds no complete read of the repository, so the rule judge names R8's give-way unjudged.
No other measure has a fact, so each stands at 0.

## recorded-facts

The two synthetic open pull requests have read draft, head-branch, base and stack facts.
Both are based on `main` and are in no native stack.
Alice has write permission at each approval's submission time; Bob has read permission only.
The branch requires `unit` and the commit-status context `deploy`.
Pull request 10 passes both, while 20 has a failed `unit` run.
The second pull request links `OTHERA-1`, whose own project and rank remain readable.
Both issues record creation at `2001-03-04T10:00:00Z` and known-empty prerequisite sets.
Missing optional priority metadata does not make their board rank unread.
The feed and judge tests vary these facts, permissions, reviews, check attempts and unread spans independently.
The evaluator excludes a draft or a pull request with no standing writer approval instead of returning a readiness-refusal verdict.
The fixture records no work segment or queue stay, so `neverStarted` is 2 and every other measure is 0.
It names no simulation rule in `expect`; `internal/windowjudge` exercises the registered observer through its public queue-step API.

## every-recorded-rule

ACME-1 runs four quarter hours from 10:00 — implementing, merging, a conflict back to implementing at 10:30, and merging again — and is done at 11:00.
ACME-2 implements from 10:00 to 10:30 and merges from 10:30, with a read of its pull request's merge state at 10:50 that GitHub answered clean against `b0000001`.
The base branch took the commit `b0000002` at 10:40, which changes a path the head changes, and git's verdict of the head against it is a conflict; the recorded base is not the base the run stands at, so git's verdict decides and the run adds a conflict loop where the record held none.
ACME-3, at P0, reaches the line at 10:05 and works half an hour; the cap of two is full from 10:00, so only a rule that starts a P0 issue outside the cap starts it there.
Under `legion-v19.57.3` a slot is kept in every phase, so ACME-1 and ACME-2 hold the two slots until 11:00 and ACME-3 starts only then, is done at 11:30, and waited 55 minutes for its slot and 85 to done.
That rule answers a conflicting head with red checks, so ACME-2's added loop is a quarter of an hour of implementing and a quarter to come back, and it opens a round of `red_checks_or_conflict`; ACME-1's own recorded round of `conflict` stands beside it.
Every issue holds a slot in a turn for the whole of its work, so `slotHours.inTurn` is 1 + 1.3333333333333333 + 0.5 = 2.8333333333333335, and the merging stretches are 1.0833333333333335 hours past the review with a slot.
Under `legion-v20.42.5` and `legion-v22.14.1` no slot is kept past the review, so ACME-1's slot comes back at 10:15 and ACME-3 starts then, is done at 10:45, and waited 10 minutes for its slot and 40 to done.
`legion-v20.42.5` moves a conflicting head back to implementing: ACME-2's rework is implementing, which holds a slot, and it opens a second round of `conflict`, so the slot-hours in a turn are 0.5 + 0.75 + 0.5 = 1.75 and the hours past the review with no slot are 1.0833333333333335.
`legion-v22.14.1` has its implementer merge the base forward in the phase the issue stands in: the rework is merging, which holds no slot and opens no round, so the slot-hours in a turn are 1.5 and the hours past the review with no slot are 1.3333333333333335.
Under `main` the conflict is answered as under `legion-v22.14.1`, and the P0 issue starts outside the cap at its arrival, so it waits no time for its slot and 30 minutes to done.
In every run three issues reach done and the hours in flight are 1 for ACME-1, 1.3333333333333333 for ACME-2 and 0.5 for ACME-3, so `inFlight.hours` is 2.8333333333333335; the maximum is 2 under `legion-v19.57.3`, where ACME-3 runs after ACME-1 has left, and 3 under the other three.
The record, written under `legion-v20.42.5`, holds no second loop: 2.5 hours in flight with a maximum of 3, 1.5 slot-hours in a turn, one hour past the review with no slot, one round of `conflict` of a quarter of an hour, and a P0 issue that waited 10 minutes for its slot and 40 to done.

## combined-rules

This window runs the candidate of R7: admission by signals, the merge window's order and board rank alone in one run.
ACME-4, at board rank `a0` and no priority, implements from 10:00 to 10:30 and holds its slot idle until its testing at 13:00, so it is an idle holder from 10:30 and counts as idle from 11:30.
ACME-1, at P2 and rank `b0`, implements to 10:30 and merges to 11:20; a person approved its head at 10:35 and its pull request 10 enters the queue at 11:10.
ACME-2, at P1 and rank `c0`, implements to 10:30 and merges to 10:50; its pull request 20 asks to enter at 10:45, and git's verdict of merging the two heads is a conflict.
Board rank alone reads the delivery order by each issue's own board place apart from priority, so ACME-1 ranks above ACME-2 although ACME-2 is the more urgent, and the merge window holds 20 out from 10:45 while 10 is ready and unmerged.
10 enters at 11:10, its group runs ten minutes from 11:10:10 and it merges at 11:20:23.5; 20 enters then, its group runs from 11:20:33.5 and it merges at 11:30:47.
ACME-1's merging work ends at 11:20 and ACME-2's at 10:50, and each waits for its pull request, so they are done at 11:20:23.5 and 11:30:47.
ACME-3 reaches the line at 12:00 with no priority; the one slot holder, ACME-4, has been idle for an hour and a half, so the idle signal reads 1, at or above the limit of 0.5, and holds its start.
ACME-4 is done at 13:15, which leaves no holder and an idle share of 0, so ACME-3 starts at 13:15 and is done at 13:45.
Four issues reach done; the hours in flight are 1.3398611111111112, 1.5130555555555556, 3.25 and 0.5, so `inFlight.hours` is 6.602916666666667, the average is 1.6507291666666667 and three stand in flight at once, a maximum of 3.
Slots are held in a turn for half an hour by each of ACME-1 and ACME-2, half an hour and a quarter by ACME-4 and half an hour by ACME-3, 2.25 in all, and ACME-4's idle stretch is 2.5 slot-hours with no turn.
ACME-1 and ACME-2 stand past their review with no slot from 10:30 to their dones, 1.8529166666666668 hours in all.
Their slotless stretches without turns, ACME-1's from 11:20 to 11:20:23.5 and ACME-2's from 10:50 to 11:30:47, remain in merging past the review.
Reading (a) counts those stretches apart, so `waitOnlyForSlot` is 0 in all three numbers.
Neither merger has a simulated approval binding.
ACME-1's 23.5 pod-bearing seconds and ACME-2's ten pod-bearing minutes are therefore slot-exempt, changing `waitingPods.hours` from 623.5/3600 = 0.17319444444444443 to 0.
ACME-4 holds its slot through both slotless merging stretches, but neither merger demands a slot.
Thus no holder/waiter pair stands: `priorityTaken` and `priorityTaken.rank` stay 0, and `priorityTaken.priorityFirst` changes from 2447/(4*3600) = 0.16993055555555556 to 0.
The excluded union runs from ACME-2's turn ending at 10:50 through its done at 11:30:47; ACME-1's 11:20 to 11:20:23.5 is inside it, so the pair-share integral removes 2447 seconds once, not twice.
The first starts waited 0, 0, 0 and 75 minutes and ACME-4's second start waited the 150 minutes to 13:00, so the 90th percentiles are 75 and 150.
The one P1 issue was done 90.78333333333333 minutes after it reached the line, and the two stays in the queue are ten minutes and 23.5 seconds each.
The record shows each pull request entering and merging at its recorded time: six hours in flight with a maximum of three, 2.25 slot-hours in a turn and 2.5 with none, 1.25 hours past the review with no slot, a P1 issue done 55 minutes after it reached the line, and stays of ten minutes each.
ACME-2's five minutes without a turn from 10:50 to 10:55 remain in merging past the review, so reading (a) counts them apart and the record's three `waitOnlyForSlot` numbers are 0; `waitingPods.hours` stays at 5/60 = 0.08333333333333333.
In the recorded releases' order the one pair of those five minutes is no inversion, since the idle holder's work came back first, and in the banded order it is one, so `priorityTaken.priorityFirst` stays at 0.020833333333333332.

## one-rule-of-each-kind

This window runs one rule of each kind picked by its name, a recorded release's among them: `legion-v19.57.3`, `github-queue+merge=1` and `priority-first`.
ACME-1, at P1, implements from 10:00 to 10:30 and merges to 10:50, its pull request 10 entering the queue at 10:40; ACME-2, at P2, implements for an hour.
Release 19.57.3 keeps a slot in every phase, so ACME-1 holds its slot through its merging, which is half an hour past the review with a slot and no other window's fact.
The queue builds 10's group at 10:40:10, it runs the recorded ten minutes and passes at 10:50:10, and 10 merges thirteen and a half seconds later, at 10:50:23.5, a stay of ten minutes and 23.5 seconds.
ACME-1's merging work ends at 10:50 and its pull request leaves at 10:50:23.5, so it is done then, with 23.5 seconds of its slot held outside a turn.
ACME-2 is done at 11:00.
The hours in flight are 50 minutes 23.5 seconds and one hour, so `inFlight.hours` is 1.8398611111111112 and the average is 0.4599652777777778, with both in flight throughout, a maximum of 2.
The slot-hours are 1.8333333333333335 in a turn and 0.006527777777777778 with none, and the half hour of merging with a slot is 0.33986111111111114 hours past the review while holding one.
The P1 issue was done 50.391666666666666 minutes after it reached the line.
The record shows the pull request merging at 10:50 and the issue leaving then: 1.8333333333333333 hours in flight, the same slot-hours all in a turn, a third of an hour past the review with a slot, a stay of ten minutes and a time to done of 50 minutes.
`TestOneRunTakesARuleOfEachKindInAnyCombination` runs this window under every combination of one registered admission, merge and priority rule, and under the combination of R7 besides.
