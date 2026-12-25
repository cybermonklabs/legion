# Report: the marks rig's world start and teardown (RigFast, INFRA-9512)

Status: final change applied to the shared tree in one batch (see "Shared tree"), checks below.
Scratch copy: `/legion/scratch/tmp/impl9512/rigfast.rAEz/repo/packages/envoy` (GOWORK=off). Laps (temporary
`testnats.Lap` lines, never in the shared tree) are kept as `/legion/scratch/tmp/impl9512/rigfast.rAEz/laps.patch`;
raw lap logs `rigfast.rAEz/before-laps.log` (before), `rigfast.rAEz/after2-laps.log` (after, final change),
`rigfast.rAEz/logs/afterlap-fanouttest.log` (the dropped draft).

Scope ruling (Main, this session): option (a) approved: one change in `internal/testnats/cluster.go`, the members'
existing cleanups run concurrently, same bound, same failure report; testnats' own tests and three cluster tests
outside fan-out (internal/bus, cmd/listener, internal/catchup) run before and after. routeSettle left alone unless
its condition can be waited on instead.

## Phase table, before (TestAMarkDuringThePlainStartReconcileKeepsItsCopy, -count=3, -parallel 1, quiet pod, load 0.0)

Seconds per phase; runs 1 / 2 / 3.

| Phase | Run 1 | Run 2 | Run 3 |
| --- | --- | --- | --- |
| users and accounts rendered (nativeaccounts) | 0.007 | 0.001 | 0.001 |
| three members launched, one after another (testnats) | 0.384 | 0.706 | 0.256 |
| meta group ready over settled routes (testnats awaitMeta; 2 s routeSettle) | 2.027 | 2.021 | 2.016 |
| ready connects and reply routes | 0.033 | 0.014 | 0.012 |
| operators connected | 0.011 | 0.061 | 0.015 |
| streams and buckets made through Apply, account by account, one after another, and their copies settled | 1.579 | 2.233 | 2.575 |
| &nbsp;&nbsp;of which the Store account (6 streams) | 0.805 | 1.317 | 1.684 |
| reader durables (presence, positions) | 0.351 | 0.382 | 0.520 |
| end durable and owner lane durable | 0.268 | 0.407 | 0.454 |
| writer, role service, Cipher stand-in | 0.015 | 0.018 | 0.012 |
| heads (envoy_context_records, its consumer, the source) | 0.318 | 0.670 | 0.435 |
| partition durable | 0.313 | 0.231 | 0.188 |
| marks world: wake-key, ends-identity, reconciled, owner connection | 0.042 | 0.071 | 0.027 |
| activation (fan-out connection, pinned dial, scan.Activate) and gate On | 0.327 | 0.445 | 0.270 |
| **world start total** | **5.677** | **7.260** | **6.781** |
| test body | 13.805 | 6.668 | 7.652 |
| teardown: partition stopped | 0.073 | 0.027 | 0.297 |
| teardown: connections, proxy, Cipher stand-in closed | 0.001 | 0.001 | 0.005 |
| teardown: member n3 stopped + its directory removed | 1.721 + 0.369 | 0.575 + 0.042 | 1.637 + 0.272 |
| teardown: member n2 stopped + its directory removed | 1.434 + 0.263 | 0.343 + 0.100 | 1.293 + 0.212 |
| teardown: member n1 stopped + its directory removed | 0.809 + 0.194 | 0.253 + 0.092 | 0.987 + 0.132 |
| **teardown total** | **4.865** | **1.435** | **4.836** |
| test (go test's time) | 24.35 | 15.36 | 19.27 |

Largest costs: the streams made one after another (1.6-2.6 s), the members stopped one after another (1.2-4.5 s),
the fixed 2 s route settle, then the consumers (0.6-1.0 s) and heads/durable (0.5-0.9 s).

## Phase table, after the final change (same test, same flags, `bin/afterlap2/`)

| Phase | Run 1 | Run 2 | Run 3 |
| --- | --- | --- | --- |
| users and accounts rendered (nativeaccounts) | 0.004 | 0.001 | 0.002 |
| three members launched, one after another (testnats) | 0.283 | 1.205 | 0.290 |
| meta group ready over settled routes (testnats awaitMeta; 2 s routeSettle) | 2.032 | 4.489 | 2.028 |
| ready connects and reply routes | 0.012 | 0.201 | 0.009 |
| operators connected | 0.010 | 0.019 | 0.006 |
| streams and buckets made through Apply, one after another, and their copies settled | 1.404 | 4.620 | 1.071 |
| &nbsp;&nbsp;of which the Store account (6 streams) | 0.787 | 2.225 | 0.662 |
| reader durables (presence, positions) | 0.356 | 0.388 | 0.189 |
| end durable and owner lane durable | 0.305 | 0.593 | 0.205 |
| writer, role service, Cipher stand-in | 0.010 | 0.010 | 0.006 |
| heads (envoy_context_records, its consumer, the source) | 0.348 | 0.474 | 0.398 |
| partition durable | 0.125 | 0.115 | 0.099 |
| marks world: wake-key, ends-identity, reconciled, owner connection | 0.036 | 0.097 | 0.013 |
| activation and gate On | 0.411 | 0.495 | 0.384 |
| **world start total** (code unchanged by the final change) | **5.336** | **12.707** | **4.700** |
| test body | 6.563 | 14.297 | 6.327 |
| teardown: partition stopped | 0.192 | 0.001 | 0.401 |
| teardown: connections, proxy, Cipher stand-in closed | 0.002 | 0.002 | 0.000 |
| teardown: the three members stopped and their directories removed, side by side | 1.585 (stops 1.01-1.09) | 1.108 (stops 0.61) | 0.567 (stops 0.39-0.45) |
| **teardown total** | **1.779** | **1.111** | **0.968** |
| test (go test's time) | 13.68 | 28.12 | 12.00 |

Run 2 was slowed before any changed code ran (members' launch 1.2 s, meta group 4.5 s, streams 4.6 s): the pod's
load at that moment, which the start phases show and the final change does not touch.

Summary: the members' part of the teardown went from 4.79 / 1.41 / 4.53 s to 1.59 / 1.11 / 0.57 s, the whole
teardown from 4.87 / 1.44 / 4.84 s to 1.78 / 1.11 / 0.97 s. The world's start is unchanged (4.7-5.3 s in the quiet
runs, against 5.7-7.3 s before, which is run-to-run spread: the same code); see "Tried and dropped" for why the
stores stay one after another, and "Not changed" for the 2 s route settle.

## Changes (final: `internal/testnats/cluster.go` and `nats.go` only; patch `rigfast.rAEz/rigfast.patch`)
- `internal/testnats/cluster.go` (Main's ruling (a)): `startCluster` registers one cleanup, before the first member
  starts, that runs every member's existing cleanup (unregister, `Server.cleanup` with its own CleanupShare bound and
  its "had not shut down" report, relay close, directory removal) side by side and waits for all; it runs where the
  members' cleanups ran before (after everything the test registered later, before the route relays close). A
  member whose launch fails has its cleanup in the list already, as it had in `t.Cleanup` before.
- `internal/testnats/nats.go`: `startIn` is `startCleanedBy(t, t.Cleanup, ...)`; `startCleanedBy` hands the
  server's cleanup to the function it is given (the cluster's list) instead of `t.Cleanup`. Every other caller is
  unchanged.

### Tried and dropped: making the stores, durables and partition durables side by side
Drafted (kept in `rigfast.rAEz/rejected/`): `Stores` made each store by its own `reconcile.Apply` in a goroutine,
each store's durables after it, `ProvisionReaders`/`EndReaders`/`OwnerLane` through a concurrent `makeDurables`, and
`startWorldOf` made the partition durables while `heads` ran. All 18 tests passed with it (first "after" column
below, `bin/after/`), but the laps showed it is no faster and sometimes much slower:
- the stores-and-durables stage took 2.27, 3.10, 2.98, 1.90, **8.74** and 2.65 s side by side
  (`logs/afterlap-fanouttest.log`), against 2.2-3.6 s one after another (streams 1.6-2.6 s + durables 0.6-1.0 s);
- the fanouttest rig tests ran slower in alternating runs: TestTheMarksSwitchMakesBothBucketsAndTheEndDurable
  before 17.06 / 14.81 / 11.25 s, side by side 19.31 / 19.63 / 18.98 s.
Likely cause [INFERENCE: read in nats-server v2.15.4's source, not traced in a run]: a new stream's or consumer's
Raft group is created on each member as it applies the meta assignment, and the preferred member campaigns 50 ms
after creating its own (`CampaignImmediately`, `minCampaignTimeout / 2`, server/raft.go); a member that has not yet
created the group cannot vote, and the candidate then waits an election timeout, 4-9 s
(`minElectionTimeoutDefault`, `maxElectionTimeoutDefault`). Ten creates at once on a two-CPU pod make that lag
likely; one at a time it is rarer. The same stall one at a time may be what made the 10-12 s starts reported under
load [INFERENCE: not seen in my quiet runs]. Nothing in the rig can shorten that timeout, so the stores stay made one
after another.

### Not changed
- testnats' `routeSettle` (2 s in `awaitMeta`, the largest fixed wait of the start). It stands for "no route pool
  connection registers again after the members' records are read" (a later first-again registration clears each
  member's record of the other, server/route.go). No reading of the monitor rules that out (a full pool to each peer
  does not show that none will drop and register again), so I found no event to wait on instead, and left it, as
  Main ruled.
- The members' launches, one after another (0.26-0.9 s): outside Main's one testnats change.
- nativeaccounts: renders the layout in 1-7 ms; nothing to cut.
- The scan world helpers and fanouttest: no fixed sleep or long poll in the world's start or stop (their waits poll
  every 10 ms, `testwait.Poll`); the partition's stop takes 0.03-0.3 s and the connections and proxies close in under
  10 ms.

## Tests before / after
Binaries built from the copy (`go test -c -p 2 -tags natslive`, GOWORK=off): `bin/before/` from the unchanged copy,
`bin/after/` with the dropped side-by-side stores plus the testnats change, `bin/after2/` with the final change (the
testnats change alone); each run one binary at a time, `-test.parallel 1`, by name (`rigfast.rAEz/run.sh`, logs
`rigfast.rAEz/logs/<label>-<pkg>.log`). Pod quiet (load 0.0) throughout.

| Test | Before | After, dropped draft | After, final |
| --- | --- | --- | --- |
| scan: TestApplyMarkAnswersEachContextsPositions (mm-apply) | PASS 11.99 s | PASS 8.93 s | PASS 14.62 s |
| scan: TestANoHeadRefusalNeedsTheLeadersListing (mm-apply) | PASS 10.38 s | PASS 15.51 s | PASS 15.09 s |
| scan: TestANoHeadRefusalWaitsForAHeadTheViewLacks (mm-apply) | PASS 21.70 s | PASS 17.48 s | PASS 14.89 s |
| scan: TestAnEndKeyAppliesAfterAnyStop (mm-ends) | PASS 17.43 s | PASS 14.98 s | PASS 18.99 s |
| scan: TestAnEndBDeletesNoCopy (mm-ends) | PASS 19.18 s | PASS 10.51 s | PASS 9.51 s |
| scan: TestAnOwnerEndKeyAppliesOnlyWhereItsHeadersPass (mm-ends) | PASS 19.29 s | PASS 19.24 s | PASS 23.51 s |
| scan: TestAMarkDuringThePlainStartReconcileKeepsItsCopy (mm-restore) | PASS 19.90 s | PASS 11.21 s | PASS 11.56 s |
| scan: TestARefusedRetakeKeepsAPendingEnd (mm-restore) | PASS 13.12 s | PASS 8.91 s | PASS 9.74 s |
| scan: TestACrashedCreateWritesItsPriorBack (mm-restore) | PASS 20.17 s | PASS 7.82 s | PASS 6.42 s |
| scan: TestRetireEndsTheMarkBeforeItAnswersDone (mm-moveback) | PASS 15.81 s | PASS 11.01 s | PASS 11.00 s |
| scan: TestAMoveBackNeverEndsAMarkByC (mm-moveback) | PASS 15.74 s | PASS 13.33 s | PASS 9.46 s |
| scan: TestAMarkAfterRetireIsRefusedNotOwner (mm-moveback) | PASS 34.91 s | PASS 17.40 s | PASS 10.32 s |
| **scan, sum of the 12** | **219.6 s** | **156.3 s** | **155.1 s** |
| fanouttest: TestStoresMakesEveryFanoutStoreThroughTheApplier | PASS 5.25 s; 4.42 / 4.25 s | PASS 9.58 s; 4.84 / 5.39 s | PASS 9.59 s |
| fanouttest: TestTheMarksSwitchMakesBothBucketsAndTheEndDurable | PASS 17.06 s; 14.81 / 11.25 s | PASS 19.31 s; 19.63 / 18.98 s | PASS 17.55 s |
| fanouttest: TestTheOwnerStandInReadsItsLaneByPull | PASS 10.09 s; 12.59 / 9.47 s | PASS 12.77 s; 9.59 / 16.04 s | PASS 10.21 s |
| bus: TestCreateMissingCopiedBucketLeavesABucketItFindsAsItIs (testnats.StartCluster) | PASS 9.56 s; 5.98 s | PASS 5.92 s | PASS 3.49 s |
| listener: TestRaisingTheStreamMovesTheListenersDurableToThreeCopies (testnats.StartCluster) | PASS 4.72 s; 11.29 s | PASS 7.58 s | PASS 4.82 s |
| catchup: TestAPredecessorThatNamesAMarkerNeedsNoSecondRead (StartCatchupCluster, 16 MiB room) | PASS 10.20 s | PASS 8.57 s | PASS 8.06 s |
| testnats package, 21 tests run (9 catch-up cluster tests and the image test skipped, see below) | PASS, all 21 | PASS, all 21 | PASS, all 21 |

Not runnable in this pod, before or after: testnats' 9 catch-up cluster tests and `internal/catchup`'s
`TestEachClientAReplicaDialsReachesClientDialed` need 112 MiB under /dev/shm, which holds 64 MiB here
(`catchup_cluster_test.go:46: ... /dev/shm has 67108864 bytes free, less than the 117440512 the stores need`), and
`TestThreeHubImageServersFormOneJetStreamCluster` needs Docker (`panic: rootless Docker not found`). The catch-up
test I ran instead states its own 16 MiB room.

## Shared tree (one batch)
- Just before the batch, `internal/testnats/cluster.go` and `nats.go` in the shared tree matched the copy's
  originals (`cmp`); the batch was one `git apply rigfast.rAEz/rigfast.patch` at the repository root (`--check` first).
  No other file of the shared tree was touched.
- `gofmt -l internal/testnats/cluster.go internal/testnats/nats.go`: no output. `go vet -tags natslive -p 2
  ./internal/testnats/`: clean.
- Tests run there (`go test -p 2 [-tags natslive] -count=1 -parallel 1 -v -run '^Name$'`, logs
  `rigfast.rAEz/shared-*.log`):
  - fanouttest TestStoresMakesEveryFanoutStoreThroughTheApplier: PASS 6.81 s
  - bus TestCreateMissingCopiedBucketLeavesABucketItFindsAsItIs: PASS 20.22 s (3.5-9.6 s in the copy; the pod was
    busier then)
  - listener TestRaisingTheStreamMovesTheListenersDurableToThreeCopies: PASS 6.51 s
  - scan TestAMarkDuringThePlainStartReconcileKeepsItsCopy: not run there: the shared tree's scan test package does
    not build (`vet: internal/fanout/scan/marks_frontier_storage_live_test.go:87:49: undefined: scan`, another
    worker's file, which uses `scan.Partition` without the import). It passed in the copy with the same change
    (11.56 s; 13.68 / 28.12 / 12.00 s with laps).
- Controls (`rigfast.rAEz/controls-check.sh`, `git apply --check` of each): 873 patches, 2 do not apply, neither
  touching a file I changed: `marks-on-accepted.patch` (`fanout/service/settings.go:168`) and
  `mm-vmail-apply-while-off.patch` (`fanout/scan/marks_loop.go`), other workers' files that moved since those
  controls were cut. No control touches `internal/testnats/`.
