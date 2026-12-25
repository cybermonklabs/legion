# ResolverFix progress (2026-12-25 08:26Z, Job 5c running)

Workspace /legion/scratch/tmp/ws-rs (jj workspace `rs`), on 5c7d8055. Nothing pushed.

## Commits (wip, on 5c7d8055, in order)
- 086c2079 (tvnztmtr): the landing wait's and the rebuild boundary's controls for 51d015a1's tests, five new and ten regenerated at 51d015a1, and cmd/fanout's testdata/served-series.txt. Not one of the six parts: it completes 51d015a1, whose tests these controls and that list serve.
- 9bc9f2b0 (lkmtnymp): unknown_until behaviour and context_lost in Step, together: protocol/context_lost_live_test.go holds both, and its start row asserts context_lost.
- 58d1150f (usnnltsv): part (9) on the scan arm, with fanouttest.AgeOutControl.
- 35d37eae (qrqxznzs): item (c), the live owner after a bucket restore (rebased).
- 20b18705 (nwpyxxqv): item (a), the witness write (rebased).
- 87b11646 (lzptmyvs): item (b), the router's start reads (head).

## Fixes
- Witness test: its fixture wrote a raw stream identity as the birth pair's stream; a pair names its stream by native.RegistrationStream's digest. The test now uses the digest for the foreign pair and for the expected witness.
- The two hung start tests: the wait was the test's setup. NotificationsAllowPurges made partition 0's takeover refuse for ever (store: a validation record's claim cannot be checked yet ... purges (true)), so replica A never owned partition 0. The tests now let age take the stream (fanouttest.AwaitAgeGap, AgeOut) under the declared settings; the router's start test likewise.
- Live-owner test: A's arm ran on the rig's default connection, which does not reconnect, so HoldWriters closed it for good and A's owners stopped. A's arm now runs on a reconnecting connection (startArm takes connection options) and the hold is a cut and release of A's own connection.

## Jobs
- Job 4 (/legion/scratch/tmp/rf.dTPiQZ/job4.log): alone, router start 40 s PASS, witness 16 s PASS, restart-below-first 16 s PASS, start-landing 27 s PASS; live owner FAIL (connection closed for good, fixed above). Stopped before its seven-test run.
- Job 4b (/legion/scratch/tmp/rf.dTPiQZ/job4b.log), at a52bca6e: the live-owner test alone PASS (10.6 s; its owner waits live, with no re-acquisition); then the seven new tests in one go test, all PASS (scan 25 s, protocol, router 14 s).
- Job 5 (job5.log): the 15 controls of the protocol, scan and router packages. Next: Job 5c (the store controls, and owner-keeps-configured-epoch with the model tools), then Job 6 (the natslive selection of protocol, store, scan and router).
- Controls at each commit: all 434 apply at the head. At the item (c) and item (a) commits, owner-keeps-configured-epoch does not apply (its context spans scan/partition.go's readHeads, changed in item (c), and router/route.go, changed in item (b)); every other control this work touched applies at each commit.
- Job 5 (job5.log), at a52bca6e: all 15 controls exit 1 (11 with FAIL lines; the four age-out ones lost their lines to partition-0 log lines, rerun in Job 7c).
- Job 7c (job7c.log), at 87b11646: the three age-out tests PASS (scan 32 s, router 22 s), 0 damaged-lead lines. Controls, each failing its test: start-reads-no-head-key (context 1 gets no copy, want [14 18]); head-in-force-before-its-record (context 2 gets [14 15 17 18], want [17 18]); start-copies-before-landing (B never stores its start wait); start-wait-restarts-at-takeover (C's wait first reads 0.001 s, want 2.52 s or more); router-view-not-set-at-start (context 1 routed nothing, want [11 12]).
