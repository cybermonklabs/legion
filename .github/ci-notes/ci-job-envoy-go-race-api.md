# Notes for the envoy-go-race-api job's steps

The derivations and the history of `.github/workflows/ci-job-envoy-go-race-api.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation or the record its job or step rests on. A value's own arithmetic stays beside the value.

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

The groups are `packages/envoy/internal/dispatch/api/test_groups.bzl`, one `go_test_part` target
per earlier group and the package's own `api_test` skipping them so it runs the last group and any
test added later, under the rules in
[ci-job-daemon-go.md](ci-job-daemon-go.md#why-internaldaemons-tests-run-in-three-legs): each test
in one target, held by `.github/scripts/go_name_lists.py` (rules 1 and 4); an anchored `-test.run`
on each part; `bazel-shards plan` spreading the sorted targets across the unit's three legs;
and ci-ok reads the legs through ci.yaml's caller.

Each test added later lands in `api_test`, so the groups drift apart: in main run
[49124773451](https://github.com/cybermonklabs/legion/actions/runs/49124773451) the three targets
took 259, 359 and 2,535 s, and the share that ran `api_test` took 44 min 52 s. They were dealt
again from race times on this lane's runner, as the header of `test_groups.bzl` says. `api_test`
takes its group by skipping every other group's names in one `-test.skip` argument, and Linux
refuses to start a process with one argument over 128 KiB: three groups of about 1,400 names
each made that argument 162,290 bytes, and the third leg's binary never started (run
[49234487873](https://github.com/cybermonklabs/legion/actions/runs/49234487873)). So the heaviest
tests fill the first two groups, and the last group holds most of the names.

`api_no_database_test` runs `NO_DATABASE`, of the same file: the tests that pass with no database
variable set, none of whose subtests skip without one, and that run no command and read no
checkout. It starts no service and runs sandboxed, so it carries no `external` tag and the remote
cache serves it while none of its inputs changes. It runs in `envoy-go-race`'s store unit, not
here: as a `go_test_part` it compiles its own race build of the package, which in a leg here would
share that leg's 4 CPUs with the leg's own compile. Both database variables name a port nothing
listens on, so a test of the part that comes to need a database fails on the refused connection
where, with no variable set, it would skip and pass. The database skip count below reads only this
job's legs, so the store job counts the part's skips itself, in its step "Count database skips of
the Dispatch API's no-database tests": a `t.Skip` left in one of these tests, or a skip on a
variable that job does not set, fails that step.

What is new here, beside the daemon's: each leg runs under `.github/actions/bazel-test` with
`-test.v=test2json`, and the job `envoy-go-race-api-database-skips`, once every leg passed, feeds
each api target's `test.log` from the legs to `packages/envoy/scripts/database-skips.sh --report`
with that target's own `-test.run` or `-test.skip`, which it reads with `bazel query`. The
package's `EXPECTED_SKIPS` lines name tests of every target of the legs, and `--report` holds each
line whose test the target's pattern takes to a test the report holds, so the job holds the lines
of every target that ran and none of a target the change did not reach, and a deleted or renamed
test's line still reads `UNKNOWN` in the report of the target that would take it.

Every `packages/envoy` package lands in a Bazel unit: `envoy-go`'s `//packages/envoy/...` takes
each package no other unit runs (it subtracts the packages of the others, such as `envoy-go-race`,
`envoy-go-race-api`, `envoy-go-race-docs`, `envoy-go-claim-model`, `envoy-go-checks`,
`text-checks` and `envoy-go-build`), and `envoy-infra-build`'s `//packages/envoy/infra/...` the
infra module's, so a package added later is picked up without a hand edit;
`bazel/test-inventory.sh` holds every test file to a test target, and
`.github/scripts/ci-bazel-jobs.test.sh` every test target to a unit.
