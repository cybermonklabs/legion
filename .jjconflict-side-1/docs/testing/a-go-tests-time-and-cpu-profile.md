# A Go test's time and CPU profile

For a test target's time, read the build events that the `ci` job keeps.
For a CPU profile, run the test by hand with Go's own profiling flag.

## A test target's time

Download the job's [Bazel build events](which-tests-a-ci-job-ran.md):

```sh
gh run download <run id> -R cybermonklabs/legion -n bazel-bep -D <directory>
```

Print each result's time beside its execution:

```sh
jq -c 'select(.id.testResult) | {
  target: .id.testResult.label, run: .id.testResult.run,
  shard: .id.testResult.shard, attempt: .id.testResult.attempt,
  status: .testResult.status,
  cached: (.testResult.cachedLocally // .testResult.executionInfo.cachedRemotely // false),
  duration_ms: .testResult.testAttemptDurationMillis
}' <directory>/bep.json
```

Only an uncached attempt's time is work done by this invocation.
Keep run, shard and attempt apart when comparing results.
A missing time is missing evidence, not zero.
The time covers the test action, not compilation, runner wait or the whole job.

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
