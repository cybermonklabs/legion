# Report: block mm-turnon, the rig cases (INFRA-9512), worker MmVproduction

Status (stopped at the request budget): ProductionObject passes scaled and record, and its control fails it.
Production1 and Production2 ran once, scaled, against a scratch stand-in of the listener helper. Production1
passed. In Production2 every row passed except the object-error row (see decision 6). No record run of (1)/(2) yet
and no control run against them. MmListenerRig's real listener helper is now in my worktree: its files come from
its scratch commit de9e7d26 (= 31bcd028 + its files), and the stub is gone. The stack starts one listener of each
entry, as the helper allows: the rig's own on member 1 and Dispatch's (`NoConsumerGrant`) on member 2. One piece is
still missing: MmTurnon's plan v71 turnon/fanouttest changes (`NewPolicyStore(t, file, stack, release)`,
`Inputs.Stack`/`Rules`, `ScrapeTargetOptions.Stack`, `ScrapeTarget.Query`), in progress in the shared tree.
No commit and no jj/git write in the shared tree.

## Where the file is

`marks_vproduction_live_test.go` is **not** in the shared tree. It called `StartListener`, which does not exist yet,
so markcheck did not compile; I removed the file at about 13:05Z and told Main. Its latest form is in my worktree
`/legion/scratch/tmp/vprod.NOL4/tree`, at local commit **baed3be9181e122fbce4d38090b1f3a51b8fbe50** = 210f0899 +
MmListenerRig's eight files from de9e7d26 + the stub removed + the second listener on `NoConsumerGrant`. Two pushes
of baed3be9 timed out at 240-300 s, so `refs/heads/scratch/INFRA-9512-vproduction` still points at
**210f08992d0e208a2ff6112b87b97e7ca0702b41**. Push baed3be9 first:
`git -C /legion/scratch/tmp/vprod.NOL4/tree push origin baed3be9:refs/heads/scratch/INFRA-9512-vproduction`. If the
pod is replaced first, redo it on 210f0899: take de9e7d26's files and drop the stub, then make the second listener
in `NewTurnOnStack` `ListenerOptions{NoConsumerGrant: true}` on member 2.

The head does not compile at its own base: it needs MmTurnon's new turnon/fanouttest files, copied in once MmTurnon
says they compile against 31bcd028's API.

## Files

- `packages/envoy/internal/fanout/markcheck/marks_vproduction_live_test.go` (new; worktree and 752023c6). It holds
  `TestMarksVProduction1`, `TestMarksVProduction2` and `TestMarksVProductionObject`, with these exported helpers:
  - `FanoutTarget`: fan-out's /metrics plus the stand-in of INFRA-8633's three series.
  - `TurnOnInputs(t, owners...)`, `TurnOnRigOptions(o, in)`, `NewTurnOnStack(t, r, in, opts, fanouts...)` and
    `StartTurnOnStack(t)`.
  - `(*TurnOnStack).Read(t)` and `AwaitPassing(t, what)`.
  - The fault table.
  VCopyC asked for these for CR54 and has the API, but `TurnOnInputs` has since gained its `t` argument.
- `packages/envoy/internal/fanout/controls/mm-vproduction-standin-lag-absent.patch` (new, in the shared tree and in
  752023c6; asked by Main). It makes the stand-in serve no partition lag series, and it must fail
  TestMarksVProduction1. Its hunk targets the file's old line 118: **regenerate it** against the final file (the loop
  `for _, p := range x.f.Owned() {` becomes `x.f.Owned()[:0]`). That stale offset is why MmTurnon saw it not apply;
  the file is also absent from the shared tree.

## The stand-in of INFRA-8633's export (for the handoff note)

`FanoutTarget` stands in, in markcheck test code only, for INFRA-8633's export of these three series:
- `envoy_fanout_standing_marks` (`listenerwire.FanoutStandingMarksSeries`): the count of standing marks from the
  replica's `service.Service.StandingMarks` reader (its `RegisterStandingMark` hook) over the partitions it owns.
  Left out when that reader errs.
- `envoy_fanout_standing_mark_oldest_age_seconds` (`listenerwire.FanoutStandingMarkOldestAgeSeries`): now minus the
  oldest `marked_at` among those marks, and 0 when there are none. Left out together with the count.
- `envoy_fanout_partition_lag_seconds{partition}` (`turnon.PartitionLagSeries`): for each partition the replica
  runs, its owner's `LastOwedRead().Lag(now)`, which is fan-out's own lag reading. Left out while that reading is
  unknown.

If fan-out's own /metrics ever serves one of the three, the test fails, so the stand-in gets deleted. Its control is
`mm-vproduction-standin-lag-absent`.

## Decisions and departures

1. The stand-in above follows Main's choice (a) and its conditions.
2. The stacks run fan-out with `ENVOY_FANOUT_MARKS` off, because the turn-on read and `wait-object` run before the
   setting goes on (spec component 8; Decision 3).
3. The stack for (1) and (2):
   - a rig of 2 partitions with a second owner `second-owner`;
   - stores sized by `turnOnLimits` at L = 100, S = 1, O = 1;
   - fan-out on members 0 and 2, role stand-ins on 0 and 1, listeners on 1 and 2;
   - the marks-on object absent from fan-out's start;
   - a fresh object reader on every read.
4. Each fault in (2) is planted, read once and undone. The stack is then read until it passes (at most 2 min) before
   the next fault. Each row asserts that the report did not pass and that the named check failed naming the fault.
5. The other-account fault runs on a small rig of its own, with envoy_session_ends in MAILBOXES, because a bucket's
   account is fixed when it is made.
6. The object-error row keeps the rig's 503 fault (`fanouttest.MarksObjectFailing`), as MmTurnon asked. At f11ed06c
   that 503 made Cloud Storage's client retry until the binary's deadline (see the run below). VCopyA's
   `marksobject.ReadTimeout` (5 s per read), which is in the shared tree but not in my base snapshot 31bcd028, now
   ends that read, so `object_read` fails instead of hanging. The row therefore needs a base that holds
   ReadTimeout. A 403 variant was in 752023c6 and was reverted in **210f0899**.
7. In TestMarksVProductionObject, the third replica reads through its own reader and stand-in. That reader runs on a
   clock the case moves past `marksobject.AbsentEvery`.

## Scratch commits (`refs/heads/scratch/INFRA-9512-vproduction`)

- `2f6417a3…` = snapshot 31bcd028 + the file + the shared tree's `remote-case.sh`, `turnon/targets.go` and
  `listenerwire/fanout_generated.go` + a listener compile stub.
- `cb61cb1c…` = 2f6417a3 + `mm-vproduction-wait-first-replica` applied.
- `f11ed06c…` = cb61cb1c with the control reversed. Its stub listener serves the private families at 1 (early runs
  only; Main ruled that (1)'s pass must judge real listeners).
- `752023c6…` = f11ed06c + the exported helpers, the 403 row, plan v71 inputs and the stand-in control. It does not
  compile at this base.
- `210f0899…` = 752023c6 with the object-error row back on the rig's 503 fault (decision 6). This is the head. It
  does not compile at this base, and its 503 row needs `marksobject.ReadTimeout` from a newer snapshot.

## Runs

Every run is `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --sh '<cmd>'`.

| Case | Commit | Command | Result |
| --- | --- | --- | --- |
| ProductionObject scaled | 2f6417a3 | `remote-case.sh ProductionObject scaled` | `--- PASS: TestMarksVProductionObject (13.49s)` |
| ProductionObject record | 2f6417a3 | `remote-case.sh ProductionObject` | `--- PASS: TestMarksVProductionObject (13.63s)` |
| Production1 scaled (stub listener) | f11ed06c | `remote-case.sh Production1 scaled` | `--- PASS: TestMarksVProduction1 (4.73s)` |
| Production2 scaled (stub listener) | f11ed06c | `remote-case.sh Production2 scaled` | `--- FAIL: TestMarksVProduction2 (1775.93s)` |

In the Production2 run, 40 of 41 rows passed, each in at most 0.07 s; the two rows that start a stack took 2.67 s and
2.86 s. The one failure was the object-error row: `marks_vproduction_live_test.go:673: the turn-on read: context
deadline exceeded` after 1765.57 s, which is the 503 retry described in decision 6. A newer base with
`marksobject.ReadTimeout` ends that read; the row has not been rerun.

Runner disk: 1.3T free on `/work`. Logs:
- `/legion/scratch/tmp/legion-remote-test-20261225T123335Z-2f6417a323f1-499b.log` (Object);
- `/legion/scratch/tmp/legion-remote-test-20261225T124344Z-f11ed06c7463-8502.log` (P1/P2).

Controls against their cases:

| Control | Form | Case run | First failing line |
| --- | --- | --- | --- |
| `mm-vproduction-wait-first-replica` | control commit cb61cb1c | `remote-case.sh ProductionObject` (record) | `marks_vproduction_live_test.go:799: WaitObject at its deadline answered <nil>; want it to name hub-a-fanout-2:8090 alone, reading 0`; `--- FAIL: TestMarksVProductionObject (3.76s)` |

## Where to resume

1. When MmTurnon says its changes compile, copy its turnon/fanouttest files into the worktree. Then add the new (2)
   rows, using the check names and details in its judge.go:
   - disabled policy;
   - wrong severity (`p.Severity = "WARNING"`);
   - a second condition;
   - a query, duration or interval off the declared form;
   - a selector answering no series in the stack.
   Their controls with TestMarksVProduction2 as the second test: `mm-vproduction-severity-ignored`,
   `-policy-form-ignored`, `-selector-no-series-passes`.
2. When MmListenerRig says `StartListener` compiles, drop `zz_listener_stub_live_test.go` and copy in listener.go
   and its fanouttest callout row. Check whether it adds a wait for the private families reading 1; `AwaitPassing`
   already polls. Then vet once through podgo.sh (in the worktree, never the shared tree's fan-out packages), and put
   the file back in the shared tree only once the shared tree compiles.
   - Base: Main's rule (INFRA-9901 round 1 landed in the shared tree, which no longer compiles until MmRecords9901
     adapts it) is to keep basing remote commits on snapshot 31bcd028 until Main sends a new snapshot. Don't fix
     those compile errors.
   - On 31bcd028 the 503 object-error row needs `marksobject.ReadTimeout`. Either take the new snapshot once it
     comes, or copy `internal/fanout/marksobject/marksobject.go` from the shared tree into the worktree, if it builds
     against the old API.
3. Regenerate `mm-vproduction-standin-lag-absent.patch` against the final file.
4. Run Production1 and Production2 scaled, then record. Then run each control against its case: either in-job
   (`git apply`, `git diff --stat`, the case's `--- FAIL:` line, `git apply -R`), or one control commit each.
   - Against Production1: `404-present`, `object-name-other`, `off-fails`, `off-names-owner`,
     `standin-lag-absent`.
   - Against Production2: `fanout-only`, `listener-series-ignored`, `skip-capture`, `skip-end-reader`,
     `values-only`, `severity-ignored`, `policy-form-ignored`, `selector-no-series-passes`.
   - `exit-zero-on-fail` names no case, but it fails every row of Production2.
   - The headers of `in-cluster` and `dns` name fanoutcmd's TestMarksVProduction3 and TestMarksVProduction4, which
     run in the pod.
