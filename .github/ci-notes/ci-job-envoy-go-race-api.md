# Notes for the API's race test shards

The envoy-go-race-api job and its workflow are gone: the API's race tests are Bazel targets, which
the test legs of `.github/workflows/ci.yaml` run wherever a change reaches them
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)). The section below keeps
the record of the three legs the job ran.

## Why the API's tests run in three legs

`internal/dispatch/api` is one package, and it set this lane's time: 1,476.4 s of a 1,578.6 s step.
Measured on this lane's own runner, in the throwaway run
[45669988563](https://github.com/cybermonklabs/legion/actions/runs/45669988563) (branch
ci/envoy-race-split-measure, deleted after it) on `ubuntu-24.04-arm` with this job's Postgres
service and its command, `-json` for each test's own time and `/proc/stat` every 5 s (job
139402324284):

- **The step is not CPU-bound**, so a bigger runner would buy little: the four vCPUs were 47.1%
  busy over the step. It is not evenly busy either — the 5-second intervals read a median of
  34.6% and a 90th percentile of 97.6%, with 125 of 315 above 90% — because the package's 2,788
  tests run 8 at a time (`apiTestParallelism`) in bursts between waits on the service.
- **The tests' own times sum to 5,835 s**, a mean 3.95 running over the package's 1,476 s, and
  the 174 tests that run alone sum 847 s. So the lever is more test slots, which means more
  runners: a leg of its own for each group of its tests.
- **One test was 595 s of that**, `TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter`,
  and it ran alone, so it blocked every other test of its own leg: the first three groups gave it
  a leg of its own, and in run 45717135535 that leg took 609.9 s beside 412.2 and 417.0 s.

#5634 then ran that test's rows on eight worlds at once, and it fell to 95 s. The groups were
dealt again from two runs of the whole package on this lane's runner at main 3ebc542c, which
carries #5634 (throwaway run
[45782644966](https://github.com/cybermonklabs/legion/actions/runs/45782644966), branch
ci/envoy-api-redeal-measure, deleted after it; jobs 139781577470 and 139781577002, `go test -json
-count=1 -race -timeout 70m`): the package took 1,043.1 and 999.0 s, its 2,900 tests summing
4,893 and 4,753 s, the 221 that run alone 473 and 457 s. Each test weighs the longer of its two
times, or that over 8 where it runs beside others, and the three groups model 357 s each. A test
that runs alone is still the floor of its leg, and the longest is now that one at 95 s, so three
legs are far from it.

The groups were `packages/envoy/internal/dispatch/api/test_groups.bzl`'s GROUPS, one
`go_test_part` per earlier group, each compiling the 1,837-file package again, and their hand-kept
lists of test names made the package's `BUILD.bazel` the file the most queue entries changed. They
are gone. `api_test` is now one race binary, compiled and linked once, run as eight shards: `api_test`
and `api_test_shard_2` to `api_test_shard_8`, each a test target of its own, so the partition of
its class places each in a leg as it places any test. `bazel/go/wrapper.sh --shard` hands rules_go's
test main its shard (`TEST_SHARD_INDEX`, `TEST_TOTAL_SHARDS`), and the main runs the tests whose
place in the binary's list falls to it. Bazel's own `shard_count` would run every shard of one
target in one leg. A test added, renamed or removed lands in a shard with no edit of `BUILD.bazel`,
whose `srcs` is a glob, and `api_test_shards_test` holds each test the binary lists to exactly one
shard (`bazel/go/shard-partition-check.sh`). The race parts that run apart (the access-plan check,
the dispatch command's test, the tests that open no database) run the same binary (`shared`), and
the plain parts run one plain binary, `api_norace_test`'s. Each part's anchored `-test.run` and
`api_test`'s `-test.skip` of those lists are held by `.github/scripts/go_name_lists.py` (rules 1, 4
and 5): each test in one target of its build.

The package's `EXPECTED_SKIPS` lines name tests of every shard. Each shard runs the database-skip
count over its own log after its tests pass, as its `check` (bazel/go/defs.bzl):
packages/envoy/scripts/database-skips-check.sh feeds the shard's own `test.log` to
`packages/envoy/scripts/database-skips.sh --report` with its `-test.skip` and the shard's two
lists (`--shard`), so a database skip that `EXPECTED_SKIPS` does not name fails it, and a line of
another shard's test is not held to this shard's log.

Every `packages/envoy` package lands in a test target, and `bazel/test-inventory.sh` holds every
test file to one, so a package added later runs where its class and the partition place it with
no hand edit.

## Why the test login uses one SCRAM iteration

The record of the step the legs above ran on their Postgres services; no job runs
`.github/scripts/postgres-scram-one-iteration.sh` since those legs became Bazel targets.

On each new Postgres connection, pgx derives a SCRAM-SHA-256 key with PBKDF2 using the iteration
count stored with the login's password. Each `internal/dispatch/api` test opens three connections,
plus those it opens during shutdown. With eight tests running at once under `-race`, a connection
took 15–23 ms at the image's default 4,096 iterations and 3–4 ms at one iteration. Setup and
cleanup for one measured iteration took 246 ms at 4,096, 186 ms at one, and 195 ms with `trust`.
See the [build-cluster measurements](dispatch://INFRA-6408/artifact/setup-measure-md).

The API race legs, `envoy-go-alone`, `envoy-go-race-impossible`, and `envoy-go-claim-model` use
one iteration for the `postgres` login on their throwaway servers. `envoy-go-race-impossible`
does this on both servers, including the one on port 5433. The login still uses SCRAM, not
`trust`, so tests that need the server to ask for a password still have one. The setting changes
only for the session that stores the CI password. Roles the tests create keep the server's
default, and no test of `internal/dispatch/api` reads the login's iteration count.

`envoy-go-skips` runs the package only to test `packages/envoy/scripts/database-skips.test.sh`,
which checks the skip counter. Two of its runs open no database, so that job is unchanged.
