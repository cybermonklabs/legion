# Profiling Go tests on demand

Required CI jobs run tests without CPU instrumentation or database-cost recording.
Use the retained Bazel build events for a target's elapsed test time.
For CPU attribution, start a separate run with Go's profiling flags on a development machine or a manually started runner.
Do not add profiling to a required job.

## Read a target's test time

Download the job's `bazel-bep-<job>-<unit>-<leg>` artifact:

```sh
gh run download <run-id> -R cybermonklabs/legion \
  -n bazel-bep-<job>-<unit>-<leg> -D <directory>
```

Read each result's `testAttemptDurationMillis` from `bep.json`:

```sh
jq -c 'select(.id.testResult) | {
  target: .id.testResult.label,
  configuration: .id.testResult.configuration.id,
  run: .id.testResult.run,
  shard: .id.testResult.shard,
  attempt: .id.testResult.attempt,
  status: .testResult.status,
  duration_ms: .testResult.testAttemptDurationMillis,
  reused_local: (.testResult.cachedLocally // false),
  reused_remote: (.testResult.executionInfo.cachedRemotely // false)
}' <directory>/bep.json
```

Divide the milliseconds by 1000 for seconds.
Keep configuration, run, shard and attempt distinct when comparing results.
A missing duration is missing evidence, not zero.
A result marked as reused describes an earlier execution, not time spent testing in this job.
This duration measures the test action, not CPU consumption, queueing, compilation or the whole job.

The same artifact retains each result's `test.log`, `test.xml` and undeclared outputs under `testlogs/<configuration>/`.
[Which tests a CI job ran](which-tests-a-ci-job-ran.md) describes the execution events and reused results.

## Take a CPU profile

Run one package and select the test to diagnose.
Replace `./path/to/package` and `TestName` with that package and test.
Run from the package's Go module and supply any services that test requires.

```sh
work=$(mktemp -d "${TMPDIR:-/tmp}/go-profile.XXXXXX")
go test ./path/to/package -run '^TestName$' -v -count=1 \
  -cpuprofile="$work/cpu.pprof" -o "$work/package.test"
go tool pprof -top "$work/package.test" "$work/cpu.pprof"
```

Read the test's own PASS line to confirm that the selector ran it and did not skip it.
`-count=1` disables Go's test-result cache for this diagnostic run.
`-cpuprofile` records CPU samples from that test process, not its child processes or a Postgres server.
Keep the binary with the profile so `pprof` can resolve its symbols.
Profiling changes execution cost, so do not compare this run's elapsed time with an unprofiled run as a regression check.

The retained `packages/envoy/testdbcost` recorder is separate and opt-in through `DATABASE_COST_DIR`.
[A database a Go test creates](a-database-a-go-test-creates.md) describes its spans.
