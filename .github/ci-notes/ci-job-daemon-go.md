# Notes for the daemon's test groups

The derivation of how internal/daemon's tests split into the groups of
`packages/daemon/internal/daemon/test_groups.bzl`, measured while the daemon-go job ran them in legs
of its own, and how the merge-order unit reads main's history. The daemon-go job's targets run
in the shard jobs now, in the configurations of `.github/ci/configurations.json` whose pattern
sets come from daemon-go (x86-64-daemon, x86-64-race-900, x86-64-race-1800 and x86-64-stamped).
A value's own arithmetic stays beside the value.

## Why the PostgreSQL installer avoids the LLVM dependency chain

The launcher's `TestPGDisk` tests start real PostgreSQL 18 clusters through `packages/daemon/docker/legion-testpg`.
That script preloads `pg_textsearch` 1.5.1 and creates `vector` and `pg_textsearch` in `template1`.
The host installer uses PGDG's server and pgvector and builds textsearch from `packages/daemon/docker/worker.Dockerfile#PG_TEXTSEARCH_COMMIT`.
It downloads the server development package at the installed server's exact version against the signed PGDG index, then extracts its headers into the temporary source directory.
Both make calls receive that tree's `includedir_server`; no development package is registered with unsatisfied dependencies.
`with_llvm=no` disables PGXS bitcode targets, not apt's Clang/LLVM dependency resolution, so extracting the headers avoids that unused dependency chain.
The source directory is removed on exit.
The installed client supplies `pg_config` and PGXS, `build-essential` supplies GCC, and `libpq-dev` supplies the internal client headers.

`legion-testpg check` proves only that the server and extension control files exist.
The real `newPGDiskRig` setup runs `legion-testpg ensure`, including both `CREATE EXTENSION` operations.
Missing programs or extensions fail these tests on GitHub Actions rather than skipping them.
Read the configured target's results as `docs/testing/which-tests-a-ci-job-ran.md` describes.

## Why internal/daemon's tests run in three legs

One leg of internal/daemon alone was the race job's time: 616 s with the Postgres service's crash
safety on, where the four other race packages took 290 s together. Measured on GitHub's own
runner, in the throwaway run
[45609991742](https://github.com/cybermonklabs/legion/actions/runs/45609991742) (branch
ci/daemon-race-cpu-scratch, deleted after it), each row a job of its own on ubuntu-24.04 with
this job's Postgres service, its images and its command, and the merge group's property count:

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
  69 s. More slots on the one runner did not help: at `-parallel 8` the package took 628.3 s
  (job 138480582657). So the lever is more runners, and the package is too long for one.

Three legs, not two, because the other race leg is the floor: it took 292 s of a 389 s job in
[45601893438](https://github.com/cybermonklabs/legion/actions/runs/45601893438) (job
139163705550). Splitting internal/daemon's 1,530 tests by name, as the same scratch run measured
them: two halves took 392.4 and 450.6 s (jobs 139190707040, 139190707062) and three thirds 198.0,
251.4 and 390.8 s (jobs 139190707083, 139190706503, 139190707056), each a round-robin over the
names rather than a balance. Two legs would leave internal/daemon setting the job's time; three,
balanced, model 278 s each at the crash-safety-on times they were measured with, and took
293.3, 259.6 and 218.3 s in run 45678673783, where the whole package had taken 641 s in one leg.

The groups are `packages/daemon/internal/daemon/test_groups.bzl`, each group but the last a
`go_test_part` target (`bazel/go/defs.bzl`) with an anchored `-test.run` of its names, while the
package's own `daemon_test` skips the earlier groups so it runs the last group and any test added
later without a hand edit:

- **Each test runs once, in one group, and a new test lands in the last group.** Every
  `test_groups.bzl` name is held to a real test of the package by
  `.github/scripts/go_name_lists.py` (rule 1, run in `.github/scripts/ci-bazel-jobs.test.sh`), and
  rule 4 holds every `-test.skip` name to another target's `-test.run` in the same package. Each
  group's regex stays below Linux's 131,072-byte argument cap.
- **A group's `-test.run` is anchored**, `^(Name|Name|…)$`, so a test whose name begins with
  another's runs in its own target only, and each test's subtests run with it.

To rebalance, move test names between groups in `packages/daemon/internal/daemon/test_groups.bzl`
based on each target's test times in the `test.xml` and `test.log` files the shard jobs keep in
their `bazel-results-shard-<entry>-<attempt>` artifacts (each Go test runs with
`-test.v=test2json` under `--config=ci`; docs/testing/which-tests-a-ci-job-ran.md says how to read
them). Read a scheduled run's: it runs every target again, where another run's served target
keeps the times of the run that wrote its cache entry.

## How the merge-order unit reads main's history

The configuration `x86-64-stamped` (the pattern set `daemon-go/merge-order`,
`//packages/daemon/internal/api:api_merge_order_test`) runs with `--stamp` and
`--workspace_status_command=bazel/go/contract-order-status.sh`. That script prints
`STABLE_DAEMON_CONTRACT_ORDER` from `scripts/daemon-contract-order.sh --stamp HEAD`, which reads
HEAD's history back to main's first-parent line and main's own history, and fails in a shallow
clone, naming what the clone lacks; Bazel then fails the configuration's command.

The shard job checks out one commit deep, so its step "Fetch the git history this entry's
configurations read, and read the worker image's stamp" (`.github/workflows/ci.yaml#shard`)
fetches that history first, with no blob, in each entry whose plan groups run
`bazel/go/contract-order-status.sh` as their workspace status command, as `x86-64-stamped` does,
or hold `x86-64-worker-image`, whose stamp reads the same order
(.github/ci-notes/ci-job-worker-image.md#where-the-image-targets-contract-order-stamp-comes-from).
The daemon-go job fetched it the same way before the shard plan, in its step "Fetch history for
HEAD's contract entries in main's merge order".
