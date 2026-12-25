# WarmStart progress (INFRA-8633 deciding benchmark: warm start from snapshots)

Brief: /legion/scratch/tmp/impl8633s.xL862g/deciding/task-warm-start.md. Workspace: /legion/scratch/tmp/gw-bench
(git worktree of legion/INFRA-8633.benchmark at 50e002067a). Package: packages/envoy/loadtest/envoyload.
Pod rules: one go command at a time under `flock -w 1200 /legion/scratch/tmp/impl8633s.xL862g/build.lock`,
GOMAXPROCS=2, named tests only; whole package in a builds Job ("$LEGION_REMOTE_TEST", as
deciding/session-start-remote/launch.sh does).

## State at 08:3xZ 2026-12-25 (pod replacement)

- Commits by WarmStart: none. Every change below is uncommitted in /legion/scratch/tmp/gw-bench (Main commits
  every workspace as wip and pushes it to a scratch branch).
- No Job launched by WarmStart: no snapshot build, no control run, no builds-Job test run. No Job logs.
- `go build`, `go vet ./loadtest/envoyload/` and `go vet -tags natslive ./loadtest/envoyload/` pass (last run in
  this session, all exit 0). gofmt -l is clean for the package.

## Decisions already taken (Main / architect)

- Condition 6 met: no v63 criterion and no R2 sentence reads carried state; the harness rebases three readings on the
  restore (fan-out table kinds/copies_stored, offered tracker sequence, native ledger + session driver state).
- Population seed-independent: every population draw uses seed 20903's streams (nativePopulationSeed); audiences
  laid out as min(8, ⌈E⌉) groups per (family, r), E = expected count over a 17-minute schedule. Accepted.
- Build and result version state follows per session against the profile's 3.55, split into session topics and
  audience follows (NativePopulation.Follows).
- Snapshot refused older than 40 h at restore, and where a stream's age removes one of its messages before the
  run's deadline; record names snapshot id, age at restore, build run. Accepted by the architect.
- Architect's condition (Main 2026-12-25): before the deciding relaunch, set nativeRestoreBytesPerSecond (now a
  stated guess, 16 MiB/s) and nativeBuildSourcesPerSecond (now 35/s) from the two warm p1 control runs' measured
  times; state the measured basis in each constant's source comment and in the record. Plan a final commit for it,
  after the control runs.
- Router rate from run session-start-ro-261225-070439-6e31: about 86.5 sources a second (scan: 70).

## Files changed (uncommitted)

- New: native_population.go, native_snapshot.go, native_warm.go, native_warm_test.go,
  runs/native/controls/warm-start-p1-s20903.yaml, runs/native/controls/warm-start-router-p1-s20903.yaml
  (git mv from session-start-*.yaml, contents rewritten: one fanout warm phase "warm-start", ramp 1m, 3m).
- Modified: fanout_table.go (warm phase's kinds/copies from warm_start.stored_kinds), job.go, job_native.go
  (-snapshot-build, SnapshotIndex, stageSnapshots), job_native_test.go (nativeTestSnapshotIndex,
  nativeTestSnapshotBytes), native_body_test.go / native_margin_test.go (planNativeStep), native_catchup.go
  (waitCatchUp bound), native_start_test.go (planNative layout arg, drawnLayout helper, traceAcquisition returns
  the start), offered.go (StopStream/RestartStream), profiles.go (scheduleSessionDraws), request_trace.go
  (resetRoutes), run.go / run_native.go (Snapshots, SnapshotBuild, Warm, nativeDuration), runs_native_test.go
  (warm deadline assertion; TestTheWarmStartControlRestoresItsFanoutStepInItsDeadline replaces the session-start
  control test), sessions_native.go (snapshotState/adoptSession), testdata/results-v1.schema.json
  (native_population, snapshot_object, snapshot_build, warm_start, cluster.snapshot_build, cluster.warm_starts,
  phase warm_start), workload.go (runStep: planNativeStep, prepareBuild/warmStart, BeforeClock, errSnapshotBuilt,
  phase record warm_start, finishWarmStart; Run skips the first fan-out start when phase 0 is warm),
  workload_native.go (restartable replicas, traceAcquisition missing-check, downloaded set).
- native_warm.go checkCleanStart now calls pure judges: judgeStreams, judgeCheckpoints (also breaks on a
  snapshot's checkpoint that is gone), judgeMarkers; checkpoints are judged after the catch-up.

## Tests run in the pod (this session), all PASS

Command form: `cd packages/envoy && GOMAXPROCS=2 flock -w 1200 /legion/scratch/tmp/impl8633s.xL862g/build.lock go test -count=1 -run '^(...)$' ./loadtest/envoyload/`
- New (native_warm_test.go): TestANativePopulationAndItsSnapshotAreTheSameForEverySeed,
  TestANativePopulationTakesItsProfilesDistributions, TestACleanStartFailsOnARestoreFanOutReads,
  TestAWarmStartStopsRestoresStartsAndChecksBeforeItsClock, TestAWarmStartAndASnapshotBuildRecordTheirSnapshot,
  TestASnapshotOlderThanFortyHoursIsRefusedAtItsRestore -> ok 0.496s.
- Updated: TestTheNativeRunFilesRenderIntoTheirArmsAndFaults, TestTheWarmStartControlRestoresItsFanoutStepInItsDeadline,
  TestEachNativeSourceOfAFamilyStoresItsFamilysBody, TestEachFamilysNativeSubjectIsOneTheNotificationStreamStores,
  TestEachAbsentSessionHoldsContextsDrawnFromContextsPerSession, TestADrawOfRSessionsReachesEveryContextOfEach,
  TestEachNativeAudienceIsMadeOfWholeSessions, TestANativeGitHubSourceNamesTheRepositoryOfItsSubjectInItsPayload,
  TestEachContextOfAPlannedSessionStartsAsAContextOfItsOwn, TestEveryContextOfASessionSeesTheCopiesOfItsFirst,
  TestTheRunsStartTracesEachSlotsFirstAcquisition, TestANativeRenderRefusesEachMissingInputByName -> ok 3.773s.

## Controls: written, NOT yet run

Patch files in /legion/scratch/tmp/impl8633s.xL862g/deciding/warm-start-controls/ (apply from the worktree root
with `git apply <patch>`, run the named test, expect FAIL, then `git apply -R <patch>`):
- population-run-seed.patch -> TestANativePopulationAndItsSnapshotAreTheSameForEverySeed fails (seeds differ).
- population-ids-only.patch -> same test fails at its last part. Update that test's comment: its control is
  "a populationOf that hashes only the sessions' ids" (the comment still says "hashes no context's follows").
  Check `strings` stays used in native_population.go under the patch.
- population-no-topics.patch -> TestANativePopulationTakesItsProfilesDistributions fails.
- clean-start-ignores-restore.patch -> TestACleanStartFailsOnARestoreFanOutReads/"a checkpoint naming a restore" fails.
- start-before-restore.patch -> TestAWarmStartStopsRestoresStartsAndChecksBeforeItsClock fails.
- record-no-build-run.patch -> TestAWarmStartAndASnapshotBuildRecordTheirSnapshot fails.
- max-age-48h.patch -> TestASnapshotOlderThanFortyHoursIsRefusedAtItsRestore fails.
- warm-keeps-starts.patch -> TestTheWarmStartControlRestoresItsFanoutStepInItsDeadline fails. FIX FIRST: under it
  `i` in `for i, p := range phases` is unused (compile error); change the patch's context to `for _, p := range`
  or keep i used, else the control "fails" by not compiling.
Suggested batches (one go command each): {population-run-seed, clean-start-ignores-restore, start-before-restore,
record-no-build-run, max-age-48h, warm-keeps-starts} then {population-no-topics, population-ids-only}.

## Next steps, in order

1. Run the control batches above; record each outcome.
2. README "Warm starts" section (what a warm phase does before its clock: stop, restore, start, check; the
   snapshot id = SHA-256 of SnapshotIdentity; storage: archives in the build attempt's folder, index at
   results/<folder>/envoy-harness/snapshots/<id>.json; render -snapshot-build <phase>; allowances; 40 h refusal;
   clean-start breaks; record fields), and fix README paragraphs that still name the session-start controls or say
   a native step's start allowance holds starts + catch-up for every step. One sentence per line where the file
   uses that form.
3. Optional before commit: live natslive round trip of snapshotStream/restoreStream on a testnats cluster
   (identity, first/last seq, consumers kept). Not written.
4. Commit (conventional message, only these paths), send the commit id to Main; whole package in a builds Job.
5. After Main says origin has the commit: render and launch the p1 scan and router snapshot builds
   (`loadgen envoy-job render ... -snapshot-build warm-start` on runs/native/controls/warm-start{,-router}-p1-s20903.yaml),
   then the two warm control runs; read restore time, clean start, phase completion.
6. Set nativeRestoreBytesPerSecond and nativeBuildSourcesPerSecond from those runs' measured times (architect's
   condition), with the basis in each comment and the record; final commit.
7. Orchestrator (successor of deciding.sh): builds lazily, bracket counts first, longest first, inside the 16-Job cap.
   Not written.

## Condition 1 count (reported earlier)

48 snapshots at the bracket's counts with the seed-independent population (2 arms × 6 counts × 4 populations),
152 across all counts; 120 and 432 respectively if the population depended on the seed.
