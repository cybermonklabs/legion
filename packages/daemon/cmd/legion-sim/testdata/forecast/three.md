# The forecast of three.json

This document shows how well the rule that three.json ran forecasts that window when the window is held out (R5).
The window is the project ACME, from 2001-03-07T08:00:00Z to 2001-03-07T20:00:00Z.
Its file has the sha256 `9701e4c124b5a0c2097f3d2f5321595a1ea7afc772c340804c90bec47c82d4c6`.
The simulator that made this forecast is at the commit `golden`.
The forecast ran on the 3 seeds from 1 to 3.
The admission rule is `legion-v20.42.5`.
The merge rule is `github-queue`.
The priority rule is `rank`.
The merge queue of acme/repo-1 ran with the settings of a version of its ruleset's history, in force from 2001-03-07T08:00:00Z on.
The forecast also ran the window with its recorded lengths and outcomes, which the last value of each row gives.
A row where that run is near the record and the forecast is not points at the models; a row where both are far from the record points at the rule.

## R3: conservative recorded slot demand

Unknown recorded binding state affects 0 issue-hours in this window.
This is assumption-exposure metadata, not an R4 measurement.

## The fit

The models come from these windows, and from no other:

| window | sha256 | project | from | to |
| --- | --- | --- | --- | --- |
| one.json | `becf431e1840c14b42bee2673f42ed4a4387a70431179219c41740ec13358431` | ACME | 2001-03-05T08:00:00Z | 2001-03-05T20:00:00Z |
| two.json | `b9a35b5124d2c92171d2a5b7aef5cbf1be69d0c11fa6174b8045bebcb0900dc4` | ACME | 2001-03-06T08:00:00Z | 2001-03-06T20:00:00Z |

None of them is three.json, the window this forecast is of.
The models were fitted by the simulator at the commit `golden`.

| model | parameter | value |
| --- | --- | --- |
| the work segments | planning ending planner_completed: segments | 2 |
| the work segments | planning: segments | 2 |
| the work segments | planning: mean minutes | 60 |
| the work segments | planning: mean turns a segment | 1 |
| the work segments | planning: the share of its time a worker is in a turn | 1 |
| the work segments | implementing ending implementer_completed: segments | 6 |
| the work segments | implementing: segments | 6 |
| the work segments | implementing: mean minutes | 83.33333333333333 |
| the work segments | implementing: mean turns a segment | 0.6666666666666666 |
| the work segments | implementing: the share of its time a worker is in a turn | 0.84 |
| the work segments | reviewing ending review_approved: segments | 2 |
| the work segments | reviewing ending review_rejected: segments | 2 |
| the work segments | reviewing: segments | 4 |
| the work segments | reviewing: mean minutes | 30 |
| the work segments | reviewing: mean turns a segment | 0 |
| the work segments | reviewing: the share of its time a worker is in a turn | 0 |
| the work segments | merging ending merged: segments | 4 |
| the work segments | merging: segments | 4 |
| the work segments | merging: mean minutes | 35 |
| the work segments | merging: mean turns a segment | 0 |
| the work segments | merging: the share of its time a worker is in a turn | 0 |
| the send-backs | planning: chance | 0 |
| the send-backs | implementing: chance | 0 |
| the send-backs | reviewing by review_changes: chance | 0.5 |
| the send-backs | reviewing by review_changes: the share that moved to implementing | 1 |
| the send-backs | reviewing: chance | 0.5 |
| the send-backs | merging: chance | 0 |
| the checks | acme/repo-1: checks | 4 |
| the checks | acme/repo-1: mean minutes | 13.5 |
| the checks | acme/repo-1: the share that passed | 0.5 |
| the merge queue | acme/repo-1: stays | 6 |
| the merge queue | acme/repo-1: the share that merged | 0.6666666666666666 |
| the merge queue | acme/repo-1: mean minutes of a stay that merged | 18 |
| the merge queue | acme/repo-1: mean minutes of a stay that was removed | 14 |
| the merge queue | acme/repo-1: mean minutes to enter again | 4 |
| the merge queue | acme/repo-1: groups | 2 |
| the merge queue | acme/repo-1: mean minutes of a group's run | 20 |
| the merge queue | acme/repo-1: the share of groups that failed | 0 |
| the merge queue | acme/repo-1: removals by failed-checks | 2 |
| the merge queue of other projects | acme/repo-1: stays | 2 |
| the merge queue of other projects | acme/repo-1: the share that merged | 1 |
| the merge queue of other projects | acme/repo-1: mean minutes of a stay that merged | 40 |
| the merge queue of other projects | acme/repo-1: mean minutes of a stay that was removed | 0 |
| the merge queue of other projects | acme/repo-1: mean minutes to enter again | 0 |
| the merge queue of other projects | acme/repo-1: groups | 0 |
| the merge queue of other projects | acme/repo-1: mean minutes of a group's run | 0 |
| the merge queue of other projects | acme/repo-1: the share of groups that failed | 0 |
| the answers of a person | answers | 2 |
| the answers of a person | mean minutes | 30 |
| the conflicts | stretches | 2 |
| the conflicts | stretches that conflicted | 0 |
| the conflicts | the base term | 0 |
| the conflicts | the term on the merges of the base branch | 0 |
| the conflict loops | loops | 0 |
| the conflict loops | mean minutes | 0 |
| the conflict loops | mean turns a loop | 0 |
| the load of the signals | uncached input tokens for each minute of an issue in flight | 2.380952380952381 |
| the load of the signals | kills for each hour of an issue in flight | 0.047619047619047616 |
| the load of the signals | issue-hours in flight | 42 |

The forecast made 9 draws of a merge group's run and its result, from the 2 runs of a merge group of those windows.
The forecast made 30 draws of a send-back and its cause, from the send-backs of those 16 work segments.
The forecast made 9 draws of a stay in a merge queue and its outcome, from the 8 stays in a merge queue of those windows.
The forecast made 30 draws of a work segment's length and turns, from the 16 work segments of the windows the models were fitted on.
The forecast made 3 draws of the time a person takes to answer, from the 2 answers of a person of those windows.

## The measures

Each row is one measure of R4 over the window.
The error is the forecast mean less the recorded value.
The relative error is the error over the recorded value, with a floor of one unit of the measure, so that measures in different units compare.

| measure | recorded | forecast mean | 95% interval | error | relative error | recorded lengths |
| --- | --- | --- | --- | --- | --- | --- |
| done | 0 | 2 | 2 to 2 | 2 | 2 | 0 |
| doneWithoutWork | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| workLeft | 2 | 0 | 0 to 0 | -2 | 1 | 2 |
| neverStarted | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waitOnlyForSlot.average | 1.375 | 0 | 0 to 0 | -1.375 | 1 | 0 |
| waitOnlyForSlot.max | 2 | 0 | 0 to 0 | -2 | 1 | 0 |
| waitOnlyForSlot.hours | 16.5 | 0 | 0 to 0 | -16.5 | 1 | 0 |
| startedWithoutSlot.average | 1.75 | 0 | 0 to 0 | -1.75 | 1 | 0 |
| startedWithoutSlot.max | 2 | 0 | 0 to 0 | -2 | 1 | 0 |
| startedWithoutSlot.hours | 21 | 0 | 0 to 0 | -21 | 1 | 0 |
| pastReview.holding.average | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| pastReview.holding.max | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| pastReview.holding.hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| pastReview.notHolding.average | 0 | 0.0462962962962963 | 0.041666666666666664 to 0.05555555555555555 | 0.0462962962962963 | 0.0462962962962963 | 1.2777777777777777 |
| pastReview.notHolding.max | 0 | 1 | 1 to 1 | 1 | 1 | 2 |
| pastReview.notHolding.hours | 0 | 0.5555555555555555 | 0.5 to 0.6666666666666666 | 0.5555555555555555 | 0.5555555555555555 | 15.333333333333334 |
| lineWait.firstStart.medianMinutes | 15 | 0 | 0 to 0 | -15 | 1 | 0 |
| lineWait.firstStart.p90Minutes | 30 | 0 | 0 to 0 | -30 | 1 | 0 |
| lineWait.firstStart.cut | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| lineWait.return.medianMinutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| lineWait.return.p90Minutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| lineWait.return.cut | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| priorityTaken | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| priorityTaken.rank | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| priorityTaken.priorityFirst | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[review_changes].rounds | 1 | 2 | 1 to 3 | 1 | 1 | 1 |
| loops[review_changes].hours | 7.5 | 2.611111111111111 | 1.5 to 3.5 | -4.888888888888889 | 0.6518518518518519 | 8 |
| loops[send_back].rounds | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[send_back].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[conflict].rounds | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[conflict].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[test_failed].rounds | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[test_failed].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[queue_drop].rounds | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[queue_drop].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[red_checks_or_conflict].rounds | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[red_checks_or_conflict].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[other_backward].rounds | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| loops[other_backward].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[blocker_done].count | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[blocker_done].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[link_removed].count | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[link_removed].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[children_closed].count | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[children_closed].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[gate_closed].count | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[gate_closed].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[left_workflow].count | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[left_workflow].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[moved_on].count | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[moved_on].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[window_end].count | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| waits[window_end].hours | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| slotHours.inTurn | 0 | 5.666666666666667 | 3.9999999999999996 to 6.5 | 5.666666666666667 | 5.666666666666667 | 4.5 |
| slotHours.noTurn | 0 | 3.2287500000000002 | 1.839861111111111 to 4.839861111111111 | 3.2287500000000002 | 3.2287500000000002 | 1.6666666666666667 |
| inFlight.average | 1.75 | 0.7875810185185185 | 0.7366550925925925 to 0.8477662037037036 | -0.9624189814814815 | 0.5499537037037038 | 1.7916666666666667 |
| inFlight.max | 2 | 2 | 2 to 2 | 0 | 0 | 2 |
| inFlight.hours | 21 | 9.450972222222221 | 8.83986111111111 to 10.173194444444443 | -11.549027777777779 | 0.5499537037037038 | 21.5 |
| urgent.P0.issues | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P0.firstSlot.medianMinutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P0.firstSlot.p90Minutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P0.firstSlot.cut | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P0.done.medianMinutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P0.done.p90Minutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P0.done.cut | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P1.issues | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P1.firstSlot.medianMinutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P1.firstSlot.p90Minutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P1.firstSlot.cut | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P1.done.medianMinutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P1.done.p90Minutes | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| urgent.P1.done.cut | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| queue[acme/repo-1].toMerge.medianMinutes | 28 | 23.66944444444444 | 20.391666666666666 to 30.225 | -4.330555555555559 | 0.15466269841269856 | 30.195833333333336 |
| queue[acme/repo-1].toMerge.p90Minutes | 40 | 40 | 40 to 40 | 0 | 0 | 40 |
| queue[acme/repo-1].toMerge.cut | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| queue[acme/repo-1].toRemoval.medianMinutes | 14 | 0 | 0 to 0 | -14 | 1 | 12.166666666666666 |
| queue[acme/repo-1].toRemoval.p90Minutes | 14 | 0 | 0 to 0 | -14 | 1 | 12.166666666666666 |
| queue[acme/repo-1].toRemoval.cut | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| queue[acme/repo-1].rebuiltGroups | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| queue[acme/repo-1].removals[failed-checks] | 1 | 0 | 0 to 0 | -1 | 1 | 2 |
| queue[acme/repo-1].removals[conflict] | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| queue[acme/repo-1].removals[head-pushed] | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| queue[acme/repo-1].removals[dequeued] | 0 | 0 | 0 to 0 | 0 | 0 | 0 |
| queue[acme/repo-1].removals[unknown] | 0 | 0 | 0 to 0 | 0 | 0 | 0 |

## The five largest errors

| measure | relative error | cause | assumptions of R3 in doubt |
| --- | --- | --- | --- |
| slotHours.inTurn | 5.666666666666667 | the rule's model: the run with the window's recorded lengths and outcomes misses the measure as well | 1, 13, 29 |
| slotHours.noTurn | 3.2287500000000002 | the rule's model: the run with the window's recorded lengths and outcomes misses the measure as well | 1, 13, 29 |
| done | 2 | the work segments: its planning ending planner_completed: segments is 2 on the windows the models were fitted on and 1 on this window | 1, 8, 12, 14, 16, 27, 31 |
| lineWait.firstStart.medianMinutes | 1 | the rule's model: the run with the window's recorded lengths and outcomes misses the measure as well | 7, 10 |
| lineWait.firstStart.p90Minutes | 1 | the rule's model: the run with the window's recorded lengths and outcomes misses the measure as well | 7, 10 |

## The signals

| signal | unit | recorded | forecast | error |
| --- | --- | --- | --- | --- |
| idle | the share of slot-hours with no worker in a turn | 0 | 0.3629678205068153 | 0.3629678205068153 |
| queue | the median minutes a pull request waits to merge | 28 | 23.66944444444444 | -4.330555555555559 |
| provider | uncached input tokens an hour | 250 | 112.51157407407406 | -137.48842592592592 |
| kills | kills an hour | 0.08333333333333333 | 0.037503858024691354 | -0.045829475308641975 |
| approvals | asks opened an hour | 0.08333333333333333 | 0.08333333333333333 | 0 |

## The conflicts by phase

The forecast column is the mean over the seeds the forecast ran.

| phase | recorded | forecast |
| --- | --- | --- |

The forecast's first seed answered 0 reads of a merge state the daemon's log holds and 0 its reader built.

## The reads git could not answer

A forecast draws every conflict from the models (R5).
Of the questions the forecast's first seed answered, these are the ones no run of this window can answer from git: the window holds no verdict of git's for them, so every rule, seed and slowdown sends them to the model.
The lacks column is the reason the window's own collection records for the input it lacks for each, and the last column is what that collection says of it.
Where the collection records none, the lacks column gives what the run's reading of the window's verdicts lacked, and the last column is empty: the verdicts the window holds then answer another question than the run asked.

The forecast's first seed met none: git could answer every question it asked.

## The classifier

The reader gave the cause of 3 removals from GitHub's REST facts.
GitHub's own reasons cover 1 of the removals, and the reader's cause agrees with 1 of them.
