# A Go test's time and CPU profile

For a test target's time, read the build events that the test legs of `ci.yaml` keep.
For a CPU profile, run the test by hand with Go's own profiling flag.

## A test target's time

The `bazel-bep-<job>-<leg>` artifact of a test leg that ran tests, such as `bazel-bep-test-arm64-9`, holds the leg's `bep.json` and `test-results.jsonl` in its `ordinary/` directory.
[Which tests a CI job ran](which-tests-a-ci-job-ran.md) says what else the artifact holds and which leg ran a target.
Download one leg's artifact:

```sh
gh run download <run id> -R cybermonklabs/legion -n bazel-bep-<job>-<leg> -D <directory>
```

Print each result's time beside its execution:

```sh
jq -c -n -R --slurpfile results <directory>/ordinary/test-results.jsonl '
  def key: [.label, .configuration.id, .run, .shard, .attempt] | tojson;
  (reduce $results[] as $r ({}; .[$r.id | key] = $r.execution)) as $execution
  | inputs
  | fromjson?
  | select(.id.testResult)
  | .id.testResult as $id
  | {target: $id.label, run: $id.run, shard: $id.shard, attempt: $id.attempt,
     status: .testResult.status, execution: $execution[$id | key],
     testAttemptDurationMillis: .testResult.testAttemptDurationMillis}' <directory>/ordinary/bep.json
```

The command reads `bep.json` line by line and skips a line that is not whole JSON, such as the last line of a run that was cut, as `.github/scripts/leg-evidence.sh` does.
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
In `packages/envoy`, pass `-tags testhooks` too, the tag Bazel builds that module's tests with (`packages/envoy/README.md`), unless the test is in a `//go:build !testhooks` file, which only the untagged build compiles.
In CI, a test target that names `services = ["postgres"]` gets one server through `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` (`bazel/go/services.bzl`), so set all three to one server.
[The server `LEGION_TEST_PG_DSN` names](the-server-legion_test_pg_dsn-names.md) says how to start that server on a development machine.

```sh
work=$(mktemp -d "${TMPDIR:-/tmp}/go-profile.XXXXXX")
go -C <module> test ./<package> -run '^<TestName>$' -v \
  -cpuprofile="$work/cpu.pprof" -o "$work/package.test"
go tool pprof -top "$work/package.test" "$work/cpu.pprof"
```

Read the test's own `PASS` line to confirm that the pattern selected it and that it did not skip.
Go caches no run that sets `-cpuprofile`, so each run executes the test.
`-cpuprofile` records the samples of the test process alone, not of a process that it starts or of a database server.
The profile carries the symbols that `-top` prints.
`-cpuprofile` keeps the test binary, as `-c` would, and `-o` puts it in `$work` beside the profile, for `pprof`'s `-disasm` view, which reads the binary's instructions.
A profiled run costs more than an unprofiled one, so compare no profiled time with a time from CI.
