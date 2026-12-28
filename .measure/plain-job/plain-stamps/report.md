# The first version of a long document: stamps and locks

PostgreSQL 18.7, schema `20261227153701`, in the pod. The pod runs at its CPU limit: a loop that touches no table loses about half of its time to pauses of up to 60 ms (`second-projects/stamp/stalls.py`). So only medians of single rows and shares count here, and no sum of a whole run.

## Where the time went

**`graph_tuples_row_security_stamp()`, 225 µs a row on the cluster.** One row of a block took, in the pod, 484 µs (a value), 717 µs (a link to the document) or 668 µs (a link to an issue).

- Two thirds of a value's time was one statement of many subqueries that puts the keys together, whatever the row names: 248 of 376 µs, each statement timed alone.
- The rest was the reads: each source came as a lock, and then a read with several aggregates over a materialized set.
- Neither the policies nor repeated planning is a cause.

**`dispatch_lock_graph_inputs`, 36 ms a call on the cluster.** It takes no lock in a loop. It joined each source once for each row of the input, so 6,000 rows that name one document read that document 6,000 times. Ten checks before it read the whole input ten times.

## The form

1. **A short way at the start of the stamp of a link.** It gives a new row its keys where every source that the row names exists once, is filled, holds one project, the same as the others, and has no owner and no second project. At the first doubt it leaves, and today's text judges the row from the start.
2. **Lock and read stay two statements,** in the order of today's text.
3. **The lock function** joins each different pair once, and reads its input once for all ten checks. It has a fixed plan, since a plan for its own arrays copies them into every arm.
4. **The full way is a block of its own.** Its hundred variables cost 15 µs a row to set up, measured alone, and a row of the short way needs none of them.

## Measured

| Median of a row's stamp, pod | Before | Now |
| --- | --- | --- |
| a value (three a block) | 484 µs | 92 µs |
| a link to the document (two) | 717 µs | 271 µs |
| a link to an issue (one) | 668 µs | 197 µs |
| the block's node (one) | 446 µs | 206 µs |
| the block's own link in `block_refs` (one) | about 850 µs | about 170 µs |
| **all eight rows of a block** | **4,850 µs** | **1,390 µs** |

- This is without part 4, which gives another 15 µs a row.
- The rule for second projects alone adds nothing measurable to `block_refs` (746 and 1,120 µs with it, 760 and 926 without).

| Lock function, 1,000 nodes and 6,000 tuples, pod | Before | Now |
| --- | --- | --- |
| median | 470 ms | 128 ms |
| least | 382 ms | 92 ms |

## What the cluster should show

Estimated from the cluster's own times and the shares above; the job has to show it.

| First version | Cluster, before | Estimate | Limit | Aim |
| --- | --- | --- | --- | --- |
| 1,000 blocks | 2,634 ms | about 1,290 ms | 2,000 ms | 1,500 ms |
| 169 blocks | 467 ms | about 240 ms | 500 ms | 250 ms |

Every time here is the median of five rounds, not a p95. The limits are those of `verification-v18.md`, line 83, which asks 500 ms as a p95. So a median under it is a sign and no proof. The aims are ours, and the job does not fail on them.

Without these three stamps and the locks, 153 of the 467 ms remain, and no part of this change makes them less. `main` takes 89 ms in all.

## The keys stay the same

`second-projects/stamp/compare.sh` puts the function with its full way alone beside the function as it is, on copies of each table, and compares every row. A third form marks each row that takes the full way. A fourth leaves the question on second projects out of the short way.

COMPARETABLE

COMPARETEXT

## The job

`measure-job/plain-stamps.sh` with its folder and `measure-job/second-projects/`:

1. It puts the rule for second projects on the tree, if it is not there yet, and times the long document.
2. It puts the form in, and renders until a pass changes nothing.
3. It runs the listed tests.
4. It times again, against `main`. It fails above the approved limits (2,000 and 500 ms), and prints the aims (1,500 and 250 ms) beside them.

It leaves one patch for the rule and one for the form.

## Tests in the pod

PostgreSQL 18.7, 28 December, 02:35 to 03:20. The pod's schema is not rendered with the rule, so some of it can only pass on the cluster.

| Test (`store`) | Result |
| --- | --- |
| `TestEveryStampWithAShortWayIsCompared` | passes |
| `TestEveryStampLocksItsSourcesInTheLockOrder` | passes |
| `TestASourceThatChangesBetweenItsLockAndItsReadGivesItsNewProject` | passes, and so does its control without the lock |
| `TestTheLockFunctionTakesItsRowsInOneOrder` | failed: my list held a message without a node, which the call never names. List corrected, not run again. The same question in SQL (`second-projects/stamp/order.py`): the old and the new function take the same 28 rows in the same order |
| `TestTheShortWayOfAStampGivesTheKeysOfItsFullWay` | no key differed. Five expectations on `graph_nodes` were wrong: a new node takes its keys from the item behind it, not from the node that stands. Corrected, not run again. It also wrote each pair of ends alone, some 10,000 statements for `graph_tuples`; now one insert writes all pairs, and those inserts are checked in SQL. `block_refs` needs the column `target_project_keys`, which the pod lacks |
| `TestAQuotedRowsNewKeyLeavesTheQuotingRowItsWritersKey` | the pod's load ended it (transaction timeout), so it says nothing |

The full way of `graph_nodes` reads neither `visibility` nor `state`, so the short way need not ask about them.
`TestAnOrdinarySaveTakesTheShortWayOfEveryStamp` (`refs`) has not been compiled.
