#!/usr/bin/env python3
"""Read how much the wall time of each envoy-go job spreads over several runs of one commit, the
factors that may account for that spread, and the CPU record each Go job of a run keeps.

A change to the envoy-go jobs counts as a gain only once it is larger than the spread of one
commit's times between runs. This script measures that spread from GitHub Actions runs of ci.yaml
in cybermonklabs/legion, and weighs the factors a run's jobs API and its jobs' logs give for each
job-run against it, so that the cause it names rests on numbers a reader can read again.

    go_cpu_record.py spread --runs <run id> <run id> ...
    go_cpu_record.py factors --runs <run id> <run id> ... [--root <dir>]
    go_cpu_record.py cpu --run <run id> [--by-invocation] [--root <dir>]
    go_cpu_record.py coverage --run <run id> [--root <dir>]
    go_cpu_record.py gain --rule below|within --ref-runs <id> ... --runs <id> ...
                         --spreads <file> --base-sha <sha> [--rows <selector> ...]
                         [--changes <file>] [--root <dir>]
    go_cpu_record.py kept --base-runs <id> ... --head-run <id> ... --base-sha <sha> --head-sha <sha>
                         [--head-job <job=run:job> ...] [--changes <file>] [--root <dir>]
    go_cpu_record.py bars --run <id> --packages <import path> ... [--listed <file>] [--accepted <file>]
    go_cpu_record.py roundtrips --runs <id> ... [--delay-runs <id> ... [--half-delay-runs <id> ...]]
                               [--alone-runs <id> ...] [--guard-job <job id>] ... [--root <dir>]
    go_cpu_record.py rule --table <file.json> [--method spearman|pearson]
    go_cpu_record.py postgres-packages [--root <dir>]

`spread` and `factors` count the five native legs that ci.yaml's envoy-go job still runs
(NATIVE_LEGS, `envoy-go / envoy-go (leg N)`, whose prefix is ENVOY_GO_CALLER). A run from before
the graph-only cut, which holds one of HISTORICAL_JOBS (the alone, race-impossible, skip counter
and natslive shares and `envoy-go-checks / envoy-go-checks-share`, whose work now runs as Bazel
targets in the test legs), counts those too, each also under its older name in
HISTORICAL_JOB_NAMES (job_runs). A job-run counts when its conclusion is
`success`; every other job-run is listed
with its conclusion. A job-run's wall is its `completed_at` less its `started_at`, in seconds,
which leaves out the time it queued.

`spread` and `factors` read, through gh, each run (`gh api repos/cybermonklabs/legion/actions/
runs/<id>`: its head_sha, run_attempt and created_at) and every page of 30 of the jobs of its
first attempt (`.../runs/<id>/attempts/1/jobs?per_page=30&page=<n>`, until the pages hold the
run's total_count). Both refuse, with exit 2 and the reason, before they read any run's jobs:
fewer than five runs or a run given twice (a spread over fewer runs says little, and the same
run twice is no second run); runs whose head_sha differ, naming each run and its sha (the
spread is that of one commit); and a run whose run_attempt is not 1 (the reader reads attempt 1's
jobs, and a re-run is a run of its own).
`factors` refuses the same, because its bar is the median spread of the same runs.

`spread` prints, for each counted job in COUNTED_JOBS' order, n (its successful job-runs), their
min, median and max wall in seconds, the spread (max − min) ÷ median as a percentage with one
decimal, the job ids of the min and the max (the first in the order of --runs where several
job-runs tie), and the conclusions of its other job-runs; a job with no successful job-run has no
spread. A median of an even count is the mean of the middle two, so 525.5 can occur. Then, for
each run, each counted job's id, conclusion and wall. It exits 1, naming on stderr each job with
fewer than five successful job-runs, whose spread is too thin to compare a change against, and
still prints everything else; 0 otherwise.

`factors` (the runs of one kind, pooled; its caller runs it once per kind) prints one row per
job-run of the counted jobs, with its conclusion, wall, test seconds, d and d_test, and these
factors, each UNKNOWN where its source does not give it:

    queue_s            the job's started_at less the run's created_at (jobs API)
    region, worker_id, image_version
                       the job log's Set up job lines: `Region: <region>`, `Worker ID: {...}`, and
                       the `Version: <version>` after `Image: ubuntu-24.04-arm` (an earlier
                       `Version:` is the Runner Image Provisioner's)
    model, cpus, probe_one, probe_all
                       the log's `go-cpu runner:` line (.github/scripts/go-cpu-runner.py)
    busy, steal, iowait, new_cache_entries, postgres_cpu
                       the log's `go-cpu usage:` line; envoy-go-checks, a job of runs from before
                       the cut, printed it without the last
                       two, and postgres_cpu is NONE for a job given no container, so both are
                       UNKNOWN there
    cache_key, cache_kind
                       actions/cache's lines in the log: `Cache restored from key: <key>` is a
                       hit, or a restore-key hit after `Cache hit for restore-key: <key>`; `Cache
                       not found for input keys: ...` is a miss, which restored no key (`none`)
    cache_restore_s    the seconds of the job's steps whose names start CACHE_RESTORE_STEP
    package_cpu, package_wall
                       the median of the ratios of the job-run's packages, read from the CPU rows
                       of its artifact (below)
    postgres_package_cpu, postgres_package_wall, other_package_cpu, other_package_wall
                       the same medians over the packages whose tests use Postgres, and over the
                       others
    setup <step>       the seconds of the job's steps whose names start each other prefix of
                       SETUP_STEPS

The log is read with `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/
<id>/logs`: gh refuses to print a job log without that flag ("the response contains terminal
escape sequences"). The reader strips each \\x1b before it parses, so a line a step echoes in
colour starts `[36;1m` and is no fact; each line starts with a 28-character timestamp and a space,
and the first fact of each kind is the one read, since the Set up job lines come first. A log gh
cannot give (GitHub drops it after the repository's retention, 90 days by default) leaves its
job-run's log factors UNKNOWN, and is listed under `logs not read` with gh's reason.

d is the job-run's wall ÷ the median wall of that job over every job-run of it in the runs given,
less 1, and d_test the same of its test steps' seconds (the test steps: every step that is neither
a setup step nor in NOT_TEST_STEP_NAMES or NOT_TEST_STEP_PREFIXES). A skipped job-run never ran on a
runner, so it has no d and is in no median and no statistic.

Then the decision rule, over the job-runs given, pooled, for each of eight branches: successful
job-runs only and all job-runs; d and d_test; Spearman and Pearson. For each factor it prints n,
the job-runs left out because the factor is UNKNOWN in their rows, the number of values, the
statistic and the effect, and whether the factor meets its bar:

  * a numeric factor meets it when |ρ| (Spearman's, with average ranks for ties; Pearson's r in
    the Pearson branches) between d and the factor is at least 0.5, and its effect, the slope of
    a least-squares fit of d on the factor times the factor's range over the job-runs, is in size
    at least half the median spread (a fraction) of the counted jobs, each job's spread as
    `spread` prints it over the same runs;
  * a categorical factor meets it when η², the share of d's variance between its values, is at
    least 0.5 and each value has at least two job-runs; its effect is the range of the per-value
    mean of d;
  * a factor with one value over the job-runs is excluded, with that value shown.

The cause is the factor that meets its bar with the largest effect. Where two or more meet it,
each is printed (`meets:`), and the first's statistic is computed again within each value of the
second (each half, at the second's median, for a numeric one), which says whether the first
still tracks d once the second is held. Where none meets it: `cause: not separated`. The bar is
the whole wall's median spread in every branch.

The per-package ratios of the analysis plan read the CPU rows of each Go job-run's artifact,
downloaded as `cpu` downloads them (below). A package's CPU seconds in a job-run are the user_s +
sys_s of its test rows added up, and its wall seconds their wall_s; its ratio in that job-run is
each over the median of the same over the job-runs of that job, in the runs given, that ran the
package. package_cpu and package_wall are the median of the job-run's packages' ratios, leaving
out a package whose median is 0; the postgres_ and other_ columns are the same two medians over
the packages that `postgres-packages` finds use Postgres under --root, and over the others, a
package with no directory there being in neither. So a wait on Postgres shows as
postgres_package_wall rising while postgres_package_cpu does not. A Go job-run whose artifact gives
no row has each ratio UNKNOWN and is listed under `artifacts not read` with the reason.
`envoy-go-checks` kept no CPU artifact, so its ratios are UNKNOWN and it is not listed.

`cpu` reads the CPU record of one run: each native leg and, in a run from before the cut, each
historical Go job of GO_JOBS (alone, race-impossible, skip counter and natslive). It downloads each one's
artifact by its name, `gh run download <run> -R cybermonklabs/legion -n go-test-events-<job id>
-D <dir>`, into a temporary directory it removes, and parses no artifact list: a download gh
answers with no artifact of that name is a job with no artifact. The rows are the artifact's
cpu/*.json; cpu/runner/ holds the runner's own files, and the events beside cpu/ are for
`coverage`. Each row is put in the first class it fits, as the job line of go-cpu-runner.py puts
it: nested (it has a parent), outside (its cwd is absolute), list (an argument `-test.list` or
`-test.list=...`), run (its binary does not end .test), test. For each job it prints each package,
the cwd of its test rows as ./<path under packages/envoy> with its import path (the module line of
the go.mod under --root, then that path), with its CPU seconds (user_s + sys_s), its own and its
children's apart (self_user_s + self_sys_s, children_user_s + children_sys_s), its wall seconds
and its binaries; then its list, outside and run rows apart, each with whether the job's total
holds it. A nested row is counted and left out, since its parent's numbers hold it. Then a row
for each job: its rows of each class, its files that are no row, its total (user_s + sys_s over
its test, list and outside rows) and the cpu= of its log's `go-cpu job:` line, and whether they
agree within the 0.01 the line's two decimals allow. It exits 1, naming each such job on stderr
once every job is printed, for a job with no artifact or with no row in its artifact (UNKNOWN),
a log that gives no job line, or a total that does not agree; 0 otherwise.
A complete all-reused Bazel invocation may have no new rows: the pre-execution ledger and full
BEP graph must account for every target and Go result, and it is reported as reused, not executed.
An invocation's Go results are the labels of its ledger's go-targets.txt, a go_test's and a Go
service_test's alike; an invocation from before that file counts each go_test its BEP configured.
A Go job the run does not hold is listed as absent.

`cpu --by-invocation` matches each test and outside row to the top-level events file that names
its package and contains its start (a Bazel target's file, which holds no `Time` stamps, holds instead the
rows its window was taken from, bazel_window); where two or more such files contain it, to the one
whose events ran at least one of the tests the row's `-test.run` names (an anchored `^(A|B|...)$`
list) and no other top-level test. Two such files are an ambiguity; where there is none, the row is
refused, naming that cause. When no file matches, only the skip counter's control step can supply a
match, and only if no other step shares that second. A control key adds the CPU row's class and
rank by start; `-test.run` is shown beside it. It prints each row's CPU and wall seconds, then
disjoint test, outside and control subtotals per package and job, with list and run rows apart.
Nested rows and the total follow `cpu`.
A row still ambiguous or unmatched exits 1 and is named. Skipped jobs supply no figures.

`gain` compares `--runs` with `--ref-runs`, one or more runs each. `--spreads` gives one
tab-separated `job, ratio, A1 or B1` line per job to judge; a ratio must be below 1. Each
`--rows` selector adds a package comparison for that job. Take it from the `selector` column
of `cpu --by-invocation`.
Row walls come from package-level Elapsed when present, otherwise from the CPU wall.
For a Bazel invocation, InvocationRow.wall_s is the result's BEP testAttemptDurationMillis
divided by 1000, not the converter's wall time.
`--changes` accepts tab-separated `package, moved:old->new, reason` records to compare the
old invocation at the reference with the new one at the runs. A requested head package absent
from both the reference runs and `--base-sha`'s tree is printed but not judged.
`--rule below` requires the runs' median to be below the reference minimum by more than the
job's ratio times the reference median (of that job or row). `--rule within` requires the
median inside the reference range widened by that many seconds on both ends. Both arms'
walls and run ids, the spread in seconds and each verdict are printed. A failed comparison
or missing evidence exits 1.

`coverage` downloads the same artifacts and reads the test2json events of the `*.jsonl` files at
each one's top level, beside cpu/. The events show a package (an event's Package) running a test
binary where one runs a test of it (Action `run`) or ends it (`pass` or `fail` with no Test),
unless its own output says `[no test files]` or it failed to build: an event with FailedBuild, or
an output of `[build failed]` or `[setup failed]`. Each package that ran one must have a test or
an outside row whose package it is; an outside row's package is the path after the last
packages/envoy of its cwd, where a harness ran a copy of the tree. A row needs no event: list,
run, nested and outside rows have none of their own, and the skip counter's database-skips
harness keeps none for its control runs. It prints, for each job, each package its events name,
what they show of it and its rows, then a row for each job; it exits 1, naming each job and
package on stderr, where a package that ran has no row, and for a job with no events or no
artifact (UNKNOWN), unless complete all-reused Bazel evidence explains the absence of events.
Native jobs retain their no-events refusal.
In a graph run, one whose test legs ran the step that keeps a leg's evidence, coverage also reads
each leg's Go ledger, never by a job's id: it downloads the run's bazel-bep-<job>-<leg> artifacts
by their pattern, as kept does, and for each of the leg's runs (ordinary, and on a scheduled run of
main the daily pair's fresh run), reads the ledger .github/scripts/ci-leg.sh keeps under
<run>/go-test-events/ as above, with its bazel/ and go-targets.txt required, so a service-wrapped
Go test's results are checked as a go_test's are, and a leg that ran Bazel and kept no ledger is
UNKNOWN, never clean. A leg that ran no test is a validated empty part where its empty-part record
is there, and UNKNOWN where it is not. Which legs the run started is the selection.json of its
ci-targets artifact, read through .github/scripts/leg_selection.py: the legs of the jobs its
`started` names, each owed its artifact and, in it, its ordinary invocation where its part holds
targets or its empty-part record where it holds none, so a started leg short of either is UNKNOWN,
the sample partial and never complete, since a run can lack one leg's artifact and hold every
other's (a cancelled leg, a failed upload); a manifest that cannot be read, names another run or is not complete is UNKNOWN as a whole,
and one from before `started` is read through the jobs that kept an artifact, with a warning. A
leg whose artifact the run's list of artifacts (`gh api
repos/cybermonklabs/legion/actions/runs/<id>/artifacts?per_page=100&page=<n>`) says GitHub made
before that leg's latest attempt started is UNKNOWN too: it is an earlier attempt's, which a re-run
that uploaded nothing left in place. It prints a row for each such run of each leg (its Go targets,
executed and reused results, events files and lines that are no event) after the jobs' table, and
exits 1 naming each UNKNOWN. Such a run need not hold a Go job.

`rule` runs the same rule over a table in a file, so it can be tested on numbers chosen by hand:
`{"median_spread": <fraction>, "rows": [{"d": <number>, "<factor>": <value>, ...}, ...]}`, a
factor numeric where its values are numbers and categorical where they are strings, and null
UNKNOWN.

`postgres-packages` prints each package directory under --root (packages/envoy by default) that
`go test ./...` there walks, so none of a nested module, and whether its tests use Postgres.
If a package has any `_test.go` file, the scan starts with its test files and its own non-test files.
It follows local imports through non-test files, looking for POSTGRES_IMPORTS or POSTGRES_VARIABLES.
It prints an import path to the match. This source scan skips `//go:build ignore` and otherwise
combines files across platforms and build tags. `factors` splits its per-package ratios by the
same classification.

Except for `spread` and `factors`, modes that list a run's jobs read all attempts with
`jobs?filter=all&per_page=30&page=<n>` and select the job with the latest start for each name.
A failed-jobs rerun also lists copies of jobs that already passed under new ids. When start and
end match, the smallest id owns the log and artifact. The selected job's id and attempt are
reported together.

`roundtrips` reads the Go jobs `cpu` reads. Each Postgres package's CPU row is matched as
`cpu --by-invocation` matches it: first to a top-level events file by package and start time,
then to the skip counter's control step if no events match. The row gives its CPU window, package
wall, CPU seconds, service and whether another package used that service for at least a tenth of
its window. The service's `pg/` file gives idle and delayed bursts, load percentiles and the hop
between `localhost` and `container`.
A window with no sample uses the last sample before it and the first after it if either is
within 10 s. The `alone` job is ordinarily not sampled; `--alone-runs` gives its loaded timings
from the `sample-alone` mode.
Each row with a package-level `storetest clones:` event gives the clone count, admin wait,
create and pool-open seconds, and the wall seconds with a clone active. `mostly_clones` is
`yes` when that last figure is at least half the row's wall, and `-` if there is no summary.

All arms must be from one head SHA. With `--delay-runs` (`delay-1ms`), the wall growth divided by
the measured extra latency gives N, the number of round trips on the wall's critical path. N
times the idle serial p50 is a lower bound when the row's own trips are not faster than idle
ones. N times the load p50 is an estimate from the probe, not the row's own trips; it can
overstate. With `--half-delay-runs` (`delay-0.5ms`), each arm must have at least two runs.
The method checks the probe's controls before naming rows. A row is named when the bound is at
least half its plain wall, the full-delay walls are all above its plain walls, and extrapolating
the delayed walls back to zero delay agrees with the plain wall within the largest arm's range.
Each `--guard-job` names a job ID from `--delay-runs`. Rows of that job name must also pass
all three naming tests with that job-run left out of the full-delay arm. The guarded estimates
table gives both sets of figures. The guard does not change the method controls.
The delay axis uses each arm's median of the per-run growth of the serial burst total over the
plain median, divided by the delayed burst's trip count, on the row's service and localhost path.
The mixed control uses the same axis on its own path. The chain control uses the odd serial trips'
mean growth over the plain median as its axis and the sum of the even trips as its wall.
If the full arm's addition is not greater than the half arm's, the binding test has insufficient
evidence. Each delayed sleep must be less than 5 ms longer than the longest plain sleep of the
same job, service and path.
Batch growth must be at most one hundredth of the same job-run's serial burst's total growth
on the same service and path.
Both negative-control packages must have an estimate row, and neither may be named.
`roundtrips` refuses its runs with exit 1 for a missing job, record or measurement, an incompatible
arm, or a failed method check; it prints no named rows in those cases.

`kept --base-runs ID... --head-run ID... --base-sha B --head-sha H [--root DIR]` compares
each head run separately against each base job: Go tests (including subtests and their execution
ranks), the skip counter's control cases, and passing proof and changed shell harness cases.
In a run of the build graph each changed harness is a harness_test target of a test leg: kept
downloads the run's bazel-bep-<job>-<leg> artifacts and finds the target by its label in their
ordinary/bep.json, wherever the packing put it, then reads its test.log beside that file. The
target must have passed, with no `FAIL:` line, even if every case from the base still passes. A
run from before the graph-only cut keeps its verdicts in its jobs' logs instead: its pooled test
job's (TEST_JOB), its proof jobs', and those of the harnesses it ran as steps of their own
(DIRECT_HARNESS_STEPS), which must have a successful conclusion under their step's name and no
failure in the job's log. kept reads those there, so a changed harness compares across the cut;
it reads no Bazel target's log of a run from before the cut. A base run from before the cut that
is no merge group's must have run TEST_JOB when a changed harness is neither database-skips.test.sh
nor forced-order.test.sh.
Invocation and test names match across runs despite generated filenames, UUIDs, a test name's
reference to its own run's commit, and a loopback port (`127.0.0.1:<port>`) in a test's name; a
changed shell harness case's words match despite a `mktemp` path (`/tmp/tmp.<10 characters>`).
It also compares top-level Go test declarations in the two Git trees. Use the Bk runs among
`--base-runs` for the skip counter's nested control events. `--head-job JOB=RUN:JOB` supplies a
missing head job from another run at H; job names may be unambiguous names after ` / `.
`--changes FILE` takes target, action and reason, separated by tabs. A target is `package:Test`
(module-relative or full import path), a package for `moved:old->new`, or
`harness:case:description:rank` (empty case if none). A removal or rename explains an absence;
it cannot excuse a base pass now failing or skipping. Missing evidence or an unlisted change
exits 1.

`bars --run ID --packages IMPORT_PATH...` reads top-level Go test events from the latest
execution of each job that uploads them, including jobs outside envoy-go. Each requested
package must have a timed package pass or fail and at least one test pass or fail in the
same invocation. Only then does it print packages over 60 s or leaf tests over 1 s. A
test is a parent only if a child started while it was running, not if their names merely
share a prefix.
`--listed FILE` takes tab-separated package, test (empty for a package), seconds and
reason. Each item over its bar must be listed at or above its measured time. Without
`--accepted`, such an item is `listed, for the reviewer`. With `--accepted FILE`, it
also needs a row with its package, test (empty for a package) and the review's link,
separated by tabs. Missing evidence or an item without the required exception exits 1.

Exit 2 is a usage error, a set of runs refused by a command other than `roundtrips`, a gh call
for a run or its jobs that failed outright, or, for every mode that takes --root, a go.mod with
no module (or no go.mod at all), with the reason on stderr. The script talks to GitHub only
through the gh CLI and gh's own credentials, holds every response in memory but the job logs
`kept` reads, which it reads a line at a time as gh prints them, and writes no file but the
artifacts gh downloads into its temporary directory, each removed once read.

Standard library only. Its tests are in go_cpu_record.test.sh.
"""

import argparse
import datetime
import functools
import importlib.util
import json
import math
import os
import re
import shutil
import statistics
import subprocess
import sys
import tempfile
from bisect import bisect_left, bisect_right
from collections import Counter, defaultdict, deque
from dataclasses import dataclass, field
from pathlib import Path

# No __pycache__ beside the scripts this one loads below: it writes no file but the artifacts it
# downloads, as its header says.
sys.dont_write_bytecode = True
import leg_selection  # noqa: E402  (beside this script)
from go_build_tags import go_skips_dir  # noqa: E402

# go-cpu-runner.py, loaded by its path, since its hyphens keep it from an import. Its row reader,
# its row classes and IN_TOTAL, the classes its job line adds up, are the ones used here, so a
# job's total here is that line's cpu= by one definition of what the total holds.
RUNNER_SPEC = importlib.util.spec_from_file_location("go_cpu_runner", Path(__file__).with_name("go-cpu-runner.py"))
go_cpu_runner = importlib.util.module_from_spec(RUNNER_SPEC)
RUNNER_SPEC.loader.exec_module(go_cpu_runner)
is_number, read_rows = go_cpu_runner.is_number, go_cpu_runner.read_rows
ROW_CLASSES, IN_TOTAL = go_cpu_runner.ROW_CLASSES, go_cpu_runner.IN_TOTAL

REPO = "cybermonklabs/legion"
# The page of a run's jobs: GitHub answers a page of 100 jobs of a large run with HTTP 502, and
# one of 30 in time.
JOBS_PAGE = 30
# The fewest runs a spread is measured over.
MIN_RUNS = 5
UNKNOWN = "UNKNOWN"

# The display name of ci.yaml's envoy-go job, which calls ci-job-envoy-go.yaml: GitHub names each
# called job's check run `<caller> / <called job>`.
ENVOY_GO_CALLER = "envoy-go"
# The native legs ci.yaml still runs, in the order the tables print them.
NATIVE_LEGS = tuple(f"{ENVOY_GO_CALLER} / envoy-go (leg {leg})" for leg in range(1, 6))
# The Go jobs the graph-only cut deleted, whose work now runs as Bazel targets in ci.yaml's test
# legs. job_runs asks for them only of a run from before the cut, which holds one of them.
HISTORICAL_GO_JOBS = (
    "envoy-go / envoy-go (alone share)",
    "envoy-go / envoy-go (race-impossible share)",
    "envoy-go / envoy-go (skip counter share)",
    "envoy-go / envoy-go (natslive share)",
)
HISTORICAL_JOBS = HISTORICAL_GO_JOBS + ("envoy-go-checks / envoy-go-checks-share",)
COUNTED_JOBS = NATIVE_LEGS + HISTORICAL_JOBS
# The Go jobs, whose artifacts keep the CPU rows.
GO_JOBS = NATIVE_LEGS + HISTORICAL_GO_JOBS
IDLE_ROUNDTRIPS_STEP_PREFIX = "Time round trips to the idle service"
ALONE_JOB, RACE_IMPOSSIBLE_JOB, SKIP_COUNTER_JOB, NATSLIVE_JOB = HISTORICAL_GO_JOBS
# Older names of the historical jobs, read under the names above without changing their recorded jobs.
HISTORICAL_JOB_NAMES = {
    "envoy-go / envoy-go (alone)": ALONE_JOB,
    "envoy-go / envoy-go (race-impossible)": RACE_IMPOSSIBLE_JOB,
    "envoy-go / envoy-go (skip counter)": SKIP_COUNTER_JOB,
    "envoy-go / envoy-go (natslive)": NATSLIVE_JOB,
    "envoy-go-checks / envoy-go-checks": HISTORICAL_JOBS[-1],
}
SKIP_COUNTER_STEP = "Test the database skip counter"
# The pg-stat run's invocation in the race-impossible job of runs from before the graph-only cut:
# its gotestsum file before the Bazel cutover; then the events the job's Bazel step wrote for the
# pg-stat unit's one target; then the events it wrote for api_pg_stat_test in the race-impossible
# unit, which ran the job's four targets in one bazel test; and last that file under the name of
# its first run, shard and attempt (-1-0-1).
PG_STAT_INVOCATIONS = (
    "race-impossible-internal-dispatch-api-pg-stat",
    "bazel-pg-stat-1-packages-envoy-internal-dispatch-api-api_pg_stat_test",
    "bazel-race-impossible-1-packages-envoy-internal-dispatch-api-api_pg_stat_test",
    "bazel-race-impossible-1-packages-envoy-internal-dispatch-api-api_pg_stat_test-1-0-1",
)
PG_STAT_PACKAGE = "internal/dispatch/api"
# The name of a native leg's artifact, and of a Go job's in a run from before the graph-only cut,
# by its job id. A test leg of the build graph keeps its Go evidence in its bazel-bep-<job>-<leg>
# artifact instead (graph_go_ledgers), which no job id names.
ARTIFACT = "go-test-events-{}"
# The Go results of one invocation of a Go ledger: each go_test, and each wrapper whose data holds
# a ci-inner go_test (a Go service_test), that its BEP configured, one label a line.
GO_TARGETS = "go-targets.txt"
# The runs of a test leg whose Go ledger .github/scripts/ci-leg.sh keeps under
# <run>/go-test-events/ of the leg's artifact: its ordinary run, and on a scheduled run of main the
# daily pair's fresh run. A leg of no test runs neither; its empty-part record is what
# leg_selection.Leg.short_of holds it to.
LEG_RUNS = ("ordinary", "fresh")
LEG_EVENTS = "go-test-events"
# What gh run download prints when the run has no artifact of the name asked for (gh 2.98.0).
NO_ARTIFACT = "no artifact matches any of the names or patterns provided"
# The module's directory in the checkout: a row's cwd is relative to GITHUB_WORKSPACE, the
# checkout's root.
MODULE_DIR = "packages/envoy"
# A total agrees with the cpu= of its log's job line, which has two decimals, within this.
ROUNDING = 0.01
# What a job's events show of a package, the one that counts first where its files differ.
RAN = "ran a test binary"
FAILED_BUILD = "failed to build"
NO_TEST_FILES = "no test files"
NOT_RUN = "ran no test binary"
SHOWS = (RAN, FAILED_BUILD, NO_TEST_FILES, NOT_RUN)

# The step each Go job runs to install Bazel and restore its caches: setup, not test, in that
# job's steps.
BAZEL_SETUP_STEP = "Set up Bazel"
# The setup steps, by the starts of their names as the jobs API gives them: what a job does before
# its tests (a leg's steps: `Set up job`, `Initialize containers`, `Run actions/checkout@<sha>`,
# `Run ./.github/actions/setup-bun`, `Run bun install --frozen-lockfile`, `Run actions/setup-go@
# <sha>`, `Run actions/cache/restore@<sha>`, `Read the service's settings back`, ...). Each is a
# factor of its own, since one slow setup step stretches the wall without touching the tests.
SETUP_STEPS = (
    "Set up job",
    "Initialize containers",
    "Run actions/checkout",
    "Run ./.github/actions/setup-bun",
    "Run bun install",
    "Run actions/setup-go",
    "Run ./.github/actions/install-",
    "Install ",
    "Run actions/cache/restore",
    "Read the service's settings back",
    "Check the service allows",
    "Postgres service version",
    "Pull test container images",
    "Record the runner's facts",
    "Sample the service's connections",
    "Start a Postgres that preloads",
    IDLE_ROUNDTRIPS_STEP_PREFIX,
    BAZEL_SETUP_STEP,
)
# The setup step whose seconds are the factor cache_restore_s, so it has no `setup` column too.
CACHE_RESTORE_STEP = "Run actions/cache/restore"
# The steps that are neither setup nor test: what runs after the tests to report and clean up.
# Every other step is a test step.
NOT_TEST_STEP_NAMES = ("Stop containers", "Complete job")
NOT_TEST_STEP_PREFIXES = ("Post ", "Report ", "Upload ")

NUMERIC = "numeric"
CATEGORICAL = "categorical"
# The factors of a row, in the order its columns print, each with its kind.
LOG_FACTORS = (
    ("region", CATEGORICAL),
    ("worker_id", CATEGORICAL),
    ("image_version", CATEGORICAL),
    ("model", CATEGORICAL),
    ("cpus", NUMERIC),
    ("probe_one", NUMERIC),
    ("probe_all", NUMERIC),
    ("busy", NUMERIC),
    ("steal", NUMERIC),
    ("iowait", NUMERIC),
    ("cache_key", CATEGORICAL),
    ("cache_kind", CATEGORICAL),
)
# The factors of the log's `go-cpu usage:` line that a row prints after cache_restore_s.
USAGE_FACTORS = (("new_cache_entries", NUMERIC), ("postgres_cpu", NUMERIC))
SETUP_COLUMNS = tuple(f"setup {prefix.strip()}" for prefix in SETUP_STEPS if prefix != CACHE_RESTORE_STEP)
# The per-package ratios, each a median over the packages of its group.
RATIO_COLUMNS = tuple(
    f"{group}package_{measure}" for group in ("", "postgres_", "other_") for measure in ("cpu", "wall")
)
FACTORS = (
    (("queue_s", NUMERIC),)
    + LOG_FACTORS
    + (("cache_restore_s", NUMERIC),)
    + USAGE_FACTORS
    + tuple((column, NUMERIC) for column in RATIO_COLUMNS)
    + tuple((column, NUMERIC) for column in SETUP_COLUMNS)
)
ROW_COLUMNS = ("run", "job", "id", "conclusion", "wall_s", "test_s", "d", "d_test") + tuple(
    name for name, _ in FACTORS
)

# The decision rule's bars, each as the header gives it.
RANK_BAR = 0.5
ETA_BAR = 0.5
MIN_JOB_RUNS_A_VALUE = 2
EFFECT_SHARE_OF_SPREAD = 0.5
METHODS = {"spearman": ("Spearman", "rho"), "pearson": ("Pearson", "r")}

# The rule of dispatch://INFRA-6312's analysis plan for the packages that use Postgres: the test
# helpers that open a database, as the ends of Go import paths, and the variables that name one.
POSTGRES_IMPORTS = ("storetest", "testpg", "testpg/testdb", "cipher/store/storetest", "pgmigrate/pgmigratetest")
POSTGRES_VARIABLES = ("DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL")
POSTGRES_IMPORT_SUFFIXES = tuple("/" + name for name in POSTGRES_IMPORTS)
POSTGRES_VARIABLE = re.compile(r"\b(?:" + "|".join(POSTGRES_VARIABLES) + r")\b")
DEFAULT_PACKAGES_ROOT = Path(__file__).resolve().parents[2] / MODULE_DIR

LOG_LINE = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{7}Z ")
FIELD = re.compile(r'(\w+)=("[^"]*"|\S*)')
GO_LAYOUT = re.compile(r"\s+|//[^\n]*|/\*.*?\*/", re.S)
GO_BUILD_IGNORE = re.compile(r"//go:build[ \t]+ignore[ \t]*")
GO_COMMENT_OR_LITERAL = re.compile(r'''//[^\n]*|/\*.*?\*/|"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|`[^`]*`''', re.S)
GO_PACKAGE = re.compile(r"package\s+\w+\s*;?")
GO_IMPORT_DECL = re.compile(r"\s*import\b\s*(?:\(([^)]*)\)|([^\n;]*))\s*;?")
GO_IMPORT_SPEC = re.compile(r'(?:^|;)\s*(?:[\w.]+\s+)?["`]([^"`]+)["`]', re.M)
# A go.mod's module directive, whose path may be quoted.
GO_MODULE = re.compile(r'^module\s+"?([^\s"]+)', re.M)


class Failure(Exception):
    """A usage error, a refused set of runs, a gh call that failed outright, or a --root with no
    module: exit 2."""


class MissingEvidence(Failure):
    """Missing or incompatible measurement evidence: exit 1."""


# ------------------------------------------------------------------------------------ GitHub


def last_line(text: str) -> str:
    lines = [line for line in text.splitlines() if line.strip()]
    return lines[-1].strip() if lines else "it printed nothing"


def gh(args: list[str]) -> tuple[int, bytes, str]:
    try:
        done = subprocess.run(["gh", *args], capture_output=True, check=False)
    except OSError as error:
        raise Failure(f"could not run gh: {error}") from error
    return done.returncode, done.stdout, done.stderr.decode("utf-8", "replace")


def gh_json(endpoint: str) -> object:
    code, out, err = gh(["api", endpoint])
    if code != 0:
        raise Failure(f"gh api {endpoint} exited {code}: {last_line(err)}")
    try:
        return json.loads(out)
    except ValueError as error:
        raise Failure(f"gh api {endpoint} printed no JSON: {error}") from error


@functools.cache
def read_jobs(run_id: int, *, first_attempt: bool = False) -> list[dict]:
    """Read all jobs of a run, including carried-over copies, or only its first attempt. Read once
    a process: coverage asks for a run's Go jobs and for its test legs, and the pages do not change
    while it runs. Callers do not change the list."""
    jobs: list[dict] = []
    page = 1
    while True:
        base = f"repos/{REPO}/actions/runs/{run_id}"
        path = "attempts/1/jobs?" if first_attempt else "jobs?filter=all&"
        endpoint = f"{base}/{path}per_page={JOBS_PAGE}&page={page}"
        payload = gh_json(endpoint)
        batch = payload.get("jobs") if isinstance(payload, dict) else None
        total = payload.get("total_count") if isinstance(payload, dict) else None
        if not isinstance(batch, list) or not isinstance(total, int):
            raise Failure(f"gh api {endpoint} gave no jobs list and total_count")
        jobs.extend(job for job in batch if isinstance(job, dict))
        if len(jobs) >= total:
            return jobs
        if not batch:
            raise Failure(f"gh api {endpoint} gave no jobs, with {len(jobs)} of the run's {total} read")
        page += 1


def jobs_by_name(run_id: int, *, first_attempt: bool = False, names: set[str] | None = None) -> dict[str, dict]:
    """Choose the latest execution, not a newer id for the same execution."""
    def execution(job):
        return job.get("started_at") or "", job.get("completed_at") or "", -job["id"]

    selected = {}
    for job in read_jobs(run_id, first_attempt=first_attempt):
        name = job.get("name")
        name = HISTORICAL_JOB_NAMES.get(name, name)
        if names is not None and name not in names:
            continue
        if name in selected:
            if first_attempt:
                raise Failure(f"run {run_id} holds multiple jobs named {name}")
            if execution(job) <= execution(selected[name]):
                continue
        selected[name] = job
    return selected


def job_attempt(job: dict | None) -> str:
    return str(job.get("run_attempt", UNKNOWN)) if job is not None else "-"


def read_log(job_id: int) -> tuple[str | None, str | None]:
    """The job's log, or None and gh's reason."""
    endpoint = f"repos/{REPO}/actions/jobs/{job_id}/logs"
    code, out, err = gh(["api", "--allow-escape-sequences", endpoint])
    if code != 0:
        return None, f"gh api --allow-escape-sequences {endpoint} exited {code}: {last_line(err)}"
    return out.decode("utf-8", "replace"), None


# ------------------------------------------------------------------------------ the set of runs


def parse_time(text: object) -> datetime.datetime | None:
    if not isinstance(text, str):
        return None
    try:
        return datetime.datetime.fromisoformat(text.replace("Z", "+00:00"))
    except ValueError:
        return None


def seconds_between(start: object, end: object) -> float | None:
    a, b = parse_time(start), parse_time(end)
    return None if a is None or b is None else (b - a).total_seconds()


def read_set(run_ids: list[int]) -> tuple[list[dict], str]:
    """The runs, refused as the header says before any of their jobs is read, and their commit."""
    if len(run_ids) < MIN_RUNS:
        raise Failure(
            f"at least five runs of one commit are needed to measure a spread, and {len(run_ids)} were given: "
            + " ".join(map(str, run_ids))
        )
    repeated = sorted(run for run, count in Counter(run_ids).items() if count > 1)
    if repeated:
        raise Failure("run ids given more than once: " + " ".join(map(str, repeated)))
    runs = []
    for run_id in run_ids:
        run = gh_json(f"repos/{REPO}/actions/runs/{run_id}")
        if not isinstance(run, dict) or not isinstance(run.get("head_sha"), str):
            raise Failure(f"gh api repos/{REPO}/actions/runs/{run_id} gave no head_sha")
        runs.append({"id": run_id, **{key: run.get(key) for key in ("head_sha", "run_attempt", "created_at")}})
    problems = [
        f"run {run['id']} is attempt {run['run_attempt']}: the reader reads the jobs of attempt 1, "
        "and a re-run is a run of its own"
        for run in runs
        if run["run_attempt"] != 1
    ]
    if len({run["head_sha"] for run in runs}) > 1:
        problems.append(
            "the runs are of more than one commit, and a spread is one commit's:\n"
            + "\n".join(f"  {run['id']} {run['head_sha']}" for run in runs)
        )
    if problems:
        raise Failure("\n".join(problems))
    return runs, runs[0]["head_sha"]


def job_runs(
    runs: list[dict], *, names: tuple[str, ...] = COUNTED_JOBS, first_attempt: bool = False,
) -> list[dict]:
    """One entry for each requested job of each run, in run order then job order. A run that holds
    none of HISTORICAL_JOBS is from after the graph-only cut, so none of them is requested of it."""
    entries = []
    wanted = set(names)
    for run in runs:
        by_name = jobs_by_name(run["id"], first_attempt=first_attempt, names=wanted)
        before_cut = any(name in by_name for name in HISTORICAL_JOBS)
        for name in names:
            if name in HISTORICAL_JOBS and not before_cut:
                continue
            job = by_name.get(name)
            if job is None:
                absent = {"run": run, "name": name, "id": None, "conclusion": "absent", "wall": None, "job": None}
                entries.append(absent)
                continue
            entries.append(
                {
                    "run": run,
                    "name": name,
                    "id": job.get("id"),
                    "conclusion": job.get("conclusion") or job.get("status") or UNKNOWN,
                    "wall": seconds_between(job.get("started_at"), job.get("completed_at")),
                    "job": job,
                }
            )
    return entries


def spread_of(entries: list[dict]) -> dict | None:
    """The successful job-runs' n, min, median, max and spread, with the job ids of the min and
    the max (the first of several that tie), or None where none succeeded."""
    walls = [(e["wall"], e["id"]) for e in entries if e["conclusion"] == "success" and e["wall"] is not None]
    if not walls:
        return None
    values = [wall for wall, _ in walls]
    low, high, median = min(values), max(values), statistics.median(values)
    return {
        "n": len(values),
        "min": low,
        "median": median,
        "max": high,
        "spread": (high - low) / median if median > 0 else None,
        "min_job": next(job for wall, job in walls if wall == low),
        "max_job": next(job for wall, job in walls if wall == high),
    }


def number(value: float | None, unknown: str = UNKNOWN) -> str:
    if value is None:
        return unknown
    if float(value).is_integer():
        return str(int(value))
    return f"{value:.10g}"


def fraction(value: float | None) -> str:
    return UNKNOWN if value is None else f"{value:.4f}"


def table(title: str, columns: tuple[str, ...] | list[str], rows: list[list[str]]) -> None:
    """A table as every subcommand prints it: a title line, a tab-separated header and rows, and
    a blank line after."""
    print(f"== {title}")
    print("\t".join(columns))
    for row in rows:
        print("\t".join(row))
    print()


def set_title(runs: list[dict], sha: str) -> str:
    return f"{len(runs)} runs of {sha}, attempt 1 ({' '.join(str(run['id']) for run in runs)})"


# ------------------------------------------------------------------------------------- spread


def spread_command(args: argparse.Namespace) -> int:
    runs, sha = read_set(args.runs)
    entries = job_runs(runs, first_attempt=True)
    rows = []
    thin = []
    for name in (name for name in COUNTED_JOBS if any(e["name"] == name for e in entries)):
        mine = [e for e in entries if e["name"] == name]
        others = Counter(e["conclusion"] for e in mine if e["conclusion"] != "success")
        not_counted = ", ".join(f"{conclusion} {count}" for conclusion, count in others.items()) or "-"
        stats = spread_of(mine)
        if stats is None:
            rows.append([name, "0", "-", "-", "-", "-", "-", "-", not_counted])
        else:
            spread_text = "-" if stats["spread"] is None else f"{100 * stats['spread']:.1f} %"
            rows.append(
                [name, str(stats["n"]), number(stats["min"]), number(stats["median"]), number(stats["max"]), spread_text]
                + [str(stats["min_job"]), str(stats["max_job"]), not_counted]
            )
        n = 0 if stats is None else stats["n"]
        if n < MIN_RUNS:
            thin.append(f"{name} ({n})")
    table(
        f"spread: {set_title(runs, sha)}",
        ("job", "n", "min_s", "median_s", "max_s", "spread", "min_job", "max_job", "not_counted"),
        rows,
    )
    table(
        "job-runs",
        ("run", "job", "id", "conclusion", "wall_s"),
        [[str(e["run"]["id"]), e["name"], number(e["id"], "-"), e["conclusion"], number(e["wall"])] for e in entries],
    )
    if thin:
        print(
            "go_cpu_record.py spread: fewer than five successful job-runs, too few for a spread to compare a change "
            "against: " + ", ".join(thin),
            file=sys.stderr,
        )
        return 1
    return 0


# ------------------------------------------------------------------------------------ factors


def as_number(text: object) -> float | None:
    """A figure as a log line spells it, or None for UNKNOWN, NONE or anything else no finite
    number."""
    try:
        value = float(text)
    except (TypeError, ValueError):
        return None
    return value if math.isfinite(value) else None


def log_lines(text: str):
    """The text of each line of a job log after its timestamp, with every \\x1b removed."""
    for line in text.lstrip("\ufeff").replace("\x1b", "").splitlines():
        if LOG_LINE.match(line):
            yield line[29:]


def fields(text: str) -> dict[str, str]:
    """The key=value pairs of a `go-cpu` line, a quoted value without its quotes."""
    return {key: value[1:-1] if value.startswith('"') else value for key, value in FIELD.findall(text)}


def log_facts(text: str) -> dict:
    """The factors a job's log gives, each read from its first line of the kind."""
    facts: dict = {}
    after_image = False
    restore_key = False
    for line in log_lines(text):
        if line.startswith("Region: "):
            facts.setdefault("region", line[len("Region: ") :].strip() or None)
        elif line.startswith("Worker ID: "):
            facts.setdefault("worker_id", line[len("Worker ID: ") :].strip() or None)
        elif line.startswith("Image: "):
            after_image = True
        elif line.startswith("Version: ") and after_image:
            facts.setdefault("image_version", line[len("Version: ") :].strip() or None)
        elif line.startswith("go-cpu runner: ") and "cpus" not in facts:
            runner = fields(line[len("go-cpu runner: ") :])
            model = runner.get("model")
            facts["model"] = model if model and model != UNKNOWN else None
            for key in ("cpus", "probe_one", "probe_all"):
                facts[key] = as_number(runner.get(key))
        elif line.startswith("go-cpu usage: ") and "busy" not in facts:
            usage = fields(line[len("go-cpu usage: ") :])
            for key in ("busy", "steal", "iowait", "new_cache_entries", "postgres_cpu"):
                facts[key] = as_number(usage.get(key))
        elif "cache_kind" in facts:
            continue
        elif line.startswith("Cache hit for restore-key: "):
            restore_key = True
        elif line.startswith("Cache restored from key: "):
            facts["cache_key"] = line[len("Cache restored from key: ") :].strip()
            facts["cache_kind"] = "restore-key" if restore_key else "hit"
        elif line.startswith("Cache not found for input keys"):
            facts["cache_key"] = "none"
            facts["cache_kind"] = "miss"
    return facts


def test_step(name: str) -> bool:
    return (not name.startswith(SETUP_STEPS) and name not in NOT_TEST_STEP_NAMES
            and not name.startswith(NOT_TEST_STEP_PREFIXES))


def step_facts(job: dict) -> dict:
    """The job's test seconds, its cache restore's seconds and each setup column's seconds, from
    the jobs API's steps: each a sum over the steps it covers, None where it covers none or a step
    of it has no times. A skipped step without times took none."""
    sums: dict[str, float | None] = {}

    def add(key: str, seconds: float | None) -> None:
        if seconds is None or (key in sums and sums[key] is None):
            sums[key] = None
        else:
            sums[key] = (sums.get(key) or 0.0) + seconds

    for step in job.get("steps") or []:
        name = step.get("name") or ""
        seconds = seconds_between(step.get("started_at"), step.get("completed_at"))
        if seconds is None and step.get("conclusion") == "skipped":
            seconds = 0.0
        prefix = next((p for p in SETUP_STEPS if name.startswith(p)), None)
        if prefix == CACHE_RESTORE_STEP:
            add("cache_restore_s", seconds)
        elif prefix is not None:
            add(f"setup {prefix.strip()}", seconds)
        elif test_step(name):
            add("test_s", seconds)
    return sums


def ratio_less_one(value: float | None, median: float | None) -> float | None:
    return None if value is None or not median else value / median - 1


def factor_rows(
    entries: list[dict], packages: "PostgresPackages", scratch: Path
) -> tuple[list[dict], list[tuple[int, str]], list[tuple[int, str]]]:
    """One row per job-run; the logs not read, each with gh's reason; and the Go job-runs whose
    artifact gave no row, each with why."""
    rows = []
    unread = []
    no_artifact = []
    for e in entries:
        if e["job"] is None:
            continue
        job = e["job"]
        ran = e["conclusion"] != "skipped"
        row: dict = {"run": e["run"]["id"], "job": e["name"], "id": e["id"], "conclusion": e["conclusion"], "ran": ran}
        row["wall_s"] = e["wall"] if ran else None
        steps = step_facts(job)
        row["test_s"] = steps.get("test_s") if ran else None
        row["queue_s"] = seconds_between(e["run"]["created_at"], job.get("started_at"))
        for column in ("cache_restore_s",) + SETUP_COLUMNS:
            row[column] = steps.get(column)
        facts: dict = {}
        if ran:
            text, why = read_log(e["id"])
            if text is None:
                unread.append((e["id"], why))
            else:
                facts = log_facts(text)
        for name, _ in LOG_FACTORS + USAGE_FACTORS:
            row[name] = facts.get(name)
        if ran and e["name"] in GO_JOBS:
            found = fetch(e["run"]["id"], e["id"], scratch)
            why = no_rows(found, e["id"])
            if why is not None:
                no_artifact.append((e["id"], why))
            else:
                row["package_sums"] = package_sums(found["rows"])
        rows.append(row)
    for measure, d in (("wall_s", "d"), ("test_s", "d_test")):
        medians = {}
        for name in COUNTED_JOBS:
            values = [r[measure] for r in rows if r["job"] == name and r[measure] is not None]
            medians[name] = statistics.median(values) if values else None
        for r in rows:
            r[d] = ratio_less_one(r[measure], medians[r["job"]])
    package_ratios(rows, packages)
    return rows, unread, no_artifact


def package_ratios(rows: list[dict], packages: "PostgresPackages") -> None:
    """Sets each row's RATIO_COLUMNS, as the header gives them, from the package_sums of each row
    whose artifact gave rows."""
    by_package: dict[tuple[str, str], list[dict]] = {}
    for row in rows:
        for cwd, sums in row.get("package_sums", {}).items():
            by_package.setdefault((row["job"], cwd), []).append(sums)
    medians = {
        key: {measure: statistics.median(sums[measure] for sums in runs) for measure in ("cpu", "wall")}
        for key, runs in by_package.items()
    }
    groups = (
        ("", lambda postgres: True),
        ("postgres_", lambda postgres: postgres is True),
        ("other_", lambda postgres: postgres is False),
    )
    for row in rows:
        sums = row.get("package_sums", {})
        postgres = {cwd: packages.uses_postgres(package_dir(cwd)) for cwd in sums}
        for group, keep in groups:
            for measure in ("cpu", "wall"):
                ratios = [
                    package[measure] / medians[(row["job"], cwd)][measure]
                    for cwd, package in sums.items()
                    if keep(postgres[cwd]) and medians[(row["job"], cwd)][measure] > 0
                ]
                row[f"{group}package_{measure}"] = statistics.median(ratios) if ratios else None


def shown(column: str, value: object) -> str:
    if value is None:
        return UNKNOWN
    if column in ("d", "d_test") + RATIO_COLUMNS:
        return f"{value:.4f}"
    if isinstance(value, float):
        return number(value)
    return str(value)


def factors_command(args: argparse.Namespace) -> int:
    # A --root that holds no module gives no package a Postgres verdict; it is refused, as cpu and
    # coverage refuse it, before any gh call.
    packages = PostgresPackages(Path(args.root))
    runs, sha = read_set(args.runs)
    entries = job_runs(runs, first_attempt=True)
    with tempfile.TemporaryDirectory(prefix="go_cpu_record.") as scratch:
        rows, unread, no_artifact = factor_rows(entries, packages, Path(scratch))
    table(
        f"factors: {set_title(runs, sha)}; {len(rows)} job-runs of the counted jobs",
        ROW_COLUMNS,
        [[shown(column, row[column]) for column in ROW_COLUMNS] for row in rows],
    )
    table("logs not read", ("id", "why"), [[str(job), why] for job, why in unread])
    table("artifacts not read", ("id", "why"), [[str(job), why] for job, why in no_artifact])
    spreads = []
    for name in COUNTED_JOBS:
        stats = spread_of([e for e in entries if e["name"] == name])
        if stats is not None and stats["spread"] is not None:
            spreads.append(stats["spread"])
    median_spread = statistics.median(spreads) if spreads else None
    bar = None if median_spread is None else EFFECT_SHARE_OF_SPREAD * median_spread
    print(
        f"median spread of the counted jobs: {fraction(median_spread)} over the {len(spreads)} jobs with a "
        f"successful job-run; a numeric factor's effect must be at least half of it: {fraction(bar)}"
    )
    print()
    populations = (
        ("successful job-runs", lambda r: r["conclusion"] == "success"),
        ("all job-runs", lambda r: r["ran"]),
    )
    for population, keep in populations:
        for measure, d in (("whole wall", "d"), ("test steps", "d_test")):
            chosen = [
                {"d": r[d], **{name: r[name] for name, _ in FACTORS}} for r in rows if keep(r) and r[d] is not None
            ]
            for method in METHODS:
                decide(f"{population}, {measure}, {METHODS[method][0]}", chosen, FACTORS, method, bar)
    return 0


# ---------------------------------------------------------------------------- the decision rule


def ranks(values: list[float]) -> list[float]:
    """Each value's rank from 1, tied values sharing the mean of the ranks they span."""
    order = sorted(range(len(values)), key=lambda i: values[i])
    result = [0.0] * len(values)
    start = 0
    while start < len(order):
        end = start
        while end + 1 < len(order) and values[order[end + 1]] == values[order[start]]:
            end += 1
        for k in range(start, end + 1):
            result[order[k]] = (start + end) / 2 + 1
        start = end + 1
    return result


def pearson(xs: list[float], ys: list[float]) -> float | None:
    """Pearson's r, or None for fewer than three pairs or a side that does not vary."""
    if len(xs) < 3 or min(xs) == max(xs) or min(ys) == max(ys):
        return None
    mx, my = math.fsum(xs) / len(xs), math.fsum(ys) / len(ys)
    sxy = math.fsum((x - mx) * (y - my) for x, y in zip(xs, ys))
    sxx = math.fsum((x - mx) ** 2 for x in xs)
    syy = math.fsum((y - my) ** 2 for y in ys)
    return sxy / math.sqrt(sxx * syy)


def spearman(xs: list[float], ys: list[float]) -> float | None:
    return pearson(ranks(xs), ranks(ys))


def slope(xs: list[float], ys: list[float]) -> float:
    """The slope of the least-squares line of ys on xs, whose xs vary."""
    mx, my = math.fsum(xs) / len(xs), math.fsum(ys) / len(ys)
    return math.fsum((x - mx) * (y - my) for x, y in zip(xs, ys)) / math.fsum((x - mx) ** 2 for x in xs)


def eta_squared(groups: dict) -> float | None:
    """The share of the variance of all the groups' values that lies between the groups' means, or
    None where the values do not vary."""
    values = [y for ys in groups.values() for y in ys]
    if min(values) == max(values):
        return None
    mean = math.fsum(values) / len(values)
    total = math.fsum((y - mean) ** 2 for y in values)
    between = math.fsum(len(ys) * (math.fsum(ys) / len(ys) - mean) ** 2 for ys in groups.values())
    return between / total


def judge(rows: list[dict], name: str, kind: str, method: str, bar: float | None) -> dict:
    """The factor's statistic over the rows (each with its `d`), its effect, and whether it meets
    its bar, with a note saying why not."""
    pairs = [(r[name], r["d"]) for r in rows if r.get(name) is not None]
    values = list(dict.fromkeys(value for value, _ in pairs))
    result = {
        "factor": name,
        "kind": kind,
        "n": len(pairs),
        "left_out": len(rows) - len(pairs),
        "values": len(values),
        "statistic": "-",
        "value": None,
        "effect": None,
        "meets": "no",
        "note": "",
    }
    if not pairs:
        result["note"] = "no job-run gives it"
        return result
    if len(values) == 1:
        result["meets"] = "excluded"
        result["note"] = f"one value: {shown(name, values[0])}"
        return result
    ds = [d for _, d in pairs]
    if kind == NUMERIC:
        xs = [float(x) for x, _ in pairs]
        result["statistic"] = METHODS[method][1]
        result["value"] = (spearman if method == "spearman" else pearson)(xs, ds)
        result["effect"] = slope(xs, ds) * (max(xs) - min(xs))
        if result["value"] is None:
            result["note"] = "fewer than three job-runs, or d does not vary"
        elif abs(result["value"]) < RANK_BAR:
            result["note"] = f"|{result['statistic']}| under {RANK_BAR}"
        elif bar is None:
            result["note"] = "no median spread to set the bar"
        elif abs(result["effect"]) < bar:
            result["note"] = "effect under the bar"
        else:
            result["meets"] = "yes"
        return result
    groups: dict = {}
    for value, d in pairs:
        groups.setdefault(value, []).append(d)
    means = [math.fsum(ds) / len(ds) for ds in groups.values()]
    result["statistic"] = "eta2"
    result["value"] = eta_squared(groups)
    result["effect"] = max(means) - min(means)
    if result["value"] is None:
        result["note"] = "d does not vary"
    elif result["value"] < ETA_BAR:
        result["note"] = f"eta2 under {ETA_BAR}"
    elif min(len(ds) for ds in groups.values()) < MIN_JOB_RUNS_A_VALUE:
        result["note"] = "a value with one job-run"
    else:
        result["meets"] = "yes"
    return result


def described(result: dict) -> str:
    return f"{result['factor']} ({result['statistic']}={result['value']:.3f}, effect={result['effect']:.4f})"


def within(first: dict, second: dict, kinds: dict, rows: list[dict], method: str, bar: float | None) -> list[str]:
    """The first factor's statistic within each value of the second, or each half of it split at
    its median for a numeric one."""
    name = second["factor"]
    held = [r for r in rows if r.get(name) is not None]
    if kinds[name] == CATEGORICAL:
        values = sorted({r[name] for r in held})
        parts = [(f"{name}={value}", [r for r in held if r[name] == value]) for value in values]
    else:
        median = statistics.median(float(r[name]) for r in held)
        parts = [
            (f"{name}<={number(median)}", [r for r in held if float(r[name]) <= median]),
            (f"{name}>{number(median)}", [r for r in held if float(r[name]) > median]),
        ]
    lines = []
    for label, part in parts:
        result = judge(part, first["factor"], kinds[first["factor"]], method, bar)
        statistic = METHODS[method][1] if kinds[first["factor"]] == NUMERIC else "eta2"
        value = "undefined" if result["value"] is None else f"{result['value']:.3f}"
        lines.append(f"within {label} (n={len(part)}): {first['factor']} {statistic}={value}")
    return lines


def decide(title: str, rows: list[dict], factors, method: str, bar: float | None) -> None:
    """Prints each factor's statistic over the rows, then the verdict."""
    kinds = dict(factors)
    results = [judge(rows, name, kind, method, bar) for name, kind in factors]
    table(
        f"statistics: {title}",
        ("factor", "kind", "n", "left_out", "values", "statistic", "value", "effect", "meets", "note"),
        [
            [r["factor"], r["kind"], str(r["n"]), str(r["left_out"]), str(r["values"]), r["statistic"]]
            + ["-" if r["value"] is None else f"{r['value']:.3f}", "-" if r["effect"] is None else f"{r['effect']:.4f}"]
            + [r["meets"], r["note"] or "-"]
            for r in results
        ],
    )
    meeting = sorted((r for r in results if r["meets"] == "yes"), key=lambda r: -abs(r["effect"]))
    if not meeting:
        print("cause: not separated")
    else:
        if len(meeting) > 1:
            for r in meeting:
                print(f"meets: {described(r)}")
        print(f"cause: {described(meeting[0])}")
        if len(meeting) > 1:
            print("\n".join(within(meeting[0], meeting[1], kinds, rows, method, bar)))
    print()


def rule_command(args: argparse.Namespace) -> int:
    try:
        with open(args.table, encoding="utf-8") as file:
            payload = json.load(file)
    except (OSError, ValueError) as error:
        raise Failure(f"--table {args.table} could not be read as JSON: {error}") from error
    spread = payload.get("median_spread") if isinstance(payload, dict) else None
    rows = payload.get("rows") if isinstance(payload, dict) else None
    if not is_number(spread) or not isinstance(rows, list):
        raise Failure(f"--table {args.table} holds no median_spread number and rows list")
    names: dict[str, None] = {}
    for row in rows:
        if not isinstance(row, dict) or not is_number(row.get("d")):
            raise Failure(f"--table {args.table}: a row with no number d: {json.dumps(row)}")
        names.update(dict.fromkeys(key for key in row if key != "d"))
    factors = []
    for name in names:
        known = [row[name] for row in rows if row.get(name) is not None]
        if all(is_number(v) for v in known):
            factors.append((name, NUMERIC))
        elif all(isinstance(v, str) for v in known):
            factors.append((name, CATEGORICAL))
        else:
            raise Failure(f"--table {args.table}: factor {name} holds both numbers and strings")
    bar = EFFECT_SHARE_OF_SPREAD * spread
    print(f"median spread: {fraction(spread)}; a numeric factor's effect must be at least half of it: {fraction(bar)}")
    print()
    table_rows = [{"d": row["d"], **{name: row.get(name) for name in names}} for row in rows]
    decide(f"{args.table}, {METHODS[args.method][0]}", table_rows, factors, args.method, bar)
    return 0


# ---------------------------------------------------------------------------- Postgres packages


def go_source(text: str) -> str | None:
    """Remove Go comments, leaving literals and line boundaries. Skip `//go:build ignore`."""
    start = 0
    while layout := GO_LAYOUT.match(text, start):
        if GO_BUILD_IGNORE.fullmatch(layout[0].rstrip()):
            return None
        start = layout.end()
    return GO_COMMENT_OR_LITERAL.sub(
        lambda token: " " + "\n" * token[0].count("\n") if token[0].startswith("/") else token[0],
        text[start:],
    )


def go_imports(text: str) -> list[str]:
    """Read the import declarations immediately after the package clause, not source in strings."""
    package = GO_PACKAGE.match(text)
    if package is None:
        return []
    paths = []
    start = package.end()
    while declaration := GO_IMPORT_DECL.match(text, start):
        paths.extend(GO_IMPORT_SPEC.findall(declaration[1] if declaration[1] is not None else declaration[2]))
        start = declaration.end()
    return paths


def go_files(names: list[str]) -> list[str]:
    """The Go files among a directory's names: the go command skips every name that starts with .
    or _."""
    return sorted(name for name in names if name.endswith(".go") and not name.startswith((".", "_")))


@dataclass
class PostgresSource:
    file: str
    verb: str
    target: str

    def describe(self, *, dependency: bool = False) -> str:
        subject = self.file
        if dependency:
            subject = "which" if self.verb == "imports" else f"whose {self.file}"
        return f"{subject} {self.verb} {self.target}"


class PostgresPackages:
    """One module's test classification. Cache each package's own and test import edges separately."""

    def __init__(self, root: Path):
        self.root = root
        self.module = module = module_of(root)
        self.sources: dict[str, list[str]] = {}
        self.local: dict[str, str] = {}
        self.edges: dict[tuple[str, bool], tuple[dict[str, str], PostgresSource | None]] = {}
        self.reasons: dict[str, str | None] = {}
        for directory, subdirectories, files in os.walk(root):
            here = Path(directory)
            subdirectories[:] = [d for d in subdirectories if d != "vendor" and not go_skips_dir(here, d)]
            package = "" if here == root else here.relative_to(root).as_posix()
            sources = go_files(files)
            self.sources[package] = sources
            if sources:
                self.local[import_path(module, package)] = package

    def _read_edges(self, package: str, tests: bool) -> tuple[dict[str, str], PostgresSource | None]:
        imports: dict[str, str] = {}
        variable_reason = None
        for name in self.sources[package]:
            if name.endswith("_test.go") != tests:
                continue
            source = Path(package) / name
            text = go_source((self.root / source).read_text(encoding="utf-8-sig", errors="replace"))
            if text is None:
                continue
            shown = source.as_posix()
            for path in go_imports(text):
                if path in POSTGRES_IMPORTS or path.endswith(POSTGRES_IMPORT_SUFFIXES):
                    return {}, PostgresSource(shown, "imports", path)
                if path in self.local:
                    imports.setdefault(path, shown)
            if variable_reason is None and (variable := POSTGRES_VARIABLE.search(text)):
                variable_reason = PostgresSource(shown, "names", variable[0])
        return imports, variable_reason

    def _edges(self, package: str, tests: bool = False) -> tuple[dict[str, str], PostgresSource | None]:
        key = (package, tests)
        if key not in self.edges:
            self.edges[key] = self._read_edges(package, tests)
        return self.edges[key]

    def _find_reason(self, package: str) -> str | None:
        if not any(name.endswith("_test.go") for name in self.sources[package]):
            return None
        # Keep paths from test files first. Both internal and external tests also link the
        # tested package's non-test files.
        seen = set()
        for tests in (True, False):
            imports, direct = self._edges(package, tests)
            if direct is not None:
                return direct.describe()
            # A breadth-first walk yields a shortest path and visits each dependency once per root,
            # even if files kept from different build configurations give the graph a cycle.
            pending = deque((path, f"{source} imports {path}") for path, source in imports.items() if path not in seen)
            seen.update(imports)
            while pending:
                path, chain = pending.popleft()
                imports, direct = self._edges(self.local[path])
                if direct is not None:
                    return f"{chain}, {direct.describe(dependency=True)}"
                for dependency in imports:
                    if dependency not in seen:
                        seen.add(dependency)
                        pending.append((dependency, f"{chain}, which imports {dependency}"))
        return None

    def reason(self, package: str) -> str | None:
        if package not in self.reasons:
            self.reasons[package] = self._find_reason(package)
        return self.reasons[package]

    def uses_postgres(self, package: str | None) -> bool | None:
        """None when the CPU row has no package directory in this module."""
        if package not in self.sources:
            return None
        return self.reason(package) is not None


def packages_command(args: argparse.Namespace) -> int:
    root = Path(args.root)
    if not root.is_dir():
        raise Failure(f"--root {root} is no directory")
    packages = PostgresPackages(root)
    rows = []
    for package, sources in packages.sources.items():
        if sources:
            why = packages.reason(package)
            rows.append([package or ".", "no" if why is None else "yes", why or "-"])
    table(f"packages: {root}", ("package", "postgres", "why"), sorted(rows))
    return 0



# ------------------------------------------------------------------------------- the CPU record


def module_of(root: Path) -> str:
    """The module path that the module line of the go.mod under root names."""
    try:
        text = (root / "go.mod").read_text(encoding="utf-8")
    except OSError as error:
        raise Failure(f"--root {root}: its go.mod, which names the module, could not be read: {error}") from error
    found = GO_MODULE.search(text)
    if found is None:
        raise Failure(f"--root {root}: its go.mod has no module line")
    return found.group(1)


def package_dir(cwd: str) -> str | None:
    """A row's package directory under MODULE_DIR, "" for the module's own: a cwd under it, or for
    an outside row's absolute cwd the path after its last MODULE_DIR, where a harness ran a copy of
    the tree; None for any other cwd."""
    if os.path.isabs(cwd):
        _, found, after = cwd.rpartition(f"/{MODULE_DIR}/")
        if found:
            return after.rstrip("/")
        return "" if cwd.rstrip("/").endswith(f"/{MODULE_DIR}") else None
    if cwd == MODULE_DIR:
        return ""
    return cwd[len(MODULE_DIR) + 1 :] if cwd.startswith(f"{MODULE_DIR}/") else None


def import_path(module: str, package: str) -> str:
    return f"{module}/{package}" if package else module


def event_packages(artifact: Path) -> tuple[list[str], int, dict[str, str]]:
    """The events files at the artifact's top level, their lines that are no event, and for each
    package they name the first of SHOWS that one of the files shows of it."""
    files = sorted(path.name for path in artifact.glob("*.jsonl") if path.is_file())
    shows: dict[str, str] = {}
    bad = 0
    for name in files:
        seen: dict[str, dict[str, bool]] = {}
        with open(artifact / name, encoding="utf-8", errors="replace") as f:
            for line in f:
                if not line.strip():
                    continue
                try:
                    event = json.loads(line)
                except ValueError:
                    event = None
                if not isinstance(event, dict):
                    bad += 1
                    continue
                # A build event names its package by ImportPath alone, and the package's own fail
                # event carries the same failure as FailedBuild.
                package = event.get("Package")
                if not isinstance(package, str):
                    continue
                flags = seen.setdefault(package, dict.fromkeys(("test", "ended", "no_tests", "failed"), False))
                action, output = event.get("Action"), event.get("Output")
                if "FailedBuild" in event:
                    flags["failed"] = True
                if event.get("Test"):
                    # A test's own output is no word on its package, so only its runs count.
                    flags["test"] = flags["test"] or action == "run"
                    continue
                if action in ("pass", "fail"):
                    flags["ended"] = True
                if isinstance(output, str):
                    flags["no_tests"] = flags["no_tests"] or "[no test files]" in output
                    flags["failed"] = flags["failed"] or "[build failed]" in output or "[setup failed]" in output
        for package, flags in seen.items():
            if flags["test"] or (flags["ended"] and not flags["no_tests"] and not flags["failed"]):
                shown_here = RAN
            elif flags["failed"]:
                shown_here = FAILED_BUILD
            elif flags["no_tests"]:
                shown_here = NO_TEST_FILES
            else:
                shown_here = NOT_RUN
            if package not in shows or SHOWS.index(shown_here) < SHOWS.index(shows[package]):
                shows[package] = shown_here
    return files, bad, shows


def json_events(path: Path):
    with path.open(encoding="utf-8", errors="replace") as events:
        for line in events:
            try:
                event = json.loads(line)
            except ValueError:
                continue
            if isinstance(event, dict):
                yield event


def bep_label(event: dict, kind: str) -> str:
    """The label of a BEP event's id of the kind (testResult, testSummary), without the main
    repository's @@, or "" for an event of another kind."""
    return str(event["id"].get(kind, {}).get("label", "")).removeprefix("@@")


def bazel_cache_evidence(artifact: Path, *, ledger: bool = False) -> dict:
    """Read observed BEP results, never replayed logs, to account for a job's executed and reused
    Go results.

    The pre-execution ledger names every invocation, and each invocation's executed.jsonl names
    the events file of each executed result by its BEP id. Require a complete BEP event graph,
    every selected target, every Go summary/result, and the events of every executed result, so
    missing evidence cannot look like reuse. An invocation's Go results are the labels of its
    go-targets.txt (GO_TARGETS), a go_test's and a Go service_test's alike, each of which its BEP
    must configure; an invocation from before that file counts each go_test rule its BEP
    configured. With `ledger`, a graph leg's run, whose ledger ci-leg.sh always keeps, a missing
    bazel/ or go-targets.txt is a why, never an empty pass."""
    root = artifact / "bazel"
    if not root.exists():
        return {"why": f"no Go ledger: no {artifact.name}/bazel/"} if ledger else {}
    reused, executed, go_targets = 0, 0, 0
    try:
        names = [json.loads(line)["name"] for line in (root / "invocations.jsonl").read_text().splitlines()]
        if not names or len(names) != len(set(names)) or set(names) != {
                path.name for path in root.iterdir() if path.is_dir()}:
            raise ValueError("missing or duplicate invocation in the pre-execution ledger")
        for name in names:
            directory = root / name
            files = {json.dumps(record["id"], sort_keys=True): record["events"]
                     for record in map(json.loads, (directory / "executed.jsonl").read_text().splitlines())}
            selected = {line.strip() for line in (directory / "targets.txt").read_text().splitlines() if line.strip()}
            events = [json.loads(line) for line in (directory / "bep.json").read_text().splitlines()]
            identities = [json.dumps(event["id"], sort_keys=True) for event in events]
            announced = {json.dumps(child, sort_keys=True) for event in events for child in event.get("children", [])}
            if (not selected or len(identities) != len(set(identities))
                    or not announced.issubset(set(identities))
                    or not any(event.get("lastMessage") is True for event in events)
                    or not any(event.get("finished", {}).get("overallSuccess") is True
                               and event["finished"].get("exitCode", {}).get("code", 0) == 0
                               for event in events)):
                raise ValueError(f"{name}: incomplete or unsuccessful BEP")
            configured = {event["id"]["targetConfigured"]["label"].removeprefix("@@"): event.get("configured", {})
                          for event in events if "targetConfigured" in event["id"]}
            if not selected.issubset(configured):
                raise ValueError(f"{name}: selected target missing from BEP")
            listed = directory / GO_TARGETS
            if listed.exists():
                go_labels = {line.strip() for line in listed.read_text().splitlines() if line.strip()}
                if not go_labels.issubset(configured):
                    raise ValueError(f"{name}: {', '.join(sorted(go_labels - configured.keys()))} of {GO_TARGETS} "
                                     f"missing from BEP")
            elif ledger:
                raise ValueError(f"{name}: no {GO_TARGETS}, so which results are Go results is unknown")
            else:
                go_labels = {label for label, target in configured.items() if target.get("targetKind") == "go_test rule"}
            go_targets += len(go_labels)
            for label in sorted(go_labels):
                results = [event for event in events if bep_label(event, "testResult") == label]
                summaries = [event["testSummary"] for event in events if bep_label(event, "testSummary") == label]
                if (not results or not summaries
                        or any(summary.get("overallStatus") != BAZEL_PASSED for summary in summaries)
                        or sum(summary.get("totalRunCount", 0) for summary in summaries) != len(results)):
                    raise ValueError(f"{name}: missing Go results or summaries for {label}")
                for event in results:
                    result, identity = event["testResult"], event["id"]["testResult"]
                    if result.get("cachedLocally") is True or result.get("executionInfo", {}).get("cachedRemotely") is True:
                        if result.get("status") != BAZEL_PASSED:
                            raise ValueError(f"{name}: non-passing cached result for {label}")
                        reused += 1
                    else:
                        executed += 1
                        events_file = files.get(json.dumps(identity, sort_keys=True))
                        if events_file is None or not (artifact / events_file).is_file() or not any(
                                isinstance(row.get("Package"), str) for row in json_events(artifact / events_file)):
                            raise ValueError(f"{name}: no execution events for {label}")
        return {"reused": reused, "executed": executed, "go_targets": go_targets,
                "all_reused": reused > 0 and executed == 0 and not list(artifact.glob("*.jsonl"))}
    except (OSError, UnicodeError, ValueError, KeyError, TypeError, AttributeError) as error:
        return {"why": f"Bazel execution/reuse evidence: {error}"}


def artifacts_made(run: int) -> dict[str, str]:
    """When each artifact of the run that GitHub still holds was made, by its name: the list of
    the run's artifacts, every page of 100. A failed read raises Failure."""
    made, page, total = {}, 1, None
    while total is None or (page - 1) * 100 < total:
        listed = gh_json(f"repos/{REPO}/actions/runs/{run}/artifacts?per_page=100&page={page}")
        total = listed.get("total_count", 0) if isinstance(listed, dict) else 0
        for artifact in (listed.get("artifacts") or []) if isinstance(listed, dict) else []:
            if not artifact.get("expired") and artifact.get("created_at"):
                made[artifact["name"]] = max(made.get(artifact["name"], ""), artifact["created_at"])
        page += 1
    return made


def graph_go_ledgers(run: int, scratch: Path, jobs: dict[str, dict]) -> tuple[list[list[str]], list[str]]:
    """Each test leg's Go evidence in a graph run, read from its bazel-bep-<job>-<leg> artifact,
    never from an artifact named for a job's id: a row for each of LEG_RUNS the leg ran, whose
    ledger under <run>/go-test-events/ bazel_cache_evidence reads with the ledger required, so a run
    that kept none is UNKNOWN, not clean; and for a leg that ran no test, a validated empty part
    where its record is there, and UNKNOWN where it is not. The legs read are the ones the run's
    manifest says its route started (leg_selection.legs), each first held to what it owes by the
    decision every reader of the run's evidence shares (leg_selection.Leg.short_of: its artifact,
    its exact ordinary/bep.json or empty-part record, a result there for each label of its part);
    an artifact beside them is read too, and a manifest that cannot be read is UNKNOWN. A leg whose
    artifact GitHub made before the leg's latest attempt in `jobs` started is UNKNOWN: a re-run of a
    leg that uploaded nothing leaves the earlier attempt's. Returns the rows and the failures."""
    into = scratch / f"graph-go-{run}"
    code, _, err = gh(["run", "download", str(run), "-R", REPO, "-p", LEG_ARTIFACTS,
                       "-p", leg_selection.SELECTION_ARTIFACT, "-D", str(into)])
    try:
        if code != 0:
            why = (f"no artifact {LEG_ARTIFACTS}" if NO_ARTIFACT in err
                   else f"gh run download {run} -R {REPO} -p {LEG_ARTIFACTS} exited {code}: {last_line(err)}")
            return [["-", "-"] + ["-"] * 5 + [f"UNKNOWN: {why}"]], [f"run {run}'s test legs: UNKNOWN: {why}"]
        held = {path.name for path in into.iterdir() if path.is_dir() and path.name.startswith("bazel-bep-")}
        try:
            started, older = leg_selection.legs(into, run, held)
        except leg_selection.Unreadable as error:
            return ([[leg_selection.SELECTION_ARTIFACT, "-"] + ["-"] * 5 + [f"UNKNOWN: {error}"]],
                    [f"run {run}'s selection: UNKNOWN: {error}"])
        rows, failed = [], []
        if older:
            print(f"::warning::{older}", file=sys.stderr)
        owed = {leg.artifact: leg for leg in started}
        for name in leg_selection.unowed(started, held):
            why = leg_selection.unowed_why(name)
            rows.append([name, "-"] + ["-"] * 5 + [f"UNKNOWN: {why}"])
            failed.append(f"{name}: UNKNOWN: {why}")
        try:
            made = artifacts_made(run)
        except Failure as error:
            made = None
            rows.append(["-", "-"] + ["-"] * 5 + [f"UNKNOWN: {error}"])
            failed.append(f"run {run}'s list of artifacts: UNKNOWN: {error}")
        for name, leg in sorted(owed.items()):
            artifact = into / name
            job = jobs.get(f"{leg.job} ({leg.number})")
            if (made is not None and name in held and job is not None and job.get("started_at")
                    and made.get(name, "") < job["started_at"]):
                why = (f"GitHub made the artifact at {made.get(name) or 'no time it lists'}, before the leg's "
                       f"latest attempt (attempt {job.get('run_attempt', UNKNOWN)}) started at {job['started_at']}: "
                       f"it is an earlier attempt's")
                rows.append([name, "-"] + ["-"] * 5 + [f"UNKNOWN: {why}"])
                failed.append(f"{name}: UNKNOWN: {why}")
                continue
            # The one decision every reader of the run's evidence makes (leg_selection): the
            # artifact, its ordinary/bep.json or empty-part record, and a result for each label.
            why = leg.short_of(into)
            if why is not None:
                rows.append([name, "-"] + ["-"] * 5 + [f"UNKNOWN: {why}"])
                failed.append(f"{name}: UNKNOWN: {why}")
                continue
            if leg.empty:
                rows.append([name, "-"] + ["-"] * 5 + ["no test: a validated empty part"])
                continue
            ran = [leg_run for leg_run in LEG_RUNS if (artifact / leg_run).is_dir()]
            for leg_run in ran:
                events = artifact / leg_run / LEG_EVENTS
                evidence = bazel_cache_evidence(events, ledger=True)
                if "why" in evidence:
                    rows.append([artifact.name, leg_run] + ["-"] * 5 + [f"UNKNOWN: {evidence['why']}"])
                    failed.append(f"{artifact.name} {leg_run}: UNKNOWN: {evidence['why']}")
                    continue
                files, bad, _ = event_packages(events)
                verdict = (f"read: {evidence['executed']} executed, {evidence['reused']} reused"
                           if evidence["go_targets"] else "read: no Go result")
                rows.append([artifact.name, leg_run, str(evidence["go_targets"]), str(evidence["executed"]),
                             str(evidence["reused"]), str(len(files)), str(bad), verdict])
        return rows, failed
    finally:
        shutil.rmtree(into, ignore_errors=True)


def fetch(run: int, job: int, scratch: Path, *, inspect=None, bazel: bool = False) -> dict:
    """Read the downloaded CPU rows and optionally the caller's artifact data, and with `bazel` the
    artifact's Bazel execution and reuse evidence (bazel_cache_evidence).
    Remove the artifact as soon as the readers return."""
    name = ARTIFACT.format(job)
    into = scratch / name
    code, _, err = gh(["run", "download", str(run), "-R", REPO, "-n", name, "-D", str(into)])
    try:
        if code != 0:
            if NO_ARTIFACT in err:
                return {"why": f"no artifact {name}"}
            return {"why": f"gh run download {run} -R {REPO} -n {name} exited {code}: {last_line(err)}"}
        rows, bad = read_rows(into / "cpu")
        found: dict = {"rows": rows, "bad": bad}
        if bazel:
            found["bazel"] = bazel_cache_evidence(into)
        if inspect is not None:
            found["inspection"] = inspect(into, rows)
        return found
    finally:
        shutil.rmtree(into, ignore_errors=True)


def go_jobs(run: int) -> list[dict]:
    """The selected execution of each Go job of the run."""
    return job_runs([{"id": run}], names=GO_JOBS)


def no_rows(found: dict, job: int) -> str | None:
    """Why a fetched artifact gives no row, or None where it gives one."""
    if "why" in found:
        return found["why"]
    return None if found["rows"] else f"no row in the cpu/ of artifact {ARTIFACT.format(job)}"


def seconds(value: float | None) -> str:
    return UNKNOWN if value is None else f"{value:.2f}"


def pair(row: dict, first: str, second: str) -> float | None:
    """Two fields of a row added up, or None where either is no number."""
    a, b = row.get(first), row.get(second)
    return a + b if is_number(a) and is_number(b) else None


def plus(total: float | None, value: float | None) -> float | None:
    return None if total is None or value is None else total + value


def package_sums(rows: list[tuple[str, dict]]) -> dict[str, dict]:
    """Of rows as read_rows gives them, the sums of each package's test rows, by cwd: cpu (user_s +
    sys_s), own (self_user_s + self_sys_s) and children (children_user_s + children_sys_s), each
    None once a row lacks a number for it, wall (wall_s), and binaries, the number of its rows."""
    packages: dict[str, dict] = {}
    for kind, row in rows:
        if kind != "test":
            continue
        sums = packages.setdefault(row["cwd"], {"cpu": 0.0, "own": 0.0, "children": 0.0, "wall": 0.0, "binaries": 0})
        sums["cpu"] += row["user_s"] + row["sys_s"]
        sums["own"] = plus(sums["own"], pair(row, "self_user_s", "self_sys_s"))
        sums["children"] = plus(sums["children"], pair(row, "children_user_s", "children_sys_s"))
        sums["wall"] += row["wall_s"]
        sums["binaries"] += 1
    return packages


def logged_cpu(text: str) -> float | None:
    """The cpu= of the first `go-cpu job:` line of a job's log."""
    for line in log_lines(text):
        if line.startswith("go-cpu job: "):
            return as_number(fields(line[len("go-cpu job: ") :]).get("cpu"))
    return None


def read_cpu_invocations(artifact: Path, rows: list[tuple[str, dict]], entry: dict, module: str) -> list["InvocationRow"]:
    return invocation_rows(entry, rows, artifact_invocations(artifact), module, None)


def print_cpu_invocations(title: str, rows: list["InvocationRow"]) -> None:
    subtotals = defaultdict(lambda: defaultdict(lambda: [0.0, 0.0]))
    total = defaultdict(lambda: [0.0, 0.0])
    details = []
    for row in rows:
        group = "control" if row.invocation == "control" else row.kind
        for sums in (subtotals[row.package][group], total[group]):
            sums[0] += row.cpu_s
            sums[1] += row.cpu_wall_s
        details.append([
            row.key, row.selector, row.invocation, row.package, row.kind, str(row.row_id), row.test_run,
            unix_us(row.start), f"{row.cpu_s:.6f}", f"{row.cpu_wall_s:.6f}",
        ])
    table(f"invocations: {title}",
          ("key", "selector", "invocation", "package", "class", "row_id", "test_run", "start", "cpu_s", "wall_s"), details)
    groups = ("test", "outside", "control")
    columns = [f"{group}_{measure}_s" for group in (*groups, "total") for measure in ("cpu", "wall")]
    table(f"invocation subtotals: {title}", ["package", *columns], [
        [package, *(f"{value:.6f}" for group in groups for value in sums[group]),
         *(f"{sum(sums[group][i] for group in groups):.6f}" for i in range(2))]
        for package, sums in [*sorted(subtotals.items()), ("<job total>", total)]
    ])


def fetch_cpu_packages(run: int, entry: dict, scratch: Path, _module: str) -> dict:
    return fetch(run, entry["id"], scratch, bazel=True)


def fetch_cpu_invocations(run: int, entry: dict, scratch: Path, module: str) -> dict:
    return fetch(run, entry["id"], scratch, bazel=True,
                 inspect=lambda path, rows: read_cpu_invocations(path, rows, entry, module))


def print_cpu_package_details(title: str, found: dict, module: str) -> None:
    lines = []
    for cwd, sums in sorted(package_sums(found["rows"]).items(), key=lambda item: (-item[1]["cpu"], item[0])):
        package = package_dir(cwd)
        shown_as = cwd if package is None else f"./{package}" if package else "."
        lines.append(
            [shown_as, UNKNOWN if package is None else import_path(module, package)]
            + [seconds(sums[key]) for key in ("cpu", "own", "children", "wall")]
            + [str(sums["binaries"])]
        )
    table(f"packages: {title}", ("package", "import_path", "cpu_s", "self_s", "children_s", "wall_s", "binaries"), lines)


def print_cpu_invocation_details(title: str, found: dict, _module: str) -> None:
    print_cpu_invocations(title, found["inspection"])


def cpu_command(args: argparse.Namespace) -> int:
    module = module_of(Path(args.root))
    entries = go_jobs(args.run)
    summary = []
    failed = []
    if args.by_invocation:
        read_cpu, print_details = fetch_cpu_invocations, print_cpu_invocation_details
        shown_classes, skip_conclusions = ("test", "outside"), ("skipped",)
    else:
        read_cpu, print_details = fetch_cpu_packages, print_cpu_package_details
        shown_classes, skip_conclusions = ("test",), ()
    with tempfile.TemporaryDirectory(prefix="go_cpu_record.") as scratch:
        for e in entries:
            attempt = job_attempt(e["job"])
            if e["job"] is None:
                summary.append([e["name"], "-"] + ["-"] * 8 + ["absent", attempt])
                continue
            if e["conclusion"] in skip_conclusions:
                summary.append([e["name"], str(e["id"])] + ["-"] * 8 + ["skipped", attempt])
                continue
            title = f"{e['name']} ({e['id']})"
            try:
                found = read_cpu(args.run, e, Path(scratch), module)
            except (OSError, UnicodeError, MissingEvidence) as error:
                found = {"why": str(error)}
            why = no_rows(found, e["id"])
            reuse = found.get("bazel", {})
            # A bazel/ directory's evidence decides wherever it fails: an executed result with no
            # events fails a job that has rows too. Complete all-reused evidence explains no rows.
            if "why" not in found and reuse.get("why"):
                why = reuse["why"]
            elif why is not None and "why" not in found and not found["rows"] and not found["bad"] \
                    and reuse.get("all_reused"):
                why = None
            if why is not None:
                summary.append([e["name"], str(e["id"])] + ["-"] * 6 + [UNKNOWN, "-", f"UNKNOWN: {why}", attempt])
                failed.append(f"{title}: UNKNOWN: {why}")
                continue
            counts = dict.fromkeys(ROW_CLASSES, 0)
            apart = []
            total = 0.0
            for kind, row in found["rows"]:
                counts[kind] += 1
                if kind == "nested":
                    continue
                cpu = row["user_s"] + row["sys_s"]
                if kind in IN_TOTAL:
                    total += cpu
                if kind not in shown_classes:
                    own, children = pair(row, "self_user_s", "self_sys_s"), pair(row, "children_user_s", "children_sys_s")
                    apart.append(
                        [kind, row["cwd"], row["binary"], seconds(cpu), seconds(own), seconds(children)]
                        + [seconds(row["wall_s"]), "yes" if kind in IN_TOTAL else "no"]
                    )
            print_details(title, found, module)
            table(f"rows apart: {title}", ("class", "cwd", "binary", "cpu_s", "self_s", "children_s", "wall_s", "in_total"), apart)
            text, unread = read_log(e["id"])
            logged = None if text is None else logged_cpu(text)
            if text is None:
                verdict = f"UNKNOWN: its log was not read: {unread}"
            elif logged is None:
                verdict = "UNKNOWN: its log has no go-cpu job: line with a cpu="
            elif abs(total - logged) <= ROUNDING + 1e-9:
                verdict = "agrees"
            else:
                verdict = f"differs: {total:.2f} here, {logged:.2f} in its log"
            if verdict != "agrees":
                failed.append(f"{title}: {verdict}")
            if verdict == "agrees" and not found["rows"] and reuse.get("all_reused"):
                verdict = f"reused ({reuse['reused']} Go results; no execution)"
            summary.append(
                [e["name"], str(e["id"])]
                + [str(counts[kind]) for kind in ("test", "list", "outside", "run", "nested")]
                + [str(found["bad"]), seconds(total), seconds(logged), verdict, attempt]
            )
    table(
        f"cpu: run {args.run}",
        ("job", "id", "test", "list", "outside", "run", "nested", "bad", "cpu_s", "log_cpu_s", "verdict", "attempt"),
        summary,
    )
    return finish("cpu", entries, failed)


def finish(command: str, entries: list[dict], failed: list[str], *, legs: bool = False) -> int:
    """How cpu and coverage end, once their tables are printed: each failure on stderr, a run that
    holds none of the Go jobs among them and no test leg of the build graph (`legs`), and exit 1
    where there is one."""
    if all(e["job"] is None for e in entries) and not legs:
        failed.append("the run holds none of the Go jobs")
    for line in failed:
        print(f"go_cpu_record.py {command}: {line}", file=sys.stderr)
    return 1 if failed else 0


def coverage_command(args: argparse.Namespace) -> int:
    module = module_of(Path(args.root))
    entries = go_jobs(args.run)
    # A graph run's test legs keep their Go results' events in their own artifacts, and its
    # manifest says which legs owe them, whether or not any leg got as far as its upload step.
    jobs = jobs_by_name(args.run)
    graph = graph_run(jobs)
    summary, legs = [], []
    failed = []
    with tempfile.TemporaryDirectory(prefix="go_cpu_record.") as scratch:
        if graph:
            legs, leg_failures = graph_go_ledgers(args.run, Path(scratch), jobs)
            failed.extend(leg_failures)
        for e in entries:
            attempt = job_attempt(e["job"])
            if e["job"] is None:
                summary.append([e["name"], "-"] + ["-"] * 5 + ["absent", attempt])
                continue
            found = fetch(args.run, e["id"], Path(scratch), bazel=True,
                          inspect=lambda path, _: event_packages(path))
            why = found.get("why")
            reuse = found.get("bazel", {})
            if why is None:
                files, bad_lines, packages = found["inspection"]
                if reuse.get("why"):
                    why = reuse["why"]
                elif not files and not reuse.get("all_reused"):
                    why = f"no events: no *.jsonl beside the cpu/ of artifact {ARTIFACT.format(e['id'])}"
            if why is not None:
                summary.append([e["name"], str(e["id"])] + ["-"] * 5 + [f"UNKNOWN: {why}", attempt])
                failed.append(f"{e['name']} ({e['id']}): UNKNOWN: {why}")
                continue
            rows_of: Counter[str] = Counter()
            for kind, row in found["rows"]:
                package = package_dir(row["cwd"]) if kind in ("test", "outside") else None
                if package is not None:
                    rows_of[import_path(module, package)] += 1
            lines = []
            missing = []
            for package, shows in sorted(packages.items()):
                rows = rows_of[package]
                if shows != RAN:
                    verdict = "needs no row"
                elif rows:
                    verdict = "covered"
                else:
                    verdict = "MISSING"
                    missing.append(package)
                lines.append([package, shows, str(rows), verdict])
            table(f"coverage: {e['name']} ({e['id']})", ("package", "events", "rows", "verdict"), lines)
            ran = sum(shows == RAN for shows in packages.values())
            summary.append(
                [e["name"], str(e["id"]), str(len(files)), str(bad_lines)]
                + [str(ran), str(ran - len(missing)), str(len(missing)),
                   "MISSING" if missing else f"reused ({reuse['reused']} Go results)" if not files else "covered", attempt]
            )
            failed.extend(
                f"{e['name']} ({e['id']}): {package} ran a test binary, and no test or outside row is of it"
                for package in missing
            )
    table(
        f"coverage: run {args.run}",
        ("job", "id", "events_files", "bad_lines", "ran", "covered", "missing", "verdict", "attempt"),
        summary,
    )
    if graph:
        table(f"coverage: test legs of run {args.run}",
              ("artifact", "run", "go_targets", "executed", "reused", "events_files", "bad_lines", "verdict"), legs)
    # A leg row, read or UNKNOWN, is a judgment; a graph run whose manifest owed no leg and that
    # held no Go job judged nothing, and fails as such.
    return finish("coverage", entries, failed, legs=bool(legs))


# -------------------------------------------------------------------------- invocation matching

MICROS = 1_000_000
EPOCH = datetime.datetime(1970, 1, 1, tzinfo=datetime.timezone.utc)
MICROSECOND = datetime.timedelta(microseconds=1)
RANDOM_INVOCATIONS = {"database-skips": 6, "backend-count": 6, "forced-order": 6, "race-memory": 8}
EVENT_SUBMICRO = re.compile(r"\.\d{6}(\d{1,3})\d*(?:Z|[+-]\d\d:\d\d)$")


def timestamp_ns(text: object) -> int | None:
    stamp = parse_time(text)
    if stamp is None or stamp.tzinfo is None:
        return None
    extra = EVENT_SUBMICRO.search(text)
    return (stamp - EPOCH) // MICROSECOND * 1000 + (
        int(extra[1].ljust(3, "0")) if extra else 0
    )


def unix_us(micros: int) -> str:
    seconds, sub = divmod(abs(micros), MICROS)
    return f"{'-' if micros < 0 else ''}{seconds}.{sub:06}"


def widened_steps(job: dict) -> list[tuple[str, int, int]]:
    windows = []
    for step in job.get("steps") or []:
        start, end = timestamp_ns(step.get("started_at")), timestamp_ns(step.get("completed_at"))
        if start is not None and end is not None and end >= start:
            windows.append((step.get("name"), start // 10**9 * MICROS, (end // 10**9 + 1) * MICROS))
    return windows


CLONE_SECONDS = r"[0-9]+\.[0-9]{3}"
CLONE_SUMMARY = re.compile(
    rf"storetest clones: n=([0-9]+) wait_s=({CLONE_SECONDS}) wait_max_s={CLONE_SECONDS} "
    rf"create_s=({CLONE_SECONDS}) create_max_s={CLONE_SECONDS} open_s=({CLONE_SECONDS}) "
    rf"in_progress_s=({CLONE_SECONDS}) tests_s={CLONE_SECONDS}\n?"
)
CLONE_COLUMNS = ("clones_n", "clones_wait_s", "clones_create_s", "clones_open_s",
                 "clones_in_progress_s", "mostly_clones")


@dataclass
class CloneSummary:
    count: int
    wait_s: float
    create_s: float
    open_s: float
    in_progress_s: float

    def columns(self, wall_s: float) -> list[str]:
        return [str(self.count), number(self.wait_s), number(self.create_s), number(self.open_s),
                number(self.in_progress_s), "yes" if self.in_progress_s >= wall_s / 2 else "no"]


@dataclass
class Invocation:
    raw_name: str
    name: str
    first_ns: int
    last_ns: int
    packages: set[str]
    elapsed: dict[str, float]
    ran: set[str]
    clones: dict[str, CloneSummary]
    # By package, the top-level tests the events ran (Action `run`, a Test with no `/`).
    tests: dict[str, set[str]]
    # The CPU rows a Bazel invocation's window is taken from (bazel_window); each is matched to it
    # by id. Empty for an invocation whose events carry their own times.
    rows: set[str] = field(default_factory=set)


def bazel_window(artifact: Path, package: str, tests: set[str]) -> tuple[int, int, set[str]] | None:
    """The window of a Bazel events file, which holds no `Time`: a Go job's Bazel step wrote it, in a
    run from before the graph-only cut, after the target ran, with `go tool test2json -t` over its
    test.log, dropping conversion-time `Time` stamps but keeping per-test `Elapsed` and the BEP
    result's test time as package `Elapsed`.
    Its test binary's own CPU rows (go-cpu-exec's start and wall, recorded while it ran) are its window: the rows of its
    package whose -test.run selects every top-level test the file ran, else the package's rows
    with no -test.run (a whole-package target). None when no row is its."""
    selected, whole = [], []
    for file in sorted((artifact / "cpu").glob("*.json")):
        try:
            row = json.loads(file.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            continue
        directory = package_dir(str(row.get("cwd", ""))) if isinstance(row, dict) else None
        if (not directory or row.get("parent") is not None
                or not str(row.get("binary", "")).endswith(".test") or not package.endswith(f"/{directory}")
                or not is_number(row.get("start")) or not is_number(row.get("wall_s"))):
            continue
        selector = test_run_arg(row.get("args") or [])
        if selector == "-":
            whole.append(row)
            continue
        try:
            if tests and all(re.search(selector, test) for test in tests):
                selected.append(row)
        except re.error:
            continue
    rows = selected or whole
    if not rows:
        return None
    starts = [round(row["start"] * MICROS) for row in rows]
    ends = [start + round(row["wall_s"] * MICROS) for start, row in zip(starts, rows)]
    return min(starts) * 1000, max(ends) * 1000, {str(row.get("id")) for row in rows}


def artifact_invocations(artifact: Path) -> list[Invocation]:
    invocations = []
    writers = Counter()
    for path in sorted(artifact.glob("*.jsonl")):
        first, last = None, None
        packages, ran, no_binary = set(), set(), set()
        elapsed, clones, tests = {}, {}, defaultdict(set)
        for event in json_events(path):
            stamp = event.get("Time")
            if isinstance(stamp, str):
                if first is None:
                    first = stamp
                last = stamp
            package = event.get("Package")
            if not isinstance(package, str):
                continue
            packages.add(package)
            if test := event.get("Test"):
                if event.get("Action") == "run":
                    ran.add(package)
                    if isinstance(test, str) and "/" not in test:
                        tests[package].add(test)
            else:
                output = event.get("Output")
                if event.get("Action") == "output" and isinstance(output, str) and (
                    match := CLONE_SUMMARY.fullmatch(output)
                ):
                    count, *seconds = match.groups()
                    clones[package] = CloneSummary(int(count), *map(float, seconds))
                if "FailedBuild" in event or (
                    isinstance(output, str)
                    and any(mark in output for mark in ("[no test files]", "[build failed]", "[setup failed]"))
                ):
                    no_binary.add(package)
                if event.get("Action") in ("pass", "fail") and is_number(event.get("Elapsed")):
                    elapsed[package] = event["Elapsed"]
        start_ns, end_ns = timestamp_ns(first), timestamp_ns(last)
        rows = set()
        if (start_ns is None or end_ns is None) and path.name.startswith("bazel-") and len(packages) == 1:
            package = next(iter(packages))
            window = bazel_window(artifact, package, tests.get(package, set()))
            if window is not None:
                start_ns, end_ns, rows = window
        if start_ns is not None and end_ns is not None:
            invocations.append(Invocation(path.stem, path.stem, start_ns, end_ns, packages, elapsed,
                                          (ran | elapsed.keys()) - no_binary, clones, tests, rows))
    for inv in sorted(invocations, key=lambda inv: (inv.first_ns, inv.raw_name)):
        writer, sep, part = inv.raw_name.rpartition("-")
        if sep and writer in RANDOM_INVOCATIONS and len(part) == RANDOM_INVOCATIONS[writer]:
            writers[writer] += 1
            inv.name = f"{writer}#{writers[writer]}"
    return invocations


def test_run_arg(args: list[str]) -> str:
    value = "-"
    for i, arg in enumerate(args):
        if arg.startswith("-test.run="):
            value = arg.split("=", 1)[1]
        elif arg == "-test.run" and i + 1 < len(args):
            value = args[i + 1]
    return value


RUN_NAMES = re.compile(r"\^\((\w+(?:\|\w+)*)\)\$")


def run_names(args: list[str]) -> set[str] | None:
    """The tests an anchored `-test.run=^(A|B|...)$` names; None for any other value."""
    match = RUN_NAMES.fullmatch(test_run_arg(args))
    return None if match is None else set(match[1].split("|"))


@dataclass
class InvocationRow:
    key: str
    invocation: str
    raw_invocation: str
    package: str
    kind: str
    row_id: str
    test_run: str
    start: int
    end: int
    elapsed_s: float | None
    cpu_s: float
    cpu_wall_s: float
    selector: str
    clones: CloneSummary | None

    @property
    def wall_s(self) -> float:
        return self.cpu_wall_s if self.elapsed_s is None else self.elapsed_s


def overlapping_window(where: str, row: dict, hits: list[Invocation], path: str) -> Invocation:
    """The window whose events ran some of the tests the row's -test.run names and no other."""
    names = run_names(row["args"])
    if names is not None:
        ran = [inv for inv in hits if inv.tests.get(path) and inv.tests[path] <= names]
        if len(ran) == 1:
            return ran[0]
        if not ran:
            raise MissingEvidence(
                f"{where}: no overlapping invocation window ran one or more of the tests "
                f"this row's -test.run names and no other: "
                f"{', '.join(inv.name for inv in hits)}"
            )
        hits = ran
    raise MissingEvidence(f"{where}: multiple invocation windows: {', '.join(inv.name for inv in hits)}")


def invocation_rows(
    entry: dict, rows: list[tuple[str, dict]], invocations: list[Invocation], module: str, include_package,
) -> list[InvocationRow]:
    """Match top-level event files first; rank otherwise-unmatched skip counter controls by start."""
    job = HISTORICAL_JOB_NAMES.get(entry["name"], entry["name"])
    by_package = defaultdict(list)
    for inv in invocations:
        for package in inv.packages:
            by_package[package].append(inv)
    steps = widened_steps(entry["job"]) if job == SKIP_COUNTER_JOB else []
    groups = defaultdict(list)
    for kind, row in rows:
        if kind not in ("test", "outside"):
            continue
        package = package_dir(row["cwd"])
        if include_package is not None and (package is None or not include_package(package)):
            continue
        row_id = row.get("id", row["binary"])
        if package is None:
            raise MissingEvidence(f"{job}: CPU row {row_id}: no package in cwd {row['cwd']}")
        where = f"{job}: {package}, CPU row {row_id}"
        start = row.get("start")
        if not is_number(start) or not math.isfinite(start):
            raise MissingEvidence(f"{where}: missing start")
        if not math.isfinite(row["wall_s"]) or row["wall_s"] < 0:
            raise MissingEvidence(f"{where}: invalid CPU wall_s")
        start = round(start * MICROS)
        end = start + round(row["wall_s"] * MICROS)
        path = import_path(module, package)
        # A Bazel invocation holds the rows its window came from; any other holds a row by time.
        hits = ([inv for inv in by_package[path] if row_id in inv.rows]
                or [inv for inv in by_package[path] if not inv.rows and inv.first_ns <= start * 1000 <= inv.last_ns])
        if len(hits) > 1:
            hits = [overlapping_window(where, row, hits, path)]
        if hits:
            inv = hits[0]
            name, raw_name = inv.name, inv.raw_name
            key = f"{job}:{name}:{package}"
            elapsed = inv.elapsed.get(path)
            clones = inv.clones.get(path)
        else:
            inside = [name for name, lo, hi in steps if lo <= start < hi]
            if inside != [SKIP_COUNTER_STEP]:
                raise MissingEvidence(f"{where}: no invocation window holds start {unix_us(start)} (UNKNOWN)")
            name = raw_name = "control"
            key = f"{job}:control:{package}:{kind}"
            elapsed = None
            clones = None
        groups[key].append(InvocationRow(
            key, name, raw_name, package, kind, row_id, test_run_arg(row["args"]), start, end,
            elapsed, row["user_s"] + row["sys_s"], row["wall_s"], key, clones,
        ))
    result = []
    for key, group in groups.items():
        for rank, row in enumerate(sorted(group, key=lambda row: (row.start, row.row_id)), 1):
            if row.invocation == "control":
                row.key = f"{key}:{rank}"
                row.selector = row.key
            elif len(group) > 1:
                row.key = f"{key}#{rank}"
            result.append(row)
    return sorted(result, key=lambda row: (row.start, row.key))


# ---------------------------------------------------------------------------------------- gain


def tsv_records(path: Path):
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except (OSError, UnicodeError) as error:
        raise Failure(f"{path}: {error}") from error
    for number, line in enumerate(lines, 1):
        if line.strip() and not line.lstrip().startswith("#"):
            yield f"{path}:{number}", line.split("\t")


def change_records(path: Path | None) -> list[tuple[str, str, str]]:
    records = []
    if path is not None:
        for where, fields_ in tsv_records(path):
            if len(fields_) != 3 or not all(fields_):
                raise Failure(f"{where}: expected target, action and reason separated by tabs")
            records.append(tuple(fields_))
    return records


def package_moves(records: list[tuple[str, str, str]]) -> dict[tuple[str, str], str]:
    """The old invocation of a package, keyed by that package and its new invocation."""
    moves = {}
    for package, action, _ in records:
        if not action.startswith("moved:"):
            continue
        names = action.removeprefix("moved:").split("->")
        if len(names) != 2 or not all(names) or names[0] == names[1] or "control" in names:
            raise Failure(f"{package}: expected moved:<old invocation>-><new invocation>, got {action!r}")
        old, new = names
        if (package, new) in moves:
            raise Failure(f"{package}: more than one move to {new}")
        moves[package, new] = old
    return moves


def gain_spreads(path: Path) -> dict[str, tuple[float, str]]:
    spreads = {}
    for where, fields_ in tsv_records(path):
        if len(fields_) != 3 or fields_[0] not in GO_JOBS or fields_[2] not in ("A1", "B1"):
            raise Failure(f"{where}: expected an envoy-go job, its spread ratio and A1 or B1 separated by tabs")
        job, value, source = fields_
        ratio = as_number(value)
        if ratio is None or not 0 <= ratio < 1:
            raise Failure(f"{where}: {job}: expected a spread ratio in [0, 1), not a number of seconds: {value}")
        if job in spreads:
            raise Failure(f"{where}: {job}: more than one spread")
        spreads[job] = ratio, source
    if not spreads:
        raise Failure(f"{path}: no job spread lines")
    return spreads


def gain_keys(selectors: list[str], spreads: dict, moves: dict) -> dict[str, list[tuple[str, str, str, str]]]:
    by_job = defaultdict(list)
    for key in selectors:
        parts = key.split(":")
        control = len(parts) >= 2 and parts[1] == "control"
        if (
            len(parts) != (5 if control else 3)
            or not all(parts[:2])
            or (control and (parts[3] not in ("test", "outside") or re.fullmatch(r"[1-9][0-9]*", parts[4]) is None))
        ):
            raise Failure(f"{key!r}: expected job:invocation:package or job:control:package:class:rank")
        job, invocation, package = parts[:3]
        if job not in spreads:
            raise Failure(f"{job}: no spread line for {key}")
        old = moves.get((package, invocation), invocation)
        ref_key = f"{job}:{old}:{package}" if old != invocation else key
        by_job[job].append((key, ref_key, package, parts[3] if control else ""))
    return by_job


def gain_invocations(artifact: Path, rows: list[tuple[str, dict]], entry: dict, module: str) -> tuple[dict, Counter]:
    walls: dict[str, float] = defaultdict(float)
    counts = Counter()
    for row in read_cpu_invocations(artifact, rows, entry, module):
        if row.invocation == "control":
            counts[row.package, row.kind] += 1
        if row.elapsed_s is not None:
            walls[row.selector] = row.elapsed_s
        else:
            walls[row.selector] += row.cpu_wall_s
    return walls, counts


def gain_arm(ids: list[int], spreads: dict, keys: dict, module: str, scratch: Path) -> dict[str, list[dict]]:
    if len(set(ids)) != len(ids):
        raise Failure(f"run ids given more than once in one arm: {' '.join(map(str, ids))}")
    by_job = defaultdict(list)
    for entry in job_runs([{"id": id_} for id_ in ids], names=tuple(spreads)):
        job, run = entry["name"], entry["run"]["id"]
        label = f"run {run}, {job} ({entry['id']})"
        if entry["conclusion"] != "success" or entry["wall"] is None:
            raise MissingEvidence(f"{label}: missing job wall evidence ({entry['conclusion']})")
        if job in keys:
            try:
                found = fetch(run, entry["id"], scratch,
                              inspect=lambda artifact, rows: gain_invocations(artifact, rows, entry, module))
                if why := no_rows(found, entry["id"]):
                    raise MissingEvidence(why)
            except (OSError, UnicodeError, MissingEvidence) as error:
                raise MissingEvidence(f"{label}: {error}") from error
            entry["row_walls"], entry["control_counts"] = found["inspection"]
        by_job[job].append(entry)
    return by_job


@functools.cache
def base_has_package(root: Path, sha: str, package: str) -> bool:
    directory = Path(package)
    if directory.is_absolute() or ".." in directory.parts:
        raise Failure(f"{package!r}: expected a package directory under --root")
    listed = kept_git(root, "ls-tree", "-rz", "--name-only", sha, "--", f"./{package}", failed_as=f"ls-tree {sha}")
    return any(path.parent == directory and path.suffix == ".go"
               for path in map(Path, listed.split("\0")))


def gain_verdict(rule: str, reference: list[float], runs: list[float], ratio: float) -> tuple[float, float, bool]:
    low, high = min(reference), max(reference)
    median = statistics.median(runs)
    tolerance = ratio * statistics.median(reference)
    if rule == "below":
        gap = low - median
        return tolerance, gap, gap > tolerance
    gap = max(low - median, median - high, 0)
    return tolerance, gap, gap <= tolerance


NEW_AT_HEAD = "new at H (absent at B)"


def gain_command(args: argparse.Namespace) -> int:
    module = module_of(args.root)
    spreads = gain_spreads(args.spreads)
    keys = gain_keys(args.rows, spreads, package_moves(change_records(args.changes)))
    with tempfile.TemporaryDirectory(prefix="go-cpu-gain-") as scratch:
        reference = gain_arm(args.ref_runs, spreads, keys, module, Path(scratch))
        candidate = gain_arm(args.runs, spreads, keys, module, Path(scratch))

    table_rows = []
    failures = []
    ref_ids, run_ids = (",".join(map(str, ids)) for ids in (args.ref_runs, args.runs))

    def arm_columns(walls):
        return [
            ",".join(number(wall, "-") for wall in walls),
            *(number(value(walls)) if None not in walls else "-"
              for value in (min, statistics.median, max)),
        ]

    def show(key, ref_key, ref_walls, run_walls, spread, problem=None):
        ratio, source = spread
        if problem is None:
            tolerance, gap, passes = gain_verdict(args.rule, ref_walls, run_walls, ratio)
            verdict = "passes" if passes else "fails"
            if not passes:
                failures.append(f"{key}: {args.rule} fails")
        else:
            tolerance = None if None in ref_walls else ratio * statistics.median(ref_walls)
            gap, verdict = None, problem
            if verdict != NEW_AT_HEAD:
                failures.append(f"{key}: {verdict}")
        table_rows.append([
            key, ref_key, ref_ids, *arm_columns(ref_walls), run_ids, *arm_columns(run_walls),
            source, str(ratio), number(tolerance, "-"), number(gap, "-"), verdict,
        ])

    for job, spread in spreads.items():
        ref_entries, run_entries = reference[job], candidate[job]
        show(job, job, [entry["wall"] for entry in ref_entries], [entry["wall"] for entry in run_entries], spread)
        for key, ref_key, package, control_class in keys.get(job, ()):
            ref_walls = [entry["row_walls"].get(ref_key) for entry in ref_entries]
            run_walls = [entry["row_walls"].get(key) for entry in run_entries]
            problem = None
            if control_class:
                for kind in ("test", "outside"):
                    counts = [[entry["control_counts"][package, kind] for entry in entries]
                              for entries in (ref_entries, run_entries)]
                    if len(set(counts[0] + counts[1])) > 1:
                        problem = (f"missing evidence: {package} control class {kind} counts "
                                   f"reference {counts[0]}, runs {counts[1]}")
                        break
            if problem is None and (None in ref_walls or None in run_walls):
                if (None not in run_walls and all(wall is None for wall in ref_walls)
                        and not base_has_package(args.root, args.base_sha, package)):
                    problem = NEW_AT_HEAD
                else:
                    missing = [str(run) for ids, walls in ((args.ref_runs, ref_walls), (args.runs, run_walls))
                               for run, wall in zip(ids, walls) if wall is None]
                    problem = f"missing evidence: no wall in run(s) {', '.join(missing)}"
            show(key, ref_key, ref_walls, run_walls, spread, problem)

    table(f"gain: {args.rule}", (
        "key", "ref_key", "ref_runs", "ref_walls_s", "ref_low_s", "ref_median_s", "ref_high_s",
        "runs", "walls_s", "low_s", "median_s", "high_s", "spread_source", "spread_ratio",
        "spread_s", "gap_s", "verdict",
    ), table_rows)
    table("gain jobs", ("arm", "run", "job", "id", "attempt"),
          [[arm, str(entry["run"]["id"]), job, str(entry["id"]), job_attempt(entry["job"])]
           for arm, comparisons in (("reference", reference), ("runs", candidate))
           for job, entries in comparisons.items() for entry in entries])
    for failure in failures:
        print(f"go_cpu_record.py gain: {failure}", file=sys.stderr)
    return 1 if failures else 0

# ----------------------------------------------------------------------------------------- kept

GENERATED_UUID = re.compile(r"(?<![0-9a-fA-F])[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}(?![0-9a-fA-F])")
GENERATED_COMMIT = re.compile(r"(?<![0-9a-fA-F])[0-9a-f]{7,40}(?![0-9a-fA-F])")
# A test server's address that the test puts in a subtest's name: internal/cipher/helper,
# internal/cipherclient and internal/googleidentity name subtests by an httptest URL.
GENERATED_PORT = re.compile(r"(?<=127\.0\.0\.1:)[0-9]{1,5}(?![0-9])")
# A path under a directory mktemp made, which a harness prints in a case's words
# (forced-order.test.sh's replaced case).
GENERATED_TMP = re.compile(r"/tmp/tmp\.[0-9A-Za-z]{10}(?![0-9A-Za-z])")
TEST_DECLARATION = re.compile(r"^[ \t]*func\s+(Test\w*)\s*\(", re.M)
SHELL_CASE = re.compile(r"(PASS|FAIL): (.+)")
POOL_GROUP = re.compile(r"([^ :]+\.test\.sh)(?: [^:]*)?: exit (\d+),")
DIRECT_GROUP = re.compile(r"Run (?:exec )?(?:bash )?([^\s]+\.test\.sh)(?:\s|$)")
DIRECT_EXIT = re.compile(r"##\[error\]Process completed with exit code ([+-]?\d+)\.?")
SKIP_HARNESS = f"{MODULE_DIR}/scripts/database-skips.test.sh"
FORCED_HARNESS = f"{MODULE_DIR}/scripts/forced-order.test.sh"
# The inventory harness of runs from before the graph-only cut, which deleted it; its cases ran in
# two jobs.
INVENTORY_HARNESS = ".github/scripts/ci-bazel-jobs.test.sh"
# The case of that harness that the lint-fast step "Check ignored directories contain no tracked
# files" ran.
INVENTORY_LINT_FAST_CASE = "ignored-directories-untracked"
CALLOUT_PROOF = "scripts/callout-check.sh"
# The two scripts whose own go test printed go_test_exit= (database-skips.sh also database_skips=)
# in its step before the Bazel cutover, each proof named by its script.
DATABASE_SKIPS_PROOF = "scripts/database-skips.sh"
BACKEND_COUNT_PROOF = "scripts/backend-count.sh"
# The step each test leg of ci.yaml runs to upload its evidence as bazel-bep-<job>-<leg>
# (.github/scripts/leg-evidence.sh): a run with such a step ran its tests on the build graph.
LEG_EVIDENCE_STEP = "Keep this leg's evidence"
LEG_ARTIFACTS = "bazel-bep-*"
# The directory of a leg's artifact that holds its ordinary run: its BEP file and test logs.
LEG_RUN = "ordinary"
# The BEP file's overallStatus of a test that passed.
BAZEL_PASSED = "PASSED"
# The jobs of runs from before the graph-only cut that ran forced-order.sh's proof.
RACE_FORCED_ORDER_JOBS = (
    "envoy-go-race / envoy-go-race (leg 6)",
    "envoy-go-race / envoy-go-race (forced-order share)",
    "envoy-go-race / envoy-go-race (forced-order)",
)
# The pooled test job of runs from before the graph-only cut, which ran the shell harnesses.
TEST_JOB = "test / test"
# The pool's wait step. In a base run from before the Bazel cutover it is how kept finds the
# jobs that ran harnesses in the pool beside the test job (envoy-go-checks, envoy-session-stall).
POOL_WAIT_STEP = "Wait for the script harnesses and judge them"
UPLOAD_EVENTS_STEP = "Upload the go test events"
# The harnesses a run from before the graph-only cut ran as steps of their own, outside Bazel,
# each by its step's name: gh-read.test.sh's --runner-worker case, since a Bazel test has no
# Runner.Worker among its parents. kept judges such a step by its conclusion.
DIRECT_HARNESS_STEPS = {
    ".github/scripts/gh-read.test.sh": "Test the wait for a spent API budget and the retry ladder (a stand-in GitHub)",
}


def kept_git(root: Path, *args: str, failed_as: str = "") -> str:
    try:
        done = subprocess.run(["git", "-C", str(root), *args], capture_output=True, check=False)
    except OSError as error:
        raise Failure(f"could not run git {args[0]}: {error}") from error
    if done.returncode:
        raise Failure(f"git {failed_as or args[0]}: {last_line(os.fsdecode(done.stderr))}")
    return os.fsdecode(done.stdout)


def source_tests(repo: Path, sha: str, packages: dict[str, str]) -> set[tuple[str, str]]:
    if not packages:
        return set()
    result = set()
    paths = kept_git(repo, "ls-tree", "-rz", "--name-only", sha, "--", *sorted(packages))
    for path in paths.split("\0"):
        if not path.endswith("_test.go") or path.rsplit("/", 1)[-1].startswith((".", "_")):
            continue
        package = packages.get(str(Path(path).parent))
        if package:
            # Mask literals as well as comments: a raw string may contain a whole Go file.
            text = GO_COMMENT_OR_LITERAL.sub(
                lambda m: " " + "\n" * m[0].count("\n"), kept_git(repo, "show", f"{sha}:{path}"),
            )
            result.update((package, name) for name in TEST_DECLARATION.findall(text))
    return result


def test_executions(path: Path, head_sha: str, packages: set[str] | None = None) -> dict[tuple[str, str, int], str]:
    ranks, active, verdicts = Counter(), {}, {}
    for event in json_events(path):
        package, name, action = (event.get(key) for key in ("Package", "Test", "Action"))
        if not package or not name or (packages is not None and package not in packages):
            continue
        if action not in ("run", "pass", "fail", "skip"):
            continue
        raw = (package, name)
        if action == "run" or raw not in active:
            name = GENERATED_UUID.sub("<uuid>", GENERATED_PORT.sub("<port>", name))
            name = GENERATED_COMMIT.sub(lambda m: "<commit>" if head_sha.startswith(m[0]) else m[0], name)
            key = (package, name)
            ranks[key] += 1
            active[raw] = (*key, ranks[key])
        if action == "run":
            verdicts[active[raw]] = "unfinished"
        else:
            verdicts[active.pop(raw)] = action
    return verdicts


@dataclass
class KeptEvents:
    invocations: dict[str, set[str]]
    tests: dict[tuple[str, str, str, int], str]
    controls: bool
    missing_packages: set[str]
    has_events: bool


def kept_events(artifact: Path, rows, name: str, module: str, changed: set[str], head_sha: str) -> KeptEvents:
    missing_packages = set()
    if name not in GO_JOBS:
        missing_packages = changed & {
            import_path(module, directory) for kind, row in rows
            if kind == "test" and (directory := package_dir(row["cwd"])) is not None
        }
    invocations, tests = {}, {}
    has_events = False
    for inv in artifact_invocations(artifact):
        has_events = True
        selected = inv.packages if name in GO_JOBS else inv.packages & changed
        if selected:
            invocations[inv.name] = selected
            missing_packages.difference_update(selected)
            tests.update(((inv.name, *key), verdict) for key, verdict in
                         test_executions(artifact / f"{inv.raw_name}.jsonl", head_sha, selected).items())
    has_controls = False
    controls = artifact / "controls" / Path(SKIP_HARNESS).name
    if name == SKIP_COUNTER_JOB:
        for case in sorted(controls.iterdir()) if controls.is_dir() else ():
            # A case runs at most one counter in its own RUNNER_TEMP.
            for inv in artifact_invocations(case):
                has_controls = True
                invocation = f"controls/{Path(SKIP_HARNESS).name}/{case.name}"
                invocations[invocation] = inv.packages
                tests.update(((invocation, *key), verdict) for key, verdict in
                             test_executions(case / f"{inv.raw_name}.jsonl", head_sha).items())
    return KeptEvents(invocations, tests, has_controls, missing_packages, has_events)


@dataclass
class KeptLog:
    harnesses: dict[str, bool] = field(default_factory=dict)
    # Why the verdict of a harness, or the verdicts of a proof, went unread, by its path.
    unread: dict[str, str] = field(default_factory=dict)
    cases: dict[tuple[str, str, str, int], str] = field(default_factory=dict)
    proofs: dict[tuple[str, str, str, int], str] = field(default_factory=dict)
    case_ranks: Counter = field(default_factory=Counter, repr=False)
    proof_ranks: Counter = field(default_factory=Counter, repr=False)

    def add_proof(self, key: tuple[str, str, str], verdict: str) -> None:
        self.proof_ranks[key] += 1
        self.proofs[(*key, self.proof_ranks[key])] = verdict.lower()

    def read(self, line: str, harness: str, proof: str, case: str) -> str:
        """One stripped line of what a harness or a proof printed: a case's heading, a harness
        case's verdict, or a proof's. Returns the case the lines after it are in."""
        if line.startswith("case: "):
            case = GENERATED_TMP.sub("/tmp/<tmp>", line.removeprefix("case: "))
        if harness and (match := SHELL_CASE.fullmatch(line)):
            verdict, description = match.groups()
            description = GENERATED_TMP.sub("/tmp/<tmp>", description)
            key = (harness, case, description.split(" — ", 1)[0] if harness == SKIP_HARNESS else description)
            self.case_ranks[key] += 1
            self.cases[(*key, self.case_ranks[key])] = verdict.lower()
        match = SHELL_CASE.fullmatch(line) if proof == SKIP_HARNESS else re.fullmatch(r"(PASS|FAIL) (.+)", line)
        if proof in (SKIP_HARNESS, FORCED_HARNESS, CALLOUT_PROOF) and match:
            verdict, description = match.groups()
            separator = " — " if proof == SKIP_HARNESS else ":"
            self.add_proof((proof, "", description.split(separator, 1)[0].strip()), verdict)
        elif proof in (DATABASE_SKIPS_PROOF, BACKEND_COUNT_PROOF) and re.fullmatch(
            r"(?:database_skips|go_test_exit)=\S+", line
        ):
            property_, value = line.split("=", 1)
            passed = value == "0" or (property_ == "database_skips" and value == "NONE")
            self.add_proof((proof, "", property_), "pass" if passed else "fail")
        return case


def harness_is(harness: str, path: str) -> bool:
    return harness == path or harness.endswith(f"/{path}")


def only_harness(harnesses: set[str], path: str) -> str:
    paths = [h for h in harnesses if harness_is(h, path)]
    return paths[0] if len(paths) == 1 else ""


def direct_path(header: str) -> str:
    match = DIRECT_GROUP.match(header)
    return match[1].removeprefix("./") if match else ""


def target_label(harness: str) -> str:
    """The harness_test target of a *.test.sh (bazel/sh/defs.bzl): in the package of its directory,
    named after its file with each - and . as _, less .sh."""
    directory, _, name = harness.rpartition("/")
    return f"//{directory}:{name.removesuffix('.sh').replace('-', '_').replace('.', '_')}"


class JobLog:
    """A job's log, read line by line as gh prints it, so that no whole log is held: iterating it
    yields each line's text after its timestamp (log_lines). Once iterated, `why` is gh's reason
    where gh gave no log, else None."""

    def __init__(self, job_id: int):
        self.endpoint = f"repos/{REPO}/actions/jobs/{job_id}/logs"
        self.why: str | None = None

    def __iter__(self):
        try:
            process = subprocess.Popen(["gh", "api", "--allow-escape-sequences", self.endpoint],
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        except OSError as error:
            raise Failure(f"could not run gh: {error}") from error
        with process:
            for raw in process.stdout:
                yield from log_lines(raw.decode("utf-8", "replace"))
            err = process.stderr.read().decode("utf-8", "replace")
        if process.returncode:
            self.why = f"gh api --allow-escape-sequences {self.endpoint} exited {process.returncode}: {last_line(err)}"


def kept_log(lines, harnesses: set[str], steps: list[dict]) -> KeptLog:
    """What a job's log holds of harness and proof verdicts: in a run from before the Bazel
    cutover, all of them, in the pool's groups, the harnesses run as steps of their own and the
    proofs' steps; in a later run from before the graph-only cut, those of DIRECT_HARNESS_STEPS.
    A graph run's jobs print none of them (graph_reports)."""
    result = KeptLog()
    direct = pool = case = proof = ""
    conclusions = {step["name"]: step["conclusion"] for step in steps if step.get("conclusion") is not None}
    for line in lines:
        if line.startswith(("##[group]", "::group::")):
            header = line.removeprefix("##[group]").removeprefix("::group::").strip()
            if match := POOL_GROUP.match(header):
                path, status = match.groups()
                pool = only_harness(harnesses, path)
                direct = proof = case = ""
                if pool:
                    result.harnesses[pool] = result.harnesses.get(pool, True) and status == "0"
                continue
            if not header.startswith("Run "):
                continue
            direct = pool = case = proof = ""
            if path := direct_path(header):
                direct = only_harness(harnesses, path)
                if direct:
                    named_step = DIRECT_HARNESS_STEPS.get(direct)
                    conclusion = conclusions.get(named_step)
                    if named_step is None:
                        result.unread.setdefault(
                            direct, f'its direct step "{header}" is not one kept knows, so its conclusion is unread')
                    elif conclusion is None:
                        result.unread.setdefault(direct, f'its step "{named_step}" has no conclusion')
                    result.harnesses[direct] = result.harnesses.get(direct, True) and conclusion == "success"
                if harness_is(SKIP_HARNESS, path):
                    proof = SKIP_HARNESS
                elif harness_is(FORCED_HARNESS, path):
                    proof = FORCED_HARNESS
            elif header == f"Run bash {CALLOUT_PROOF}":
                proof = CALLOUT_PROOF
            elif script := re.match(rf"Run (?:bash )?(?:(?:{MODULE_DIR}/)?scripts/|\./)(database-skips|backend-count)\.sh\b", header):
                proof = f"scripts/{script[1]}.sh"
            continue
        if line.strip() in ("##[endgroup]", "::endgroup::"):
            # Actions closes the command preview before the direct step prints its output.
            pool = ""
            continue
        line = line.strip()
        if direct and (line.startswith("FAIL:") or ((exit_code := DIRECT_EXIT.fullmatch(line)) and int(exit_code[1]))):
            result.harnesses[direct] = False
        case = result.read(line, pool or direct, proof, case)
    return result


def bazel_tests(bep: Path, labels: set[str]) -> tuple[dict[str, str], dict[str, list[str]]]:
    """Of each of the labels a BEP file holds: its verdict (its testSummary's overallStatus), and
    the test.log of the last attempt of each of its shards and runs, by its path under testlogs/,
    where .github/scripts/leg-evidence.sh keeps it (the path after the log's URI's /testlogs/)."""
    statuses, logs = {}, defaultdict(dict)
    for event in json_events(bep) if bep.is_file() else ():
        ident = event.get("id") or {}
        if (summary := ident.get("testSummary")) and summary.get("label") in labels:
            statuses[summary["label"]] = str((event.get("testSummary") or {}).get("overallStatus"))
        elif (test := ident.get("testResult")) and test.get("label") in labels:
            for output in (event.get("testResult") or {}).get("testActionOutput") or ():
                uri = str(output.get("uri", ""))
                if output.get("name") != "test.log" or "/testlogs/" not in uri:
                    continue
                shard, attempt = (test.get("shard", 0), test.get("run", 0)), test.get("attempt", 0)
                if attempt >= logs[test["label"]].get(shard, (-1, ""))[0]:
                    logs[test["label"]][shard] = (attempt, uri.split("/testlogs/", 1)[1])
    return statuses, {label: [path for _, (_, path) in sorted(shards.items())] for label, shards in logs.items()}


def ran_legs(jobs: dict[str, dict]) -> bool:
    """Whether the run's jobs ran a test leg of the build graph that kept its evidence."""
    return any(step.get("name") == LEG_EVIDENCE_STEP and step.get("conclusion") not in (None, "skipped")
               for job in jobs.values() for step in job.get("steps") or ())


# The job that selects a graph run's tests and writes its manifest (ci-targets' selection.json).
TARGETS_JOB = "targets"


def graph_run(jobs: dict[str, dict]) -> bool:
    """Whether the run tested on the build graph: it holds the targets job, whatever became of it
    and of the legs it started, or a job of it ran LEG_EVIDENCE_STEP. A run whose every leg was
    cancelled before that step is still a graph run, whose manifest says which legs owe evidence,
    so it is judged UNKNOWN by them rather than on its native jobs alone."""
    return TARGETS_JOB in jobs or ran_legs(jobs)


def graph_reports(run: int, harnesses: set[str], scratch: Path) -> tuple[list[KeptLog], str | None]:
    """What a graph run holds of the changed harnesses: a report for each of its
    bazel-bep-<job>-<leg> artifacts whose ordinary run holds a harness_test target of one, found by
    its label in that run's BEP file wherever the packing put it, with its verdict and the cases of
    its test.log. No job's log holds them, since Bazel prints a test's output only where it failed
    (.bazelrc's --test_output). Where gh gives no artifact: no report, and why."""
    harness_of = {target_label(harness): harness for harness in harnesses}
    into = scratch / f"graph-{run}"
    code, _, err = gh(["run", "download", str(run), "-R", REPO, "-p", LEG_ARTIFACTS, "-D", str(into)])
    try:
        if code != 0:
            return [], (f"no artifact {LEG_ARTIFACTS}" if NO_ARTIFACT in err
                        else f"gh run download {run} -R {REPO} -p {LEG_ARTIFACTS} exited {code}: {last_line(err)}")
        reports = []
        for artifact in sorted(into.iterdir()):
            evidence = artifact / LEG_RUN
            statuses, logs = bazel_tests(evidence / "bep.json", set(harness_of))
            if not statuses and not logs:
                continue
            report = KeptLog()
            for label in sorted(statuses.keys() | logs.keys()):
                harness, status = harness_of[label], statuses.get(label)
                paths = [evidence / "testlogs" / path for path in logs.get(label, ())]
                if status is None:
                    why = f"the {LEG_RUN}/bep.json of {artifact.name} holds no test summary of {label}"
                elif not (paths and all(path.is_file() for path in paths)):
                    why = f"{artifact.name} holds no test.log of {label}"
                else:
                    why = ""
                report.harnesses[harness] = report.harnesses.get(harness, True) and status == BAZEL_PASSED and not why
                if why:
                    report.unread.setdefault(harness, why)
                    continue
                case = ""
                for path in paths:
                    with path.open(encoding="utf-8", errors="replace") as log:
                        for line in log:
                            line = line.strip()
                            if line.startswith("FAIL:"):
                                report.harnesses[harness] = False
                            case = report.read(line, harness, "", case)
            reports.append(report)
        return reports, None
    finally:
        shutil.rmtree(into, ignore_errors=True)


def kept_job_name(jobs: dict[str, dict], name: str) -> str:
    if name in jobs:
        return name
    matches = [job for job in jobs if job.endswith(f" / {name}")]
    if len(matches) != 1:
        raise Failure(f"{name}: expected one job name, got {', '.join(matches) or 'none'}")
    return matches[0]


def kept_job_ran(job: dict | None) -> bool:
    return job is not None and job.get("conclusion") in ("success", "failure")


def kept_candidate(name: str, job: dict, changed: set[str]) -> bool:
    return kept_job_ran(job) and (name in GO_JOBS or (bool(changed) and any(
        step.get("name") == UPLOAD_EVENTS_STEP and step.get("conclusion") != "skipped"
        for step in job.get("steps", ())
    )))


@dataclass
class KeptCache:
    module: str
    changed: set[str]
    harnesses: set[str]
    jobs: dict[int, dict[str, dict]] = field(default_factory=dict)
    metadata: dict[int, dict] = field(default_factory=dict)
    logs: dict[int, tuple[KeptLog, str | None]] = field(default_factory=dict)
    evidence: dict[int, tuple[KeptEvents | None, str | None]] = field(default_factory=dict)
    graphs: dict[int, tuple[list[KeptLog], str | None]] = field(default_factory=dict)
    used_jobs: dict[tuple[int, str], dict] = field(default_factory=dict)

    def load_run(self, run: int) -> dict[str, dict]:
        if run not in self.jobs:
            self.metadata[run] = gh_json(f"repos/{REPO}/actions/runs/{run}")
            self.jobs[run] = jobs_by_name(run)
        return self.jobs[run]

    def log_at(self, run: int, job: dict) -> tuple[KeptLog, str | None]:
        self.used_jobs[run, HISTORICAL_JOB_NAMES.get(job["name"], job["name"])] = job
        job_id = job["id"]
        if job_id not in self.logs:
            log = JobLog(job_id)
            result = kept_log(log, self.harnesses, job.get("steps") or [])
            self.logs[job_id] = (KeptLog(), log.why) if log.why else (result, None)
        return self.logs[job_id]

    def graph_at(self, run: int, scratch: Path) -> tuple[list[KeptLog], str | None]:
        if run not in self.graphs:
            self.graphs[run] = graph_reports(run, self.harnesses, scratch)
        return self.graphs[run]

    def events_at(self, run: int, name: str, scratch: Path) -> tuple[KeptEvents | None, str | None]:
        job = self.jobs[run].get(name)
        if not kept_job_ran(job):
            return None, job.get("conclusion") if job else "absent"
        self.used_jobs[run, name] = job
        key = job["id"]
        if key not in self.evidence:
            head_sha = self.metadata[run].get("head_sha") or ""
            found = fetch(run, key, scratch,
                          inspect=lambda path, rows: kept_events(path, rows, name, self.module, self.changed, head_sha))
            events, why = found.get("inspection"), found.get("why")
            if events and not events.has_events:
                why = f"no top-level events in {ARTIFACT.format(key)}"
            elif events and events.missing_packages:
                why = f"no events for CPU package(s) {', '.join(sorted(events.missing_packages))}"
            self.evidence[key] = (None, why) if why else (events, None)
        return self.evidence[key]


@dataclass
class KeptVerdicts:
    module: str
    changes: dict[str, tuple[str, str]]
    failed: int = 0

    def go_change(self, package: str, test: str) -> tuple[str, str] | None:
        short = package.removeprefix(f"{self.module}/")
        return self.changes.get(f"{package}:{test}", self.changes.get(f"{short}:{test}"))

    def fail(self, text: str) -> None:
        self.failed += 1
        print(f"go_cpu_record.py kept: {text}", file=sys.stderr)

    def excuse(self, change, target_exists, where: str, missing: str) -> None:
        if change:
            action, reason = change
            if action == "removed" or target_exists(action.removeprefix("renamed:")):
                print(f"{where}: {missing}; {action} listed: {reason}")
                return
            self.fail(f"{where}: {missing}; {action} not proved")
        else:
            self.fail(f"{where}: {missing}")


def compare_go_tests(old: KeptEvents, head: KeptEvents, where: str, moves: dict[tuple[str, str], str],
                     verdicts: KeptVerdicts) -> None:
    old_names, new_names = sorted(old.invocations), sorted(head.invocations)
    if old_names != new_names:
        print(f"{where}: invocations: base [{', '.join(old_names)}]; head [{', '.join(new_names)}]")
    tested = {key[0] for key in old.tests}
    for invocation in sorted(set(old_names) - set(new_names)):
        if invocation not in tested and not all(
            (package, invocation) in moves
            and package in head.invocations.get(moves[package, invocation], ())
            for package in old.invocations[invocation]
        ):
            verdicts.fail(f"{where}, {invocation}: absent invocation")
    new_names_by_package = defaultdict(set)
    for _, package, test, _ in head.tests.keys() - old.tests.keys():
        new_names_by_package[package].add(test)
    for (inv, package, test, rank), verdict in old.tests.items():
        # The rank and job remain the same across an invocation move.
        new_inv = moves.get((package, inv), inv)
        actual = head.tests.get((new_inv, package, test, rank))
        item = f"{where}, {new_inv}, {package}:{test} #{rank}"
        if actual is None:
            other = sorted(new_names_by_package[package])
            detail = f"absent (new head tests: {', '.join(other) or '-'})"
            verdicts.excuse(verdicts.go_change(package, test), lambda new: (
                (outcome := head.tests.get((new_inv, package, new, rank))) is not None
                and (verdict != "pass" or outcome == "pass")
            ), item, detail)
        elif verdict == "pass" and actual != "pass":
            verdicts.fail(f"{item}: {actual} (base passed)")


def compare_proofs(old_report: tuple[KeptLog, str | None], head_report: tuple[KeptLog, str | None],
                   where: str, verdicts: KeptVerdicts) -> None:
    old, old_error = old_report
    head, head_error = head_report
    if old_error or head_error:
        verdicts.fail(f"{where}: {old_error or head_error}")
    elif not old.proofs:
        verdicts.fail(f"{where}: base log has no proof verdicts")
    else:
        for key, verdict in old.proofs.items():
            why = head.unread.get(key[0])
            actual = head.proofs.get(key, f"absent ({why})" if why else "absent")
            if verdict == "pass" and actual != "pass":
                verdicts.fail(f"{where}, {key[0]}:{key[2]} #{key[3]}: {actual} (base passed)")


def kept_shell_reports(run: int, cache: KeptCache, verdicts: KeptVerdicts,
                       scratch: Path) -> tuple[dict[str, list[KeptLog]], bool]:
    """The harness reports of the run, and whether one of them went unread (each such run or job
    already failed, naming why): those of its jobs' logs, which hold every verdict of a run from
    before the graph-only cut, and those of its test legs' artifacts (graph_reports)."""
    by_harness, unread = defaultdict(list), False
    for name, job in cache.jobs[run].items():
        if not kept_job_ran(job) or not (name in (TEST_JOB, SKIP_COUNTER_JOB, *RACE_FORCED_ORDER_JOBS) or any(
            step.get("name") in (POOL_WAIT_STEP, *DIRECT_HARNESS_STEPS.values())
            or ".test.sh" in step.get("name", "")
            for step in job.get("steps", ())
        )):
            continue
        log, why = cache.log_at(run, job)
        if why:
            verdicts.fail(f"run {run}, {name}: {why}")
            unread = True
        for harness in log.harnesses:
            by_harness[harness].append(log)
    if ran_legs(cache.jobs[run]):
        reports, why = cache.graph_at(run, scratch)
        if why:
            verdicts.fail(f"run {run}: {why}")
            unread = True
        for report in reports:
            for harness in report.harnesses:
                by_harness[harness].append(report)
    return by_harness, unread


def compare_harness_cases(base_runs: list[int], head_runs: list[int], cache: KeptCache, verdicts: KeptVerdicts,
                          scratch: Path) -> None:
    if not cache.harnesses:
        return
    base_shells, base_unread = defaultdict(list), False
    for base in base_runs:
        if cache.metadata[base].get("event") != "merge_group" and any(
            h not in (SKIP_HARNESS, FORCED_HARNESS) for h in cache.harnesses
        ) and not ran_legs(cache.jobs[base]) and not kept_job_ran(cache.jobs[base].get(TEST_JOB)):
            verdicts.fail(f"base run {base}: {TEST_JOB} is {cache.jobs[base].get(TEST_JOB, {}).get('conclusion', 'absent')}")
        reports, unread = kept_shell_reports(base, cache, verdicts, scratch)
        base_unread = base_unread or unread
        if INVENTORY_HARNESS in reports:
            cases = {case for report in reports[INVENTORY_HARNESS]
                     for path, case, _, _ in report.cases if path == INVENTORY_HARNESS}
            if INVENTORY_LINT_FAST_CASE not in cases or not cases - {"", INVENTORY_LINT_FAST_CASE}:
                verdicts.fail(f"base run {base}: harness {INVENTORY_HARNESS} has no full inventory report")
        for harness, logs in reports.items():
            base_shells[harness].extend((base, report) for report in logs)
    for head in head_runs:
        head_shells, head_unread = kept_shell_reports(head, cache, verdicts, scratch)
        for harness in sorted(cache.harnesses):
            if not head_shells[harness]:
                if not head_unread:
                    verdicts.fail(f"head run {head}: no job ran harness {harness}")
                continue
            if not base_shells[harness]:
                if not base_unread:
                    verdicts.fail(f"base runs: no job ran harness {harness}")
                continue
            reports = head_shells[harness]
            if harness == INVENTORY_HARNESS:
                # Its cases ran in two jobs before the graph-only cut. Compare their union, but let
                # a failure in either report, or in any repeated case, keep its failure.
                combined = KeptLog(harnesses={harness: all(r.harnesses[harness] for r in reports)})
                for report in reports:
                    if harness in report.unread:
                        combined.unread[harness] = report.unread[harness]
                    for key, result in report.cases.items():
                        if key[0] == harness and (key not in combined.cases or result != "pass"):
                            combined.cases[key] = result
                reports = [combined]
            for report in reports:
                if not report.harnesses[harness]:
                    why = report.unread.get(harness)
                    verdicts.fail(f"head run {head}: harness {harness}{f': {why}' if why else ' did not pass'}")
                    if why and all(key[0] != harness for key in report.cases):
                        continue
                for base, old in base_shells[harness]:
                    for (path, case, description, rank), verdict in old.cases.items():
                        if path != harness or verdict != "pass":
                            continue
                        where = f"base run {base} -> head run {head}, {harness}:{case}:{description}:{rank}"
                        actual = report.cases.get((harness, case, description, rank))
                        if actual is None:
                            verdicts.excuse(verdicts.changes.get(f"{harness}:{case}:{description}:{rank}"),
                                            lambda new: report.cases.get((harness, case, new, rank)) == "pass",
                                            where, "absent")
                        elif actual != "pass":
                            verdicts.fail(f"{where}: {actual} (base passed)")


def kept_command(args: argparse.Namespace) -> int:
    root = args.root.resolve()
    module = module_of(root)
    repo = Path(kept_git(root, "rev-parse", "--show-toplevel").strip())
    prefix = root.relative_to(repo)
    changed_files = kept_git(repo, "diff", "--no-renames", "--name-only", "-z", args.base_sha, args.head_sha,
                             "--", "*_test.go", "*.test.sh").split("\0")
    directories, harnesses = {}, set()
    for file in changed_files:
        if file.endswith(".test.sh"):
            harnesses.add(file)
        elif file.endswith("_test.go") and Path(file).is_relative_to(prefix):
            directory = Path(file).parent
            relative = directory.relative_to(prefix)
            directories[str(directory)] = import_path(module, "" if relative == Path(".") else str(relative))
    changed = set(directories.values())
    old_source = source_tests(repo, args.base_sha, directories)
    new_source = source_tests(repo, args.head_sha, directories)
    records = change_records(args.changes)
    moves = {(package if package == module or package.startswith(f"{module}/") else import_path(module, package), old): new
             for (package, new), old in package_moves(records).items()}
    changes = {target: (action, reason) for target, action, reason in records if not action.startswith("moved:")}
    if any(action != "removed" and not (action.startswith("renamed:") and action.removeprefix("renamed:"))
           for action, _ in changes.values()):
        raise Failure("--changes: expected removed, renamed:<new name> or moved:<old invocation>-><new invocation>")

    verdicts = KeptVerdicts(module, changes)
    for package, test in sorted(old_source - new_source):
        verdicts.excuse(verdicts.go_change(package, test), lambda name: (package, name) in new_source,
                        f"{package}:{test}", "removed from the source")

    cache = KeptCache(module, changed, harnesses)
    jobs = cache.jobs

    base_jobs = defaultdict(list)
    all_base_jobs = {}
    for run in args.base_runs:
        all_base_jobs.update(cache.load_run(run))
    for run in args.head_run:
        cache.load_run(run)
    head_sources = {}
    for source in args.head_job:
        target, equal, rhs = source.partition("=")
        run, colon, name = rhs.partition(":")
        if not equal or not colon or not run.isdecimal() or not name:
            raise Failure(f"--head-job {source!r}: expected <job>=<run id>:<job>")
        run = int(run)
        target = kept_job_name(all_base_jobs, target)
        source_name = kept_job_name(cache.load_run(run), name)
        if not str(cache.metadata[run].get("head_sha", "")).startswith(args.head_sha):
            raise Failure(f"--head-job {source!r}: run {run} is not at H ({args.head_sha})")
        if target in head_sources:
            raise Failure(f"--head-job: more than one source for {target}")
        head_sources[target] = (run, source_name)

    compared, comparisons = 0, []
    with tempfile.TemporaryDirectory(prefix="go-cpu-kept-") as temp:
        scratch = Path(temp)
        for base in args.base_runs:
            for name, job in jobs[base].items():
                if not kept_candidate(name, job, changed):
                    continue
                old, why = cache.events_at(base, name, scratch)
                if why:
                    verdicts.fail(f"base run {base}, {name}: {why}")
                elif old.invocations:
                    base_jobs[name].append((base, old))
        if not base_jobs and not harnesses and not verdicts.failed:
            verdicts.fail("no base job with tests")
        for name in GO_JOBS:
            if name in base_jobs:
                continue
            base_conclusions = {jobs[base].get(name, {}).get("conclusion", "absent") for base in args.base_runs}
            if base_conclusions <= {"absent", "skipped", "cancelled"} and any(
                name in jobs[run] for run in (*args.base_runs, *args.head_run)
            ):
                verdicts.fail(f"{name}: no base job ran ({', '.join(sorted(base_conclusions))})")
        if SKIP_COUNTER_JOB in base_jobs and not any(old.controls for _, old in base_jobs[SKIP_COUNTER_JOB]):
            verdicts.fail(f"{SKIP_COUNTER_JOB}: no base Bk control events; give a Bk run in --base-runs")

        for head in args.head_run:
            for name, sources in sorted(base_jobs.items()):
                head_run, head_name = head, name
                head_missing = not kept_job_ran(jobs[head].get(name))
                if head_missing:
                    head_run, head_name = head_sources.get(name, (head, name))
                head_events, why = cache.events_at(head_run, head_name, scratch)
                proof_job = name in (SKIP_COUNTER_JOB, NATSLIVE_JOB, *RACE_FORCED_ORDER_JOBS)
                if head_events is None:
                    hint = "; use --head-job for a missing job" if head_missing else ""
                    verdicts.fail(f"head run {head}, {name}: no head evidence ({why}){hint}")
                    # Its proofs are in its log, not in its Go events: judge them still.
                    if not proof_job or not kept_job_ran(jobs[head_run].get(head_name)):
                        continue
                for base, old in sources:
                    label = "base Bk" if old.controls else "base"
                    where = f"{label} run {base} -> head run {head}, {name}"
                    if head_run != head or head_name != name:
                        where += f" (head source {head_run}: {head_name})"
                    before = verdicts.failed
                    if head_events is not None:
                        compare_go_tests(old, head_events, where, moves, verdicts)
                    if proof_job:
                        compare_proofs(cache.log_at(base, jobs[base][name]),
                                       cache.log_at(head_run, jobs[head_run][head_name]), where, verdicts)
                    if head_events is None:
                        continue
                    compared += len(old.tests)
                    comparisons.append([
                        str(base), str(jobs[base][name]["id"]), label, name,
                        str(head), str(head_run), str(jobs[head_run][head_name]["id"]), head_name,
                        str(len(old.tests)), "kept" if before == verdicts.failed else "not kept",
                        job_attempt(jobs[base][name]), job_attempt(jobs[head_run][head_name]),
                    ])

        compare_harness_cases(args.base_runs, args.head_run, cache, verdicts, scratch)

    if comparisons:
        table("kept job comparisons", ("base_run", "base_job_id", "base_kind", "base_job", "head_run",
                                       "source_run", "source_job_id", "source_job", "executions", "verdict",
                                       "base_attempt", "source_attempt"),
              comparisons)
    if cache.used_jobs:
        table("kept jobs", ("run", "job", "id", "attempt"),
              [[str(run), name, str(job["id"]), job_attempt(job)] for (run, name), job in sorted(cache.used_jobs.items())])
    print(f"kept: {compared} Go test executions compared across {len(args.head_run)} head run(s); {verdicts.failed} failure(s)")
    return 1 if verdicts.failed else 0


# ----------------------------------------------------------------------------------------- bars


def bars_events(artifact: Path, packages: set[str]) -> tuple[set[str], list[tuple[str, str, str, float]]]:
    proved, items = set(), []
    for path in sorted(artifact.glob("*.jsonl")):
        package_ends, test_ends, running, parents = set(), set(), set(), set()
        for event in json_events(path):
            package = event.get("Package")
            if not isinstance(package, str) or package not in packages:
                continue
            name, action = event.get("Test") or "", event.get("Action")
            if name:
                key = (package, name)
                if action == "run":
                    # t.Run keeps slashes inside a case name. Search from the longest
                    # prefix and use the first one that is the body of a running test.
                    prefix = name.rpartition("/")[0]
                    while prefix:
                        parent = (package, prefix)
                        if parent in running:
                            parents.add(parent)
                            break
                        prefix = prefix.rpartition("/")[0]
                    running.add(key)
                elif action == "cont":
                    running.add(key)
                elif action == "pause":
                    running.discard(key)
                elif action in ("skip", "pass", "fail"):
                    running.discard(key)
                    if action != "skip":
                        test_ends.add(package)
                    elapsed = event.get("Elapsed")
                    if key not in parents and is_number(elapsed) and math.isfinite(elapsed) and elapsed > 1:
                        items.append((path.stem, package, name, elapsed))
                    parents.discard(key)
            elif action in ("pass", "fail"):
                elapsed = event.get("Elapsed")
                if is_number(elapsed) and math.isfinite(elapsed) and elapsed >= 0:
                    package_ends.add(package)
                    if elapsed > 60:
                        items.append((path.stem, package, "", elapsed))
        proved.update(package_ends & test_ends)
    return proved, items


def bars_exceptions(listed_path: Path | None, accepted_path: Path | None) -> tuple[dict, dict]:
    listed, accepted = {}, {}
    if listed_path is not None:
        for where, fields_ in tsv_records(listed_path):
            if len(fields_) != 4 or not fields_[0] or not fields_[3].strip():
                raise Failure(f"{where}: expected package, test (or empty), seconds and reason separated by tabs")
            package, test, seconds_, reason = fields_
            elapsed = as_number(seconds_)
            if elapsed is None or elapsed < 0:
                raise Failure(f"{where}: expected nonnegative seconds, got {seconds_!r}")
            listed[package, test] = (elapsed, reason)
    if accepted_path is not None:
        for where, fields_ in tsv_records(accepted_path):
            if len(fields_) != 3 or not fields_[0] or not fields_[2].strip():
                raise Failure(f"{where}: expected package, test (or empty) and review link separated by tabs")
            package, test, review = fields_
            accepted[package, test] = review
    return listed, accepted


def bars_command(args: argparse.Namespace) -> int:
    listed, accepted = bars_exceptions(args.listed, args.accepted)
    packages = set(args.packages)
    proved, items, unread = set(), [], []
    jobs = jobs_by_name(args.run)
    with tempfile.TemporaryDirectory(prefix="go-cpu-bars-") as temp:
        scratch = Path(temp)
        for name, job in sorted(jobs.items()):
            if job.get("conclusion") == "skipped":
                continue
            upload = next((step for step in job.get("steps", ()) if step.get("name") == UPLOAD_EVENTS_STEP), None)
            if not (upload.get("conclusion") == "success" if upload else name in GO_JOBS):
                continue
            found = fetch(args.run, job["id"], scratch,
                          inspect=lambda path, _: bars_events(path, packages))
            if why := found.get("why"):
                unread.append(f"{name} ({job['id']}): {why}")
                continue
            job_proved, job_items = found["inspection"]
            proved.update(job_proved)
            items.extend((name, job, *item) for item in job_items)
    for why in unread:
        print(f"bars run {args.run}: {why}", file=sys.stderr)
    for package in sorted(packages - proved):
        print(f"bars run {args.run}: {package}: needs a package pass or fail with Elapsed "
              "and at least one test pass or fail in the same invocation", file=sys.stderr)
    if unread or packages - proved:
        return 1

    rows, failed = [], 0
    for name, job, invocation, package, test, elapsed in items:
        key = (package, test)
        cap, reason = listed.get(key, (None, ""))
        review = accepted.get(key, "")
        if cap is None:
            verdict = "not listed"
        elif cap < elapsed:
            verdict = "listed time below measured time"
        elif args.accepted is None:
            verdict = "listed, for the reviewer"
        elif not review:
            verdict = "not accepted"
        else:
            verdict = "accepted"
        failed += verdict not in ("listed, for the reviewer", "accepted")
        rows.append([name, str(job["id"]), job_attempt(job), invocation, package, test,
                     number(elapsed), number(cap, "-"), verdict, reason, review])
    if rows:
        table(f"bars over time limits, run {args.run}",
              ("job", "id", "attempt", "invocation", "package", "test", "s", "listed_s", "verdict", "reason", "review"),
              rows)
    print(f"bars run {args.run}: {len(packages)} package(s) proved; {len(rows)} item(s) over the time bars; "
          f"{failed} failure(s)")
    return 1 if failed else 0



# --------------------------------------------------------------------------------- round trips

PG_PATHS = ("localhost", "container")
DELAY_US = {"delay-0.5ms": 500, "delay-1ms": 1000}
UNSAMPLED = "not sampled (alone)"
BOUND_LABEL = "a lower bound where the row's own round trips are not faster than idle ones"
ESTIMATE_LABEL = "estimate: the probe's samples over the row's window, not the row's own round trips; it can overstate"
PG_ARMS = {
    "runs": ("plain", "default", "sample-alone"),
    "delay_runs": ("delay-1ms",),
    "half_delay_runs": ("delay-0.5ms",),
    "alone_runs": ("sample-alone",),
}
PROBE_TIME = re.compile(r"-?[0-9]+\.[0-9]{6}")
NETEM_LINE = re.compile(
    r"^pg roundtrips delay: service=([\w-]+) veth=\S+ qdisc=qdisc netem \S+ root\b"
    r".*?\bdelay ([0-9]+(?:\.[0-9]+)?)(us|ms)(?:\s|$)"
)


@dataclass(frozen=True)
class ProbeStats:
    n: int
    errors: int
    total_ms: float | None
    p50_us: int | None
    p90_us: int | None
    odd_mean_ms: float | None = None
    even_total_ms: float | None = None

    def metrics(self) -> tuple:
        return self.n, self.errors, self.total_ms, self.p50_us, self.p90_us


def probe_stats(readings, *, serial=False) -> ProbeStats:
    good = []
    errors = 0
    for value in readings:
        if value is None:
            errors += 1
        else:
            good.append(value)
    good.sort()
    n = len(good)
    if not n:
        return ProbeStats(0, errors, None, None, None)
    odd_mean_ms = even_total_ms = None
    if serial:
        # Split by TSV order, not by time or by latency rank.
        odd, even = readings[::2], readings[1::2]
        if None not in odd:
            odd_mean_ms = statistics.mean(odd) / 1000
        if even and None not in even:
            even_total_ms = sum(even) / 1000
    # The probe uses the nearest rank, not interpolation between adjacent samples.
    return ProbeStats(n, errors, sum(good) / 1000, good[(n + 1) // 2 - 1], good[(9 * n + 9) // 10 - 1],
                      odd_mean_ms, even_total_ms)


@dataclass
class ServiceProbe:
    bursts: dict[tuple[str, str, str], ProbeStats]
    load: dict[str, list[tuple[int, int | None]]]


def read_service_probe(file: Path) -> ServiceProbe:
    bursts = defaultdict(list)
    load = {path: [] for path in PG_PATHS}
    with file.open(encoding="utf-8") as lines:
        for lineno, line in enumerate(lines, 1):
            cols = line.rstrip("\n").split("\t")
            if len(cols) != 5:
                raise MissingEvidence(f"{file.name}:{lineno}: expected five TSV columns")
            time, kind, path, pattern, latency = cols
            if not (
                PROBE_TIME.fullmatch(time) and path in PG_PATHS
                and (latency == "ERR" or re.fullmatch(r"[0-9]+", latency))
                and (kind in ("idle", "delayed") and pattern in ("serial", "concurrent", "batch", "sleep", "mixed")
                     or kind == "load" and pattern == "sample")
            ):
                raise MissingEvidence(f"{file.name}:{lineno}: not a probe row")
            value = None if latency == "ERR" else int(latency)
            if kind == "load":
                load[path].append((int(time.replace(".", "")), value))
            else:
                bursts[kind, path, pattern].append(value)
    for samples in load.values():
        samples.sort(key=lambda sample: sample[0])
    return ServiceProbe({key: probe_stats(values, serial=key[2] == "serial") for key, values in bursts.items()}, load)


@dataclass
class LoadWindow:
    stats: ProbeStats | None
    sampling: str
    bracket: str = "-"


def sample_window(samples: list[tuple[int, int | None]], start: int, end: int) -> LoadWindow:
    first = bisect_left(samples, start, key=lambda sample: sample[0])
    stop = bisect_right(samples, end, lo=first, key=lambda sample: sample[0])
    if first < stop:
        return LoadWindow(probe_stats(samples[i][1] for i in range(first, stop)), "in window")
    before = samples[first - 1] if first else None
    after = samples[first] if first < len(samples) else None
    near_before = before is not None and start - before[0] <= 10 * MICROS
    near_after = after is not None and after[0] - end <= 10 * MICROS
    if not (near_before or near_after):
        return LoadWindow(None, UNKNOWN)
    return LoadWindow(
        probe_stats(sample[1] for sample in (before, after) if sample is not None),
        "bracketed",
        ",".join(unix_us(sample[0]) if sample is not None else "-" for sample in (before, after)),
    )


@dataclass
class TripRow:
    invocation_row: InvocationRow
    service: str
    shared: bool
    load: dict[str, LoadWindow]


@dataclass
class TripJob:
    mode: str
    bursts: dict[str, dict[tuple[str, str, str], ProbeStats]]
    rows: dict[str, TripRow]
    cpu_s: float
    whole_load: dict[tuple[str, str], ProbeStats] = field(default_factory=dict)


def declared_services(pg: Path) -> dict[str, str]:
    services = {}
    file = pg / "services.tsv"
    if file.is_file():
        for line in file.read_text(encoding="utf-8").splitlines():
            cols = line.split("\t")
            if (len(cols) != 2 or not re.fullmatch(r"[\w.#-]+", cols[0])
                    or not re.fullmatch(r"[\w-]+", cols[1]) or cols[0] in services):
                raise MissingEvidence("bad or duplicate invocation in pg/services.tsv")
            services[cols[0]] = cols[1]
    return services


def verify_netem(job_id: int, services, delay: int) -> None:
    log, error = read_log(job_id)
    if error:
        raise MissingEvidence(error)
    delayed = set()
    for line in log_lines(log):
        match = NETEM_LINE.match(line)
        if match:
            shown_us = float(match[2]) * (1000 if match[3] == "ms" else 1)
            # tc renders the probe's 500us request as 499us on the captured runners.
            if shown_us == delay or (delay == 500 and shown_us == 499):
                delayed.add(match[1])
    for service in services:
        if service not in delayed:
            expected = "1ms" if delay == 1000 else f"{delay}us"
            raise MissingEvidence(f"no netem delay {expected} for {service}")


def job_test_window(entry: dict) -> tuple[int, int] | None:
    windows = [(start, end) for name, start, end in widened_steps(entry["job"])
               if name and test_step(name)]
    if not windows:
        return None
    return min(start for start, _ in windows), max(end for _, end in windows) - 1


def read_trip_job(artifact: Path, cpu_rows: list[tuple[str, dict]], entry: dict, packages: PostgresPackages) -> TripJob:
    pg = artifact / "pg"
    if not pg.is_dir():
        raise MissingEvidence("no pg/ directory")
    mode = (pg / "mode.txt").read_text(encoding="utf-8").strip()
    mapping = declared_services(pg)
    race = entry["name"] == RACE_IMPOSSIBLE_JOB
    stat_invocation = next((inv for inv in PG_STAT_INVOCATIONS if mapping.get(inv) == "pg-stat-statements"), None)
    if race and stat_invocation is None:
        raise MissingEvidence(f"{' or '.join(PG_STAT_INVOCATIONS)}: no pg-stat-statements declaration in pg/services.tsv")
    services = {"postgres", *mapping.values()}
    services.update(path.stem.removeprefix("roundtrips-") for path in pg.glob("roundtrips-*.tsv"))
    probes = {service: read_service_probe(pg / f"roundtrips-{service}.tsv") for service in sorted(services)}
    alone = entry["name"] == ALONE_JOB
    unsampled = alone and mode != "sample-alone"
    if mode in DELAY_US:
        verify_netem(entry["id"], probes, DELAY_US[mode])
        if alone:
            for service, probe in probes.items():
                if not any(kind == "delayed" for kind, _, _ in probe.bursts):
                    raise MissingEvidence(f"{service}: no delayed burst")
    for service, probe in probes.items():
        for path in PG_PATHS:
            serial = probe.bursts.get(("idle", path, "serial"))
            if serial is None or serial.p50_us is None:
                raise MissingEvidence(f"{service} {path}: no idle serial p50")
    if not cpu_rows:
        raise MissingEvidence("no CPU rows")
    invocations = artifact_invocations(artifact)
    binaries = invocation_rows(entry, cpu_rows, invocations, packages.module, packages.uses_postgres)
    seen = {(row.raw_invocation, import_path(packages.module, row.package)) for row in binaries}
    # The events expose a deleted CPU row, even in a one-run read. The service
    # declaration also exposes a deleted port-5433 invocation even if its events are gone.
    for inv in invocations:
        for package in sorted(inv.ran):
            directory = packages.local.get(package)
            if (inv.raw_name, package) not in seen and directory is not None and packages.uses_postgres(directory):
                raise MissingEvidence(f"{inv.name}:{directory}: no CPU row (UNKNOWN)")
    if race and (stat_invocation, import_path(packages.module, PG_STAT_PACKAGE)) not in seen:
        raise MissingEvidence(f"{stat_invocation}:{PG_STAT_PACKAGE}: no CPU row (UNKNOWN)")
    by_service = defaultdict(list)
    for row in binaries:
        service = mapping.get(row.raw_invocation, mapping.get(row.invocation, "postgres"))
        by_service[service].append(row)
    cpu_s = sum(row["user_s"] + row["sys_s"] for kind, row in cpu_rows if kind in IN_TOTAL)
    trip = TripJob(mode, {service: probe.bursts for service, probe in probes.items()}, {}, cpu_s)
    for service, binaries_here in by_service.items():
        probe = probes[service]
        for row in binaries_here:
            shared = any(other.package != row.package and
                         min(other.end, row.end) - max(other.start, row.start) >= (row.end - row.start) / 10
                         for other in binaries_here)
            load = {}
            for path in PG_PATHS:
                sample = LoadWindow(None, UNSAMPLED) if unsampled else sample_window(probe.load[path], row.start, row.end)
                if not unsampled and (sample.stats is None or sample.stats.p50_us is None):
                    if not alone:
                        raise MissingEvidence(f"{row.key}: {service} {path} load UNKNOWN in "
                                              f"{unix_us(row.start)}–{unix_us(row.end)}")
                    sample.sampling = UNKNOWN
                load[path] = sample
            trip.rows[row.key] = TripRow(row, service, shared, load)
    test_window = job_test_window(entry)
    if not unsampled:
        for service, probe in probes.items():
            for path in PG_PATHS:
                stats = probe_stats(value for time, value in probe.load[path]
                                    if test_window is None or test_window[0] <= time <= test_window[1])
                trip.whole_load[service, path] = stats
    return trip


def arm_flag(arm: str) -> str:
    return f"--{arm.replace('_', '-')}"


def roundtrips_runs(args: argparse.Namespace) -> dict[str, list[dict]]:
    requested = {arm: getattr(args, arm) for arm in PG_ARMS if getattr(args, arm)}
    if "half_delay_runs" in requested and "delay_runs" not in requested:
        raise MissingEvidence("--half-delay-runs needs --delay-runs")
    if "half_delay_runs" in requested and any(len(ids) < 2 for ids in requested.values()):
        raise MissingEvidence("two runs needed in each arm to name rows")
    runs = {}
    for arm, ids in requested.items():
        if len(set(ids)) != len(ids):
            raise MissingEvidence(f"{arm_flag(arm)}: run ids given more than once")
        runs[arm] = []
        for run_id in ids:
            run = gh_json(f"repos/{REPO}/actions/runs/{run_id}")
            if not isinstance(run, dict) or not isinstance(run.get("head_sha"), str):
                raise MissingEvidence(f"run {run_id}: no head SHA")
            runs[arm].append({**run, "id": run_id})
    sha = runs["runs"][0]["head_sha"]
    for arm, arm_runs in runs.items():
        for run in arm_runs:
            if run["head_sha"] != sha:
                raise MissingEvidence(f"{arm_flag(arm)}: run {run['id']} head SHA {run['head_sha']} "
                                      f"differs from run {runs['runs'][0]['id']} head SHA {sha}")
    return runs


def read_trip_arms(runs: dict[str, list[dict]], packages: PostgresPackages, scratch: Path) -> dict[str, list[dict]]:
    arms = {}
    for arm, arm_runs in runs.items():
        entries = job_runs(arm_runs, names=GO_JOBS)
        for entry in entries:
            if not entry["id"] or entry["conclusion"] == "skipped":
                raise MissingEvidence(f"run {entry['run']['id']}: missing {entry['name']} ({entry['conclusion']})")
        first = None
        for entry in entries:
            label = f"run {entry['run']['id']}, {entry['name']} ({entry['id']})"
            try:
                found = fetch(entry["run"]["id"], entry["id"], scratch,
                              inspect=lambda artifact, rows: read_trip_job(artifact, rows, entry, packages))
                if "why" in found:
                    raise MissingEvidence(found["why"])
            except (OSError, UnicodeError, MissingEvidence) as error:
                raise MissingEvidence(f"{label}: {error}") from error
            entry["trip"] = found["inspection"]
            mode = entry["trip"].mode
            if first is None:
                first = mode, label
            else:
                first_mode, first_label = first
                if mode != first_mode:
                    raise MissingEvidence(f"{arm_flag(arm)}: different modes: {first_label} {first_mode}; {label} {mode}")
        mode, label = first
        if mode not in PG_ARMS[arm]:
            raise MissingEvidence(f"{label}: mode {mode} not allowed in {arm_flag(arm)}")
        arms[arm] = entries
    return arms


def arm_trip_jobs(entries: list[dict]) -> dict[str, list[dict]]:
    jobs = defaultdict(list)
    for entry in entries:
        jobs[entry["name"]].append(entry)
    return jobs


def check_trip_inventory(arms: dict[str, list[dict]]) -> None:
    """Every comparable job-run must contribute the same set of stable row keys."""
    reference = {entry["name"]: entry for entry in arms["runs"]
                 if entry["run"] == arms["runs"][0]["run"]}
    for arm, entries in arms.items():
        for entry in entries:
            job, trip = entry["name"], entry["trip"]
            if arm == "alone_runs" and job != ALONE_JOB:
                continue
            expected = reference[job]
            first = expected["trip"]
            missing = sorted(first.rows.keys() - trip.rows.keys())
            extra = sorted(trip.rows.keys() - first.rows.keys())
            if missing or extra:
                raise MissingEvidence(f"run {entry['run']['id']} (job {entry['id']}) versus run {expected['run']['id']}: "
                                      f"row inventory differs: missing {', '.join(missing) or '-'}; "
                                      f"extra {', '.join(extra) or '-'}")


def mid(values) -> float | None:
    values = list(values)
    return statistics.median(values) if values and all(value is not None for value in values) else None


def burst_stats(entry: dict, service: str, path: str, kind: str, pattern: str) -> ProbeStats | None:
    return entry["trip"].bursts.get(service, {}).get((kind, path, pattern))


def burst_metric(entry: dict, service: str, path: str, kind: str, pattern: str, metric: str) -> float | None:
    stats = burst_stats(entry, service, path, kind, pattern)
    return getattr(stats, metric) if stats else None


def burst_growth(entry: dict, service: str, path: str, pattern: str) -> tuple[
    float | None, float | None, float | None
]:
    idle = burst_metric(entry, service, path, "idle", pattern, "p50_us")
    delayed = burst_metric(entry, service, path, "delayed", pattern, "p50_us")
    return idle, delayed, None if idle is None or delayed is None else delayed - idle


def idle_added_us(entry: dict, service: str, path: str) -> float | None:
    _, _, growth = burst_growth(entry, service, path, "serial")
    return growth


def serial_axis(plain: list[dict], half: list[dict], full: list[dict], service: str, path: str, *,
                odd: bool = False) -> tuple[float | None, float | None]:
    def measured(stats: ProbeStats | None) -> float | None:
        if stats is None:
            return None
        if odd:
            return stats.odd_mean_ms
        return stats.total_ms if not stats.errors else None

    baseline = mid(measured(burst_stats(entry, service, path, "idle", "serial")) for entry in plain)

    def growth(entry: dict) -> float | None:
        stats = burst_stats(entry, service, path, "delayed", "serial")
        delayed = measured(stats)
        if baseline is None or delayed is None:
            return None
        return delayed - baseline if odd else (delayed - baseline) / stats.n

    return mid(growth(entry) for entry in half), mid(growth(entry) for entry in full)


def load_p50(row: TripRow, path: str) -> float | None:
    sample = row.load[path].stats
    return sample.p50_us if sample else None


def binding(plain: list[float], half: list[float], full: list[float], x_half: float | None,
            x1: float | None) -> tuple[float, float, float, float, float | None, bool | None]:
    w0, w_half, w1 = map(statistics.median, (plain, half, full))
    spread = max(max(values) - min(values) for values in (plain, half, full))
    if x_half is None or x1 is None or x1 <= x_half:
        return w0, w_half, w1, spread, None, None
    offset = x_half * (w1 - w_half) / (x1 - x_half)
    # Subtract nearby medians before comparing, so very similar walls don't lose precision.
    distance = abs((w0 - w_half) + offset)
    return w0, w_half, w1, spread, w_half - offset, distance <= spread + 1e-12


@dataclass
class TripEstimate:
    key: str
    package: str
    basis: str
    w0: float
    w_half: float | None
    w1: float
    added_us: float | None
    n: float | None
    bound: float | None
    estimate: float | None
    estimate_unknown: str
    x_half_us: float | None
    x1_us: float | None
    verdict: str
    t3: bool
    plain_max: float
    full_min: float
    intercept: float | None
    spread: float | None
    guards: "list[tuple[int, TripEstimate | None]]" = field(default_factory=list)


def trip_guard_ids(arms: dict[str, list[dict]], ids: list[int]) -> dict[str, list[int]]:
    if not ids:
        return {}
    delay_jobs = {entry["id"]: entry["name"] for entry in arms.get("delay_runs", [])}
    guards = defaultdict(list)
    for job_id in dict.fromkeys(ids):
        if job_id not in delay_jobs:
            raise MissingEvidence(f"--guard-job {job_id}: no such job in --delay-runs")
        guards[delay_jobs[job_id]].append(job_id)
    return guards


def estimate_trip(job: str, key: str, row: TripRow, plain: list[dict], half: list[dict],
                  full: list[dict], alone_entries: list[dict]) -> TripEstimate:
    p, h, f = ([entry["trip"].rows[key] for entry in entries] for entries in (plain, half, full))
    plain_w, half_w, full_w = ([item.invocation_row.wall_s for item in rows] for rows in (p, h, f))
    plain_max, full_min = max(plain_w), min(full_w)
    x_half = x1 = intercept = spread = binds = None
    if half:
        x_half, x1 = serial_axis(plain, half, full, row.service, "localhost")
        w0, w_half, w1, spread, intercept, binds = binding(plain_w, half_w, full_w, x_half, x1)
    else:
        w0, w_half, w1 = mid(plain_w), None, mid(full_w)
    idle = mid(burst_metric(entry, item.service, "localhost", "idle", "serial", "p50_us")
               for entry, item in zip(plain, p))
    estimate_unknown = UNKNOWN
    alone = job == ALONE_JOB
    if alone:
        added_us = mid(idle_added_us(entry, item.service, "localhost") for entry, item in zip(full, f))
        load = mid(load_p50(entry["trip"].rows[key], "localhost") for entry in alone_entries)
        if not alone_entries:
            estimate_unknown = UNSAMPLED
    else:
        load, delayed = (mid(load_p50(item, "localhost") for item in rows) for rows in (p, f))
        added_us = None if load is None or delayed is None else delayed - load
    n = (w1 - w0) * MICROS / added_us if added_us is not None and added_us > 0 else None
    bound = n * idle / MICROS if n is not None and idle is not None else None
    estimate = n * load / MICROS if n is not None and load is not None else None
    t3 = False
    if not half:
        verdict = "not judged"
    elif full_min <= plain_max or bound is None or (bound >= w0 / 2 and binds is None):
        verdict = "insufficient evidence"
    elif bound >= w0 / 2:
        if binds:
            verdict, t3 = "named", bound >= 10
        else:
            verdict = "insufficient evidence (not binding at 0 ms)"
    elif estimate is not None and estimate >= w0 / 2:
        verdict, t3 = "load wait, not proven", estimate >= 10
    else:
        verdict = "-"
    return TripEstimate(key, row.invocation_row.package, "idle-added" if alone else "load-added",
                        w0, w_half, w1, added_us, n, bound, estimate, estimate_unknown,
                        x_half * 1000 if x_half is not None else None,
                        x1 * 1000 if x1 is not None else None, verdict, t3,
                        plain_max, full_min, intercept, spread)


def estimate_trips(arms: dict[str, list[dict]], guards: dict[str, list[int]]) -> list[TripEstimate]:
    if "delay_runs" not in arms:
        return []
    plain_jobs = arm_trip_jobs(arms["runs"])
    full_jobs = arm_trip_jobs(arms["delay_runs"])
    half_jobs = arm_trip_jobs(arms.get("half_delay_runs", []))
    alone_entries = arm_trip_jobs(arms.get("alone_runs", [])).get(ALONE_JOB, [])
    estimates = []
    for job, plain in plain_jobs.items():
        full, half = full_jobs[job], half_jobs.get(job, [])
        reduced_arms = [(job_id, [entry for entry in full if entry["id"] != job_id])
                        for job_id in guards.get(job, ())]
        for key, row in plain[0]["trip"].rows.items():
            estimate = estimate_trip(job, key, row, plain, half, full, alone_entries)
            if reduced_arms:
                estimate.guards = [
                    (job_id, estimate_trip(job, key, row, plain, half, remaining, alone_entries) if remaining else None)
                    for job_id, remaining in reduced_arms
                ]
            estimates.append(estimate)
    return estimates


NEGATIVE_CONTROL_PACKAGES = ("internal/dispatch/legion", "internal/dispatch/legionfacts")


@dataclass
class TripMethodCheck:
    name: str
    where: str
    figures: str
    holds: bool


def trip_method(arms: dict[str, list[dict]], estimates: list[TripEstimate]) -> list[TripMethodCheck]:
    if "half_delay_runs" not in arms:
        return []
    plain, half, full = (arm_trip_jobs(arms[arm]) for arm in ("runs", "half_delay_runs", "delay_runs"))
    checks = []

    def record(name: str, where: str, figures: str, holds: bool) -> None:
        checks.append(TripMethodCheck(name, where, figures, holds))

    for job, plain_runs in plain.items():
        half_runs, full_runs = half[job], full[job]
        for entry in [*half_runs, *full_runs]:
            delay = DELAY_US[entry["trip"].mode]
            for service in entry["trip"].bursts:
                for path in PG_PATHS:
                    where = f"{job} ({entry['id']}) / {service} / {path}"
                    for pattern in ("serial", "concurrent"):
                        idle, delayed, growth = burst_growth(entry, service, path, pattern)
                        lo, hi = 0.8 * delay, 1.2 * delay
                        holds = growth is not None and lo <= growth <= hi
                        record(f"{pattern}-delay", where,
                               f"idle_us={number(idle)} delayed_us={number(delayed)} growth_us={number(growth)} "
                               f"wanted_us={number(lo, '-')}..{number(hi)}", holds)
                    idle, delayed, growth = burst_growth(entry, service, path, "batch")
                    serial_idle, serial_delayed = (burst_metric(entry, service, path, kind, "serial", "total_ms")
                                                   for kind in ("idle", "delayed"))
                    # The TSV stores whole microseconds; compare the exact totals in that unit.
                    serial_growth = (None if serial_idle is None or serial_delayed is None else
                                     round(serial_delayed * 1000) - round(serial_idle * 1000))
                    bound = None if serial_growth is None else serial_growth / 100
                    record("batch-delay", where,
                           f"idle_us={number(idle)} delayed_us={number(delayed)} growth_us={number(growth)} "
                           f"serial_growth_us={number(serial_growth)} bound_us={number(bound)}",
                           growth is not None and serial_growth is not None and 100 * growth <= serial_growth)
                    sleep_plain = [burst_metric(base, service, path, "idle", "sleep", "p50_us") for base in plain_runs]
                    slept = burst_metric(entry, service, path, "delayed", "sleep", "p50_us")
                    plain_max = max(sleep_plain) if all(value is not None for value in sleep_plain) else None
                    bound_us = 5_000
                    record("sleep-delay", where,
                           f"delayed_us={number(slept)} plain_max_us={number(plain_max)} "
                           f"extra_bound_us={number(bound_us)}",
                           slept is not None and plain_max is not None and slept - plain_max < bound_us)
        if job == ALONE_JOB:
            continue
        services = sorted({service for entries in (plain_runs, half_runs, full_runs)
                           for entry in entries for service in entry["trip"].bursts})
        for service in services:
            for path in PG_PATHS:
                for name, pattern, metric in (("chain-binding", "serial", "even_total_ms"),
                                              ("mixed-not-binding", "mixed", "total_ms")):
                    where = f"{job} / {service} / {path}"
                    chain = name == "chain-binding"
                    x_half, x1 = serial_axis(plain_runs, half_runs, full_runs, service, path, odd=chain)
                    axis = f"half_added_ms_per_trip={number(x_half)} full_added_ms_per_trip={number(x1)}"
                    p, h, f = ([burst_metric(entry, service, path, kind, pattern, metric) for entry in entries]
                               for kind, entries in (("idle", plain_runs), ("delayed", half_runs), ("delayed", full_runs)))
                    if any(value is None for values in (p, h, f) for value in values):
                        record(name, where, f"plain_ms={p} half_ms={h} full_ms={f} {axis}", False)
                        continue
                    w0, wh, w1, spread, intercept, binds = binding(p, h, f, x_half, x1)
                    figures = (f"{axis} plain_ms={number(w0)} half_ms={number(wh)} full_ms={number(w1)} "
                               f"line_at_zero_ms={number(intercept, 'insufficient evidence')} range_ms={number(spread)}")
                    if chain:
                        record(name, where, figures, binds is True)
                    else:
                        record(name, where, f"{figures} plain_max_ms={number(max(p))} full_min_ms={number(min(f))}",
                               min(f) > max(p) and binds is False)
    for package in NEGATIVE_CONTROL_PACKAGES:
        controls = [row for row in estimates if row.package == package]
        if not controls:
            record("negative-control", package, "no estimate rows", False)
        for row in controls:
            record("negative-control", row.key,
                   f"wall_s={number(row.w0)} bound_s={number(row.bound)} verdict={row.verdict}", row.verdict != "named")
    return checks


def print_trip_runs(arms: dict[str, list[dict]], verdicts: dict[str, str]) -> None:
    jobs, rows, probe_rows, hops = [], [], [], []
    figures = defaultdict(list)
    stats_names = ("n", "errors", "total_ms", "p50_us", "p90_us")
    load_columns = ("sampling", "bracket", "n", "errors", "p50_us", "p90_us", "idle_us")
    for arm, entries in arms.items():
        arm = arm.replace("_", "-")
        for entry in entries:
            run, job, job_id, trip = entry["run"], entry["name"], entry["id"], entry["trip"]
            prefix = [arm, str(run["id"]), job, str(job_id)]
            jobs.append([*prefix, job_attempt(entry["job"]),
                         trip.mode, run["head_sha"], entry["conclusion"], number(entry["wall"]), number(trip.cpu_s)])
            figures[arm, "job", job, "wall_s"].append(entry["wall"])
            figures[arm, "job", job, "cpu_s"].append(trip.cpu_s)
            for key, row in trip.rows.items():
                binary = row.invocation_row
                values = [*prefix, key, binary.invocation, binary.package, binary.kind, binary.row_id, binary.test_run,
                          row.service, "shared" if row.shared else "alone", unix_us(binary.start), unix_us(binary.end),
                          number(binary.wall_s), number(binary.cpu_s), verdicts.get(key, "not judged")]
                for metric in ("wall_s", "cpu_s"):
                    figures[arm, "row", key, metric].append(getattr(binary, metric))
                bursts = trip.bursts[row.service]
                for path in PG_PATHS:
                    sample, idle = row.load[path], bursts["idle", path, "serial"].p50_us
                    values.extend((sample.sampling, sample.bracket))
                    for metric in ("n", "errors", "p50_us", "p90_us"):
                        value = getattr(sample.stats, metric) if sample.stats else None
                        values.append(number(value, sample.sampling))
                        figures[arm, "row", key, f"{path}_{metric}"].append(value)
                    values.append(number(idle))
                    figures[arm, "row", key, f"{path}_idle_us"].append(idle)
                values.extend(binary.clones.columns(binary.wall_s) if binary.clones else ["-"] * len(CLONE_COLUMNS))
                rows.append(values)
            for service, bursts in trip.bursts.items():
                measurements = dict(bursts)
                for path in PG_PATHS:
                    if (stats := trip.whole_load.get((service, path))) is not None:
                        measurements["load", path, "sample"] = stats
                for (kind, path, pattern), stats in sorted(measurements.items()):
                    probe_rows.append([*prefix, service, kind, path, pattern, *map(number, stats.metrics())])
                    for metric, value in zip(stats_names, stats.metrics()):
                        figures[arm, "probe", f"{job}:{service}:{kind}:{path}:{pattern}", metric].append(value)
                a, b = (bursts["idle", path, "serial"].p50_us for path in PG_PATHS)
                a_load, b_load = (trip.whole_load.get((service, path)) for path in PG_PATHS)
                hop = (a_load.p50_us - b_load.p50_us if a_load and b_load
                       and a_load.p50_us is not None and b_load.p50_us is not None else None)
                hops.append([*prefix, service, number(a - b), number(hop, UNSAMPLED if a_load is None else UNKNOWN)])
                for metric, value in (("idle_us", a - b), ("load_us", hop)):
                    figures[arm, "hop", f"{job}:{service}", metric].append(value)
    columns = ("arm", "run", "job", "id")
    table("roundtrips jobs", columns + ("attempt", "mode", "head_sha", "conclusion", "wall_s", "cpu_s"), jobs)
    table("roundtrips rows", columns + ("key", "invocation", "package", "class", "row_id", "test_run",
          "service", "shared", "start", "end", "wall_s", "cpu_s", "verdict")
          + tuple(f"{path}_{name}" for path in PG_PATHS for name in load_columns) + CLONE_COLUMNS, rows)
    table("roundtrips probe", columns + ("service", "kind", "path", "pattern") + stats_names, probe_rows)
    table("roundtrips hops", columns + ("service", "idle_us", "load_us"), hops)
    ranges = []
    counts = {arm.replace("_", "-"): len({entry["run"]["id"] for entry in entries}) for arm, entries in arms.items()}
    for key, values in sorted(figures.items()):
        expected = counts[key[0]]
        if expected < 2:
            continue
        known = [value for value in values if value is not None]
        ranges.append([*key, str(len(known)), number(min(known) if known else None),
                       number(mid(known)), number(max(known) if known else None)])
    if ranges:
        table("roundtrips ranges", ("arm", "type", "key", "metric", "n", "min", "median", "max"), ranges)


def print_trip_estimates(estimates: list[TripEstimate], method_valid: bool) -> None:
    if not estimates:
        return
    table("roundtrips estimates",
          ("key", "plain_wall_s", "half_wall_s", "full_wall_s", "added_us", "N", "basis", "bound_s",
           "bound_share", "bound_condition", "estimate_s", "estimate_share", "estimate_label",
           "half_added_us", "full_added_us", "verdict", "t3"),
          [[row.key, number(row.w0), number(row.w_half, "-"), number(row.w1), number(row.added_us),
            number(row.n, "insufficient evidence"), row.basis, number(row.bound),
            number(row.bound / row.w0 if row.bound is not None and row.w0 else None), BOUND_LABEL,
            number(row.estimate, row.estimate_unknown),
            number(row.estimate / row.w0 if row.estimate is not None and row.w0 else None, row.estimate_unknown),
            ESTIMATE_LABEL, number(row.x_half_us, "-"), number(row.x1_us, "-"),
            row.verdict if method_valid else "method invalid", "yes" if method_valid and row.t3 else "no"]
           for row in estimates])


def print_guarded_trip_estimates(estimates: list[TripEstimate]) -> None:
    rows = []
    for row in estimates:
        for job_id, without in row.guards:
            for arm, estimate in (("all", row), ("without guarded job", without)):
                metrics = [estimate.w1, estimate.full_min, estimate.x1_us, estimate.added_us, estimate.n,
                           estimate.bound, estimate.intercept, estimate.spread] if estimate else [None] * 8
                rows.append([row.key, str(job_id), arm, number(row.w0), number(row.plain_max), number(row.w_half),
                             number(row.x_half_us), *map(number, metrics)])
    if rows:
        table("roundtrips guarded estimates",
              ("key", "guard_job", "full_delay_arm", "plain_wall_s", "plain_max_s", "half_wall_s", "half_added_us",
               "full_wall_s", "full_min_s", "full_added_us", "added_us", "N", "bound_s",
               "line_at_zero_s", "range_s"), rows)


def roundtrips_command(args: argparse.Namespace) -> int:
    packages = PostgresPackages(Path(args.root))
    runs = roundtrips_runs(args)
    with tempfile.TemporaryDirectory(prefix="go-cpu-roundtrips-") as scratch:
        arms = read_trip_arms(runs, packages, Path(scratch))
    guards = trip_guard_ids(arms, args.guard_job)
    check_trip_inventory(arms)
    estimates = estimate_trips(arms, guards)
    checks = trip_method(arms, estimates)
    for row in estimates:
        if row.verdict == "named" and any(without is None or without.verdict != "named"
                                          for _, without in row.guards):
            row.verdict, row.t3 = "insufficient evidence (slow delay-1ms job-run)", False
    failed = any(not check.holds for check in checks)
    if checks:
        table("roundtrips method", ("check", "where", "figures", "result"),
              [[check.name, check.where, check.figures, "holds" if check.holds else "fails"] for check in checks])
    if failed:
        print("method invalid")
        verdicts = {key: "method invalid" for entries in arms.values() for entry in entries
                    for key in entry["trip"].rows}
    else:
        verdicts = {row.key: row.verdict for row in estimates}
    print_trip_runs(arms, verdicts)
    print_trip_estimates(estimates, not failed)
    print_guarded_trip_estimates(estimates)
    return 1 if failed else 0


# ------------------------------------------------------------------------------------------ CLI


def positive_id(text: str, kind: str) -> int:
    if not text.isdigit() or (value := int(text)) <= 0:
        raise argparse.ArgumentTypeError(f"{text!r} is no {kind} id")
    return value


def run_id(text: str) -> int:
    return positive_id(text, "run")


def job_id(text: str) -> int:
    return positive_id(text, "job")


def parse(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Read the spread of the envoy-go jobs' wall times over runs of one commit, the factors that may account for it, and the CPU record of a run's Go jobs.",
        epilog=("Exit 2: a usage error, a set of runs refused by a command other than roundtrips, "
                "a gh call that failed, or a --root with no module. spread exits 1 when a job has fewer "
                "than five successful job-runs. cpu, coverage, gain, kept, bars and roundtrips exit 1 "
                "when their evidence is missing, incompatible or fails a check."),
    )
    root_help = "the module's directory, whose go.mod names the module and whose test files say which packages use Postgres"
    commands = parser.add_subparsers(dest="command", required=True)
    spread = commands.add_parser("spread", help="each counted job's min, median, max and spread, and each job-run's wall")
    spread.add_argument("--runs", type=run_id, nargs="+", required=True, metavar="RUN_ID")
    factors = commands.add_parser("factors", help="each job-run's factors, and the decision rule over them")
    factors.add_argument("--runs", type=run_id, nargs="+", required=True, metavar="RUN_ID")
    factors.add_argument("--root", default=str(DEFAULT_PACKAGES_ROOT), metavar="DIR", help=root_help)
    cpu = commands.add_parser("cpu", help="each Go job's CPU seconds by package, from its artifact, against its log's total")
    cpu.add_argument("--run", type=run_id, required=True, metavar="RUN_ID")
    cpu.add_argument("--root", default=str(DEFAULT_PACKAGES_ROOT), metavar="DIR", help=root_help)
    cpu.add_argument("--by-invocation", action="store_true", help="match each test and outside row to its invocation")
    gain = commands.add_parser("gain", help="compare job and invocation walls against a reference arm")
    gain.add_argument("--rule", choices=("below", "within"), required=True)
    gain.add_argument("--ref-runs", type=run_id, nargs="+", required=True, metavar="RUN_ID")
    gain.add_argument("--runs", type=run_id, nargs="+", required=True, metavar="RUN_ID")
    gain.add_argument("--spreads", type=Path, required=True, metavar="FILE")
    gain.add_argument("--rows", nargs="+", default=[], metavar="SELECTOR",
                      help="values from the `selector` column of cpu --by-invocation")
    gain.add_argument("--changes", type=Path, metavar="FILE")
    gain.add_argument("--base-sha", required=True, metavar="SHA")
    gain.add_argument("--root", default=str(DEFAULT_PACKAGES_ROOT), type=Path, metavar="DIR", help=root_help)
    kept = commands.add_parser("kept", help="check that each base test is kept in each head run")
    kept.add_argument("--base-runs", type=run_id, nargs="+", required=True, metavar="RUN_ID")
    kept.add_argument("--head-run", type=run_id, nargs="+", required=True, metavar="RUN_ID")
    kept.add_argument("--head-job", action="extend", nargs="+", default=[], metavar="JOB=RUN:JOB")
    kept.add_argument("--base-sha", required=True, metavar="SHA")
    kept.add_argument("--head-sha", required=True, metavar="SHA")
    kept.add_argument("--changes", type=Path, metavar="FILE")
    kept.add_argument("--root", default=str(DEFAULT_PACKAGES_ROOT), type=Path, metavar="DIR", help=root_help)
    bars = commands.add_parser("bars", help="check package and leaf test time limits from a CI run")
    bars.add_argument("--run", type=run_id, required=True, metavar="RUN_ID")
    bars.add_argument("--packages", nargs="+", required=True, metavar="IMPORT_PATH")
    bars.add_argument("--listed", type=Path, metavar="FILE")
    bars.add_argument("--accepted", type=Path, metavar="FILE")
    roundtrips = commands.add_parser("roundtrips", help="Postgres round trips by job, service and package invocation")
    for arm in ("runs", "delay-runs", "half-delay-runs", "alone-runs"):
        roundtrips.add_argument(f"--{arm}", type=run_id, nargs="+", required=arm == "runs", metavar="RUN_ID")
    roundtrips.add_argument("--guard-job", type=job_id, action="append", default=[], metavar="JOB_ID",
                            help="also test naming with this job ID left out of --delay-runs; repeatable")
    roundtrips.add_argument("--root", default=str(DEFAULT_PACKAGES_ROOT), metavar="DIR", help=root_help)
    coverage = commands.add_parser("coverage", help="whether each package a Go job's events show running a test binary has a row")
    coverage.add_argument("--run", type=run_id, required=True, metavar="RUN_ID")
    coverage.add_argument("--root", default=str(DEFAULT_PACKAGES_ROOT), metavar="DIR", help=root_help)
    rule = commands.add_parser("rule", help="the decision rule over a table in a file")
    rule.add_argument("--table", required=True, metavar="FILE")
    rule.add_argument("--method", choices=tuple(METHODS), default="spearman")
    packages = commands.add_parser("postgres-packages", help="the package directories whose tests use Postgres")
    packages.add_argument("--root", default=str(DEFAULT_PACKAGES_ROOT), metavar="DIR")
    return parser.parse_args(argv)


COMMANDS = {
    "spread": spread_command,
    "factors": factors_command,
    "cpu": cpu_command,
    "gain": gain_command,
    "kept": kept_command,
    "bars": bars_command,
    "roundtrips": roundtrips_command,
    "coverage": coverage_command,
    "rule": rule_command,
    "postgres-packages": packages_command,
}


def main(argv: list[str]) -> int:
    args = parse(argv)
    try:
        return COMMANDS[args.command](args)
    except MissingEvidence as failure:
        print(f"go_cpu_record.py {args.command}: {failure}", file=sys.stderr)
        return 1
    except Failure as failure:
        print(f"go_cpu_record.py {args.command}: {failure}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
