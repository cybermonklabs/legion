# A Go test's time and CPU profile

For a test target's time, read the build events that each test leg of `ci.yaml` keeps.
For a CPU profile, run the test by hand with Go's own profiling flag.
Do not add profiling to a required job.

## A test target's time

Each test leg uploads `bazel-bep-<job>-<leg>`, such as `bazel-bep-test-arm64-9`, whose `ordinary/` directory holds the leg's `bep.json` and `test-results.jsonl`.
[Which tests a CI job ran](which-tests-a-ci-job-ran.md) says what else the artifact holds and which leg ran a target.
Download one leg's artifact:

```sh
gh run download <run id> -R cybermonklabs/legion -n bazel-bep-<job>-<leg> -D <directory>
```

Print each result's time beside its execution:

```sh
jq -c -n --slurpfile results <directory>/ordinary/test-results.jsonl '
  def key: [.label, .configuration.id, .run, .shard, .attempt] | tojson;
  (reduce $results[] as $r ({}; .[$r.id | key] = $r.execution)) as $execution
  | inputs
  | select(.id.testResult)
  | .id.testResult as $id
  | {target: $id.label, run: $id.run, shard: $id.shard, attempt: $id.attempt,
     status: .testResult.status, execution: $execution[$id | key],
     testAttemptDurationMillis: .testResult.testAttemptDurationMillis}' <directory>/ordinary/bep.json
```

A target's time is the `testAttemptDurationMillis` of its result in `bep.json`, in milliseconds, which Bazel writes as a string.
`test-results.jsonl` gives each result's `execution`: `executed`, `reused-local` or `reused-remote`.
Only an `executed` result's time is work that this leg did.
A reused result's time, like its retained `test.log` and `test.xml`, describes an earlier execution that the cache served.
Keep run, shard and attempt apart when you compare results: a sharded or retried target has one result for each.
A missing time is missing evidence, not zero.
The time covers the test action alone, not its compilation, its wait for a runner or the whole leg.
Read `ordinary/`: a leg's artifact also holds `fresh/`, its run from nothing, when a scheduled run or a dispatch with `daily-comparison` ran that leg's daily set.

## A CPU profile

Run one package by hand, on a development machine or another runner, and select the test to diagnose.
Run it in the package's Go module, such as `packages/daemon` or `packages/envoy`, and start each service the test needs.
In CI, a test target that names `services = ["postgres"]` gets one server through `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` (`bazel/go/services.bzl`), so set all three to one server.
[The server `LEGION_TEST_PG_DSN` names](the-server-legion_test_pg_dsn-names.md) says how to start that server on a development machine.
The session client's owned-server proofs start their own Postgres servers and read none of the three.

```sh
work=$(mktemp -d "${TMPDIR:-/tmp}/go-profile.XXXXXX")
go -C <module> test ./<package> -run '^<TestName>$' -v -count=1 \
  -cpuprofile="$work/cpu.pprof" -o "$work/package.test"
go tool pprof -top "$work/package.test" "$work/cpu.pprof"
```

Read the test's own `PASS` line to confirm that the pattern selected it and that it did not skip.
`-count=1` turns off Go's test-result cache for this run.
`-cpuprofile` records the samples of the test process alone, not of a process that it starts or of a database server.
The profile carries the symbols that `-top` prints.
`-o` keeps the test binary for `pprof`'s `-disasm` view, which reads the binary's instructions.
A profiled run costs more than an unprofiled one, so compare no profiled time with a time from CI.
