# ResolverFix: make ResolverRest's part (9) and its three gap items pass, then commit them

## Workspace and rules

- Workspace: `/legion/scratch/tmp/ws-rs` (jj workspace `rs`). Its `@` holds ResolverRest's uncommitted work on
  5c7d8055 (the unknown_until contract-only commit). Read `/legion/scratch/tmp/impl8633s.xL862g/stageb/progress-ResolverRest.md`
  whole first: it lists every piece in `@`, its test and its control. ResolverRest stopped; you continue its work.
  Commit with jj in that workspace only (`jj -R /legion/scratch/tmp/ws-rs ...`), as `wip(ResolverFix): <part>`.
  Do not push. Send each commit id in a progress note.
- The rules of the spec for this work: `/legion/scratch/tmp/impl8633s.xL862g/stageb/spec-v101.md`, R6 (the start
  below the first sequence, the bucket restore, the landing rule, the witness) and "Records of a context"
  (context_lost). The plan's item (9), (6) and (10) text: `/legion/scratch/tmp/impl8633s.xL862g/stageb/plan-now2.md`,
  the `f-resolver` block.
- Read `packages/envoy/AGENTS.md`, `docs/testing.md` and `docs/testing/a-go-test-that-opens-a-nats-client.md`.
- The pod has 2 CPUs and shared memory. One go command at a time, under
  `flock -w 1200 /legion/scratch/tmp/impl8633s.xL862g/build.lock`, `GOMAXPROCS=2`. In the pod run only vet, gofmt,
  builds and single named tests. Packages and controls go to builds Jobs through
  `/legion/scratch/tmp/rs-remote.sh <workspace> <out-prefix> <body-file>` (bodies: `/legion/scratch/tmp/rs-job3a-body.sh`
  and `rs-job3b-body.sh`, which you may change). Run one Job at a time.
- Comments say why, only where the code cannot show it. A comment never restates the code, narrates the
  change, records history or an incident, quotes a Dispatch issue or leaves a TODO.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running.
  Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep`
  around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.

## What Job 3a showed at `@` (log `/legion/scratch/tmp/rs-jobs/job3a.log`)

- PASS: `TestABucketRestoreReadsEveryHeadKeyBeforeACopy`, `TestEverySourceAnUnknownStateKeepsFromAContextIsCountedContextLost` (3 rows).
- FAIL `TestAThirdRowPairOfAConfirmedRegistrationIsWrittenAsItsWitness` (scan/witness_live_test.go:40): the test
  encodes a head whose registration stream is "not a digest of 64 lowercase hexadecimal characters". A fixture fault
  of the test, by its message; check it.
- FAIL `TestAStartBelowTheFirstSequenceCopiesNothingUntilItsHeadValuesLand` and
  `TestARestartBelowTheFirstSequenceSetsEachContextAtTheFirstRetainedSource` (scan/start_heads_live_test.go:83 and
  :46): 'gave up waiting for replica A to own both partitions' after 1,470 s. The activation never completes.
  Find where it waits, and why the wait never ends.
- FAIL `TestABucketRestoreUnderAWriterHoldStopsALiveOwnersCopiesUntilItsHeadsLand` (start_heads_live_test.go:184) and
  `TestARestartBelowTheFirstSequenceRoutesByEachContextsHeadKey` (router/start_heads_live_test.go:25): store creation
  through the applier timed out (`$JS.API.STREAM.CREATE...` unanswered). These ran beside the two hung tests, so
  rerun them alone before you call them flaky or fix them.

## The change

1. Fix each failure at its cause. A wait that never ends is a fault of the code or of the test's setup: say which.
2. When the seven new tests pass in one Job, run every control of part (9) and of items (a), (b), (c), the
   unknown_until case and the context_lost case, each by the command in its header, each failing its test, and
   the six controls ResolverRest remade (progress note, "Remade"). Then run the whole natslive selection of the
   protocol, store, scan and router packages in one Job, and report each failure with its first lines.
3. Commit the work as wip commits in this order, each holding only its own paths: unknown_until behaviour with its
   test and control; context_lost in Step; part (9) on the scan arm; item (c) the live owner after a bucket restore;
   item (a) the witness write; item (b) the router's start reads. If two of them share a file so that they cannot be
   split, say so and commit them together.

## Report

Each commit id, each fix with its cause, each Job's log path, each test's and control's outcome, and the
package selection's failures.
