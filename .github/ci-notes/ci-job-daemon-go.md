# Notes for the daemon's host tools and its test groups

The daemon-go job and its workflow are gone: the daemon's Go tests are Bazel targets, which the test
legs of `.github/workflows/ci.yaml` run wherever a change reaches them, most of them in the x86_64
class, since they run the pinned Oh My Pi, whose release ships linux-x64 alone
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)).
The last two sections are the record of the legs the job ran, which the pinned copies of
go_legs.py under tools/bazelci/cmd/ci-test-results read old runs by, and of the groups of
internal/daemon's tests, which are its targets still.

## Why the push recorder is built before Bazel setup

Every `test-x86_64` leg installs the leak guard's pinned strace recorder through [the install-strace action](../actions/install-strace/action.yml), for internal/leakguard's recording push tests, which run in that class.
The installer builds the verified original strace 6.8 archive with only the upstream `next_event` C correction.
The action exports its absolute path as `LEGION_PREPUSH_STRACE` and puts its `bin` directory first on `PATH`.
It must precede `setup-bazel`: the runtime-input census includes `strace` and hashes that binary and its resolved shared libraries into `LEGION_RUNNER_TOOLS`.
The explicit path and the census must identify the same recorder.
The `test-arm64` and `test-browser` legs run no recording test and install no recorder.

The action restores an exact source/recipe/platform key and checks `install-identity.json` against the actual binary on a hit.
A miss builds before the tests, so a pull request works before main has filled a new key.
The platform is in the key ([its fields](ci-caches.md#the-prepush-strace-recorder)), and the build is reproducible within one platform, so every cold leg of one image puts the same binary hash into `LEGION_RUNNER_TOOLS`.
Each image rollout therefore builds from source until main's fill saves that platform's key.
There is one Launchpad archive source, using the verified Ubuntu-download pattern rather than a `.github/ci-tools.yaml` release-asset row.
See [the cache fill](ci-caches.md#the-prepush-strace-recorder) and [the local prerequisite](../../docs/testing/prepush-strace-recorder.md).

The action runs once per `test-x86_64` leg and adds no job.
Cold: 48 s build, 49 s step (run 49158445475, job 151222215157). The warm restore and `--check` are unmeasured until `main`'s fill saves the key.
Standard `ubuntu-24.04` runners on this public repository bill $0/day.

## Why tmux setup checks the runner first

In [the timed-out daemon job](https://github.com/cybermonklabs/legion/actions/runs/47004148876/job/143906756850),
the tmux setup step lasted 74 min 15 s. The job hit its 75-minute limit while `apt-get update`
was waiting for the Azure Ubuntu mirror, before any Go test ran.
A [later run of the same job](https://github.com/cybermonklabs/legion/actions/runs/47030830316/job/143995405758)
reported that tmux was already installed, spent 5 s in the old installer, and passed.

So the [install-tmux action](../actions/install-tmux/action.yml), which every `test-x86_64` leg
runs, installs tmux with apt only when the runner's own tmux cannot report its version.

## Where the TestPGDisk tests get PostgreSQL 18

The launcher's `TestPGDisk` tests start real PostgreSQL 18 clusters with the worker image's `packages/daemon/docker/legion-testpg`.
That script preloads `pg_textsearch` and creates both `vector` and `pg_textsearch` in `template1` before a test gets its database.
`//packages/daemon/internal/launcher:launcher_test` names the `postgresql_server` tool (`bazel/tools/defs.bzl`).
Its tree is the checksum-pinned PostgreSQL 18 of `bazel/postgres/extensions.bzl`, with pgvector and pg_textsearch merged in.
The tool puts the tree's `bin/` first on PATH, for `psql` and `pg_isready`, and in `PGBIN`, the server directory the script runs.
The leg installs no PostgreSQL. Bazel fetches each archive by its sha256 into the repository cache that `setup-bazel` restores, and the tree's files are inputs of the test's key.

`legion-testpg check` reports the server version and the two extension control files; it does not prove that a cluster can load them.
Runtime proof is the real `newPGDiskRig` setup in `testpg_disk_test.go`, which runs `legion-testpg ensure`, including both `CREATE EXTENSION` operations, before the named tests run.
Missing programs or extensions fail those tests on GitHub Actions rather than skipping them.

## Why the daemon's tests run in legs

This is the record of the job before the Bazel graph chose CI's work: the daemon's tests now run
wherever the partition of their class places them.

A go test step lasts as long as its longest package, or as its packages' sum over the runner's
four cores when that is longer, and most of this module's packages run their tests one after
another. go test starts packages in the order it is given them, and the plain step gave them in
import-path order, so one long package that came late set the step's time. In merge group
45553934471 (2026-11-25, 19.1 minutes, a group that ran only the daemon's jobs):

- daemon-go took 940 s, 809 s of it the plain step. internal/store ran 542 s and ended with the
  step, so it started 267 s in, behind the packages before it. The step's 91 packages summed
  2,269 s; after internal/store the longest were internal/runtime/sandbox 287 s,
  internal/workflow 281 s and cmd/legion 276 s (job 139002010987).
- daemon-go-race took 765 s, 667 s of it the race step: internal/daemon 629 s, internal/intake
  522 s and internal/launcher 311 s, each on a core of its own (job 139002011254).

So each step ran in legs, one runner per leg, all at the same time: the plain step in three, since
its long packages competed for the runner's cores and its one Postgres service, and the race step
in four, internal/daemon taking three, a group of its tests each
([below](#why-internaldaemons-tests-run-in-three-legs)), and the other race packages one.
.github/go-legs.yaml listed each leg's packages for the native runs, and its rules (every package
of the module in exactly one place, every top-level test of a split package in exactly one group,
and a leg that runs a group runs that package alone) are the ones .github/scripts/go_legs.py
holds the envoy module's native legs to today.

Standard runners on this public repository bill no money; the cost of a leg is runner concurrency.

## Why internal/daemon's tests run in three legs

One leg of internal/daemon alone was the race job's time: 616 s with the Postgres service's crash
safety on, where the four other race packages took 290 s together. Measured on GitHub's own
runner, in the throwaway run
[45609991742](https://github.com/cybermonklabs/legion/actions/runs/45609991742) (branch
ci/daemon-race-cpu-scratch, deleted after it), each row a job of its own on ubuntu-24.04 with
the job's Postgres service, its images and its command, and the merge group's property count:

- **The step is not CPU-bound**, so a bigger runner would buy little. Over the whole step
  (job 139190706860, 615.9 s, package 611.6 s, 1,527 of the 1,530 listed tests run) `/proc/stat`
  every 5 s reads the four vCPUs **60.4% busy** — user 35.9%, system and interrupts 24.5%,
  iowait 6.5%, steal 0 — with the 5-second intervals at a median of 66.8% and a 90th percentile
  of 82.2%, and 3 of 122 above 90%.
- **Part of the wait was the service's disk.** The same commit and command with the service's
  crash safety off (`fsync`, `full_page_writes` and `synchronous_commit`; job 139190707452) took
  **458.7 s**, and iowait fell from 6.5% to 0.5%. Every Postgres service starts with that setting
  on its `command:` line (.github/scripts/postgres-service-settings.sh).
- **The rest is test slots.** The tests' own times sum to 2,189 s over a 612 s package, a mean
  3.58 of the four slots `TestMain`'s `-parallel 4` gives, and the 65 tests that run alone sum
  69 s.
  At `-parallel 8` that whole package took 628.3 s (job 138480582657), so more slots did not help it then.
  Split as it is now, the slots help the target whose tests mostly wait on processes and clocks: `daemon_test` took 913.1 s at 8 against 1183.9 s at 4 (runs 49454919820 and 49450357891), while the two group targets, heavier on the database, slowed (602.5 to 799.5 s, 294.9 to 420.7 s).
  So `daemon_test` runs at 8 and the groups at 4, and the lever for the rest is more runners.

Three groups, not two: splitting internal/daemon's 1,530 tests by name, as the same scratch run
measured them, two halves took 392.4 and 450.6 s (jobs 139190707040, 139190707062) and three
thirds 198.0, 251.4 and 390.8 s (jobs 139190707083, 139190706503, 139190707056), each a
round-robin over the names rather than a balance. Three, balanced, model 278 s each at the
crash-safety-on times they were measured with, and took 293.3, 259.6 and 218.3 s in run
45678673783, where the whole package had taken 641 s in one leg.

Six targets, not three: by run 49637940230 (the INFRA-3570 batch's head) `daemon_test` alone took
1,181.6 s, its leg's Bazel run 1,305 s (job 152914535869, 27.6 min), against 323.1 and 321.1 s for
the two groups. INFRA-7828 cut its longest tests at their cause and split `daemon_test`'s tests into
four eight-slot targets, `daemon_group3_test` to `daemon_group5_test` and `daemon_test`, dealt from
run 49686203223's logs to about 274 s each. The two four-slot groups keep their tests:
`daemon_group1_test` carries `daemon_test`'s `slow` tag and `daemon_group2_test` does not, so a
test moved between them would change which runs, pull request or merge group, run it. The
heading above keeps its old words because pinned copies of `go_legs.py` and `go_legs_groups.py`
link to it.

The groups are `packages/daemon/internal/daemon/test_groups.bzl`, each group but the last a
`go_test_part` target (`bazel/go/defs.bzl`) with an anchored `-test.run` of its names, while the
package's own `daemon_test` skips the earlier groups so it runs the last group and any test added
later without a hand edit. Each is a test target of its own, so the partition can place each
group in a leg of its own. Each group, and `daemon_kept_property_test`, is a shared part
(`go_test_part`'s `shared`): a deadline wrapper of its own that runs `daemon_test`'s inner race
binary with its own args, so the six race targets take one compile and link of the package where
each built its own before (`daemon_test`'s `shared_inner` keeps the args off that inner).

Not one target with Bazel's `shard_count`, though rules_go deals a sharded test's cases across its
shards itself: `.github/scripts/ci-targets/targets.py` packs labels onto legs (`leg_count`, `pack`),
and a leg runs `bazel test` over its labels, so every shard of a target runs in one leg; and
`daemon_test` is `exclusive`, so Bazel runs those shards one after another. One sharded target
would run the whole package's race tests on one runner, about 2,000 s.

Two rules hold the groups:

- **Each test runs once, in one group, and a new test lands in the last group.** Every
  `test_groups.bzl` name is held to a real test of the package by
  `.github/scripts/go_name_lists.py` (rule 1, which the `targets` job runs), and rule 4 holds every
  `-test.skip` name to another target's `-test.run` in the same package. Each group's regex stays
  below Linux's 131,072-byte argument cap.
- **A group's `-test.run` is anchored**, `^(Name|Name|…)$`, so a test whose name begins with
  another's runs in its own target only, and each test's subtests run with it.

To rebalance, run `packages/daemon/internal/daemon/deal_test_groups.py` with the `test.log` of each
eight-slot target of one or more runs (`daemon_test` and `daemon_group3_test` on; the
`bazel-bep-test-x86_64-<leg>` artifacts' `ordinary/testlogs/...`; each Go test runs with
`-test.v=test2json` under `--config=ci`): it deals the eight-slot groups again, heaviest test
first, lists every other test the package declares in `daemon_test`'s list, and prints each
group's modelled time and the size of `daemon_test`'s `-test.skip`, refusing a deal that would pass
Linux's cap. A new eight-slot group needs a shared `go_test_part` in `BUILD.bazel` and its `GROUPS`
index in `daemon_test`'s skip.

## Why each check-state test runs once, in a part with a database check

A Verification check names the daemon's check-state tests one by one.
In record, api, intake and daemon, each package's `CHECK_STATES_TESTS` list names its check-state tests (daemon's in `test_groups.bzl`, beside the lists the deal leaves as they are), and a `go_test_part` target of the package runs only them: `//packages/daemon/internal/record:record_check_states_test`, `//packages/daemon/internal/api:api_check_states_test`, `//packages/daemon/internal/intake:intake_check_states_test` and `//packages/daemon/internal/daemon:daemon_check_states_test`.
The package's other test targets skip those tests with a `-test.skip` of the same list, so each test runs once.
`.github/scripts/go_name_lists.py` (rule 4) holds each skipped name to the part's `-test.run`.
The workflow package's check-state tests run in `workflow_test` alone: its held-merge-close check, a `required_cases_check`, refuses a run that a `-test.run` or `-test.skip` narrowed, so that target skips nothing and the package has no part.

A test of the daemon module that needs PostgreSQL skips when `LEGION_TEST_PG_DSN` is unset (`testdb.SkipMessage`), and a skip passes its target.
So each part's `check` is `packages/daemon/internal/testpg/testdb/check-db-skips.py`.
After the part's tests pass, the check reads the test's log with `go tool test2json` and fails the target when a test skipped with that message, or when the log holds no test's result.
A run without `--config=ci` writes no test's events into the log: in CI that fails the target, and elsewhere the check says so and passes.
`workflow_test` holds one check, the held-merge-close check, which fails only a skipped case that its declaration (`packages/daemon/internal/workflow/held-merge-close.json`) names.
