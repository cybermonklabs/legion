# Notes for the daemon's host tools and its test groups

The daemon-go job and its workflow are gone: the daemon's Go tests are Bazel targets, which the test
legs of `.github/workflows/ci.yaml` run wherever a change reaches them, most of them in the x86_64
class, since they run the pinned Oh My Pi, whose release ships linux-x64 alone
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)).
What the job's steps set up for those tests on the host, every `test-x86_64` leg sets up now, and the first three sections
say why each such step is as it is. The last two are the record of the legs the job ran, which the
pinned copies of go_legs.py under tools/bazelci/cmd/ci-test-results read old runs by, and of the
groups of internal/daemon's tests, which are its targets still.

## Why the push recorder is copied out of an image

Every `test-x86_64` leg installs the leak guard's pinned strace recorder through [the install-strace action](../actions/install-strace/action.yml), for internal/leakguard's recording push tests, which run in that class.
The recorder is strace 6.8 with only the upstream `next_event` C correction, built by [install.sh](../prepush-strace/install.sh) in [the recorder's image](../prepush-strace/prepush-strace.Dockerfile), which `.github/workflows/image-publish.yaml` publishes and the `prepush-strace` row of `.github/ci-images.yaml` pins by digest.
The action pulls that image by its digest through the pull-test-images action, which retries a transient registry error once; it then copies `/prepush-strace` out of the image, exports the binary's absolute path as `LEGION_PREPUSH_STRACE` and puts its `bin` directory first on `PATH`.
The digest is the check of the bytes: Docker refuses a manifest or a layer whose content does not hash to it.
The image's build stage takes its compiler and headers from one dated Ubuntu archive snapshot, so a rebuild that changes none of the source, the patch, the build flags or that snapshot (an edit of the build workflow, say) makes the same recorder bytes, and so the same `LEGION_RUNNER_TOOLS`, which is in the key of every `test-x86_64` test.
It must precede `setup-bazel`: the runtime-input census includes `strace` and hashes that binary and its resolved shared libraries into `LEGION_RUNNER_TOOLS`.
The explicit path and the census must identify the same recorder.
The `test-arm64` and `test-browser` legs run no recording test and install no recorder.

A leg reads only this repository's package, which it already pulls its test images from: no leg builds strace or reads Launchpad.
The legs used to restore the recorder from an Actions cache entry keyed on the runner image, and a leg on an image main had not filled built it from the Launchpad archive.
In job [152624637526](https://github.com/cybermonklabs/legion/actions/runs/49567351843/job/152624637526) (2026-12-15) Launchpad served that archive at another size than the pin, and the leg failed before any test.
Every leg now hashes one binary into `LEGION_RUNNER_TOOLS`, whatever its runner image.
The image's build reads Launchpad once per recipe change, in image-publish.yaml; the image has no Bazel target, so no test leg builds it.
See [the local prerequisite](../../docs/testing/prepush-strace-recorder.md).

The action runs once per `test-x86_64` leg and adds no job.
Standard `ubuntu-24.04` runners on this public repository bill $0/day.

## Why tmux setup checks the runner first

In [the timed-out daemon job](https://github.com/cybermonklabs/legion/actions/runs/47004148876/job/143906756850),
the tmux setup step lasted 74 min 15 s. The job hit its 75-minute limit while `apt-get update`
was waiting for the Azure Ubuntu mirror, before any Go test ran.
A [later run of the same job](https://github.com/cybermonklabs/legion/actions/runs/47030830316/job/143995405758)
reported that tmux was already installed, spent 5 s in the old installer, and passed.

So the [install-tmux action](../actions/install-tmux/action.yml), which every `test-x86_64` leg
runs, installs tmux with apt only when the runner's own tmux cannot report its version.
The leg's PostgreSQL 18 install has a five-minute limit of its own, so a stalled mirror does not
hold the leg until its own timeout.

## Why the PostgreSQL installer avoids the LLVM dependency chain

The launcher's `TestPGDisk` tests start real PostgreSQL 18 clusters with the worker image's `packages/daemon/docker/legion-testpg`.
That script preloads `pg_textsearch` and creates both `vector` and `pg_textsearch` in `template1` before a test gets its database.
The host installer, `.github/scripts/install-host-postgresql.sh`, which the `test-x86_64` step "Install PostgreSQL 18, pgvector and pg_textsearch" runs, keeps PostgreSQL 18 and pgvector from PGDG and builds pg_textsearch from `packages/daemon/docker/worker.Dockerfile#PG_TEXTSEARCH_COMMIT`.

PGDG's `postgresql-server-dev-18` package depends on `clang-19` and `llvm-19-dev` even when a build passes `with_llvm=no`.
That flag disables PGXS's LLVM bitcode build and install targets, not apt's dependency resolution.
The installer downloads the development package at the installed server's exact version with `apt-get download`, which checks the package against the same signed PGDG index as an install.
It extracts the package into its temporary source directory and passes that tree's `includedir_server` to both make calls.
No development package is registered with unsatisfied dependencies, and the temporary tree is removed on exit.

`postgresql-client-18`, already required by the server, supplies the versioned `pg_config` and PGXS makefiles.
`build-essential` supplies the GCC toolchain those makefiles select.
`libpq-dev` supplies their internal client headers and is installed normally; the server and its dependencies supply the development package's remaining runtime requirements.
Only the development package's unused Clang/LLVM dependency chain is left out.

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

The groups are `packages/daemon/internal/daemon/test_groups.bzl`, each group but the last a
`go_test_part` target (`bazel/go/defs.bzl`) with an anchored `-test.run` of its names, while the
package's own `daemon_test` skips the earlier groups so it runs the last group and any test added
later without a hand edit. Each is a test target of its own, so the partition can place each
group in a leg of its own:

- **Each test runs once, in one group, and a new test lands in the last group.** Every
  `test_groups.bzl` name is held to a real test of the package by
  `.github/scripts/go_name_lists.py` (rule 1, which the `targets` job runs), and rule 4 holds every
  `-test.skip` name to another target's `-test.run` in the same package. Each group's regex stays
  below Linux's 131,072-byte argument cap.
- **A group's `-test.run` is anchored**, `^(Name|Name|…)$`, so a test whose name begins with
  another's runs in its own target only, and each test's subtests run with it.

To rebalance, move test names between groups in `packages/daemon/internal/daemon/test_groups.bzl`
based on each target's test times in the `bazel-bep-<job>-<leg>` artifacts' `test.xml` and
`test.log` files (each Go test runs with `-test.v=test2json` under `--config=ci`).
