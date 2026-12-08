#!/usr/bin/env python3
"""Read what the databases of the Go tests cost in one CI run, write it as database-cost.md, and hold
that document to the run's artifacts.

    database_cost.py collect --run <id> --attempt <n> --into <dir> [--repo <dir>]
    database_cost.py report --into <dir> --users <users.txt> --run <id> [--repo <dir>] [--second <dir>]
        [--cut <name> <package> <job> --before <dir> --after <dir>]... [--wal-trial <name>]...
        [--dispositions <file>] [--carried <file>] [--detail <file>] > database-cost.md
    database_cost.py check --doc <file> --users <users.txt> --into <dir> [--repo <dir>] [--second <dir>]
        [--cut <name> <package> <job> --before <dir> --after <dir>]... [--wal-trial <name>]...
        [--detail <file>]
    database_cost.py kept --before <dir> --after <dir> --package <p> --job <j> [--repo <dir>]

It is the reader of the db-cost task of #7215 (its plan, S4). Its tests are in
database_cost.test.sh, beside it.

`collect` reads run <id>'s attempt <n> of cybermonklabs/legion through gh and writes into <dir>:
the run, which `gh api repos/cybermonklabs/legion/actions/runs/<id>/attempts/<n>` gives, cut to
its id, name, event, head_sha, head_branch, run_attempt, status, conclusion and times, as
run.json; each page of 100
of its jobs as jobs-page-<p>.json (`.../runs/<id>/attempts/<n>/jobs?per_page=100&page=<p>`, as
GitHub sends it, until the pages hold the attempt's total_count), each job's go test events
artifact into go-test-events-<job id>/ (`gh run download <id> -R cybermonklabs/legion -n
go-test-events-<job id> -D <dir>/go-test-events-<job id>`), the bun test report of each job of
ci.yaml's pi-legion job into bun-test-reports-<job id>/ (artifact bun-test-reports-<job id>),
and the log of the job named `changes` and of each job whose workflow runs
packages/envoy/scripts/database-skips.test.sh as job-<job id>.log, read with go_cpu_record.py's
read_log (`gh api --allow-escape-sequences .../actions/jobs/<job id>/logs`; gh refuses a log that
holds escape sequences without the flag, and the skip counter's does). A skipped job is asked for
nothing. What it got for each job goes in collected.json: `downloaded`, or `none: <why>` for a
job with no such artifact or log, or with an artifact GitHub holds and refuses to serve (an HTTP
5xx answer, named with GitHub's words); an attempt with no job named `changes` records `none: the
attempt has no job named changes` as its `changes`. A gh
answer that says a rate limit was hit makes it wait until the x-ratelimit-reset that `gh api
--include rate_limit` gives (60 s when that time has passed, as a secondary limit asks), then
ask again, ten times at most. It writes nothing else, and is the one subcommand that calls gh.

The jobs of a run and their workflow steps are matched through the workflows of the checkout at
--repo (default: the current directory): a job the jobs API names `<caller> / <name>` is the job
of the workflow that ci.yaml's job <caller> calls whose `name:` (each ${{ }} read as any text) or
id gives <name>; a job named without a slash is ci.yaml's own. A suite is a ci.yaml job id; a
leg is one job of it, as the jobs API names it.

`report` reads such a directory, written by collect or put together by hand in the same layout,
and prints the document. Without collected.json the jobs read are those whose artifact
directory the tree holds, and a job without one is listed as not collected. Its sources:

  * the go test events: every *.jsonl at an artifact's top level, and each control case's under
    controls/<harness>/<case>/;
  * the rows .github/scripts/go-cpu-exec.py wrote in the artifact's cpu/ (read with
    go-cpu-runner.py's read_rows, through go_cpu_record.py), each with the binary's window and
    the Postgres checkpoint counters and WAL insertion position it read before and after the
    binary (`postgres`);
  * the two readings of the job's own service, right before its first test and right after its
    last, that .github/scripts/pg-service-readings.py wrote in the artifact's pg-service/
    (before.json and after.json);
  * the span lines packages/envoy/testdbcost wrote in each database-cost/ under the artifact;
  * users.txt, the output of .github/scripts/database-users.sh, with --rule for the rule that
    lists each package (`deps`, `name` or both); a line with no rule asks for no span file;
  * the bun test report of the pi-legion job and the log of the skip counter's job.

The join. A binary is one row of class `test` (or `outside`, a test binary of a copy of the
tree, whose package is the path after the copy's packages/ or tools/). go test writes a
package's start event before it starts the binary and its terminal event after the binary ends,
so the row's window lies inside the package execution: the row's events are those of the one
execution of its package (its cwd mapped to an import path by the go.mod above it at --repo),
in the job's event files, whose start is at or before the row's start and whose terminal event
(no Test; pass, fail or skip, with Elapsed) is at or after the row's end, within 1 ms. An
execution is a start event and the terminal event after it, each with its Time; one with no
terminal is a binary with no end. A row whose args hold -test.list lists tests and runs none: it
is no execution; a row with a parent (a wrapper below a test binary) is counted in its parent.
A copy of a test binary that a test starts inherits GO_CPU_PARENT, so its spans carry its
parent's exec_row and a pid of its own, and count once, in the parent's execution, between the
parent's readings. The spans of a wrapped execution are the lines whose exec_row is the row's
id; in a job that runs no wrapper (no cpu/ in its artifact, as text-checks) they are the lines
of that package whose start lies inside the execution's start and end. A control case is an
execution of its own when its events hold one; one whose events hold none (a stand-in go writes
no start) is report-only. A package that did not build is a failed execution, not a zero.

What counts as what, from the span kinds:
  clone        a `create` of database=test, from=template or from=empty; background=true ones with
               no test (a clone a template's stock made before a test asked for it,
               packages/daemon/internal/testpg/testdb) apart, off every test's path, as background
               drops are; and the seconds of a `take` (a test's wait for such a clone, on its
               path), which is no create
  template     a `create` of database=template (made; one with reused=true waited for another
               binary's and is no template made, its seconds still template seconds), the
               `prepare` span of storetest.OpenFrom's callback, and a `rename`
  seed         a `seed` span (a shared helper's fixture), and, in a test that migrated its own
               database, the seconds from the end of that database's create to the start of
               its first migration on it (a store run or a helper's migrate span, whichever
               comes first, so no second is both)
  migration    a `migrate` span: a store run (key store, which the migrationtime observer
               writes for every migration a store or pgmigrate applies, whoever calls it), a
               helper's span, or testdbcost.Migration's (key direct)
  scratch boot a `migrate` span of key `daemon scratch dispatch` (process=child), which
               scratchDispatch.start of packages/daemon/internal/daemon writes around a scratch
               Dispatch's first start: the child's boot, its migration of an empty database
               with it, which the test waits for. It is no migration and starts no seed: the
               build of the binary between the database's create and the launch counts nowhere
  drop         a `drop`; background=true ones apart from those on a test's path
A span inside another span of the same process, and of the same test and key or of the same
database, counts in its own kind and is taken out of the outer one (so a store run inside a
helper's migrate span counts once, and a store run inside a prepare span moves from the
template's seconds to migrations); a clone made ahead, which runs beside the other work of its
process, holds and lies inside only spans of its own database. A store run names no test: it is
the test's whose create made its database, or whose take took it. A row that a test, or a helper
of its own package, writes is that test's own time. A migration that a Dispatch or daemon process
started by a test runs is that process's, and is in the test's time only.

Checkpoints requested: two for each create that copies a database by file copy, none for a create
that copies it through the log, and one for each database lifetime's drop that succeeds. A create
span's `strategy` attribute says which, `file_copy` or `wal_log` as CREATE DATABASE's STRATEGY
names them; a span with none is a file copy, since every create of the helpers names strategy
file_copy (each module's internal/textcheck holds them to it), and one of any other strategy
leaves the figure `not read`. A create with reused=true or that failed copies none, and a take is
no create. A lifetime runs from a create of a name to the next drop of it that succeeds, kept per
server across every binary of the job, a rename carrying it to its new name; PostgreSQL requests no
checkpoint for a drop that fails or for `drop database if exists` of a database already gone. A
span's server is its own `server` attribute (a server the test started itself, own:<instance
id>), else, for a span of a test that read an own server's counters, that server where the span
starts inside its two readings, else the server of the row's postgres entry. The server
checkpoints during a binary are the deltas of its row's readings (num_done, num_requested, write
and sync milliseconds) and of the readings each own server's test took
(testdbcost.ServerReading), beside the number of other binaries of the job on the same server
whose windows overlap its own; binaries that overlap share those deltas, so no total sums them,
while totals do sum the checkpoints requested.

The server log during a binary is the same: the bytes between the WAL insertion positions
(wal_insert_lsn, a pg_lsn's text) of the two readings of one server, which the whole server wrote
in the binary's window, never the binary alone. It is listed for each server beside that count of
overlapping binaries and summed nowhere, the package rows and their total included. It is `not
read: <why>`, never 0, for readings that hold no position (written before the readers took it), a
position that is null (a server in recovery) or no pg_lsn, two readings of different runs of the
server (two instance ids), and an after position below the one before.

Each job's own service over its tests: pg-service-readings.py reads the servers the job's
variables name right before the job's first test and right after its last, so the two readings
span its test steps and none of its setup. For each server the reading before names, the job's
figure is the bytes of log between its position then and its position after, the after line found
by the server's first variable, and `not read: <why>` as for a binary, and where the run holds no
artifact of the job, the artifact holds no pg-service/ reading of a phase (a run from before the
readings), or a reading names no server. The jobs listed are those whose workflow job has a
Postgres service, a services: entry whose key or image holds postgres or pgvector, as
check-workflow-files.sh's rule 7 tells one. It is the server's log over the whole test phase, so
it overlaps every binary window of the job and is added to none of them.

The wall share of an execution's database work: its serial tests' database seconds (a test
with no pause event, and work no test owns), plus its parallel tests' database seconds times its
parallel phase (the first cont event to the last final event of a test that paused) over the
sum of the parallel tests' elapsed. Database seconds are clone, template, seed, migration,
scratch boot and on-path drop seconds. Each kind's seconds are also kept in three parts, by the
database the span is on: `template` (a template database, one a span of database=template or a
rename names, that no prepare span of storetest.OpenFrom prepares: Open's template and the
filled templates cloned from it), `corpus template` (a template database such a prepare span
prepares: the corpus its callback builds) and `test database` (any other); the wall share of a
part is reckoned as the kind's, so a kind's parts sum to it.

The document, in this order: Method and sources (the run, attempt, event, head, each read job's
checkout where its log shows it, the sources and what counts as what, daemon-go's pull-request
workload, the recorder's own cost, the database users only build-tagged files make); the table
(three phase rows first, then one row per package of users.txt and ci.yaml job that ran its
binary, its legs summed, then the total); the phase rows in detail; Executions (one line per
job, leg and binary) and their servers; what the artifacts lack; the suites over 8 minutes and
each database cost on their jobs over the bar, with the tests whose spans explain less than half
their elapsed; the cuts; the carried costs. A completed observation of no work is 0; missing
evidence is `not read: <reason>`, never 0.

The three phase rows: (1) the parallel phase of internal/dispatch/api in envoy-go-race-api; (2)
the seed spans of the tests of internal/dispatch/legionfacts's plans_test.go that call its seed
helper (read from that file at --repo), with each test's own figure; (3) the top-level tests of
internal/dispatch/store that migrated a database they created, each test once and each second
once, serial and parallel apart, in each leg.

The suites: a job's run time runs from its start to the end of its last step; with --second <dir>
(a directory of another attempt's jobs-page-*.json, as collect writes them), each job's time is
the slower of its run here and its run there, the job matched by its name. Only a run that is a
measurement, status `completed` and conclusion `success` (Job.measurable), gives a time: a job
with no such run in either attempt is in no chain, and the document lists each job of the run and
of the second attempt that was not skipped and whose run is no measurement, with its status and
conclusion, a fact of the run that decides no cut. A suite's work path
is its longest chain of job times through the needs: of ci.yaml at --repo and of the workflow it
calls, with `changes` left out; a suite whose path passes 480 s is over the bar, and so is each
of its jobs whose own chain does. Each such job that holds database work is listed with both its
runs, its time (its chain), its database wall share and its kind (S6 of the plan): database work
decides it when its time less its whole database wall share is at most 480 s; otherwise other
work holds it, and its line is the larger of 15 s and the difference between its two runs. Each
database cost on it (a package's clones, templates, seeds, migrations, scratch Dispatch boots or
drops in that job, in one part, with its wall share) is listed largest first with its outcome
under S6 and its disposition, TBD unless --dispositions gives it: lines `<package dir>\\t<job>\\t
<cost>\\t<part>\\t<disposition>`, or `<package dir>\\t<job>\\t<cost>\\t<disposition>` for every part
of that cost that has no line of its own. A disposition that starts with `carried` is carried by
an open pull request, one that starts with `what the test checks` is the tests' subject, and
each other one that is not TBD was taken. The outcomes: a carried cost is `carried part` and the
tests' subject `the tests' subject`, passed over on both kinds. On a job that database work
decides, the time that decides is the job's after time at the last kept cut on it, with every
cost taken before it counted in it, else its time; the other costs, the taken ones first, are
each `take` while that time, less the carried wall share and the wall share of the costs taken
after it, passes 480 s, and `no cost needed` after. On a job that other work holds, each other
cost is `take` when its wall share is at least the line, else below the job's run-to-run spread.
The figures S6 reads are those the document shows, to two decimals. The note under each job
names the next cost to take and, while the job still passes 480 s with each cost it takes
taken, what that rest is: carried, the tests' subject, below the line, not needed, and not
database work. Then, for every job of such a suite, the tests whose clone, seed, migration and
drop spans on their own path explain less than half their elapsed, longest first (each of 1 s or
more, the rest counted): a clone made ahead or a background drop explains no test's elapsed,
though its database is the test's that took or made it.

A cut is `--cut <name> <package dir> <job> --before <dir> --after <dir>`, the i-th cut taking
the i-th --before and --after; each such <dir> is one collected run, or a directory of one or
two of them (the run and its re-run). A side's time is the slower of its runs, for the package's
binary elapsed in that job and for the job's run time; the four package times are listed, and a
cut whose after time is not lower is `saves nothing`. The two sides of a cut are pull requests
opened at one moment, so that each run tests its head merged with the same `main` tip: a run's
main tip is the first parent of the merge commit it checked out, the <base> of the `HEAD is now
at <sha> Merge <head> into <base>` line that actions/checkout prints in each job-*.log of the run
(the changes job's, the skip counter's). The table of cuts names the one main tip of each cut's
runs. report and check fail, naming the cut, when a run holds no log, a log holds no such line, the
logs of one run name two tips, or the cut's runs name more than one tip, each run listed with its
tip.
Each selected job must be a measurement (Job.measurable: status `completed` and conclusion
`success`), including for a preview.
report and check refuse any other or missing value before they produce a cut verdict.
The refusal names the cut, side, run, attempt, job, status and conclusion.
A failed workflow or unrelated job does not disqualify a successful selected job.
Diagnostic reports without cuts still read failed and unfinished jobs.
Each attempt directory is read once, by its canonical path, however many cuts name it: its jobs
pages, and the artifacts of the jobs those cuts select there and of no other job.
A cut that `--wal-trial <name>` names is a WAL trial, whose record is each side's log: for each
run of each side, the cut job's own service log over its tests (as above), and each binary of the
cut's package in that job with each of its servers' log during its window and the number of other
binaries of the job on that server. When the workflow and job resolve and give it no Postgres
service, the server cell names that workflow source and `not applicable`, leaving its service
WAL value blank. An unresolved workflow or job does not establish inapplicability. Every binary
window is still required. The two tables of WAL trials list them; neither sums a window, or a
run's windows with its job's figure. Every other cut, and every cut over runs from before the
readings, is measured as above, with no log asked of it.
--carried takes lines `<cost>\\t<carrier pull request>\\t<issue>\\t<state>`.

With --detail, `report` writes the per-binary and per-test listings (each binary, each binary's
servers, phase 3's tests, and each suite's tests whose spans explain less than half their
elapsed) to that file, and the document names the file in place of each: a Dispatch document
holds at most 65,536 markdown elements, which a whole run's listings pass, so the document goes up
as a Markdown document and the listings as a file beside it. `check --detail` reads the two as one.

`check` builds the document again from --into (and --second, and the --cut, --before and --after
given to it, read as report reads them) and exits 1 naming: each package of users.txt with no row,
or that no job read ran; each figure that differs, and each row of a table the document holds that
the artifacts do not give, or lacks, or holds in another order. The table of cuts is measured
again from those runs, each cut's package, job, main tip, times and verdict; a cut the document
holds with no --cut of its name fails as a cut with no evidence, and so does each side of a cut
that is not finished evidence: two distinct attempts of CI (each its run id and attempt number)
whose measured job names one head_sha, the plan's two runs of one commit (report measures a side
of one run too, as a preview), and each run of each side of a WAL trial that lacks its log: an
applicable job figure, or a window of a binary of the cut's package, that is `not read`. The
dispositions and the carried costs, which come from elsewhere, are not compared: the S6 outcomes
are reckoned again from the dispositions the document itself holds and from the kept cuts
measured again. It also names, with --second, each job over the bar that holds database work and
whose run here, or whose run in the second attempt, is none or no measurement, whose line it
cannot read; and each lack of evidence: a binary with no
end; a line of an event file that is no event (a truncated file); a row no execution encloses (a
binary with no events); in a job that runs the wrapper, an execution that ran a test binary with
no row; each file or package execution a job's own steps that ran name and its artifact lacks
(each `gotestsum --jsonfile
"$RUNNER_TEMP/go-test-events/<name>.jsonl" ... -- go test -json ... <packages>` line, and each
run of a script of SCRIPT_TABLE, read from the workflow at --repo and the step conclusions of
the jobs page; a step fed its packages by xargs names its file alone); each script a workflow
step runs that writes into go-test-events and that SCRIPT_TABLE lacks; each execution of a
deps-rule package with no span file; each `child` line whose copy left no file; each own
server lacking one before or one after reading; each test of plans_test.go's seed that ran with
no seed span; a pi-legion job that ran with no bun report, or with no execution of each package
that .github/ci-gates/pi-legion.py's mode="test" row names, or, for each row of RIG_BATCHES its
report shows ran, a batch with no execution of one of them; each batch-scored call of rig.test.ts
that RIG_BATCHES does not name; and a skip counter job with no log, or whose log's line
`...: case <name> go real packages <dir>...` (as database-skips.test.sh prints it), for a case
whose lines show the counter ran go test (its `go_test_exit=`, which database-skips.sh prints
only then), names a package the case's controls hold no execution of. Each named job the
document names that the artifacts lack fails as a row the artifacts do not give.

`kept` reads one package (an import path or a directory) in one job (a jobs API name or a
suite), each occurrence of each test and subtest and its result, in every run on both sides.
Each job of that name or suite that an attempt did not skip must be a measurement
(Job.measurable), or kept refuses the attempt, naming it, the job, its status and its conclusion.
It reads the main tip as a cut does and refuses runs that do not name one tip. UUIDs and loopback
ports use go_cpu_record's generated-name patterns. A UUID's first group standing alone (8 hex
digits), a UUID whose last group runs past 12 hex digits, and 64-hex IDs are candidates too, as
tests name invalid ids built from a generated UUID (TestAnIssuesHandoffBodiesRead's
planned.ID[:8] and planned.ID + "0"); none is ignored merely for looking generated. Every
other form stays literal. Only fields that vary between distinct attempts at the same head
on one side are normalized there; values stable across those attempts on either side stay
literal. One before/after pair establishes no generated identity. Occurrence counts and outcomes
are compared separately for every before/after attempt pair, never unioned across attempts.
New passing occurrences are allowed. A lost occurrence, a new skip or failure, or a changed
result exits 1, naming the attempts; none exits 0. No execution of the package in a run exits 2.

Exit 2 is a usage error, an unreadable input (runs of a cut, or of kept, that do not name one main
tip among them, or whose measured job is no measurement) or a gh call that failed outright, with
the reason on stderr. Standard library
only, and gh.
"""

import argparse
import bisect
import calendar
import json
import os
import posixpath
import re
import shlex
import sys
import time
import xml.etree.ElementTree as ElementTree
from collections import Counter, defaultdict
from pathlib import Path

# No __pycache__ beside the scripts this one loads: it writes nothing but collect's files.
sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import go_cpu_record  # noqa: E402

REPO = go_cpu_record.REPO
JOBS_PAGE = 100
# The bar a suite's work path and a job's chain are held to, in seconds.
BAR_S = 480.0
# A row's window and its execution's events are compared within this, in seconds.
EPS = 0.001
# The S8 list names each test of at least this many seconds, and counts the rest.
LISTED_TEST_S = 1.0
# How many times collect waits on a rate limit for one call before it gives up.
RATE_LIMIT_TRIES = 10
DB_VARS = ("DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN", "DISPATCH_BENCH_DATABASE_URL")
RUN_FIELDS = ("id", "name", "event", "head_sha", "head_branch", "run_attempt", "status", "conclusion",
              "created_at", "run_started_at", "updated_at")
NOT_COLLECTED = "not collected"
REFUSED_DOWNLOAD = "none: GitHub refused the download of "
SKIP_HARNESS = "database-skips.test.sh"
SKIP_HARNESS_PATH = "packages/envoy/scripts/database-skips.test.sh"
# The job of ci.yaml whose log collect reads beside the skip counter's: its checkout step shows the
# merge commit a pull-request run tested, and so the main tip a cut's run merged its head into.
CHANGES_JOB = "changes"
PI_LEGION_SUITE = "pi-legion"
PI_LEGION_GATE = ".github/ci-gates/pi-legion.py"
GATE_CONSTANTS = ".github/scripts/ci_job_reads.py"
RIG_TEST = "packages/pi-legion/scripts/skill-scenarios/rig.test.ts"
PLANS_TEST = "packages/envoy/internal/dispatch/legionfacts/plans_test.go"
API_PACKAGE_DIR = "packages/envoy/internal/dispatch/api"
STORE_PACKAGE_DIR = "packages/envoy/internal/dispatch/store"
LEGIONFACTS_DIR = "packages/envoy/internal/dispatch/legionfacts"
RACE_API_SUITE = "envoy-go-race-api"
# The key of the migrate span scratchDispatch.start (packages/daemon/internal/daemon) writes around
# a scratch Dispatch's first start: the child's boot, which the test waits for.
SCRATCH_BOOT_KEY = "daemon scratch dispatch"
# The key of the prepare span of storetest.OpenFrom's callback, which builds a corpus template.
OPEN_FROM_KEY = "storetest.OpenFrom"
# The parts of a cost, by the database its spans are on.
TEMPLATE_PART, CORPUS_PART, TEST_PART = "template", "corpus template", "test database"
# A job that other work holds over the bar takes each cost whose wall share is at least the larger
# of this and the difference between its two runs: its line.
LINE_FLOOR_S = 15.0
DATABASE_KIND, OTHER_KIND = "database work decides", "other work holds"
# The directory of a job's artifact that holds pg-service-readings.py's two readings of the job's
# own service, and the two, one file each.
SERVICE_DIR = "pg-service"
SERVICE_PHASES = ("before", "after")
# What makes a services: entry a Postgres service: its key or its image holds one of these, as
# check-workflow-files.sh's rule 7 (postgres_service_steps.py) reads it.
POSTGRES_WORDS = ("postgres", "pgvector")
# The checkpoints PostgreSQL requests for a CREATE DATABASE, by the STRATEGY a create span's
# `strategy` attribute names: a file copy requests two, a copy through the log none. A create span
# with no such attribute is a file copy: every create of the helpers names strategy file_copy, which
# each module's internal/textcheck holds them to.
CREATE_REQUESTS = {"file_copy": 2, "wal_log": 0}
DEFAULT_STRATEGY = "file_copy"

# The scripts that a workflow step runs and that write under $RUNNER_TEMP/go-test-events: each
# that writes go test events itself, with the prefix of its file there, the module its package
# arguments are read in (a directory, `-C` for the directory its -C names, else that one, or
# `step` for the step's working directory), and which of its arguments are packages (`before --`:
# the ./ arguments before its --; `arguments`: each ./ argument); and each that writes something
# else there, with what.
SCRIPT_TABLE = {
    "packages/envoy/scripts/backend-count.sh": {"writes": "events", "prefix": "backend-count-",
                                                "module": "packages/envoy", "packages": "before --"},
    "packages/envoy/scripts/database-skips.sh": {"writes": "events", "prefix": "database-skips-",
                                                 "module": "packages/envoy", "packages": "arguments"},
    "packages/envoy/scripts/forced-order.sh": {"writes": "events", "prefix": "forced-order-",
                                               "module": "-C packages/envoy", "packages": "arguments"},
    ".github/scripts/race_memory.py": {"writes": "events", "prefix": "race-memory-",
                                       "module": "step", "packages": "arguments"},
    SKIP_HARNESS_PATH: {"writes": "control cases under controls/, which the job's log names"},
    ".github/scripts/go-cpu-runner.py": {"writes": "the runner's facts under cpu/runner/, no events"},
    ".github/scripts/go-cpu-exec.py": {"writes": "rows under cpu/, no events"},
    ".github/scripts/postgres-roundtrips.sh": {"writes": "the round-trip probe's measurements under pg/, no events"},
    ".github/scripts/pg-service-readings.py": {"writes": "the job's own service readings under pg-service/, no events"},
    # Harnesses that name go-test-events: each runs its subject under a RUNNER_TEMP of its own, or
    # holds the name as text, and writes nothing into the job's.
    ".github/scripts/check-ci-filters.test.sh": {"writes": "nothing there: the name is fixture text"},
    ".github/scripts/go-cpu.test.sh": {"writes": "rows under a RUNNER_TEMP of its own"},
    ".github/scripts/go-test-step-expansion.test.sh": {"writes": "nothing there: the name is fixture text"},
    ".github/scripts/go_cpu_record.test.sh": {"writes": "nothing there: it reads artifacts a stand-in gh serves"},
    ".github/scripts/race_memory.test.sh": {"writes": "events under a RUNNER_TEMP of its own"},
    ".github/scripts/database_cost.test.sh": {"writes": "nothing there: it reads artifacts a stand-in gh serves"},
    "packages/envoy/scripts/forced-order.test.sh": {"writes": "events under a RUNNER_TEMP of its own"},
}

# The rows of rig.test.ts that run batch-scored, each with the helper whose body holds its calls
# (or None where the test's own body does), the counts of calls that body may hold, and the labels
# its calls run in order, each with how its label is told: the control's label holds "control"
# (rig.test.ts names it notice-control-<suffix>), the positive one's does not. The reader reads the
# rig.test.ts of the run's own tree. Up to main's #7114, keptNotice ran each label in a batch of
# its own (2 calls); from it on, it runs both labels in one batch (1 call), one cell each
# (rig.sh's batch_scored_cell). Either way each cell's go test events are named for its own label
# (label_texts' LABEL_TEXTS_BATCH), so the labels below are what the reader matches.
RIG_BATCHES = (
    {"test": "a notice kept before the launch reaches a child owner's RPC session as a card and starts its turn, "
             "and one kept for another role does not",
     "helper": "keptNotice", "calls": (1, 2),
     "batches": (("positive", r"^(?!.*control)"), ("control", r"control"))},
)

COLUMNS = (
    "tests passed", "tests failed", "tests skipped", "subtests",
    "clones from template", "clones from empty", "clone s", "background clones", "background clone s",
    "templates made", "template s",
    "seed s", "migration s", "scratch boot s", "tests that migrated their own database",
    "drops on a test's path", "drop s", "background drops", "background drop s",
    "checkpoints requested", "servers", "server num_done delta", "server num_requested delta",
    "server write ms", "server sync ms", "other binaries on the server",
    "elapsed s", "database wall s",
)
COUNT_COLUMNS = {"tests passed", "tests failed", "tests skipped", "subtests", "clones from template",
                 "clones from empty", "background clones", "templates made", "tests that migrated their own database",
                 "drops on a test's path", "background drops", "checkpoints requested"}
SPAN_COLUMNS = ("clones from template", "clones from empty", "clone s", "background clones", "background clone s",
                "templates made", "template s", "seed s", "migration s", "scratch boot s",
                "tests that migrated their own database",
                "drops on a test's path", "drop s", "background drops", "background drop s",
                "checkpoints requested")
SERVER_COLUMNS = ("server num_done delta", "server num_requested delta", "server write ms", "server sync ms")
# A pg_lsn's text: its high and its low 32 bits, each in hexadecimal, joined by a slash.
LSN = re.compile(r"([0-9A-Fa-f]{1,8})/([0-9A-Fa-f]{1,8})")
# The column of a binary's server log during its window (wal_window), in the table of each binary's
# servers and of a WAL trial's windows, and the column of a job's own service log over its tests
# (service_wal). Neither is in COLUMNS, so no package row or total sums either.
WAL_COLUMN = "server WAL bytes"
SERVICE_WAL_COLUMN = "WAL bytes"

TIME = re.compile(r"(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)$")
LOG_STAMP = re.compile(r"^\ufeff?\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z ")
CASE_LINE = re.compile(r"database-skips\.test\.sh: case (\S+) go (real|stand-in) packages(?: (.*))?$")
GOTESTSUM = re.compile(
    r'(?<![^ \t\n|])gotestsum[ \t]+--jsonfile[ \t]+"\$RUNNER_TEMP/go-test-events/([A-Za-z0-9._-]+\.jsonl)"'
    r'[ \t]+--format[ \t]+standard-(?:quiet|verbose)[ \t]+--raw-command[ \t]+--'
    r'[ \t]+go[ \t]+test[ \t]+-json(?=[ \t\n]|$)')
SCRIPT_PATH = re.compile(r"^(?:\.github/scripts/[^/]+|packages/[^/]+/scripts/(?:[^/]+/)*[^/]+)$")
RIG_CALLS = (re.compile(r'\bstep\(\s*\[\s*"batch-scored"'),
             re.compile(r'Bun\.spawn(?:Sync)?\(\s*\[\s*"bash"\s*,\s*rigSh\s*,\s*"batch-scored"'))


class Failure(Exception):
    """A usage error, an input that cannot be read, or a gh call that failed outright: exit 2."""


# ------------------------------------------------------------------------------- small readers


def parse_time(text: object) -> float | None:
    """An RFC 3339 time, nanoseconds and all, in Unix seconds; None for anything else."""
    if not isinstance(text, str):
        return None
    found = TIME.match(text)
    if not found:
        return None
    year, month, day, hour, minute, second = (int(found.group(i)) for i in range(1, 7))
    seconds = calendar.timegm((year, month, day, hour, minute, second))
    if found.group(7):
        seconds += float("0" + found.group(7))
    zone = found.group(8)
    if zone != "Z":
        sign = 1 if zone[0] == "+" else -1
        seconds -= sign * (int(zone[1:3]) * 3600 + int(zone[4:6]) * 60)
    return seconds


def number(value: object) -> bool:
    return isinstance(value, (int, float)) and not isinstance(value, bool)


def read_json(path: Path) -> object:
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError) as error:
        raise Failure(f"{path} is no JSON file: {error}") from error


def top_test(name: str) -> str:
    return name.split("/", 1)[0]


def union_length(intervals: list[tuple[float, float]]) -> float:
    total, end = 0.0, None
    for a, b in sorted(intervals):
        if end is None or a > end:
            total += b - a
            end = b
        elif b > end:
            total += b - end
            end = b
    return total


# ------------------------------------------------------------------------- a subset of YAML


class Yaml:
    """The YAML the workflows of this repository use: block mappings and sequences, block
    scalars, one-line flow sequences and mappings, quoted and plain scalars, comments."""

    KEY = re.compile(r"""^("[^"]*"|'[^']*'|[^\s"'#][^:]*?)\s*:(?:\s+(.*))?$""")

    def __init__(self, text: str):
        self.lines = text.split("\n")
        self.i = 0

    @staticmethod
    def indent(line: str) -> int:
        return len(line) - len(line.lstrip(" "))

    @staticmethod
    def uncomment(text: str) -> str:
        quote = None
        for index, char in enumerate(text):
            if quote:
                if char == quote:
                    quote = None
            elif char in "\"'" and (index == 0 or text[index - 1] in " \t[,{:"):
                quote = char
            elif char == "#" and (index == 0 or text[index - 1] in " \t"):
                return text[:index].rstrip()
        return text.rstrip()

    def skip(self) -> None:
        while self.i < len(self.lines):
            text = self.lines[self.i].strip()
            if text in ("", "---") or text.startswith("#"):
                self.i += 1
                continue
            break

    def load(self) -> object:
        self.skip()
        if self.i >= len(self.lines):
            return None
        return self.node(self.indent(self.lines[self.i]))

    def node(self, ind: int) -> object:
        self.skip()
        content = self.lines[self.i][ind:]
        if content.startswith("- ") or content == "-":
            return self.sequence(ind)
        return self.mapping(ind)

    def mapping(self, ind: int) -> dict:
        out: dict = {}
        while True:
            self.skip()
            if self.i >= len(self.lines):
                return out
            line = self.lines[self.i]
            here = self.indent(line)
            content = line[here:]
            if here != ind or content.startswith("- ") or content == "-":
                return out
            found = self.KEY.match(self.uncomment(content))
            if not found:
                raise Failure(f"no YAML mapping key in line {self.i + 1}: {content[:80]}")
            key = found.group(1).strip("\"'")
            self.i += 1
            out[key] = self.value(found.group(2) or "", ind)

    def value(self, rest: str, ind: int) -> object:
        rest = self.uncomment(rest).strip()
        if rest == "":
            self.skip()
            if self.i < len(self.lines):
                line = self.lines[self.i]
                here = self.indent(line)
                if here > ind or (here == ind and line[here:].startswith("- ")):
                    return self.node(here)
            return None
        if rest[0] in "|>":
            return self.block(rest, ind)
        if rest.startswith("["):
            return [self.scalar_text(part) for part in self.split_flow(rest[1:rest.rindex("]")])]
        if rest.startswith("{"):
            out = {}
            for part in self.split_flow(rest[1:rest.rindex("}")]):
                key, _, item = part.partition(":")
                out[key.strip().strip("\"'")] = self.scalar_text(item)
            return out
        text = rest
        while True:
            if self.i >= len(self.lines) or rest[0] in "\"'":
                break
            line = self.lines[self.i]
            if line.strip() == "" or self.indent(line) <= ind or line.strip().startswith("#"):
                break
            text += " " + self.uncomment(line.strip())
            self.i += 1
        return self.scalar_text(text)

    @staticmethod
    def split_flow(text: str) -> list[str]:
        parts, current, quote = [], "", None
        for char in text:
            if quote:
                current += char
                if char == quote:
                    quote = None
            elif char in "\"'":
                quote = char
                current += char
            elif char == ",":
                parts.append(current)
                current = ""
            else:
                current += char
        if current.strip():
            parts.append(current)
        return [part.strip() for part in parts if part.strip()]

    @staticmethod
    def scalar_text(text: str) -> object:
        text = text.strip()
        if len(text) >= 2 and text[0] == text[-1] == "'":
            return text[1:-1].replace("''", "'")
        if len(text) >= 2 and text[0] == text[-1] == '"':
            return text[1:-1].replace('\\"', '"').replace("\\\\", "\\")
        return text

    def block(self, indicator: str, ind: int) -> str:
        lines = []
        block_indent = None
        while self.i < len(self.lines):
            line = self.lines[self.i]
            if line.strip() == "":
                lines.append("")
                self.i += 1
                continue
            here = self.indent(line)
            if here <= ind:
                break
            if block_indent is None:
                block_indent = here
            lines.append(line[block_indent:] if here >= block_indent else line.strip())
            self.i += 1
        while lines and lines[-1] == "":
            lines.pop()
        if indicator.startswith(">"):
            return " ".join(line for line in lines if line) + ("" if "-" in indicator else "\n")
        return "\n".join(lines) + ("" if "-" in indicator else "\n")

    def sequence(self, ind: int) -> list:
        out: list = []
        while True:
            self.skip()
            if self.i >= len(self.lines):
                return out
            line = self.lines[self.i]
            here = self.indent(line)
            content = line[here:]
            if here != ind or not (content.startswith("- ") or content == "-"):
                return out
            item = content[2:] if content.startswith("- ") else ""
            if self.uncomment(item).strip() == "":
                self.i += 1
                out.append(self.value("", ind))
            elif self.KEY.match(self.uncomment(item)) and not item.lstrip().startswith(("'", '"')):
                self.lines[self.i] = " " * (ind + 2) + item
                out.append(self.mapping(ind + 2))
            else:
                self.i += 1
                out.append(self.value(item, ind))


def load_yaml(path: Path) -> dict:
    try:
        text = path.read_text(encoding="utf-8")
    except OSError as error:
        raise Failure(f"cannot read {path}: {error}") from error
    loaded = Yaml(text).load()
    return loaded if isinstance(loaded, dict) else {}


# ---------------------------------------------------------------------------- the repository


class Repo:
    """What the reader reads in the checkout at --repo: modules, workflows and the tables it
    holds to the tree."""

    def __init__(self, root: str):
        self.root = Path(root).resolve()
        self._modules: dict[str, tuple[str, str] | None] = {}
        self._workflows: dict[str, dict] = {}
        self._texts: dict[str, str | None] = {}

    def text(self, rel: str) -> str | None:
        if rel not in self._texts:
            try:
                self._texts[rel] = (self.root / rel).read_text(encoding="utf-8", errors="replace")
            except OSError:
                self._texts[rel] = None
        return self._texts[rel]

    def module(self, rel_dir: str) -> tuple[str, str] | None:
        """The module directory (repository-relative) and module path of the go.mod at or above
        rel_dir."""
        rel_dir = posixpath.normpath(rel_dir.strip("/")) if rel_dir.strip("/") else "."
        if rel_dir in self._modules:
            return self._modules[rel_dir]
        found = None
        text = self.text(posixpath.join(rel_dir, "go.mod") if rel_dir != "." else "go.mod")
        if text is not None:
            path = go_cpu_record.GO_MODULE.search(text)
            if path:
                found = (rel_dir, path.group(1))
        if found is None and rel_dir not in (".", ""):
            found = self.module(posixpath.dirname(rel_dir) or ".")
        self._modules[rel_dir] = found
        return found

    def import_path(self, rel_dir: str) -> str | None:
        found = self.module(rel_dir)
        if found is None:
            return None
        module_dir, module_path = found
        rel_dir = posixpath.normpath(rel_dir)
        if rel_dir == module_dir:
            return module_path
        return f"{module_path}/{posixpath.relpath(rel_dir, module_dir)}"

    def workflow(self, rel: str) -> dict:
        if rel not in self._workflows:
            path = self.root / rel
            self._workflows[rel] = load_yaml(path) if path.is_file() else {}
        return self._workflows[rel]

    def ci(self) -> dict:
        ci = self.workflow(".github/workflows/ci.yaml")
        if not ci.get("jobs"):
            raise Failure(f"{self.root}/.github/workflows/ci.yaml holds no jobs: --repo names no checkout")
        return ci

    def workflow_jobs(self) -> list[tuple[str, str, dict]]:
        """Every (workflow path, job id, job) of ci.yaml and of each workflow a job of it calls."""
        out, seen = [], set()
        for job_id, job in (self.ci().get("jobs") or {}).items():
            if not isinstance(job, dict):
                continue
            uses = job.get("uses")
            if isinstance(uses, str) and uses.startswith("./"):
                rel = uses[2:]
                if rel not in seen:
                    seen.add(rel)
                    for inner_id, inner in (self.workflow(rel).get("jobs") or {}).items():
                        if isinstance(inner, dict):
                            out.append((rel, inner_id, inner))
            else:
                out.append((".github/workflows/ci.yaml", job_id, job))
        return out


def display_pattern(template: str) -> re.Pattern:
    parts = re.split(r"\$\{\{.*?\}\}", template)
    return re.compile("^" + ".+?".join(re.escape(part) for part in parts) + "$")


class JobPlan:
    """Where a job of the run comes from: its suite, its workflow and the workflow's job."""

    def __init__(self, repo: Repo, name: str):
        self.name = name
        self.workflow, self.job_id, self.job = None, None, {}
        ci_jobs = repo.ci().get("jobs") or {}
        caller, sep, callee = name.partition(" / ")
        if not sep:
            self.suite = name
            if isinstance(ci_jobs.get(name), dict):
                self.workflow, self.job_id, self.job = ".github/workflows/ci.yaml", name, ci_jobs[name]
            return
        self.suite = caller
        for job_id, job in ci_jobs.items():
            if isinstance(job, dict) and caller in (job_id, job.get("name")):
                self.suite = job_id
                uses = job.get("uses")
                if isinstance(uses, str) and uses.startswith("./"):
                    self.workflow = uses[2:]
                break
        if self.workflow is None:
            return
        for job_id, job in (repo.workflow(self.workflow).get("jobs") or {}).items():
            if not isinstance(job, dict):
                continue
            template = str(job.get("name") or job_id)
            if display_pattern(template).match(callee) or (not job.get("name") and callee.startswith(job_id + " (")):
                self.job_id, self.job = job_id, job
                break

    def steps(self) -> list[dict]:
        return [step for step in (self.job.get("steps") or []) if isinstance(step, dict)]

    def working_directory(self, repo: Repo, step: dict) -> str:
        for holder in (step, ((self.job.get("defaults") or {}).get("run") or {}),
                       (((repo.workflow(self.workflow or "").get("defaults") or {}).get("run")) or {})):
            directory = holder.get("working-directory") if isinstance(holder, dict) else None
            if isinstance(directory, str) and directory:
                return posixpath.normpath(directory)
        return "."

    def has_server(self) -> bool:
        """Whether the job gives its tests a Postgres server: a service, or one of DB_VARS in
        its environment or its steps."""
        if self.job.get("services"):
            return True
        return any(var in json.dumps(self.job) for var in DB_VARS)

    def postgres_service(self) -> bool:
        """Whether the job has a Postgres service of its own: a services: entry whose key, or whose
        image, holds one of POSTGRES_WORDS."""
        services = self.job.get("services")
        if not isinstance(services, dict):
            return False
        for key, service in services.items():
            image = service.get("image") if isinstance(service, dict) else None
            text = f"{key} {image if isinstance(image, str) else ''}".lower()
            if any(word in text for word in POSTGRES_WORDS):
                return True
        return False


def step_ran(job_steps: list[dict], step: dict) -> bool:
    """Whether the jobs API shows the workflow step ran (success or failure)."""
    name = step.get("name")
    run = step.get("run")
    for api_step in job_steps:
        api_name = str(api_step.get("name") or "")
        if isinstance(name, str) and name:
            matched = display_pattern(name).match(api_name)
        elif isinstance(run, str):
            first = run.strip().split("\n", 1)[0].strip()
            matched = api_name.startswith("Run ") and first.startswith(api_name[4:].rstrip(". ")[:60])
        else:
            matched = False
        if matched:
            return api_step.get("conclusion") in ("success", "failure")
    return False


def logical_lines(script: str) -> list[str]:
    lines, current = [], ""
    for raw in script.split("\n"):
        stripped = raw.strip()
        if stripped.endswith("\\"):
            current += stripped[:-1] + " "
            continue
        current += stripped
        if current and not current.startswith("#"):
            lines.append(current)
        current = ""
    if current:
        lines.append(current)
    return lines


def words(text: str) -> list[str]:
    try:
        return shlex.split(text, comments=True)
    except ValueError:
        return text.split()


def package_args(args: list[str]) -> list[str] | None:
    """The ./ package arguments of a command, or None where one of them is a shell variable."""
    found = []
    for arg in args:
        if arg.startswith("./") or arg == ".":
            if "$" in arg:
                return None
            found.append(arg)
    return found


class Expected:
    """One file and the package executions a step that ran says it must hold."""

    def __init__(self, step: str, what: str, file: str, prefix: bool, module_dir: str | None,
                 packages: list[str] | None):
        self.step, self.what, self.file, self.prefix = step, what, file, prefix
        self.module_dir, self.packages = module_dir, packages


def step_expectations(repo: Repo, plan: JobPlan, step: dict) -> list[Expected]:
    run = step.get("run")
    if not isinstance(run, str):
        return []
    workdir = plan.working_directory(repo, step)
    name = str(step.get("name") or run.strip().split("\n", 1)[0])
    out = []
    for line in logical_lines(run):
        found = GOTESTSUM.search(line)
        if found:
            fed = "xargs" in line[:found.start()]
            packages = None if fed else package_args(words(line[found.end():]))
            module = repo.module(workdir)
            what = f"gotestsum {found.group(1)}" + (f" of {' '.join(packages)}" if packages else "")
            out.append(Expected(name, what, found.group(1), False, module[0] if module else workdir, packages))
            continue
        tokens = words(line)
        for index, token in enumerate(tokens):
            rel = script_rel(workdir, token)
            entry = SCRIPT_TABLE.get(rel) if rel else None
            if not entry or entry.get("writes") != "events":
                continue
            args = tokens[index + 1:]
            fed = "xargs" in tokens[:index]
            if entry["packages"] == "before --":
                packages = package_args(args[:args.index("--")] if "--" in args else args)
            else:
                packages = package_args(args)
            module_dir = entry["module"]
            if module_dir == "step":
                found_module = repo.module(workdir)
                module_dir = found_module[0] if found_module else workdir
            elif module_dir.startswith("-C "):
                module_dir = posixpath.normpath(args[args.index("-C") + 1]) if "-C" in args[:-1] else module_dir[3:]
            shown = " ".join([posixpath.basename(rel)] + (packages or []))
            out.append(Expected(name, shown, entry["prefix"], True, module_dir, None if fed else packages))
            break
    return out


def script_rel(workdir: str, token: str) -> str | None:
    if "/" not in token or token.startswith(("-", "$", "http")):
        return None
    rel = posixpath.normpath(posixpath.join(workdir, token)) if not token.startswith("/") else None
    if rel is None:
        return None
    return rel if SCRIPT_PATH.match(rel) else None


def unlisted_scripts(repo: Repo) -> list[str]:
    """Each script a workflow step runs that writes into go-test-events and that SCRIPT_TABLE
    does not hold, with the workflow that runs it."""
    problems = []
    seen = set()
    for workflow, job_id, job in repo.workflow_jobs():
        plan = JobPlan.__new__(JobPlan)
        plan.workflow, plan.job_id, plan.job, plan.suite, plan.name = workflow, job_id, job, job_id, job_id
        for step in plan.steps():
            run = step.get("run")
            if not isinstance(run, str):
                continue
            workdir = plan.working_directory(repo, step)
            for line in logical_lines(run):
                for token in words(line):
                    rel = script_rel(workdir, token)
                    if not rel or rel in SCRIPT_TABLE or (rel, workflow) in seen:
                        continue
                    text = repo.text(rel)
                    if text is not None and "go-test-events" in text:
                        seen.add((rel, workflow))
                        problems.append(f"{rel}, which a step of {workflow} job {job_id} runs, writes into "
                                        f"go-test-events and the reader's SCRIPT_TABLE has no entry for it")
    return problems


def pi_legion_packages(repo: Repo) -> list[str]:
    """The import paths of the packages the mode="test" row of the pi-legion gate names."""
    text = repo.text(PI_LEGION_GATE) or ""
    found = re.search(r'(\w+),\s*\[([^\]]*)\],\s*mode="test"', text)
    if not found:
        raise Failure(f"{PI_LEGION_GATE} holds no row with mode=\"test\"")
    constants = dict(re.findall(r'^(\w+) = "([^"]+)"', repo.text(GATE_CONSTANTS) or "", re.M))
    module_dir = constants.get(found.group(1))
    if module_dir is None:
        raise Failure(f"{GATE_CONSTANTS} does not define {found.group(1)}, which {PI_LEGION_GATE} names")
    out = []
    for package in re.findall(r'"([^"]+)"', found.group(2)):
        path = repo.import_path(posixpath.normpath(posixpath.join(module_dir, package)))
        if path:
            out.append(path)
    return out


def rig_problems(repo: Repo) -> list[str]:
    """Each batch-scored call of rig.test.ts that RIG_BATCHES does not name, and each helper
    whose calls it counts otherwise."""
    text = repo.text(RIG_TEST)
    if text is None:
        return [f"{RIG_TEST} cannot be read, so the rig rows that start batches are not known"]
    lines = text.split("\n")
    helpers = {row["helper"]: row for row in RIG_BATCHES if row["helper"]}
    tests = {row["test"]: row for row in RIG_BATCHES if not row["helper"]}
    calls: dict[str, int] = defaultdict(int)
    problems = []
    offsets = [0]
    for line in lines:
        offsets.append(offsets[-1] + len(line) + 1)
    for pattern in RIG_CALLS:
        for found in pattern.finditer(text):
            index = next(i for i in range(len(lines)) if offsets[i + 1] > found.start())
            unit = enclosing_unit(lines, index)
            if unit is None:
                problems.append(f"{RIG_TEST}: a batch-scored call outside any test or function")
            elif unit[0] == "helper" and unit[1] in helpers:
                calls[unit[1]] += 1
            elif unit[0] == "test" and unit[1] in tests:
                calls[unit[1]] += 1
            else:
                problems.append(f"{RIG_TEST}: the {unit[0]} \"{unit[1]}\" runs batch-scored and the reader's "
                                f"RIG_BATCHES does not name it")
    for row in RIG_BATCHES:
        key = row["helper"] or row["test"]
        if calls.get(key, 0) not in row["calls"]:
            problems.append(f"{RIG_TEST}: {key} holds {calls.get(key, 0)} batch-scored calls and the reader's "
                            f"RIG_BATCHES allows {' or '.join(map(str, row['calls']))}")
        if row["test"] not in text:
            problems.append(f"{RIG_TEST} holds no test \"{row['test']}\", which RIG_BATCHES names")
    return problems


def enclosing_unit(lines: list[str], index: int) -> tuple[str, str] | None:
    level = len(lines[index]) - len(lines[index].lstrip())
    for i in range(index - 1, -1, -1):
        line = lines[i]
        if not line.strip():
            continue
        here = len(line) - len(line.lstrip())
        # A line that closes a bracket (the `) {` after a function's parameters) is no unit.
        if here >= level or line.lstrip().startswith((")", "]", "}")):
            continue
        level = here
        function = re.match(r"\s*(?:export\s+)?(?:async\s+)?function\s+(\w+)\s*\(", line)
        if function:
            return ("helper", function.group(1))
        if re.match(r"\s*(?:test|it)(?:\.\w+(?:\([^()]*(?:\([^()]*\))?[^()]*\))?)*\(", line):
            rest = "\n".join(lines[i:i + 4])
            name = re.search(r"\(\s*([\"'`])(.*?)\1", rest[rest.index("("):], re.S)
            return ("test", name.group(2) if name else line.strip())
    return None


def plans_seed_tests(repo: Repo) -> list[str]:
    """The Test functions of plans_test.go that call a function of the file that starts a seed
    span, or start one themselves."""
    text = repo.text(PLANS_TEST)
    if text is None:
        return []
    functions = {}
    for found in re.finditer(r"^func (\w+)\(.*?\n}\n", text, re.M | re.S):
        functions[found.group(1)] = found.group(0)
    seeders = {name for name, body in functions.items()
               if re.search(r'testdbcost\.Start\(\s*t\s*,\s*"seed"', body) and not name.startswith("Test")}
    out = []
    for name, body in functions.items():
        if not name.startswith("Test"):
            continue
        if re.search(r'testdbcost\.Start\(\s*t\s*,\s*"seed"', body) or any(
                re.search(r"\b" + seeder + r"\(", body) for seeder in seeders):
            out.append(name)
    return out


# ------------------------------------------------------------------------------- the run's data


class Job:
    def __init__(self, raw: dict, plan: JobPlan):
        self.id = raw.get("id")
        self.name = str(raw.get("name"))
        self.plan = plan
        self.suite = plan.suite
        self.status = raw.get("status")
        self.conclusion = raw.get("conclusion")
        self.steps = [step for step in (raw.get("steps") or []) if isinstance(step, dict)]
        self.started = parse_time(raw.get("started_at"))
        ends = [parse_time(step.get("completed_at")) for step in self.steps]
        ends = [end for end in ends if end is not None]
        self.ended = max(ends) if ends else parse_time(raw.get("completed_at"))
        self.ran = self.conclusion not in ("skipped", None) and self.started is not None
        self.artifact: Path | None = None
        self.events_status = NOT_COLLECTED
        self.bun: Path | None = None
        # pg-service-readings.py's two readings of the job's own service, by phase: its record,
        # None where the artifact holds none, or why the file is no reading (read_service_readings).
        self.service: dict[str, dict | str | None] = {}
        self.log: Path | None = None
        self.head_sha = raw.get("head_sha")
        # The template databases and corpus templates its spans name (template_databases).
        self.templates: set[str] = set()
        self.corpora: set[str] = set()

    @property
    def runtime(self) -> float:
        if not self.ran or self.started is None or self.ended is None:
            return 0.0
        return max(0.0, float(self.ended - self.started))

    @property
    def measurable(self) -> bool:
        """Whether the job's run is a measurement: status `completed` and conclusion `success`. It is
        the one predicate every reader of a job's time or tests takes (measure_cuts,
        SecondAttempt.runtime, Model.bar, kept_attempt): a job's run that is none supplies no time."""
        return self.status == "completed" and self.conclusion == "success"

    @property
    def skipped(self) -> bool:
        """Whether the attempt skipped the job, which so ran nothing."""
        return self.conclusion == "skipped"

    @property
    def result(self) -> str:
        """The job's status and conclusion, as a job whose run is no measurement is named."""
        return f"status {self.status!r} and conclusion {self.conclusion!r}"


class Execution:
    def __init__(self, job: Job, file: str, package: str, start: float, case: str | None):
        self.job, self.file, self.package, self.start, self.case = job, file, package, start, case
        self.end: float | None = None
        self.result: str | None = None
        self.elapsed: float | None = None
        self.failed_build = False
        self.no_tests = False
        self.cached = False
        self.tests: dict[str, dict] = {}
        self.first_cont: float | None = None
        self.row: dict | None = None
        self.spans: list[dict] = []
        self.span_file = False
        self.missing_files: list[str] = []
        self.servers: list[dict] = []
        self.figures: dict = {}
        self.test_db: dict[str, float] = defaultdict(float)
        self.test_spans: dict[str, float] = defaultdict(float)
        self.migrated_tests: dict[str, dict] = {}
        self.binary_db: float = 0.0
        # Each (cost kind, part) of the execution's database work: its seconds and wall share.
        self.costs: dict[tuple[str, str], dict] = {}

    @property
    def ran_binary(self) -> bool:
        return not (self.failed_build or self.no_tests or self.cached)

    @property
    def label(self) -> str:
        if self.row:
            return f"row {self.row['id']}"
        return f"{self.file} at {self.start:.3f}"


def read_event_file(job: Job, path: Path, rel: str, case: str | None) -> tuple[list[Execution], list[str]]:
    """The executions an event file holds, and what it lacks, without retaining its raw lines."""
    executions, problems = [], []
    open_ones: dict[str, Execution] = {}
    try:
        with path.open("rb") as events:
            for number_, raw in enumerate(events, 1):
                if raw.endswith(b"\n"):
                    raw = raw[:-1]
                else:
                    problems.insert(0, f"{job.name}: {rel} ends inside a line: a truncated event file")
                if not raw.strip():
                    continue
                try:
                    event = json.loads(raw)
                except ValueError:
                    problems.append(f"{job.name}: {rel} holds text that is no event, at its record {number_}: a truncated event file")
                    continue
                if not isinstance(event, dict):
                    continue
                package = event.get("Package")
                if not isinstance(package, str):
                    continue
                action, test = event.get("Action"), event.get("Test")
                moment = parse_time(event.get("Time"))
                if action == "start" and not test:
                    if moment is None:
                        continue
                    if package in open_ones:
                        executions.append(open_ones.pop(package))
                    open_ones[package] = Execution(job, rel, package, moment, case)
                    continue
                execution = open_ones.get(package)
                if execution is None:
                    continue
                if event.get("FailedBuild"):
                    execution.failed_build = True
                if test:
                    entry = execution.tests.setdefault(test, {"ran": False, "paused": False, "result": None,
                                                              "elapsed": None, "end": None})
                    if action == "run":
                        entry["ran"] = True
                    elif action == "pause":
                        entry["paused"] = True
                    elif action == "cont" and "/" not in test:
                        if execution.first_cont is None and moment is not None:
                            execution.first_cont = moment
                    elif action in ("pass", "fail", "skip"):
                        entry["result"], entry["end"] = action, moment
                        entry["elapsed"] = event.get("Elapsed") if number(event.get("Elapsed")) else None
                    continue
                output = event.get("Output")
                if isinstance(output, str):
                    if "[no test files]" in output:
                        execution.no_tests = True
                    if "[build failed]" in output or "[setup failed]" in output:
                        execution.failed_build = True
                    if output.startswith("ok") and "(cached)" in output:
                        execution.cached = True
                if action in ("pass", "fail", "skip") and moment is not None:
                    execution.end, execution.result = moment, action
                    execution.elapsed = event.get("Elapsed") if number(event.get("Elapsed")) else moment - execution.start
                    executions.append(open_ones.pop(package))
    except OSError as error:
        return [], [f"{job.name}: {rel} cannot be read: {error}"]
    for execution in open_ones.values():
        executions.append(execution)
    return executions, problems


def read_spans(directory: Path, base: Path) -> tuple[list[dict], set[str], list[str]]:
    """Every span line of every database-cost/ under the directory, each with its file, the
    names of the files, and the lines that are no span. Each file is read a line at a time, as
    read_event_file reads an event file, so only the spans it keeps stay in memory, never the file's
    text. It reads in text mode, as go_cpu_record.json_events reads events: UTF-8 with each byte it
    cannot decode replaced, and a record ending at a \\n, a \\r\\n or a \\r. A file that cannot be read
    to its end gives no span and no lack."""
    spans, files, problems = [], set(), []
    for path in sorted(directory.rglob("database-cost/*.jsonl")):
        rel = path.relative_to(base).as_posix()
        files.add(path.name)
        kept, lacks = [], []
        try:
            with path.open(encoding="utf-8", errors="replace") as lines:
                for number_, line in enumerate(lines, 1):
                    if not line.strip():
                        continue
                    try:
                        span = json.loads(line)
                    except ValueError:
                        lacks.append(f"{rel} holds text that is no span, at its record {number_}")
                        continue
                    if isinstance(span, dict) and number(span.get("start")):
                        span["_file"] = path.name
                        span["_index"] = len(spans) + len(kept)
                        span.setdefault("seconds", 0)
                        kept.append(span)
        except OSError:
            continue
        spans.extend(kept)
        problems.extend(lacks)
    return spans, files, problems


def read_service_readings(artifact: Path) -> dict[str, dict | str | None]:
    """The artifact's two readings of the job's own service, as pg-service-readings.py writes them
    in pg-service/, by phase: the record, None where its file is not there, or why it is no
    reading (no JSON object whose lines are pg-counters' lines, each naming its variables, each
    variable's name a string)."""
    out: dict[str, dict | str | None] = {}
    for phase in SERVICE_PHASES:
        path = artifact / SERVICE_DIR / f"{phase}.json"
        if not path.is_file():
            out[phase] = None
            continue
        try:
            record = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            record = None
        lines = record.get("lines") if isinstance(record, dict) else None
        whole = isinstance(lines, list) and all(
            isinstance(line, dict) and isinstance(line.get("var"), str) and isinstance(line.get("vars"), list)
            and all(isinstance(name, str) for name in line["vars"])
            for line in lines)
        out[phase] = record if whole else f"not read: {SERVICE_DIR}/{phase}.json is no reading"
    return out


def read_attempt(directory: Path, repo: Repo) -> tuple[dict, list[Job], int, object, object]:
    """An attempt's run.json (or {}), its jobs from its jobs-page-*.json, their total_count (or
    their number), and its run id and attempt number."""
    meta = read_json(directory / "run.json") if (directory / "run.json").is_file() else {}
    pages = sorted(directory.glob("jobs-page-*.json"), key=lambda p: int(re.sub(r"\D", "", p.stem) or 0))
    if not pages:
        raise Failure(f"{directory} holds no jobs-page-*.json")
    raw_jobs, total = [], None
    for page in pages:
        payload = read_json(page)
        if not isinstance(payload, dict) or not isinstance(payload.get("jobs"), list):
            raise Failure(f"{page} holds no jobs list")
        total = payload.get("total_count", total)
        raw_jobs.extend(job for job in payload["jobs"] if isinstance(job, dict))
    jobs = [Job(raw, JobPlan(repo, str(raw.get("name")))) for raw in raw_jobs]
    run_id = meta.get("id") or next((raw.get("run_id") for raw in raw_jobs if raw.get("run_id")), None)
    attempt = meta.get("run_attempt") or next((raw.get("run_attempt") for raw in raw_jobs if raw.get("run_attempt")), None)
    return meta, jobs, total if isinstance(total, int) else len(raw_jobs), run_id, attempt


class SecondAttempt:
    """Another attempt of the run (--second): only its jobs pages are read, for each job's run
    time, the job matched by its name."""

    def __init__(self, directory: str, repo: Repo):
        path = Path(directory)
        if not path.is_dir():
            raise Failure(f"--second {directory} is no directory")
        _, jobs, self.total_jobs, self.run_id, self.attempt = read_attempt(path, repo)
        self.jobs: dict[str, Job] = {}
        for job in jobs:
            self.jobs.setdefault(job.name, job)

    def runtime(self, name: str) -> float | None:
        """The job's run time in this attempt, or None where the attempt holds no run of it that is a
        measurement (Job.measurable) with a start and an end; no_time says why."""
        job = self.jobs.get(name)
        if job is None or not job.measurable or not job.ran or job.ended is None:
            return None
        return job.runtime

    def no_time(self, name: str) -> str:
        """Why runtime gives the job no time: the attempt holds no run of it, or the run it holds is
        no measurement, named by its status and conclusion."""
        job = self.jobs.get(name)
        if job is not None and not job.measurable:
            return f"the second attempt holds no successful run of it: its run there has {job.result}"
        return "the second attempt holds no run of it"


class Run:
    """One collected run: its jobs, their executions and everything joined to them."""

    def __init__(self, into: str, repo: Repo, users: dict[str, dict] | None, selected: set[str] | None = None):
        """`selected` names the jobs whose artifacts, bun reports and logs it loads: every job's where
        it is None (the run a document is of), else those a cut measures there (measure_cuts)."""
        self.into = Path(into)
        if not self.into.is_dir():
            raise Failure(f"--into {into} is no directory")
        self.repo = repo
        self.users = users or {}
        self.problems: list[str] = []
        self.collected = read_json(self.into / "collected.json") if (self.into / "collected.json").is_file() else None
        self.meta, self.jobs, self.total_jobs, self.run_id, self.attempt = read_attempt(self.into, repo)
        self.executions: list[Execution] = []
        self.rows: dict[int, list[tuple[str, dict]]] = {}
        self.spans: dict[int, list[dict]] = {}
        self.cases: dict[int, dict[str, list[Execution]]] = {}
        self.case_dirs: dict[int, set[str]] = {}
        self.recorder = {"readings": 0, "read_s": 0.0, "span_lines": 0}
        for job in self.jobs:
            if selected is None or job.name in selected:
                self.load_job(job)
        self.join()

    def load_job(self, job: Job) -> None:
        record = ((self.collected or {}).get("jobs") or {}).get(str(job.id), {})
        directory = self.into / f"go-test-events-{job.id}"
        if directory.is_dir():
            job.artifact, job.events_status = directory, "downloaded"
        elif self.collected is not None:
            status = record.get("events")
            job.events_status = status if isinstance(status, str) else NOT_COLLECTED
            if status == "downloaded":
                self.problems.append(f"{job.name}: collected.json says its artifact was downloaded and "
                                     f"go-test-events-{job.id}/ is not there")
            elif isinstance(status, str) and status.startswith(REFUSED_DOWNLOAD):
                # A refused artifact is no reading: the job's packages are measured only from a
                # run of the job whose artifact GitHub served.
                self.problems.append(f"{job.name}: {status[len('none: '):]}; this run holds no reading of the job")
        bun = self.into / f"bun-test-reports-{job.id}"
        job.bun = bun if bun.is_dir() else None
        log = self.into / f"job-{job.id}.log"
        job.log = log if log.is_file() else None
        if job.artifact is None:
            return
        rows, _ = go_cpu_record.read_rows(str(job.artifact / "cpu"))
        job.service = read_service_readings(job.artifact)
        self.rows[job.id] = rows
        spans, _, span_problems = read_spans(job.artifact, job.artifact)
        self.spans[job.id] = spans
        self.problems.extend(f"{job.name}: {problem}" for problem in span_problems)
        self.recorder["span_lines"] += len(spans)
        for _, row in rows:
            for entry in row.get("postgres") or []:
                if isinstance(entry, dict) and number(entry.get("read_s")):
                    self.recorder["readings"] += 1
                    self.recorder["read_s"] += entry["read_s"]
        files = sorted(path for path in job.artifact.glob("*.jsonl") if path.is_file())
        for path in files:
            executions, problems = read_event_file(job, path, path.name, None)
            self.executions.extend(executions)
            self.problems.extend(problems)
        cases: dict[str, list[Execution]] = {}
        dirs: set[str] = set()
        for case_dir in sorted(job.artifact.glob("controls/*/*")):
            if not case_dir.is_dir():
                continue
            dirs.add(case_dir.name)
            found: list[Execution] = []
            for path in sorted(case_dir.glob("*.jsonl")):
                rel = path.relative_to(job.artifact).as_posix()
                executions, problems = read_event_file(job, path, rel, case_dir.name)
                found.extend(executions)
                self.problems.extend(problems)
            cases[case_dir.name] = found
            self.executions.extend(found)
        self.cases[job.id] = cases
        self.case_dirs[job.id] = dirs

    # ------------------------------------------------------------------------------- the join

    def package_of_cwd(self, cwd: str) -> str | None:
        if os.path.isabs(cwd):
            cut = max(cwd.rfind("/packages/"), cwd.rfind("/tools/"))
            if cut < 0:
                return None
            cwd = cwd[cut + 1:]
        return self.repo.import_path(cwd)

    def wrapped(self, job: Job) -> bool:
        return job.artifact is not None and (job.artifact / "cpu").is_dir()

    def join(self) -> None:
        by_job: dict[int, list[Execution]] = defaultdict(list)
        for execution in self.executions:
            by_job[execution.job.id].append(execution)
            if execution.end is None:
                self.problems.append(f"{execution.job.name}: {execution.package} in {execution.file}: a binary with "
                                     f"no end (a start event and no terminal event)")
        for job in self.jobs:
            if job.artifact is None:
                continue
            executions = by_job.get(job.id, [])
            for kind, row in self.rows.get(job.id, []):
                # An outside row is a copy's; one that lists its tests runs none, as a list row.
                if kind not in ("test", "outside") or any(arg == "-test.list" or arg.startswith("-test.list=")
                                                         for arg in row["args"]):
                    continue
                package = self.package_of_cwd(row["cwd"])
                start, end = row.get("start"), None
                if number(start):
                    end = start + row["wall_s"]
                matches = [ex for ex in executions if ex.package == package and number(start)
                           and ex.start <= start + EPS and ex.end is not None and ex.end >= end - EPS]
                if not matches:
                    open_ended = [ex for ex in executions if ex.package == package and number(start)
                                  and ex.start <= start + EPS and ex.end is None]
                    if open_ended:
                        open_ended[-1].row = open_ended[-1].row or row
                        continue
                    self.problems.append(f"{job.name}: row {row.get('id')} ({package or row['cwd']}, "
                                         f"{row.get('binary')}): a binary with no events (no package execution "
                                         f"encloses its window)")
                    continue
                chosen = max(matches, key=lambda ex: ex.start)
                if chosen.row is not None:
                    self.problems.append(f"{job.name}: rows {chosen.row.get('id')} and {row.get('id')} both lie in the "
                                         f"execution of {package} in {chosen.file}")
                    continue
                chosen.row = row
            if self.wrapped(job):
                for execution in executions:
                    if execution.row is None and execution.end is not None and execution.ran_binary:
                        where = f"case {execution.case} " if execution.case else ""
                        self.problems.append(f"{job.name}: {where}{execution.package} in {execution.file} ran a test "
                                             f"binary and has no row (a package execution with no row)")
        for execution in self.executions:
            self.attach_spans(execution)

    def attach_spans(self, execution: Execution) -> None:
        job = execution.job
        spans = self.spans.get(job.id, [])
        if execution.row is not None:
            row_id = execution.row.get("id")
            execution.spans = [span for span in spans if span.get("exec_row") == row_id]
            pid = execution.row.get("pid")
            files = {span["_file"] for span in execution.spans}
            if isinstance(pid, int):
                execution.span_file = f"{row_id}-{pid}.jsonl" in files
            else:
                execution.span_file = bool(files)
            for span in execution.spans:
                if span.get("kind") == "child":
                    child = (span.get("attrs") or {}).get("child_pid")
                    if f"{row_id}-{child}.jsonl" not in files:
                        execution.missing_files.append(f"{row_id}-{child}.jsonl")
        elif execution.end is not None and not self.wrapped(job):
            execution.spans = [span for span in spans if span.get("exec_row") in ("none", None)
                               and span.get("package") == execution.package
                               and execution.start - EPS <= span["start"] <= execution.end + EPS]
            execution.span_file = bool(execution.spans)


# ------------------------------------------------------------------------------------- figures


class Users:
    def __init__(self, path: str, repo: Repo):
        try:
            lines = Path(path).read_text(encoding="utf-8").split("\n")
        except OSError as error:
            raise Failure(f"--users {path} cannot be read: {error}") from error
        self.dirs: list[str] = []
        self.rule: dict[str, str | None] = {}
        self.path_of: dict[str, str] = {}
        self.dir_of: dict[str, str] = {}
        for line in lines:
            parts = line.split()
            if not parts:
                continue
            directory = parts[0].strip("/")
            self.dirs.append(directory)
            self.rule[directory] = parts[1] if len(parts) > 1 else None
            path_ = repo.import_path(directory)
            if path_:
                self.path_of[directory] = path_
                self.dir_of[path_] = directory
        if not self.dirs:
            raise Failure(f"--users {path} names no package")
        self.dirs = sorted(set(self.dirs))

    def wants_spans(self, package: str) -> bool:
        return self.rule.get(self.dir_of.get(package, ""), None) in ("deps", "both")


def span_end(span: dict) -> float:
    return span["start"] + (span.get("seconds") or 0)


def made_ahead(span: dict) -> bool:
    """A create of a clone a template's stock made before a test asked for it: background=true
    and no test. The test that takes it records a take."""
    return span.get("kind") == "create" and bool((span.get("attrs") or {}).get("background")) and not span.get("test")


def database_owners(spans: list[dict]) -> tuple[dict[str, str], dict[str, float]]:
    """Each test database's test, and the moment that test came to hold it: those of its create,
    or, for a clone made ahead, of the take that took it, whatever the order of their lines."""
    owner: dict[str, str] = {}
    held: dict[str, float] = {}
    takes = []
    for span in spans:
        attrs = span.get("attrs") or {}
        if not attrs.get("db"):
            continue
        if span.get("kind") == "create" and attrs.get("database") == "test":
            owner[attrs["db"]] = top_test(span.get("test") or "")
            held[attrs["db"]] = span_end(span)
        elif span.get("kind") == "take":
            takes.append(span)
    for span in takes:
        owner[span["attrs"]["db"]] = top_test(span.get("test") or "")
        held[span["attrs"]["db"]] = span_end(span)
    return owner, held


def self_seconds(spans: list[dict]) -> dict[int, float]:
    """Rule 4: each span's seconds less the union of the spans inside it of the same process
    and of the same test and key or of the same database; a clone made ahead runs beside the
    tests' and the template's other work, so it holds and lies inside only spans of its own
    database."""
    timed = [span for span in spans if span.get("kind") not in ("open", "child", "server_reading")]
    by_pid: dict[object, list[dict]] = defaultdict(list)
    for span in timed:
        by_pid[span.get("pid")].append(span)
    out = {}
    for group in by_pid.values():
        group.sort(key=lambda span: (span["start"], -(span.get("seconds") or 0)))
        starts = [span["start"] for span in group]
        for outer in group:
            a, b = outer["start"], span_end(outer)
            database = (outer.get("attrs") or {}).get("db")
            ahead = made_ahead(outer)
            inner = []
            # The group is sorted by start, so only the spans from the first that starts at a to
            # the last that starts by b can lie inside the outer span.
            for other in group[bisect.bisect_left(starts, a - 1e-6):bisect.bisect_right(starts, b + 1e-6)]:
                if other is outer:
                    continue
                if other["start"] < a - 1e-6 or span_end(other) > b + 1e-6:
                    continue
                if (other.get("seconds") or 0) == (outer.get("seconds") or 0) and other["_index"] < outer["_index"]:
                    continue
                same = (database and (other.get("attrs") or {}).get("db") == database) or (
                    not (ahead or made_ahead(other))
                    and other.get("test") == outer.get("test") and other.get("key") == outer.get("key"))
                if same:
                    inner.append((other["start"], span_end(other)))
            out[outer["_index"]] = max(0.0, (outer.get("seconds") or 0) - union_length(inner))
    return out


def server_of_spans(execution: Execution) -> dict[int, str]:
    """Each span's server key, as the header says."""
    windows: dict[str, list] = defaultdict(list)
    readings = [span for span in execution.spans if span.get("kind") == "server_reading"]
    for span in readings:
        attrs = span.get("attrs") or {}
        windows[str(attrs.get("server"))].append((attrs.get("phase"), span["start"], top_test(span.get("test") or "")))
    own = {}
    for server, marks in windows.items():
        befores = [mark for mark in marks if mark[0] == "before"]
        afters = [mark for mark in marks if mark[0] == "after"]
        if len(befores) == 1 and len(afters) == 1:
            own[server] = (befores[0][1], afters[0][1], befores[0][2])
    service = row_service(execution.row)
    out = {}
    for span in execution.spans:
        attrs = span.get("attrs") or {}
        if attrs.get("server"):
            out[span["_index"]] = str(attrs["server"])
            continue
        test = top_test(span.get("test") or "")
        if test:
            found = [server for server, (a, b, owner) in own.items() if owner == test and a <= span["start"] <= b]
        else:
            found = [server for server, (a, b, owner) in own.items() if a <= span["start"] <= b]
        out[span["_index"]] = found[0] if len(found) == 1 else service
    return out


def row_service(row: dict | None) -> str:
    for entry in (row or {}).get("postgres") or []:
        if isinstance(entry, dict) and entry.get("instance_id"):
            return f"service:{entry['instance_id']}"
    return "service"


def compute_job_lifetimes(executions: list[Execution]) -> None:
    """The checkpoints each execution's drops request, by the lifetimes of the job's databases,
    each counted on the server whose lifetime it ends. A rename or a drop whose server holds no
    lifetime of its name ends the one lifetime of that name on another server, if there is one."""
    events = []
    for execution in executions:
        servers = server_of_spans(execution)
        execution.figures["_servers_of_spans"] = servers
        execution.figures["_drop_checkpoints"] = 0
        execution.figures["_drops_by_server"] = defaultdict(int)
        for span in execution.spans:
            if span.get("kind") in ("create", "drop", "rename") and not span.get("error"):
                events.append((span_end(span), span["_index"], execution, span, servers.get(span["_index"], "service")))
    events.sort(key=lambda item: (item[0], item[1]))
    open_lifetimes: set[tuple[str, str]] = set()

    def lifetime(server: str, name: object) -> tuple[str, str] | None:
        if (server, name) in open_lifetimes:
            return (server, name)
        others = [key for key in open_lifetimes if key[1] == name]
        return others[0] if len(others) == 1 else None

    for _, _, execution, span, server in events:
        attrs = span.get("attrs") or {}
        kind = span.get("kind")
        if kind == "create":
            if attrs.get("reused") or not attrs.get("db"):
                continue
            open_lifetimes.add((server, attrs["db"]))
        elif kind == "rename":
            key = lifetime(server, attrs.get("old_db"))
            if key:
                open_lifetimes.discard(key)
                open_lifetimes.add((key[0], attrs.get("new_db")))
        elif kind == "drop":
            key = lifetime(server, attrs.get("db"))
            if key:
                open_lifetimes.discard(key)
                execution.figures["_drop_checkpoints"] += 1
                execution.figures["_drops_by_server"][key[0]] += 1


def compute_figures(execution: Execution, users: Users, has_server: bool) -> None:
    """The figures of one execution, as COLUMNS names them."""
    figures = execution.figures
    tests = execution.tests
    tops = {name: entry for name, entry in tests.items() if "/" not in name}
    figures["tests passed"] = sum(1 for entry in tops.values() if entry["result"] == "pass")
    figures["tests failed"] = sum(1 for entry in tops.values() if entry["result"] == "fail")
    figures["tests skipped"] = sum(1 for entry in tops.values() if entry["result"] == "skip")
    figures["subtests"] = sum(1 for name, entry in tests.items() if "/" in name and entry["result"])
    figures["elapsed s"] = execution.elapsed if execution.elapsed is not None else f"not read: {execution.package} has no end"
    wants = users.wants_spans(execution.package)
    if not execution.span_file and execution.spans == [] and wants:
        why = "not read: no span file" if execution.end is not None else "not read: no end"
        for column in SPAN_COLUMNS:
            figures[column] = why
        figures["database wall s"] = why
    else:
        span_figures(execution)
    server_figures(execution, has_server)


def create_requests(span: dict) -> int | None:
    """The checkpoints a create span's statement requested, as the header's "Checkpoints requested"
    says: none for a create that reused a database or failed, else CREATE_REQUESTS of the strategy
    its `strategy` attribute names (DEFAULT_STRATEGY where it names none); None for a strategy the
    reader does not know."""
    attrs = span.get("attrs") or {}
    if attrs.get("reused") or span.get("error"):
        return 0
    return CREATE_REQUESTS.get(str(attrs.get("strategy", DEFAULT_STRATEGY)).lower())


def unknown_strategy(span: dict) -> str:
    """The figure of checkpoints requested where a create's strategy is none the reader knows."""
    return f"not read: a create of strategy {(span.get('attrs') or {}).get('strategy')!r}"


def span_figures(execution: Execution) -> None:
    figures = execution.figures
    spans = execution.spans
    selfs = self_seconds(spans)
    for column in SPAN_COLUMNS:
        figures[column] = 0
    creator, create_end = database_owners(spans)
    first_migration: dict[str, float] = {}
    migrated: dict[str, dict] = {}
    test_db: dict[str, float] = defaultdict(float)
    test_spans: dict[str, float] = defaultdict(float)
    costs: dict[tuple[str, str], dict] = defaultdict(lambda: {"serial": 0.0, "parallel": 0.0, "seconds": 0.0})
    paused = {name for name, entry in execution.tests.items() if "/" not in name and entry["paused"]}
    binary_db = 0.0
    unknown = None

    def owner(span: dict) -> str:
        test = top_test(span.get("test") or "")
        if test:
            return test
        return creator.get((span.get("attrs") or {}).get("db") or "", "")

    def add(kind: str, column: str, span: dict, seconds: float, on_path: bool = True) -> None:
        # Work off every test's path (a clone made ahead, a background drop) counts in its column
        # alone: no test waited for it, so it explains no test's elapsed, though its database's
        # owner is a test.
        nonlocal binary_db
        figures[column] += seconds
        if not on_path:
            return
        test = owner(span)
        if test:
            test_spans[test] += seconds
            test_db[test] += seconds
        else:
            binary_db += seconds
        cost = costs[(kind, span_part(span, execution.job))]
        cost["seconds"] += seconds
        cost["parallel" if test in paused else "serial"] += seconds

    for span in spans:
        kind = span.get("kind")
        attrs = span.get("attrs") or {}
        seconds = selfs.get(span["_index"], 0.0)
        if kind == "create":
            if attrs.get("database") == "template":
                if not attrs.get("reused") and not span.get("error"):
                    figures["templates made"] += 1
                add("templates", "template s", span, seconds)
            elif made_ahead(span):
                figures["background clones"] += 1
                add("background clones", "background clone s", span, seconds, on_path=False)
            else:
                if attrs.get("from") == "empty":
                    figures["clones from empty"] += 1
                else:
                    figures["clones from template"] += 1
                add("clones", "clone s", span, seconds)
            requested = create_requests(span)
            if requested is None:
                unknown = unknown_strategy(span)
            else:
                figures["checkpoints requested"] += requested
        elif kind == "take":
            add("clones", "clone s", span, seconds)
        elif kind in ("prepare", "rename"):
            add("templates", "template s", span, seconds)
        elif kind == "seed":
            add("seeds", "seed s", span, seconds)
        elif kind == "migrate" and span.get("key") == SCRATCH_BOOT_KEY:
            # The child's boot: no migration of the test's, and no end of a seed.
            add("scratch Dispatch boots", "scratch boot s", span, seconds)
        elif kind == "migrate":
            add("migrations", "migration s", span, seconds)
            database = attrs.get("db")
            if database in creator:
                first_migration[database] = min(first_migration.get(database, span["start"]), span["start"])
                test = creator[database]
                entry = migrated.setdefault(test, {"seed": 0.0, "migration": 0.0})
                entry["migration"] += seconds
        elif kind == "drop":
            if attrs.get("background"):
                figures["background drops"] += 1
                add("background drops", "background drop s", span, seconds, on_path=False)
            else:
                figures["drops on a test's path"] += 1
                add("drops", "drop s", span, seconds)
    for database, start in first_migration.items():
        gap = start - create_end.get(database, start)
        if gap > 0:
            test = creator[database]
            figures["seed s"] += gap
            test_db[test] += gap
            test_spans[test] += gap
            migrated[test]["seed"] += gap
            cost = costs[("seeds", span_part({"attrs": {"db": database}}, execution.job))]
            cost["seconds"] += gap
            cost["parallel" if test in paused else "serial"] += gap
    figures["tests that migrated their own database"] = len([test for test in migrated if test])
    figures["checkpoints requested"] += figures.get("_drop_checkpoints", 0)
    if unknown:
        figures["checkpoints requested"] = unknown
    execution.test_db, execution.test_spans = test_db, test_spans
    execution.migrated_tests = migrated
    execution.binary_db = binary_db
    phase, parallel_elapsed = parallel_phase(execution)
    factor = min(1.0, phase / parallel_elapsed) if parallel_elapsed > 0 else 0.0
    serial = binary_db + sum(seconds for test, seconds in test_db.items() if test not in paused)
    parallel = sum(seconds for test, seconds in test_db.items() if test in paused)
    figures["database wall s"] = serial + parallel * factor
    execution.costs = {key: {"seconds": cost["seconds"], "wall": cost["serial"] + cost["parallel"] * factor}
                       for key, cost in costs.items()}


def template_databases(spans: list[dict]) -> tuple[set[str], set[str]]:
    """The template databases a job's spans name (a span of database=template, or a rename's
    either name), and of those the corpus templates that a prepare span of storetest.OpenFrom
    prepares."""
    templates, corpora = set(), set()
    for span in spans:
        attrs = span.get("attrs") or {}
        if attrs.get("database") == "template" and attrs.get("db"):
            templates.add(attrs["db"])
        if span.get("kind") == "rename":
            templates.update(name for name in (attrs.get("old_db"), attrs.get("new_db")) if name)
        if span.get("kind") == "prepare" and span.get("key") == OPEN_FROM_KEY and attrs.get("db"):
            corpora.add(attrs["db"])
    return templates, corpora


def span_part(span: dict, job: "Job") -> str:
    """The part of a cost a span counts in, by the database it is on."""
    attrs = span.get("attrs") or {}
    database = attrs.get("db") or attrs.get("old_db")
    if database in job.corpora:
        return CORPUS_PART
    if database in job.templates:
        return TEMPLATE_PART
    return TEST_PART


def parallel_phase(execution: Execution) -> tuple[float, float]:
    """The parallel phase (first cont to the last final event of a test that paused) and the
    summed elapsed of the tests that paused."""
    paused = [entry for name, entry in execution.tests.items() if "/" not in name and entry["paused"]]
    ends = [entry["end"] for entry in paused if entry["end"] is not None]
    if not paused or execution.first_cont is None or not ends:
        return 0.0, 0.0
    return max(0.0, max(ends) - execution.first_cont), sum(entry["elapsed"] or 0.0 for entry in paused)


def server_figures(execution: Execution, has_server: bool) -> None:
    figures = execution.figures
    servers = []
    row = execution.row
    if row is not None:
        if "pid" not in row and "postgres" not in row:
            servers.append({"server": "not read: a row written before the checkpoint reader", "missing": True})
        for entry in row.get("postgres") or []:
            if not isinstance(entry, dict):
                continue
            label = f"service {entry.get('var')} {entry.get('instance_id') or entry.get('server') or ''}".strip()
            if entry.get("unread") or not (isinstance(entry.get("before"), dict) and isinstance(entry.get("after"), dict)):
                servers.append({"server": label, "missing": True,
                                "why": f"not read: {entry.get('unread') or 'no before and after reading'}"})
                continue
            servers.append({"server": label, "key": f"service:{entry.get('instance_id')}",
                            "before": entry["before"], "after": entry["after"],
                            "source": entry.get("source"), "missing": False})
    readings: dict[str, dict[str, list]] = defaultdict(lambda: {"before": [], "after": []})
    for span in execution.spans:
        attrs = span.get("attrs") or {}
        if span.get("kind") == "server_reading" and attrs.get("phase") in ("before", "after"):
            readings[str(attrs.get("server"))][attrs["phase"]].append(span)
        elif attrs.get("server"):
            readings[str(attrs["server"])]
    for server in sorted(readings):
        marks = readings[server]
        good = {phase: [span for span in marks[phase] if not span.get("error")] for phase in ("before", "after")}
        if len(good["before"]) == 1 and len(good["after"]) == 1:
            before = (good["before"][0].get("attrs") or {}).get("reading") or {}
            after = (good["after"][0].get("attrs") or {}).get("reading") or {}
            servers.append({"server": server, "key": server, "before": before, "after": after,
                            "source": before.get("source"), "missing": False, "own": True})
        else:
            lacks = []
            for phase in ("before", "after"):
                if len(good[phase]) != 1:
                    lacks.append(f"{len(good[phase])} {phase} readings")
            servers.append({"server": server, "key": server, "missing": True, "own": True,
                            "why": f"not read: {server} has {' and '.join(lacks)}"})
    if not servers:
        if row is None and has_server:
            servers.append({"server": "not read: the job runs no wrapper", "missing": True})
        else:
            servers.append({"server": "observed, no server", "none": True, "missing": False})
    execution.servers = servers
    for server in servers:
        if not server.get("missing") and not server.get("none"):
            server["wal"] = wal_window(server["before"], server["after"])
    requested_on: dict[str, int] = defaultdict(int, execution.figures.get("_drops_by_server") or {})
    unknown: dict[str, str] = {}
    keys = execution.figures.get("_servers_of_spans", {})
    for span in execution.spans:
        if span.get("kind") != "create":
            continue
        key = keys.get(span["_index"], "service")
        requested = create_requests(span)
        if requested is None:
            unknown[key] = unknown_strategy(span)
        else:
            requested_on[key] += requested
    for server in servers:
        key = server.get("key", "")
        server["requested"] = unknown.get(key, requested_on.get(key, 0))
    missing = [server for server in servers if server.get("missing")]
    figures["servers"] = "; ".join(server.get("why", server["server"]) if server.get("missing") and server.get("why")
                                   else server["server"] for server in servers)
    if missing:
        why = missing[0].get("why") or missing[0]["server"]
        for column in SERVER_COLUMNS:
            figures[column] = why
        return
    totals = {"server num_done delta": 0, "server num_requested delta": 0, "server write ms": 0.0, "server sync ms": 0.0}
    done_unread = False
    for server in servers:
        if server.get("none"):
            continue
        before, after = server["before"], server["after"]
        server["deltas"] = deltas(before, after)
        if server["deltas"]["done"] is None:
            done_unread = True
        else:
            totals["server num_done delta"] += server["deltas"]["done"]
        totals["server num_requested delta"] += server["deltas"]["requested"] or 0
        totals["server write ms"] += server["deltas"]["write"] or 0
        totals["server sync ms"] += server["deltas"]["sync"] or 0
    figures.update(totals)
    if done_unread:
        figures["server num_done delta"] = "not read: no num_done before PostgreSQL 18"


def deltas(before: dict, after: dict) -> dict:
    def delta(name: str):
        a, b = before.get(name), after.get(name)
        return b - a if number(a) and number(b) else None
    return {"done": delta("num_done"), "requested": delta("num_requested"),
            "write": delta("write_time"), "sync": delta("sync_time")}


def wal_position(reading: dict) -> int | str:
    """A reading's WAL insertion position in bytes, or `not read: <why>` where it holds none: no
    wal_insert_lsn (a reading written before the readers took it), a null one (a server in
    recovery), or one that is no pg_lsn or is 0/0, which names no position."""
    if "wal_insert_lsn" not in reading:
        return "not read: no WAL position in its readings"
    value = reading["wal_insert_lsn"]
    if value is None:
        return "not read: the server gave no WAL position (it was in recovery)"
    found = LSN.fullmatch(value) if isinstance(value, str) else None
    position = int(found.group(1), 16) << 32 | int(found.group(2), 16) if found else 0
    return position if position else f"not read: the WAL position {value!r} is no position"


def wal_window(before: dict, after: dict) -> int | str:
    """The bytes of log a server wrote between two of its readings, the difference of their WAL
    insertion positions: the whole server's log, never one binary's. `not read: <why>`, never 0,
    where either reading has no position, the two are of different runs of the server (their
    instance ids differ), or the position went back."""
    first, last = wal_position(before), wal_position(after)
    for value in (first, last):
        if isinstance(value, str):
            return value
    if not before.get("instance_id") or before.get("instance_id") != after.get("instance_id"):
        return "not read: the readings are of two runs of the server"
    if last < first:
        return "not read: the WAL position went back"
    return last - first


def service_wal(job: Job) -> list[tuple[str, int | str]]:
    """The log the job's own service wrote over the job's tests, as the header's "Each job's own
    service over its tests" says: (server, bytes or `not read: <why>`) for each server its reading
    before the tests names, or one ("", why) where there is none to name."""
    if job.artifact is None:
        return [("", "not read: the run holds no go test events of this job")]
    before, after = job.service.get("before"), job.service.get("after")
    for phase, record in zip(SERVICE_PHASES, (before, after), strict=True):
        if record is None:
            return [("", f"not read: the artifact holds no {SERVICE_DIR}/{phase}.json")]
        if isinstance(record, str):
            return [("", record)]
    if before.get("unread"):
        return [("", f"not read: {before['unread']} before the tests")]
    after_of: dict[str, dict] = {}
    for line in after["lines"]:
        for name in line["vars"]:
            after_of.setdefault(name, line)
    out: list[tuple[str, int | str]] = []
    for line in before["lines"]:
        if line.get("unread"):
            out.append((f"service {line['var']}", f"not read: {line['unread']} before the tests"))
            continue
        label = f"service {line['var']} {line.get('instance_id') or ''}".strip()
        then = after_of.get(line["var"])
        if then is None:
            out.append((label, f"not read: {after.get('unread') or 'the reading after the tests names no such server'}"))
        elif then.get("unread"):
            out.append((label, f"not read: {then['unread']} after the tests"))
        else:
            out.append((label, wal_window(line, then)))
    return out or [("", "not read: the reading before the tests names no server")]


def overlaps(run: Run) -> None:
    """For each execution, the other binaries of its job on one of its servers whose windows
    overlap its own."""
    by_job: dict[int, list[Execution]] = defaultdict(list)
    for execution in run.executions:
        if execution.row is not None and number(execution.row.get("start")):
            by_job[execution.job.id].append(execution)
    for execution in run.executions:
        if execution.row is None or not number(execution.row.get("start")):
            execution.figures["other binaries on the server"] = (
                execution.figures["servers"] if execution.figures.get("servers") == "observed, no server"
                else "not read: no row")
            continue
        mine = {server.get("key") for server in execution.servers if server.get("key")}
        if not mine:
            execution.figures["other binaries on the server"] = 0
            continue
        a = execution.row["start"]
        b = a + execution.row["wall_s"]
        count = 0
        for other in by_job[execution.job.id]:
            if other is execution:
                continue
            theirs = {server.get("key") for server in other.servers if server.get("key")}
            oa = other.row["start"]
            ob = oa + other.row["wall_s"]
            if mine & theirs and oa < b and ob > a:
                count += 1
        execution.figures["other binaries on the server"] = count
        for server in execution.servers:
            server["others"] = count


class Model:
    """Everything the document says, computed from one collected run (and the run times of a
    second attempt of it)."""

    def __init__(self, run: Run, users: Users, repo: Repo, second: SecondAttempt | None = None):
        self.run, self.users, self.repo, self.second = run, users, repo, second
        self.problems = list(run.problems)
        by_job: dict[int, list[Execution]] = defaultdict(list)
        for execution in run.executions:
            by_job[execution.job.id].append(execution)
        for job in run.jobs:
            job.templates, job.corpora = template_databases(run.spans.get(job.id, []))
            compute_job_lifetimes(by_job.get(job.id, []))
        for execution in run.executions:
            compute_figures(execution, users, execution.job.plan.has_server())
        overlaps(run)
        self.user_executions = [ex for ex in run.executions if ex.package in users.dir_of and ex.end is not None]
        self.evidence()
        self.bar()

    def database_job(self, job: Job) -> bool:
        """Whether a job can hold a database cost: its workflow gives it a server, or it ran a
        package of users.txt."""
        return job.plan.has_server() or any(ex.job is job for ex in self.user_executions)

    def bar(self) -> None:
        """Each job's time (the slower of its runs here and in the second attempt that are
        measurements, Job.measurable; a job with neither is in no chain), each job's chain and each
        suite's work path of those times, the suites over the bar with their jobs over it, each job
        of either attempt that was not skipped and whose run is no measurement (unmeasured), and,
        with a second attempt, each job over the bar with database work whose run here, or whose run
        there, gives no time, so that its line cannot be read."""
        self.this_runs = {job.id: job.runtime if job.measurable else None for job in self.run.jobs}
        self.second_runs = {job.id: self.second.runtime(job.name) if self.second else None for job in self.run.jobs}
        times = {}
        for job in self.run.jobs:
            measured = [run for run in (self.this_runs[job.id], self.second_runs[job.id]) if run is not None]
            if measured:
                times[job.id] = max(measured)
        self.chains, self.paths = suite_paths(self.run, self.repo, times)
        self.over: list[tuple[str, list[Job], list[Job]]] = []
        for suite in sorted(self.paths, key=lambda s: -self.paths[s]):
            if self.paths[suite] > BAR_S:
                jobs = [job for job in self.run.jobs if job.suite == suite and job.ran]
                self.over.append((suite, jobs, [job for job in jobs if self.chains[job.id] > BAR_S]))
        attempts = [(f"run {self.run.run_id}, attempt {self.run.attempt}", self.run.jobs)]
        if self.second is not None:
            attempts.append((f"run {self.second.run_id}, attempt {self.second.attempt}", list(self.second.jobs.values())))
        self.unmeasured = [(label, job) for label, jobs in attempts for job in jobs
                           if not job.skipped and not job.measurable]
        if self.second is None:
            return
        for _, _, above in self.over:
            for job in above:
                if not self.database_job(job):
                    continue
                if self.this_runs[job.id] is None:
                    self.problems.append(f"{job.name}: the job is over the bar and its run here has {job.result}, "
                                         f"which is no measurement: cannot read its line")
                if self.second_runs[job.id] is None:
                    self.problems.append(f"{job.name}: the job is over the bar and {self.second.no_time(job.name)}: "
                                         f"cannot read its line")

    def evidence(self) -> None:
        run, users, repo = self.run, self.users, self.repo
        for execution in run.executions:
            if execution.end is None or not execution.ran_binary:
                continue
            where = f"{execution.job.name}: {('case ' + execution.case + ' ') if execution.case else ''}"
            if users.wants_spans(execution.package) and not execution.span_file:
                self.problems.append(f"{where}{users.dir_of[execution.package]} ({execution.label}): an execution of "
                                     f"a deps-rule package with no span file")
            for name in execution.missing_files:
                self.problems.append(f"{where}{execution.package} ({execution.label}): a child line names a copy "
                                     f"of the test binary whose span file {name} is missing")
            for server in execution.servers:
                if server.get("own") and server.get("missing"):
                    self.problems.append(f"{where}{execution.package} ({execution.label}): {server['why'][10:]}")
        self.plans_seeds = plans_seed_tests(repo)
        legionfacts = users.path_of.get(LEGIONFACTS_DIR) or repo.import_path(LEGIONFACTS_DIR)
        for execution in run.executions:
            if execution.package != legionfacts or execution.end is None:
                continue
            seeded = {top_test(span.get("test") or "") for span in execution.spans if span.get("kind") == "seed"}
            for test in self.plans_seeds:
                if execution.tests.get(test, {}).get("ran") and test not in seeded:
                    self.problems.append(f"{execution.job.name}: {test} of plans_test.go ran with no seed span")
        for job in run.jobs:
            if not job.ran:
                continue
            self.job_evidence(job)
        self.problems.extend(unlisted_scripts(repo))
        self.problems.extend(rig_problems(repo))

    def job_evidence(self, job: Job) -> None:
        run, repo = self.run, self.repo
        plan = job.plan
        ran_steps = [step for step in plan.steps() if step_ran(job.steps, step)]
        runs_skips = any(SKIP_HARNESS in str(step.get("run") or "") for step in ran_steps)
        if job.suite == PI_LEGION_SUITE and any("bun_test_run" in str(step.get("run") or "") or
                                                "pi-legion" in str(step.get("name") or "") for step in ran_steps):
            self.pi_legion_evidence(job)
        if runs_skips:
            self.skip_counter_evidence(job)
        if job.artifact is None:
            return
        executions = [ex for ex in run.executions if ex.job is job and ex.case is None and ex.end is not None]
        for step in ran_steps:
            for expected in step_expectations(repo, plan, step):
                if expected.prefix:
                    files = [path.name for path in job.artifact.glob(expected.file + "*.jsonl")]
                else:
                    files = [expected.file] if (job.artifact / expected.file).is_file() else []
                if not files:
                    self.problems.append(f"{job.name}: step \"{expected.step}\" runs {expected.what} and the artifact "
                                         f"holds no {expected.file}{'*.jsonl' if expected.prefix else ''}")
                    continue
                held = [ex for ex in executions if ex.file in files]
                if expected.packages is None:
                    continue
                for package in expected.packages:
                    if package.endswith("/...") or package in (".", "./..."):
                        if not held:
                            self.problems.append(f"{job.name}: step \"{expected.step}\" runs {expected.what} and "
                                                 f"{', '.join(files)} holds no package execution")
                        continue
                    path_ = repo.import_path(posixpath.normpath(posixpath.join(expected.module_dir or ".", package)))
                    if not any(ex.package == path_ for ex in held):
                        self.problems.append(f"{job.name}: step \"{expected.step}\" runs {expected.what} and "
                                             f"{', '.join(files)} holds no execution of {package}")

    def pi_legion_evidence(self, job: Job) -> None:
        if job.bun is None:
            self.problems.append(f"{job.name}: the pi-legion job ran and the run holds no bun test report of it")
            return
        packages = pi_legion_packages(self.repo)
        executions = [ex for ex in self.run.executions if ex.job is job and ex.end is not None]
        for package in packages:
            if not any(ex.package == package for ex in executions):
                self.problems.append(f"{job.name}: the pi-legion job ran and its artifact holds no execution of "
                                     f"{package}")
        ran = rig_rows_ran(job.bun)
        shorts = {package.rsplit("/", 1)[-1]: package for package in packages}
        file_name = re.compile(r"^pi-legion-(.+)-(" + "|".join(map(re.escape, shorts)) + r")-(Test\w*)-(\d+)-(\d+)\.jsonl$")
        by_label: dict[str, set[str]] = defaultdict(set)
        for ex in executions:
            found = file_name.match(ex.file)
            if found:
                by_label[found.group(1)].add(ex.package)
        for row in RIG_BATCHES:
            if row["test"] not in ran:
                continue
            for batch, pattern in row["batches"]:
                labels = [label for label in by_label if re.search(pattern, label)]
                held = set().union(*(by_label[label] for label in labels)) if labels else set()
                for package in packages:
                    if package not in held:
                        self.problems.append(f"{job.name}: the {batch} batch of the rig row \"{row['test'][:60]}...\" "
                                             f"has no execution of {package}")

    def skip_counter_evidence(self, job: Job) -> None:
        if job.log is None:
            self.problems.append(f"{job.name}: the job runs {SKIP_HARNESS} and the run holds no log of it")
            return
        cases = parse_case_lines(job.log)
        held_cases = self.run.cases.get(job.id, {})
        dirs = self.run.case_dirs.get(job.id, set())
        envoy = "packages/envoy"
        for name, go, packages, ran_go in cases:
            if go != "real" or not ran_go:
                continue
            if name not in dirs:
                self.problems.append(f"{job.name}: case {name} ran the real go and controls/{SKIP_HARNESS}/{name}/ "
                                     f"is not in the artifact")
                continue
            executions = [ex for ex in held_cases.get(name, []) if ex.end is not None]
            for package in packages:
                path_ = self.repo.import_path(posixpath.normpath(posixpath.join(envoy, package)))
                if not any(ex.package == path_ for ex in executions):
                    self.problems.append(f"{job.name}: case {name} {package}: the case ran the real go on it and its "
                                         f"controls hold no execution of it")


def parse_case_lines(log: Path) -> list[tuple[str, str, list[str], bool]]:
    """Each case line of a skip counter log: its name, real or stand-in, its packages, and
    whether the lines up to the next case line show the counter ran go test."""
    try:
        text = log.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return []
    cases: list[list] = []
    for raw in text.split("\n"):
        line = LOG_STAMP.sub("", raw.replace("\x1b", "")).rstrip("\r")
        found = CASE_LINE.search(line)
        if found:
            cases.append([found.group(1), found.group(2), (found.group(3) or "").split(), False])
        elif cases and "go_test_exit=" in line:
            cases[-1][3] = True
    return [tuple(case) for case in cases]


def rig_rows_ran(bun: Path) -> set[str]:
    ran = set()
    for path in sorted(bun.rglob("*.xml")):
        try:
            root = ElementTree.parse(path).getroot()
        except (ElementTree.ParseError, OSError):
            continue
        for case in root.iter("testcase"):
            if str(case.get("file") or "").endswith("rig.test.ts") and case.find("skipped") is None:
                ran.add(str(case.get("name")))
    return ran


# ------------------------------------------------------------------------------------- tables


class Table:
    """One table of the document: its title, its columns, how many of them key a row, which it
    takes from elsewhere (not compared by check), and its rows."""

    def __init__(self, title: str, columns: list[str], key: int, rows: list[list[str]], human: tuple = ()):
        self.title, self.columns, self.key, self.rows, self.human = title, columns, key, rows, human

    def render(self) -> list[str]:
        out = [f"### {self.title}", "", "| " + " | ".join(self.columns) + " |",
               "| " + " | ".join("---" for _ in self.columns) + " |"]
        if not self.rows:
            out.append("| " + " | ".join(["none"] + [""] * (len(self.columns) - 1)) + " |")
        for row in self.rows:
            out.append("| " + " | ".join(cell.replace("|", "\\|") for cell in row) + " |")
        out.append("")
        return out


def shown(value: object, column: str = "") -> str:
    """A figure as the document spells it: a count whole, any other number to two decimals."""
    if isinstance(value, str):
        return value
    if value is None:
        return "not read"
    if column in COUNT_COLUMNS or column in ("server num_done delta",
                                             "server num_requested delta", "other binaries on the server",
                                             WAL_COLUMN, SERVICE_WAL_COLUMN):
        return str(int(value))
    return f"{float(value):.2f}"


def server_label(server: dict) -> str:
    """A server of a binary as the tables of servers name it: its label, or why it was not read."""
    return server.get("why", server["server"]) if server.get("missing") and server.get("why") else server["server"]


def wal_cell(server: dict) -> str:
    """A server's log during a binary's window as the tables of servers show it (WAL_COLUMN): blank
    for a binary that read no server, `not read` for a server without both readings, else its
    bytes or why they are not read (wal_window)."""
    if server.get("none"):
        return ""
    if server.get("missing"):
        return "not read"
    return shown(server.get("wal"), WAL_COLUMN)


def summed(executions: list[Execution]) -> dict:
    out: dict = {}
    for column in COLUMNS:
        values = [ex.figures.get(column) for ex in executions]
        if column == "servers":
            seen = []
            for value in values:
                for part in str(value).split("; "):
                    if part not in seen:
                        seen.append(part)
            out[column] = "; ".join(seen)
            continue
        missing = [value for value in values if isinstance(value, str) or value is None]
        if missing:
            out[column] = missing[0] if missing[0] is not None else "not read"
        elif column == "other binaries on the server":
            out[column] = max(values) if values else 0
        else:
            out[column] = sum(values)
    return out


def short_leg(job: Job) -> str:
    return job.name.split(" / ", 1)[1] if " / " in job.name else job.name


def is_detail(title: str) -> bool:
    """Whether a table is one of the per-binary or per-test listings that `report --detail` writes
    to the detail file: a Dispatch document holds at most 65,536 markdown elements, and these
    listings hold most of a run's cells."""
    return title in DETAIL_TABLES or title.startswith("Tests on ")


DETAIL_TABLES = ("Each binary", "Each binary's servers", "Phase 3: the dispatch/store tests that migrated their own database")
COSTS_TITLE = "Database costs on "
COST_COLUMNS = ["package", "cost", "part", "seconds", "wall share s", "S6 outcome", "disposition"]
JOB_COLUMNS = ["job", "this run s", "second run s", "time s", "database wall share s", "without database work s",
               "kind", "line s"]


def r2(value: float) -> float:
    """A figure as the document shows it, to two decimals: S6 reckons with what a reader sees."""
    return float(f"{value:.2f}")


def judge_job(model: Model, job: Job, dispositions: dict, kept_after: dict[str, float]) -> dict:
    """S6 over one job over the bar: its row of the jobs over the bar (its runs, time, database
    wall share, kind and line), its costs largest first, each with its outcome and disposition,
    and the note under them."""
    time_ = r2(model.chains[job.id])
    this = r2(model.this_runs[job.id]) if model.this_runs[job.id] is not None else None
    other = r2(model.second_runs[job.id]) if model.second_runs[job.id] is not None else None
    no_this = f"not read: its run here has {job.result}, which is no measurement"
    no_second = ("not read: no second attempt given" if model.second is None
                 else f"not read: {model.second.no_time(job.name)}")
    no_line = no_this if this is None else no_second
    unread: dict[str, str] = {}
    if job.artifact is None:
        unread["not read: the run holds no go test events of this job"] = ""
    summed: dict[tuple[str, str, str], list[float]] = {}
    for ex in model.user_executions:
        if ex.job is not job or ex.case is not None:
            continue
        directory = model.users.dir_of[ex.package]
        if isinstance(ex.figures.get("clone s"), str):
            unread.setdefault(directory, ex.figures["clone s"])
            continue
        for (kind, part), cost in ex.costs.items():
            if cost["seconds"] > 0:
                entry = summed.setdefault((directory, kind, part), [0.0, 0.0])
                entry[0] += cost["seconds"]
                entry[1] += cost["wall"]
    costs = []
    for (directory, kind, part), (seconds, wall) in summed.items():
        disposition = disposition_of(dispositions, directory, job.name, kind, part)
        costs.append({"directory": directory, "kind": kind, "part": part, "seconds": r2(seconds), "wall": r2(wall),
                      "disposition": disposition, "class": disposition_class(disposition)})
    costs.sort(key=lambda c: (-c["wall"], -c["seconds"], c["directory"], c["kind"], c["part"]))
    db = r2(sum(c["wall"] for c in costs))
    without = None if unread else r2(time_ - db)
    kind = ("not read: its database costs are not read" if without is None
            else DATABASE_KIND if without <= BAR_S else OTHER_KIND)
    line = (r2(max(LINE_FLOOR_S, abs(this - other))) if kind == OTHER_KIND and this is not None and other is not None
            else None)
    carried = r2(sum(c["wall"] for c in costs if c["class"] == "carried"))
    subject = r2(sum(c["wall"] for c in costs if c["class"] == "subject"))
    measured = kept_after.get(job.name)
    decide = measured if measured is not None else time_
    for c in costs:
        c["outcome"] = {"carried": "carried part", "subject": "the tests' subject"}.get(c["class"], "not read")
    # The costs S6 may take: those already taken first, then the open ones, each largest first.
    takeable = [c for c in costs if c["class"] == "taken"] + [c for c in costs if c["class"] == "open"]
    remaining = r2(decide - carried)
    taken_since = 0.0
    for c in takeable:
        held = c["class"] == "taken" and measured is not None
        if kind == DATABASE_KIND:
            if held:
                c["outcome"] = "take"
            elif remaining > BAR_S:
                c["outcome"] = "take"
                remaining = r2(remaining - c["wall"])
            else:
                c["outcome"] = "no cost needed"
        elif kind == OTHER_KIND:
            if line is None:
                c["outcome"] = "not read: no line"
            elif c["wall"] >= line:
                c["outcome"] = "take"
            else:
                c["outcome"] = f"below the job's run-to-run spread (line {line:.2f} s)"
        if c["outcome"] == "take" and not held:
            taken_since += c["wall"]
    rows = [[c["directory"], c["kind"], c["part"], shown(c["seconds"]), shown(c["wall"]), c["outcome"], c["disposition"]]
            for c in costs]
    rows += [[directory, why, "", "", "", "not read", "TBD"] for directory, why in sorted(unread.items())]
    row = [job.name, shown(this) if this is not None else no_this, shown(other) if other is not None else no_second,
           shown(time_), shown(db) if without is not None else kind, shown(without) if without is not None else kind, kind,
           ("" if kind != OTHER_KIND else shown(line) if line is not None else no_line)]
    if this is not None and other is not None:
        runs = f"its runs took {this:.2f} s here and {other:.2f} s in the second attempt"
    else:
        here = (f"its run took {this:.2f} s here" if this is not None
                else f"its run here has {job.result}, which is no measurement,")
        there = (f"its run took {other:.2f} s in the second attempt" if other is not None
                 else "no second attempt is given" if model.second is None else model.second.no_time(job.name))
        runs = f"{here} and {there}"
    runs += f", so its time is {time_:.2f} s"
    out = []
    if kind == DATABASE_KIND:
        basis = (f"its after time at the last kept cut, {measured:.2f} s" if measured is not None
                 else f"its chain in this run, {time_:.2f} s" if model.second is None
                 else f"the slower of its chains in the two runs, {time_:.2f} s")
        start = r2(decide - carried)
        out.append(f"{job.name}: the time that decides is {basis}" +
                   (f"; less the {carried:.2f} s of wall share that open pull requests carry, {start:.2f} s." if carried
                    else "."))
        upcoming = next((c for c in takeable if c["class"] == "open" and c["outcome"] == "take"), None)
        if start <= BAR_S:
            out.append(f"It is within {BAR_S:.0f} s: no cost is needed.")
        elif upcoming is not None:
            out.append(f"It passes {BAR_S:.0f} s, so the next cost to take is {upcoming['directory']} {upcoming['kind']} "
                       f"({upcoming['part']}) ({upcoming['wall']:.2f} s of wall). Taking each cost marked take brings "
                       f"it to {remaining:.2f} s.")
        else:
            out.append(f"It passes {BAR_S:.0f} s with every cost it may take taken.")
        out.append(f"Database work decides it: {runs}; without all {db:.2f} s of its database wall share it would "
                   f"take {without:.2f} s, at most {BAR_S:.0f} s.")
    elif kind == OTHER_KIND:
        out.append(f"{job.name}: other work holds it over the bar: {runs}; without all {db:.2f} s of its database "
                   f"wall share it would still take {without:.2f} s, over {BAR_S:.0f} s.")
        if line is not None:
            out.append(f"Its line is {line:.2f} s, the larger of {LINE_FLOOR_S:.0f} s and the {abs(this - other):.2f} s "
                       f"between its two runs: each cost whose wall share is at least its line is taken, and each "
                       f"smaller one is below its run-to-run spread.")
        else:
            out.append(f"Its line is {no_line}.")
    else:
        out.append(f"{job.name}: {runs}; its database costs are not read, so its kind and what remains are not known.")
    rest = r2(decide - taken_since)
    if kind in (DATABASE_KIND, OTHER_KIND) and rest > BAR_S:
        left = {outcome: r2(sum(c["wall"] for c in takeable if c["outcome"].startswith(outcome)))
                for outcome in ("below", "no cost needed", "not read")}
        parts = [f"{carried:.2f} s carried", f"{subject:.2f} s the tests' subject"]
        if kind == OTHER_KIND:
            parts.append(f"{left['below']:.2f} s below its line" if line is not None
                         else f"{left['not read']:.2f} s whose line is not read")
        if left["no cost needed"]:
            parts.append(f"{left['no cost needed']:.2f} s it need not take")
        work = r2(rest - carried - subject - sum(left.values()))
        out.append(f"With each cost it takes taken it would still take {rest:.2f} s, over {BAR_S:.0f} s: "
                   f"{', '.join(parts)} and {work:.2f} s not database work.")
    return {"row": row, "costs": rows, "note": [" ".join(out), ""]}


class Document:
    def __init__(self, model: Model, args: argparse.Namespace):
        self.model, self.args = model, args
        self.run, self.users, self.repo = model.run, model.users, model.repo
        self.tables: list[Table] = []
        self.lines: list[str] = []
        # With --detail, the detail tables go to detail_lines, and the document names the file.
        self.detail = getattr(args, "detail", None)
        self.detail_lines: list[str] = []

    def build(self) -> None:
        run = self.run
        self.lines += [f"# Database cost of run {run.run_id}, attempt {run.attempt}", ""]
        self.method()
        self.package_table()
        self.phase_details()
        self.executions()
        self.service()
        self.lacks()
        self.suites()
        self.cuts()
        self.carried()

    def section(self, title: str, prose: list[str] | None = None) -> None:
        self.lines += [f"## {title}", ""] + (prose or [])

    def add(self, table: Table, note: list[str] | None = None) -> None:
        self.tables.append(table)
        if self.detail and is_detail(table.title):
            self.detail_lines += table.render() + (note or [])
            self.lines += [f"The table \"{table.title}\" is in `{Path(self.detail).name}`, beside this document.", ""]
            return
        self.lines += table.render() + (note or [])

    def method(self) -> None:
        run = self.run
        meta = run.meta
        read = [job for job in run.jobs if job.artifact is not None]
        heads = sorted({job.head_sha for job in run.jobs if job.head_sha})
        facts = [
            ["run", str(run.run_id)],
            ["attempt", str(run.attempt)],
            ["event", str(meta.get("event")) if meta.get("event") else "not read: no run.json"],
            ["head SHA", ", ".join(heads) if heads else "not read"],
            ["jobs in the attempt", str(run.total_jobs)],
            ["jobs whose go test events were read", str(len(read))],
            ["jobs that ran with no events read", str(sum(1 for job in run.jobs if job.ran and job.artifact is None))],
            ["the wrapper's checkpoint readings", str(run.recorder["readings"])],
            ["the wrapper's seconds reading them", f"{run.recorder['read_s']:.2f}"],
            ["span lines", str(run.recorder["span_lines"])],
        ]
        second = self.model.second
        if second is None:
            facts += [["second attempt", "not given"], ["jobs in the second attempt", "not given"]]
        else:
            facts += [["second attempt", f"run {second.run_id}, attempt {second.attempt}"],
                      ["jobs in the second attempt", str(second.total_jobs)]]
        self.section("Method and sources", [
            "This document is written by `.github/scripts/database_cost.py report`, and "
            "`database_cost.py check` holds it to the same artifacts. Its header says how each figure is read.",
            "",
        ])
        self.add(Table("The run", ["fact", "value"], 1, facts))
        checkouts = []
        for job in run.jobs:
            if job.log is None:
                continue
            checkout, parent = read_checkout(job.log)
            checkouts.append([job.name, checkout or "not read: the log shows no checkout",
                              parent or "not read: the checkout is no merge commit"])
        self.add(Table("The commit each job checked out", ["job", "commit", "first parent"], 1, checkouts),
                 ["A job whose log the run does not hold is not listed: collect reads only the logs of the changes job "
                  "and the skip counter's.", ""])
        jobs = []
        for job in run.jobs:
            if not job.ran:
                continue
            jobs.append([job.name, job.suite, job.events_status if job.artifact is None else "downloaded",
                         "yes" if job.bun else "no", "yes" if job.log else "no"])
        self.add(Table("The jobs read", ["job", "suite", "go test events", "bun report", "log"], 1, jobs))
        self.lines += [
            "Sources: the go test events of each job; the row `.github/scripts/go-cpu-exec.py` writes for each test "
            "binary, with the Postgres checkpoint counters it read before and after the binary; the span lines "
            "`packages/envoy/testdbcost` writes for each create, drop, migration, seed, template preparation, "
            "rename and take of a ready clone a test helper makes, and for each migration a store or pgmigrate "
            "applies; and the readings a "
            "test takes of a server it starts itself. A reading is of a test binary's execution: the go test run "
            "of a package's binary with every copy of itself it starts.",
            "",
            "A clone is a create of a database one test uses, from a template or from an empty one; a template is "
            "one made once and copied, with its preparation. A seed is a fixture a shared helper writes, timed by a "
            "span in that helper, and, in a test that migrated its own database, the time from that database's create "
            "to its first migration. A row that a test, or a helper of its own package, writes is that test's own "
            "time, so the seed column of a package such as packages/daemon/internal/admit holds only its shared "
            "fixtures. A migration is every migration a test binary applies, whoever calls it; one that a Dispatch "
            "or daemon process started by a test runs is that process's, and is in the test's time only.",
            "",
            "A background clone (the columns background clones and background clone s) is a clone a template's "
            "stock made before a test asked for it (packages/daemon/internal/testpg/testdb): a create with no test, "
            "off every test's path, as a background drop is. The test that takes it waits a take, whose seconds are "
            "in its clone seconds and which is no create, so each database counts one create and its two "
            "checkpoint requests.",
            "",
            "A scratch Dispatch's boot (the column scratch boot s, and the cost scratch Dispatch boots) is the span "
            "of key `daemon scratch dispatch` that scratchDispatch.start in packages/daemon/internal/daemon writes "
            "around a scratch Dispatch's first start: the child's boot, with its migration of an empty database, "
            "which the test waits for. It is not in the migration seconds, and it ends no seed: the build of the "
            "binary between the database's create and the launch is counted nowhere.",
            "",
            "Both sides of a cut are pull-request runs. On a pull request daemon-go runs 8 kept-property seeds and "
            "2,000 fuzz iterations, against 30 seeds and the full fuzz run in a merge group (its workflow, "
            ".github/workflows/ci-job-daemon-go.yaml).",
            "",
            "The recorder's own cost: the wrapper's readings and their seconds are above; each span is one append of "
            "one line, and sends no statement to any server.",
            "",
            "Database users that only build-tagged test files make, and so have no row: packages/envoy/infra/core, "
            "whose dispatch_permissions_live_test.go is tagged natslive and runs in envoy-infra-go against a Postgres "
            "container that test starts itself, which no reader here reads (the method of R1 counts the default "
            "build alone).",
            "",
            "Evidence that is missing is `not read: <reason>`, never 0. #7108's head is not read here: the document "
            "names its state under the carried costs.",
            "",
        ]

    def package_rows(self) -> tuple[list[list[str]], dict[tuple[str, str], list[Execution]]]:
        groups: dict[tuple[str, str], list[Execution]] = defaultdict(list)
        for ex in self.model.user_executions:
            if ex.case is not None:
                continue
            groups[(self.users.dir_of[ex.package], ex.job.suite)].append(ex)
        rows = []
        for directory in self.users.dirs:
            suites = sorted(suite for (d, suite) in groups if d == directory)
            if not suites:
                rows.append([directory, "not read: no job read ran it", ""] +
                            ["not read: no job read ran it"] * len(COLUMNS))
                continue
            for suite in suites:
                executions = groups[(directory, suite)]
                legs = ", ".join(sorted({short_leg(ex.job) for ex in executions}))
                figures = summed(executions)
                rows.append([directory, suite, legs] + [shown(figures[column], column) for column in COLUMNS])
        return rows, groups

    def package_table(self) -> None:
        self.section("The table", [
            "The first three rows are the phases R2 names, counted in no package total; then one row for each package "
            "of users.txt and each ci.yaml job that ran its binary, its legs summed; then the total of the package "
            "rows, which sums checkpoints requested and not the servers' deltas, since binaries that overlap share "
            "them.",
            "",
        ])
        phases = self.phase_rows()
        rows, groups = self.package_rows()
        total_execs = [ex for executions in groups.values() for ex in executions]
        total = summed(total_execs) if total_execs else {column: 0 for column in COLUMNS}
        total_row = ["total", "", ""] + [shown(total[column], column) for column in COLUMNS]
        for index, column in enumerate(COLUMNS):
            if column in SERVER_COLUMNS or column in ("servers", "other binaries on the server"):
                total_row[3 + index] = "not summed"
        self.add(Table("Database cost by package and job", ["package", "job", "legs"] + list(COLUMNS), 2,
                       phases + rows + [total_row]))

    def phase_rows(self) -> list[list[str]]:
        model = self.model
        api = self.users.path_of.get(API_PACKAGE_DIR) or self.repo.import_path(API_PACKAGE_DIR)
        store = self.users.path_of.get(STORE_PACKAGE_DIR) or self.repo.import_path(STORE_PACKAGE_DIR)
        legionfacts = self.users.path_of.get(LEGIONFACTS_DIR) or self.repo.import_path(LEGIONFACTS_DIR)
        rows = []
        api_execs = [ex for ex in model.run.executions if ex.package == api and ex.job.suite == RACE_API_SUITE
                     and ex.end is not None and any(e["paused"] for n, e in ex.tests.items() if "/" not in n)]
        rows.append(self.phase_row("phase 1: the API's parallel phase", api_execs, "parallel"))
        facts_execs = [ex for ex in model.run.executions if ex.package == legionfacts and ex.end is not None
                       and ex.case is None]
        rows.append(self.phase_row("phase 2: the legionfacts seed", facts_execs, "plans"))
        store_execs = [ex for ex in model.run.executions if ex.package == store and ex.end is not None and ex.case is None]
        rows.append(self.phase_row("phase 3: the dispatch/store migration tests", store_execs, "migrated"))
        return rows

    def phase_tests(self, ex: Execution, which: str) -> set[str]:
        tops = {name for name in ex.tests if "/" not in name}
        if which == "parallel":
            return {name for name in tops if ex.tests[name]["paused"]}
        if which == "plans":
            return {name for name in tops if name in self.model.plans_seeds}
        return {name for name in ex.migrated_tests if name}

    def phase_row(self, label: str, executions: list[Execution], which: str) -> list[str]:
        if not executions:
            return [label, "not read: no job read ran it", ""] + ["not read: no job read ran it"] * len(COLUMNS)
        figures: dict = {column: 0 for column in COLUMNS}
        missing = None
        for ex in executions:
            tests = self.phase_tests(ex, which)
            if isinstance(ex.figures.get("clone s"), str):
                missing = ex.figures["clone s"]
            sub = phase_figures(ex, tests, which)
            for column, value in sub.items():
                if isinstance(value, str):
                    figures[column] = value
                elif not isinstance(figures[column], str):
                    figures[column] = figures[column] + value
        if missing:
            # Phase 3's tests are those the spans show migrating their own database, so without the
            # spans not even its tests are known.
            columns = COLUMNS if which == "migrated" else SPAN_COLUMNS + ("database wall s",)
            for column in columns:
                if column != "servers":
                    figures[column] = missing
        suites = sorted({ex.job.suite for ex in executions})
        legs = ", ".join(sorted({short_leg(ex.job) for ex in executions}))
        return [label, ", ".join(suites), legs] + [shown(figures[column], column) for column in COLUMNS]

    def phase_details(self) -> None:
        model = self.model
        self.section("The phase rows in detail")
        legionfacts = self.users.path_of.get(LEGIONFACTS_DIR) or self.repo.import_path(LEGIONFACTS_DIR)
        rows = []
        for ex in model.run.executions:
            if ex.package != legionfacts or ex.end is None or ex.case is not None:
                continue
            for test in model.plans_seeds:
                entry = ex.tests.get(test)
                if not entry or not entry["ran"]:
                    rows.append([ex.job.name, test, "did not run", "", ""])
                    continue
                seeds = [span for span in ex.spans if span.get("kind") == "seed" and top_test(span.get("test") or "") == test]
                selfs = self_seconds(ex.spans) if seeds else {}
                rows.append([ex.job.name, test, shown(entry["elapsed"]),
                             str(len(seeds)), shown(sum(selfs.get(span["_index"], 0.0) for span in seeds))
                             if seeds else "not read: no seed span"])
        self.add(Table("Phase 2: the seeds of plans_test.go's tests", ["job", "test", "elapsed s", "seed spans", "seed s"],
                       2, rows))
        store = self.users.path_of.get(STORE_PACKAGE_DIR) or self.repo.import_path(STORE_PACKAGE_DIR)
        rows = []
        for ex in model.run.executions:
            if ex.package != store or ex.end is None or ex.case is not None:
                continue
            for test in sorted(name for name in ex.migrated_tests if name):
                entry = ex.tests.get(test, {})
                migrated = ex.migrated_tests[test]
                rows.append([ex.job.name, test, "parallel" if entry.get("paused") else "serial",
                             shown(entry.get("elapsed")), shown(migrated["seed"]), shown(migrated["migration"])])
        self.add(Table("Phase 3: the dispatch/store tests that migrated their own database",
                       ["job", "test", "mode", "elapsed s", "seed s", "migration s"], 2, rows))
        modes = defaultdict(lambda: [0, 0.0, 0.0, 0.0])
        for row in rows:
            entry = modes[(row[0], row[2])]
            entry[0] += 1
            for index, cell in enumerate(row[3:6]):
                entry[index + 1] += float(cell) if re.match(r"^-?\d+(\.\d+)?$", cell) else 0.0
        self.add(Table("Phase 3 by leg and mode", ["job", "mode", "tests", "elapsed s", "seed s", "migration s"], 2,
                       [[job, mode, str(v[0]), shown(v[1]), shown(v[2]), shown(v[3])]
                        for (job, mode), v in sorted(modes.items())]))

    def executions(self) -> None:
        self.section("Executions", ["One line per job, leg and binary, with the same figures, so no leg is lost in a sum.", ""])
        rows, servers = [], []
        for ex in sorted(self.model.user_executions, key=lambda ex: (ex.job.name, ex.case or "", self.users.dir_of[ex.package], ex.start)):
            binary = ex.row["id"] if ex.row else f"{ex.file} {ex.start:.3f}"
            job = ex.job.name + (f" case {ex.case}" if ex.case else "")
            rows.append([job, self.users.dir_of[ex.package], str(binary)] + [shown(ex.figures.get(column), column) for column in COLUMNS])
            for server in ex.servers:
                d = server.get("deltas") or {}
                servers.append([job, self.users.dir_of[ex.package], str(binary), server_label(server),
                                str(server.get("source") or ""),
                                shown(d.get("done"), "server num_done delta") if "deltas" in server and d.get("done") is not None else ("" if server.get("none") else ("not read" if server.get("missing") else "not read: no num_done")),
                                shown(d.get("requested"), "server num_requested delta") if "deltas" in server else "",
                                shown(d.get("write")) if "deltas" in server else "",
                                shown(d.get("sync")) if "deltas" in server else "",
                                str(server.get("requested", 0)),
                                wal_cell(server),
                                shown(server.get("others", ex.figures.get("other binaries on the server")), "other binaries on the server")])
        self.add(Table("Each binary", ["job", "package", "binary"] + list(COLUMNS), 3, rows))
        self.add(Table("Each binary's servers", ["job", "package", "binary", "server", "source", "num_done delta",
                                                 "num_requested delta", "write ms", "sync ms", "checkpoints requested",
                                                 WAL_COLUMN, "other binaries on it"], 4, servers))

    def service(self) -> None:
        self.section("Each job's own service over its tests", [
            "The log each job's own Postgres service wrote from the reading right before the job's first test to the "
            "one right after its last (`.github/scripts/pg-service-readings.py`), for each job whose workflow gives it "
            "a Postgres service. It is the whole server's log over the job's test phase, so it overlaps every binary "
            "window above and is added to none of them. A reading that is missing, or of another run of the server, "
            "is not read, never 0.", ""])
        rows = []
        for job in sorted((job for job in self.run.jobs if job.ran and job.plan.postgres_service()), key=lambda job: job.name):
            rows.extend([job.name, server, shown(value, SERVICE_WAL_COLUMN)] for server, value in service_wal(job))
        self.add(Table("Each job's own service over its tests", ["job", "server", SERVICE_WAL_COLUMN], 2, rows))

    def lacks(self) -> None:
        self.section("What the artifacts lack", [
            "Each lack `database_cost.py check` names; while any is here, check exits 1.", ""])
        self.add(Table("Lacks", ["lack"], 1, [[problem] for problem in sorted(set(self.model.problems))]))

    def suites(self) -> None:
        model = self.model
        self.section("Suites over 8 minutes and each cost on them", [
            "A suite is a ci.yaml job; its work path is its longest chain of job run times through needs:, with "
            "changes left out, each job's run time the slower of its runs in this attempt and in the second attempt "
            "where one is given. A suite over 480 s is over the bar, and so is each of its jobs whose own chain is.",
            "",
            "Each job over the bar that holds database work is one of two kinds. Database work decides it when its "
            "time less its whole database wall share, carried costs included, is at most 480 s: its other costs are "
            "taken largest first while the time that decides (its time, or its after time at the last kept cut), "
            "less the wall share that open pull requests carry and the costs taken since, passes 480 s. Otherwise "
            "other work holds it over the bar: each other cost whose wall share is at least its line, the larger of "
            "15 s and the difference between its two runs, is taken, and each smaller one is below its run-to-run "
            "spread. A carried cost (a disposition that starts with `carried`) and the tests' subject (one that "
            "starts with `what the test checks`) are passed over on both kinds.",
            "",
            "A cost is a package's clones, templates, seeds, migrations, scratch Dispatch boots or drops in a job, "
            "in one part: `template`, on a template database that no storetest.OpenFrom callback prepares (Open's "
            "template and the filled templates cloned from it); `corpus template`, on a template database such a "
            "callback prepares; and `test database`, on any other. Each part has its own wall share and disposition.",
            ""])
        rows = []
        for suite in sorted(model.paths, key=lambda s: -model.paths[s]):
            over = model.paths[suite] > BAR_S
            above = next((above for name, _, above in model.over if name == suite), [])
            rows.append([suite, shown(model.paths[suite]),
                         ", ".join(f"{short_leg(job)} ({model.chains[job.id]:.0f} s)" for job in above) if over else "",
                         "yes" if over else "no"])
        self.add(Table("Suites", ["suite", "work path s", "jobs over the bar", "over the bar"], 1, rows))
        if model.unmeasured:
            # The table is there only where such a job is: a run whose jobs all succeeded or were
            # skipped holds none.
            self.lines += [
                "Each job of the run, and of the second attempt, that was not skipped and whose run is no "
                "measurement (a status other than `completed` or a conclusion other than `success`) gives no time "
                "to the work paths above or to a job's line: it is a fact of the run, named with its status and "
                "conclusion, and decides no cut.", ""]
            self.add(Table("Jobs whose run is no measurement", ["attempt", "job", "status", "conclusion"], 2,
                           [[label, job.name, "none" if job.status is None else str(job.status),
                             "none" if job.conclusion is None else str(job.conclusion)]
                            for label, job in model.unmeasured]))
        dispositions = getattr(self.args, "document_dispositions", None)
        if dispositions is None:
            dispositions = read_dispositions(self.args.dispositions)
        kept_after = kept_cut_times(self.cut_results())
        judged = {job.id: judge_job(model, job, dispositions, kept_after)
                  for _, _, above in model.over for job in above if model.database_job(job)}
        self.add(Table("Jobs over the bar", JOB_COLUMNS, 1, [verdict["row"] for verdict in judged.values()]))
        for suite, jobs, above in model.over:
            db_jobs = [job for job in jobs if model.database_job(job)]
            for job in above:
                if job.id in judged:
                    self.add(Table(COSTS_TITLE + job.name, COST_COLUMNS, 3, judged[job.id]["costs"],
                                   human=("disposition",)), judged[job.id]["note"])
            if not db_jobs:
                continue
            listed, unread, rest_count, rest_s = [], [], 0, 0.0
            for job in db_jobs:
                if job.artifact is None:
                    unread.append([job.name, "not read: the run holds no go test events of this job", "", "", "", ""])
                for ex in self.model.user_executions:
                    if ex.job is not job or ex.case is not None:
                        continue
                    for test, entry in ex.tests.items():
                        if "/" in test or not entry["result"] or entry["elapsed"] is None:
                            continue
                        spans_s = ex.test_spans.get(test, 0.0) if not isinstance(ex.figures.get("clone s"), str) else None
                        if spans_s is not None and spans_s >= entry["elapsed"] / 2:
                            continue
                        if entry["elapsed"] < LISTED_TEST_S:
                            rest_count += 1
                            rest_s += entry["elapsed"]
                            continue
                        binary = ex.row["id"] if ex.row else f"{ex.file} {ex.start:.3f}"
                        listed.append([job.name, self.users.dir_of[ex.package], str(binary), test, shown(entry["elapsed"]),
                                       shown(spans_s) if spans_s is not None else "not read: no span file"])
            listed.sort(key=lambda row: (-float(row[4]), row[0], row[2], row[3]))
            self.add(Table(f"Tests on {suite} whose spans explain less than half their elapsed",
                           ["job", "package", "binary", "test", "elapsed s", "span s"], 4, listed + unread),
                     [f"And {rest_count} more such tests under {LISTED_TEST_S:.0f} s each, {rest_s:.2f} s in all.", ""])

    def cut_results(self) -> list[dict]:
        if not hasattr(self, "_cuts"):
            self._cuts = measure_cuts(self.args, self.repo, self.users)
        return self._cuts

    def cuts(self) -> None:
        self.section("Cuts", [
            "Each side's time is the slower of its runs; a cut whose after time is not lower saves nothing. Its main "
            "tip is the first parent of the merge commit each of its runs checked out: every run, before and after, "
            "merged its head into that commit of main.", "",
            "A cut that --wal-trial names is a WAL trial. For each run of each side, the first table of WAL trials lists "
            "the cut job's own service log over its tests where its resolved workflow and job give it a Postgres "
            "service. When both resolve and give it no Postgres service, the server cell names `not applicable` and "
            "the workflow file and job, leaving the service WAL value blank, never 0. An unresolved workflow or job "
            "does not establish inapplicability, so missing service readings still fail `check`. Jobs with their own "
            "Postgres service still need valid service readings. The second table lists each binary of the cut's "
            "package in that job with each of its servers' log during its window and the number of the job's other "
            "binaries on that server. Every binary window still needs its server's WAL readings, including for a job "
            "with no own Postgres service. Each figure is the whole server's log, and none is summed with another "
            "window or with the job's figure. This changes no historical missing reading, failed run or trial verdict.", ""])
        rows, totals, windows = [], [], []
        for cut in self.cut_results():
            times = [shown(value) for value in cut["before"]] + [""] * (2 - len(cut["before"]))
            times += [shown(value) for value in cut["after"]] + [""] * (2 - len(cut["after"]))
            rows.append([cut["name"], cut["package"], cut["job"], cut["tip"]] + times +
                        [shown(cut["before_s"]), shown(cut["after_s"]), shown(cut["job_before_s"]),
                         shown(cut["job_after_s"]), cut["verdict"]])
            for side in ("before", "after"):
                for record in cut["wal"][side]:
                    head = [cut["name"], side, record["run"]]
                    totals.extend(head + [server, shown(value, SERVICE_WAL_COLUMN)] for server, value in record["totals"])
                    if record["service_not_applicable"]:
                        totals.append(head + [record["service_not_applicable"], ""])
                    windows.extend(head + window["cells"] for window in record["windows"])
        self.add(Table("Cuts", ["cut", "package", "job", "main tip", "before run 1 s", "before run 2 s", "after run 1 s",
                                "after run 2 s", "before s", "after s", "job before s", "job after s", "verdict"],
                       1, rows))
        self.add(Table("WAL trial job totals", ["cut", "side", "run", "server", SERVICE_WAL_COLUMN], 4, totals))
        self.add(Table("WAL trial binary windows", ["cut", "side", "run", "binary", "server", WAL_COLUMN,
                                                    "other binaries on the server"], 5, windows))

    def carried(self) -> None:
        self.section("Carried costs")
        rows = []
        if self.args.carried:
            try:
                lines = Path(self.args.carried).read_text(encoding="utf-8").split("\n")
            except OSError as error:
                raise Failure(f"--carried {self.args.carried} cannot be read: {error}") from error
            for line in lines:
                if line.strip():
                    parts = line.split("\t") + [""] * 4
                    rows.append(parts[:4])
        self.add(Table("Carried costs", ["cost", "carrier", "issue", "state"], 1, rows,
                       human=("carrier", "issue", "state")))

    def text(self) -> str:
        return "\n".join(self.lines).rstrip("\n") + "\n"


def phase_figures(ex: Execution, tests: set[str], which: str) -> dict:
    """The COLUMNS of the given tests of one execution, for a phase row."""
    out: dict = {column: 0 for column in COLUMNS}
    for name in tests:
        entry = ex.tests.get(name, {})
        if entry.get("result") == "pass":
            out["tests passed"] += 1
        elif entry.get("result") == "fail":
            out["tests failed"] += 1
        elif entry.get("result") == "skip":
            out["tests skipped"] += 1
    out["subtests"] = sum(1 for name, entry in ex.tests.items() if "/" in name and top_test(name) in tests and entry["result"])
    selfs = self_seconds(ex.spans)
    creator, _ = database_owners(ex.spans)
    for span in ex.spans:
        attrs = span.get("attrs") or {}
        test = top_test(span.get("test") or "") or creator.get(attrs.get("db") or "", "")
        if test not in tests:
            continue
        if which == "plans" and span.get("kind") != "seed":
            continue
        seconds = selfs.get(span["_index"], 0.0)
        kind = span.get("kind")
        if kind == "create":
            if attrs.get("database") == "template":
                out["template s"] += seconds
                if not attrs.get("reused") and not span.get("error"):
                    out["templates made"] += 1
            elif made_ahead(span):
                out["background clones"] += 1
                out["background clone s"] += seconds
            else:
                out["clones from empty" if attrs.get("from") == "empty" else "clones from template"] += 1
                out["clone s"] += seconds
            requested = create_requests(span)
            if requested is None:
                out["checkpoints requested"] = unknown_strategy(span)
            elif not isinstance(out["checkpoints requested"], str):
                out["checkpoints requested"] += requested
        elif kind == "take":
            out["clone s"] += seconds
        elif kind in ("prepare", "rename"):
            out["template s"] += seconds
        elif kind == "seed":
            out["seed s"] += seconds
        elif kind == "migrate" and span.get("key") == SCRATCH_BOOT_KEY:
            out["scratch boot s"] += seconds
        elif kind == "migrate" and which != "plans":
            out["migration s"] += seconds
        elif kind == "drop":
            if attrs.get("background"):
                out["background drops"] += 1
                out["background drop s"] += seconds
            else:
                out["drops on a test's path"] += 1
                out["drop s"] += seconds
    for test in tests:
        migrated = ex.migrated_tests.get(test)
        if migrated and which != "plans":
            out["seed s"] += migrated["seed"]
    out["tests that migrated their own database"] = len([t for t in tests if t in ex.migrated_tests])
    elapsed = [ex.tests[t]["elapsed"] or 0.0 for t in tests if t in ex.tests]
    if which == "parallel":
        phase, parallel_elapsed = parallel_phase(ex)
        out["elapsed s"] = phase
        db = sum(ex.test_db.get(t, 0.0) for t in tests)
        out["database wall s"] = db * phase / parallel_elapsed if parallel_elapsed > 0 else 0.0
    else:
        out["elapsed s"] = sum(elapsed)
        out["database wall s"] = sum(ex.test_db.get(t, 0.0) for t in tests)
    for column in SERVER_COLUMNS:
        out[column] = "not read: a phase holds no binary of its own"
    out["servers"] = ex.figures.get("servers", "")
    out["other binaries on the server"] = "not read: a phase holds no binary of its own"
    return out


def read_checkout(log: Path) -> tuple[str | None, str | None]:
    try:
        text = log.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return None, None
    lines = [LOG_STAMP.sub("", line.replace("\x1b", "")) for line in text.split("\n")]
    commit = parent = None
    for index, line in enumerate(lines):
        if "git log -1 --format=%H" in line and index + 1 < len(lines):
            candidate = lines[index + 1].strip()
            if re.fullmatch(r"[0-9a-f]{40}", candidate):
                commit = candidate
        merge = re.search(r"Merge ([0-9a-f]{40}) into ([0-9a-f]{40})", line)
        if merge and parent is None:
            parent = merge.group(2)
    return commit, parent


def suite_paths(run: Run, repo: Repo, times: dict[int, float]) -> tuple[dict[int, float], dict[str, float]]:
    """Each job's chain of the given job times through needs:, and each suite's work path. A job
    the times do not hold, whose runs gave no time (Model.bar), is in no chain, as a job that did not
    run is not."""
    ci_jobs = repo.ci().get("jobs") or {}
    by_suite: dict[str, list[Job]] = defaultdict(list)
    for job in run.jobs:
        if job.ran and job.id in times:
            by_suite[job.suite].append(job)

    def needs_of(holder: dict) -> list[str]:
        needs = holder.get("needs") if isinstance(holder, dict) else None
        if isinstance(needs, str):
            return [needs]
        return [str(need) for need in needs] if isinstance(needs, list) else []

    chains: dict[int, float] = {}
    suite_chain: dict[str, float] = {}

    def chain(job: Job, seen: frozenset) -> float:
        if job.id in chains:
            return chains[job.id]
        before = 0.0
        for need in needs_of(job.plan.job):
            for other in by_suite.get(job.suite, []):
                if other.plan.job_id == need and other.id not in seen:
                    before = max(before, chain(other, seen | {job.id}))
        for need in needs_of(ci_jobs.get(job.suite) or {}):
            if need == "changes" or need == job.suite:
                continue
            before = max(before, suite_path(need, seen | {job.id}))
        chains[job.id] = times[job.id] + before
        return chains[job.id]

    def suite_path(suite: str, seen: frozenset) -> float:
        if suite not in suite_chain:
            suite_chain[suite] = max([chain(job, seen) for job in by_suite.get(suite, []) if job.id not in seen] or [0.0])
        return suite_chain[suite]

    paths = {}
    for suite in by_suite:
        if suite == "changes":
            continue
        paths[suite] = suite_path(suite, frozenset())
    for job in run.jobs:
        if job.ran and job.id in times and job.id not in chains:
            chain(job, frozenset())
        chains.setdefault(job.id, 0.0)
    return chains, paths


def read_dispositions(path: str | None) -> dict[tuple[str, str, str, str | None], str]:
    """Each line's disposition by (package dir, job, cost, part): a line of five fields names its
    part, and a line of four holds for each part of its cost that has no line of its own (part
    None)."""
    out = {}
    if not path:
        return out
    try:
        lines = Path(path).read_text(encoding="utf-8").split("\n")
    except OSError as error:
        raise Failure(f"--dispositions {path} cannot be read: {error}") from error
    for line in lines:
        parts = [part.strip() for part in line.split("\t")]
        if len(parts) >= 5 and parts[0]:
            out[(parts[0], parts[1], parts[2], parts[3])] = parts[4]
        elif len(parts) == 4 and parts[0]:
            out[(parts[0], parts[1], parts[2], None)] = parts[3]
    return out


def disposition_of(dispositions: dict, directory: str, job: str, kind: str, part: str) -> str:
    return dispositions.get((directory, job, kind, part)) or dispositions.get((directory, job, kind, None)) or "TBD"


def disposition_class(disposition: str) -> str:
    """carried, subject (what the test checks), open (TBD) or taken (any other)."""
    text = disposition.strip().lower()
    if text.startswith("carried"):
        return "carried"
    if text.startswith("what the test checks"):
        return "subject"
    return "open" if text in ("", "tbd") else "taken"


def document_dispositions(tables: dict[str, tuple[list[str], list[list[str]]]]) -> dict:
    """The dispositions a document's cost tables hold, keyed as read_dispositions keys them."""
    out = {}
    for title, (columns, rows) in tables.items():
        if not title.startswith(COSTS_TITLE) or not {"package", "cost", "part", "disposition"} <= set(columns):
            continue
        job = title[len(COSTS_TITLE):]
        for row in rows:
            if len(row) == len(columns):
                cell = dict(zip(columns, row, strict=True))
                out[(cell["package"], job, cell["cost"], cell["part"])] = cell["disposition"]
    return out


def run_dirs(path: str) -> list[Path]:
    base = Path(path)
    if (base / "jobs-page-1.json").is_file():
        return [base]
    found = sorted(child for child in base.iterdir() if (child / "jobs-page-1.json").is_file()) if base.is_dir() else []
    if not found or len(found) > 2:
        raise Failure(f"{path} holds no collected run, or more than two")
    return found


def main_tip(what: str, runs: list[Path]) -> str:
    """The commit of main every run merged its head into: the first parent of the merge commit each
    run checked out, which read_checkout reads from each job-*.log the run holds (the changes job's,
    the skip counter's). A Failure naming `what` when a run holds no log, a log holds no merge
    commit, the logs of one run name two tips, or the runs name more than one."""
    tips: dict[Path, str] = {}
    for directory in runs:
        parents = {}
        for log in sorted(directory.glob("job-*.log")):
            _, parent = read_checkout(log)
            if parent is None:
                raise Failure(f"{what}: {log} holds no `Merge <head> into <base>` line: the main tip its run merged "
                              f"its head into cannot be read")
            parents[log.name] = parent
        if not parents:
            raise Failure(f"{what}: {directory} holds no job log (job-<id>.log): the main tip its run merged its head "
                          f"into cannot be read")
        if len(set(parents.values())) > 1:
            raise Failure(f"{what}: the logs of {directory} name more than one main tip: "
                          + ", ".join(f"{name} {tip}" for name, tip in parents.items()))
        tips[directory] = next(iter(parents.values()))
    if len(set(tips.values())) > 1:
        raise Failure(f"{what}: the runs name more than one main tip: "
                      + ", ".join(f"{directory} {tip}" for directory, tip in tips.items()))
    return next(iter(tips.values()))


def wal_trial_run(run: Run, job: Job, package: str) -> dict:
    """What a WAL trial reads of one run of a side (the header's paragraph of cuts): the run, the cut
    job's own service log over its tests (service_wal), omitted only when its resolved workflow
    and job give it no Postgres service, the source reason it is then not applicable, and each
    window of each binary of the package in that job: its table cells (the binary, each of its
    servers, that server's log during the window and the job's other binaries on that server)
    and the gap that keeps it out of the trial's record, None where it has none."""
    for execution in run.executions:
        server_figures(execution, execution.job.plan.has_server())
    overlaps(run)
    windows = []
    for ex in sorted((ex for ex in run.executions if ex.job is job and ex.package == package and ex.case is None),
                     key=lambda ex: ex.start):
        binary = str(ex.row["id"] if ex.row else f"{ex.file} {ex.start:.3f}")
        for server in ex.servers:
            label, wal = server_label(server), server.get("wal")
            if server.get("none"):
                gap = None
            elif server.get("missing"):
                gap = f"binary {binary}: {label}"
            else:
                gap = f"binary {binary} on {label}: {wal}" if isinstance(wal, str) else None
            others = shown(server.get("others", ex.figures.get("other binaries on the server")), "other binaries on the server")
            windows.append({"cells": [binary, label, wal_cell(server), others], "gap": gap})
    no_own_service = (job.plan.workflow is not None and job.plan.job_id is not None
                      and not job.plan.postgres_service())
    return {"run": f"run {run.run_id} attempt {run.attempt}", "job": job.name,
            "totals": [] if no_own_service else service_wal(job),
            "service_not_applicable": (
                f"not applicable: {job.plan.workflow} job {job.plan.job_id} has no Postgres service"
                if no_own_service else None),
            "windows": windows}


def measure_cuts(args: argparse.Namespace, repo: Repo, users: Users) -> list[dict]:
    """Each --cut measured from its runs, as the header's paragraph of cuts says. Each attempt
    directory is read once, keyed by its canonical path however a --before or --after spells it: one
    Run, which loads the artifacts of the jobs that the cuts naming the directory select there and of
    no other job, serves each of those cuts and is dropped after the last of them."""
    cuts = args.cut or []
    befores, afters = args.before or [], args.after or []
    if not (len(cuts) == len(befores) == len(afters)):
        raise Failure("each --cut takes one --before and one --after, in order")
    trials = set(getattr(args, "wal_trial", None) or [])
    strays = sorted(trials - {name for name, _, _ in cuts})
    if strays:
        raise Failure(f"--wal-trial names no --cut: {', '.join(strays)}")
    sides_of = [{"before": run_dirs(before), "after": run_dirs(after)} for before, after in zip(befores, afters, strict=True)]
    selected: dict[Path, set[str]] = defaultdict(set)
    uses: Counter = Counter()
    for (_, _, job_name), runs in zip(cuts, sides_of, strict=True):
        for directory in runs["before"] + runs["after"]:
            selected[directory.resolve()].add(job_name)
            uses[directory.resolve()] += 1
    loaded: dict[Path, Run] = {}
    out = []
    for (name, package_dir, job_name), runs in zip(cuts, sides_of, strict=True):
        package = users.path_of.get(package_dir.strip("/")) or repo.import_path(package_dir.strip("/"))
        tip = main_tip(f"cut {name}", runs["before"] + runs["after"])
        sides, attempts, wal = {}, {}, {"before": [], "after": []}
        for side in ("before", "after"):
            times, job_times, attempts[side] = [], [], []
            for directory in runs[side]:
                key = directory.resolve()
                run = loaded.get(key)
                if run is None:
                    run = loaded[key] = Run(str(directory), repo, None, selected[key])
                uses[key] -= 1
                if not uses[key]:
                    del loaded[key]
                job = next((job for job in run.jobs if job.name == job_name), None)
                if job is None:
                    raise Failure(f"{directory} holds no job named {job_name}")
                if not job.measurable:
                    raise Failure(f"cut {name}: its {side} side's run {run.run_id} attempt {run.attempt}: "
                                  f"job {job.name} (id {job.id}) has {job.result}. "
                                  "A measured job must have status 'completed' and conclusion 'success'.")
                executions = [ex for ex in run.executions if ex.job is job and ex.package == package and ex.case is None]
                if not executions or any(ex.elapsed is None for ex in executions):
                    raise Failure(f"{directory}: job {job_name} holds no whole execution of {package_dir}")
                times.append(sum(ex.elapsed for ex in executions))
                job_times.append(job.runtime)
                attempts[side].append((directory, run.run_id, run.attempt, job.head_sha))
                if name in trials:
                    wal[side].append(wal_trial_run(run, job, package))
            sides[side] = (times, job_times)
        before_s, after_s = max(sides["before"][0]), max(sides["after"][0])
        verdict = "saves nothing" if after_s >= before_s else f"kept: saves {before_s - after_s:.2f} s"
        out.append({"name": name, "package": package_dir, "job": job_name, "tip": tip, "before": sides["before"][0],
                    "after": sides["after"][0], "before_s": before_s, "after_s": after_s,
                    "job_before_s": max(sides["before"][1]), "job_after_s": max(sides["after"][1]),
                    "verdict": verdict, "attempts": attempts, "wal_trial": name in trials, "wal": wal})
    return out


def unfinished_cut(cut: dict) -> list[str]:
    """What keeps a measured cut from being finished evidence, which check holds each cut to: each
    side is two distinct attempts of CI (two pairs of run id and attempt number) whose measured job
    names one head_sha, the plan's two runs of one commit; and, for a WAL trial, each run of each
    side holds its job's own service log unless its resolved workflow and job give it no Postgres
    service, and every window's server log (wal_trial_run). report reads a side of one run too, as a preview."""
    problems = []
    for side in ("before", "after"):
        where = f"cut {cut['name']}: its {side} side"
        runs = cut["attempts"][side]
        if len(runs) != 2:
            problems.append(f"{where} holds {len(runs)} run ({', '.join(str(run[0]) for run in runs)}), and a "
                            f"finished cut holds two attempts of one head")
            continue
        (dir_a, run_a, attempt_a, head_a), (dir_b, run_b, attempt_b, head_b) = runs
        if None in (run_a, attempt_a, run_b, attempt_b) or (run_a, attempt_a) == (run_b, attempt_b):
            problems.append(f"{where} holds no two distinct attempts: {dir_a} is run {run_a} attempt {attempt_a}, "
                            f"{dir_b} is run {run_b} attempt {attempt_b}")
        if not head_a or head_a != head_b:
            problems.append(f"{where}'s runs name no one head: {dir_a} {head_a}, {dir_b} {head_b}")
    if not cut["wal_trial"]:
        return problems
    for side in ("before", "after"):
        for record in cut["wal"][side]:
            where = f"cut {cut['name']}: its {side} side's {record['run']}"
            for server, value in record["totals"]:
                if isinstance(value, str):
                    problems.append(f"{where} lacks the own service log of {record['job']}"
                                    f"{' on ' + server if server else ''}: {value}")
            problems.extend(f"{where} lacks the server log of {window['gap']}" for window in record["windows"]
                            if window["gap"])
    return problems


def kept_cut_times(cuts: list[dict]) -> dict[str, float]:
    """The after time of the last kept cut on each job, to two decimals as the table of cuts
    shows it."""
    out = {}
    for cut in cuts:
        if cut["verdict"].startswith("kept"):
            out[cut["job"]] = r2(cut["job_after_s"])
    return out


# ----------------------------------------------------------------------------------- commands


def build_document(args: argparse.Namespace) -> tuple[Document, Model]:
    repo = Repo(args.repo)
    users = Users(args.users, repo)
    run = Run(args.into, repo, None)
    model = Model(run, users, repo, SecondAttempt(args.second, repo) if args.second else None)
    document = Document(model, args)
    document.build()
    return document, model


def report_command(args: argparse.Namespace) -> int:
    document, model = build_document(args)
    if model.run.run_id is not None and str(model.run.run_id) != str(args.run):
        raise Failure(f"--run {args.run} is not the run {args.into} holds ({model.run.run_id})")
    if args.detail:
        title = f"# Detail tables of the database cost of run {model.run.run_id}, attempt {model.run.attempt}"
        Path(args.detail).write_text("\n".join([title, ""] + document.detail_lines).rstrip("\n") + "\n", encoding="utf-8")
    sys.stdout.write(document.text())
    return 0


def parse_tables(text: str) -> dict[str, tuple[list[str], list[list[str]]]]:
    tables, title, lines = {}, None, text.split("\n")
    index = 0
    while index < len(lines):
        line = lines[index]
        if line.startswith("### "):
            title = line[4:].strip()
        elif line.startswith("| ") and title is not None and index + 1 < len(lines) and lines[index + 1].startswith("| ---"):
            columns = split_row(line)
            rows = []
            index += 2
            while index < len(lines) and lines[index].startswith("|"):
                rows.append(split_row(lines[index]))
                index += 1
            if len(rows) == 1 and rows[0][0] == "none" and all(cell == "" for cell in rows[0][1:]):
                rows = []
            tables[title] = (columns, rows)
            title = None
            continue
        index += 1
    return tables


def split_row(line: str) -> list[str]:
    cells = re.split(r"(?<!\\)\|", line.strip())[1:-1]
    return [cell.strip().replace("\\|", "|") for cell in cells]


def check_command(args: argparse.Namespace) -> int:
    try:
        text = Path(args.doc).read_text(encoding="utf-8")
        if args.detail:
            text += "\n" + Path(args.detail).read_text(encoding="utf-8")
    except OSError as error:
        raise Failure(f"--doc {args.doc} or --detail {args.detail} cannot be read: {error}") from error
    args.dispositions, args.carried = None, None
    found = parse_tables(text)
    # The dispositions come from elsewhere: S6's outcomes are reckoned again from those the document
    # holds, and from the cuts measured again from --cut's runs, as report measures them.
    args.document_dispositions = document_dispositions(found)
    document, model = build_document(args)
    failures = []
    if not model.unmeasured:
        for row in found.get("Jobs whose run is no measurement", ([], []))[1]:
            failures.append(f"table \"Jobs whose run is no measurement\": the document's row "
                            f"{' / '.join(row[:2])} is one the artifacts do not give")
    for table in document.tables:
        if table.title == "Carried costs":
            continue
        if table.title not in found:
            failures.append(f"the document has no table \"{table.title}\"")
            continue
        columns, rows = found[table.title]
        if columns != table.columns:
            failures.append(f"table \"{table.title}\": its columns are not {', '.join(table.columns)}")
            continue
        expected = {tuple(row[:table.key]): row for row in table.rows}
        held = {}
        for row in rows:
            if len(row) != len(table.columns):
                failures.append(f"table \"{table.title}\": the row {' / '.join(row[:table.key])} has {len(row)} cells")
                continue
            held[tuple(row[:table.key])] = row
        for key, row in held.items():
            if key not in expected:
                if table.title == "Cuts":
                    failures.append(f"table \"Cuts\": the document's cut {key[0]} has no evidence: check was given no "
                                    f"--cut {key[0]} <package> <job> with its --before and --after runs")
                else:
                    failures.append(f"table \"{table.title}\": the document's row {' / '.join(key)} is one the artifacts "
                                    f"do not give{named_job_note(table, key, model)}")
                continue
            for index, column in enumerate(table.columns):
                if column in table.human:
                    continue
                if row[index] != expected[key][index]:
                    failures.append(f"table \"{table.title}\", row {' / '.join(key)}: {column} is {row[index]!r} in the "
                                    f"document and {expected[key][index]!r} from the artifacts")
        for key in expected:
            if key not in held:
                failures.append(f"table \"{table.title}\": the document has no row {' / '.join(key)}")
        order = [tuple(row[:table.key]) for row in rows if tuple(row[:table.key]) in expected]
        want = [key for key in (tuple(row[:table.key]) for row in table.rows) if key in held]
        if len(order) != len(set(order)):
            failures.append(f"table \"{table.title}\": the document holds a row twice")
        elif order != want:
            first = next(i for i, (a, b) in enumerate(zip(order, want, strict=True)) if a != b)
            failures.append(f"table \"{table.title}\": its rows are out of order from {' / '.join(order[first])}, where "
                            f"the artifacts put {' / '.join(want[first])}")
    for cut in document.cut_results():
        failures.extend(unfinished_cut(cut))
    table_rows = found.get("Database cost by package and job", ([], []))[1]
    named = {row[0] for row in table_rows}
    ran = {model.users.dir_of[ex.package] for ex in model.user_executions if ex.case is None}
    for directory in model.users.dirs:
        if directory not in named:
            failures.append(f"package {directory} of {args.users} has no row in the table")
        if directory not in ran:
            failures.append(f"package {directory} of {args.users}: no job read ran it")
    failures.extend(sorted(set(model.problems)))
    for failure in failures:
        print(f"check: {failure}")
    if failures:
        print(f"check: {len(failures)} failures")
        return 1
    print(f"check: {args.doc} holds every figure of {args.into}, and the artifacts lack nothing it needs")
    return 0


def named_job_note(table: Table, key: tuple, model: Model) -> str:
    """Where a row the artifacts do not give names a job, whether the artifacts hold that job."""
    if "job" not in table.columns[:table.key]:
        return ""
    cell = key[table.columns.index("job")].split(" case ", 1)[0]
    names = {job.name for job in model.run.jobs} | {job.suite for job in model.run.jobs}
    return f" (the artifacts hold no job {cell})" if cell and not cell.startswith("not read") and cell not in names else ""


# Candidate fields use the CPU reader's UUID and loopback-port convention, plus the invalid ids a
# test builds from a generated UUID: its first group alone (a token of exactly 8 hex digits, with
# no letter, digit, `_` or `-` beside it) and the UUID with hex digits added to its last group.
# Unlike that reader, kept first requires same-head repeat evidence before replacing any field.
KEPT_ID = re.compile(
    f"(?P<uuid>{go_cpu_record.GENERATED_UUID.pattern})|"
    r"(?P<uuid_long>(?<![0-9a-fA-F])[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{13,}(?![0-9a-fA-F]))|"
    f"(?P<port>{go_cpu_record.GENERATED_PORT.pattern})|"
    r"(?P<hash>(?<![0-9a-fA-F])[0-9a-fA-F]{64}(?![0-9a-fA-F]))|"
    r"(?P<uuid_prefix>(?<![0-9A-Za-z_-])[0-9a-fA-F]{8}(?![0-9A-Za-z_-]))")


def kept_attempt(directory: Path, repo: Repo, package: str, job_name: str) -> dict:
    """Raw occurrence outcomes, kept apart by job and attempt. Count run/terminal events as
    go_cpu_record.test_executions does, without its unconditional name replacement: stable IDs
    must remain literal, and repeated names must not overwrite earlier occurrences. The jobs read
    are those of that name or suite that the attempt did not skip (a skipped job ran nothing); before
    any of their events is read, each must be a measurement (Job.measurable), or the attempt is refused."""
    _, jobs, _, run_id, attempt = read_attempt(directory, repo)
    measured = [job for job in jobs if job_name in (job.name, job.suite) and not job.skipped]
    for job in measured:
        if not job.measurable:
            raise Failure(f"{directory}: run {run_id} attempt {attempt}: job {job.name} (id {job.id}) has {job.result}. "
                          "A measured job must have status 'completed' and conclusion 'success'.")
    tests: dict[tuple[str, str], Counter] = defaultdict(Counter)
    heads, found = {}, False
    for job in measured:
        heads[job.name] = job.head_sha
        for path in sorted((directory / f"go-test-events-{job.id}").glob("*.jsonl")):
            active = set()
            try:
                for event in go_cpu_record.json_events(path):
                    if event.get("Package") != package:
                        continue
                    name, action = event.get("Test"), event.get("Action")
                    if action == "start" and not name:
                        found = True
                    if not name or action not in ("run", "pass", "fail", "skip"):
                        continue
                    outcomes = tests[job.name, name]
                    if action == "run":
                        outcomes["unfinished"] += 1
                        active.add(name)
                    else:
                        if name in active:
                            outcomes["unfinished"] -= 1
                            active.remove(name)
                        outcomes[action] += 1
            except OSError as error:
                raise Failure(f"{path} cannot be read: {error}") from error
    if not found:
        raise Failure(f"{directory} holds no execution of {package} in {job_name}")
    return {"directory": directory, "id": (run_id, attempt), "heads": heads, "tests": tests}


def kept_names(sides: list[list[dict]]) -> None:
    """Learn variable fields only within a side's distinct attempts at one head. A token present
    in every repeat of either head stays literal everywhere, even beside other, variable tokens
    of the same shape. Counts and outcomes survive replacement of variable tokens."""
    names = {}
    for attempts in sides:
        for sample in attempts:
            sample["variable"] = set()
            sample["fields"] = defaultdict(set)
            for job, name in sample["tests"]:
                if name not in names:
                    matches = tuple(KEPT_ID.finditer(name))
                    shape = KEPT_ID.sub(lambda m: f"<{m.lastgroup}>", name)
                    names[name] = (shape, matches)
                shape, matches = names[name]
                for index, match in enumerate(matches):
                    sample["fields"][job, shape, index].add(match[0])
    stable: dict[tuple, set[str]] = defaultdict(set)
    for attempts in sides:
        groups = defaultdict(dict)
        for sample in attempts:
            if None in sample["id"]:
                continue
            for job, head in sample["heads"].items():
                if isinstance(head, str) and re.fullmatch(r"[0-9a-f]{40}", head):
                    groups[job, head][sample["id"]] = sample
        for (job, _), repeated in groups.items():
            if len(repeated) < 2:
                continue
            samples = list(repeated.values())
            common = set.intersection(*(set(sample["fields"]) for sample in samples))
            for field in common:
                if field[0] != job:
                    continue
                values = [sample["fields"][field] for sample in samples]
                stable[field].update(set.intersection(*values))
                if any(value != values[0] for value in values[1:]):
                    for sample in samples:
                        sample["variable"].add(field)
    for attempts in sides:
        for sample in attempts:
            normalized: dict[tuple[str, str, tuple], Counter] = defaultdict(Counter)
            for (job, name), outcomes in sample["tests"].items():
                shape, matches = names[name]
                if not matches:
                    normalized[job, name, ()].update(outcomes)
                    continue
                parts, masked, end = [], [], 0
                for index, match in enumerate(matches):
                    field = (job, shape, index)
                    variable = field in sample["variable"] and match[0] not in stable[field]
                    if variable:
                        masked.append(index)
                    value = f"<{match.lastgroup}>" if variable else match[0]
                    parts.extend((name[end:match.start()], value))
                    end = match.end()
                parts.append(name[end:])
                # Literal "<uuid>" text is not the identity of a replaced UUID field.
                normalized[job, "".join(parts), tuple(masked)].update(outcomes)
            sample["tests"] = normalized


def kept_differences(before: dict, after: dict) -> list[str]:
    """Each before occurrence must retain its outcome; only extra passing occurrences are free."""
    def outcomes(counts):
        return ", ".join(result if count == 1 else f"{result} x{count}"
                         for result, count in sorted(counts.items()) if count) or "not run"

    lines = []
    for key in sorted(before.keys() | after.keys()):
        _, name, _ = key
        a, b = before.get(key, Counter()), after.get(key, Counter())
        count_a, count_b = sum(a.values()), sum(b.values())
        if count_b < count_a:
            counts = f" ({count_a} occurrences before, {count_b} after)" if count_a > 1 and count_b else ""
            lines.append(f"ran before and not after: {name}{counts}")
        extra, missing = b - a, a - b
        if extra["skip"]:
            lines.append(f"a new skip: {name}")
        elif any(result != "pass" for result in extra) or (count_b >= count_a and missing):
            lines.append(f"its result changed: {name}: {outcomes(a)} before, {outcomes(b)} after")
    return lines


def kept_command(args: argparse.Namespace) -> int:
    repo = Repo(args.repo)
    target = args.package.strip("/")
    package = target if "." in target.split("/", 1)[0] else repo.import_path(target)
    runs = {"before": run_dirs(args.before), "after": run_dirs(args.after)}
    tip = main_tip(f"{args.package} in {args.job}", runs["before"] + runs["after"])
    print(f"kept: every run of both sides merged its head into main tip {tip}")
    sides = [[kept_attempt(directory, repo, package, args.job) for directory in runs[side]]
             for side in ("before", "after")]
    kept_names(sides)
    failed = False
    for before in sides[0]:
        for after in sides[1]:
            lines = kept_differences(before["tests"], after["tests"])
            if lines:
                failed = True
                print(f"kept: comparing before {before['directory']} with after {after['directory']}")
                for line in lines:
                    print(f"kept: {line}")
    if failed:
        return 1
    count = max(sum(sum(outcomes.values()) for outcomes in sample["tests"].values()) for sample in sides[0])
    print(f"kept: {count} test and subtest occurrences of {args.package} in {args.job} retained their results "
          f"in every before/after attempt comparison")
    return 0


# ------------------------------------------------------------------------------------- collect


def rate_limited(text: str) -> bool:
    return bool(re.search(r"rate limit|HTTP 429", text, re.I))


def wait_for_reset() -> None:
    code, out, _ = go_cpu_record.gh(["api", "--include", "rate_limit"])
    reset = None
    if code == 0:
        found = re.search(rb"^x-ratelimit-reset:\s*(\d+)", out, re.I | re.M)
        if found:
            reset = int(found.group(1))
    now = time.time()
    time.sleep(reset - now + 1 if reset and reset > now else 60)


def gh_call(args: list[str]) -> tuple[int, bytes, str]:
    for _ in range(RATE_LIMIT_TRIES):
        code, out, err = go_cpu_record.gh(args)
        if code == 0 or not rate_limited(err):
            return code, out, err
        wait_for_reset()
    return code, out, err


def gh_api_json(endpoint: str) -> object:
    code, out, err = gh_call(["api", endpoint])
    if code != 0:
        raise Failure(f"gh api {endpoint} exited {code}: {go_cpu_record.last_line(err)}")
    try:
        return json.loads(out)
    except ValueError as error:
        raise Failure(f"gh api {endpoint} printed no JSON: {error}") from error


def collect_command(args: argparse.Namespace) -> int:
    repo = Repo(args.repo)
    into = Path(args.into)
    into.mkdir(parents=True, exist_ok=True)
    base = f"repos/{REPO}/actions/runs/{args.run}/attempts/{args.attempt}"
    meta = gh_api_json(base)
    if not isinstance(meta, dict):
        raise Failure(f"gh api {base} gave no run")
    (into / "run.json").write_text(json.dumps({field: meta.get(field) for field in RUN_FIELDS}) + "\n", encoding="utf-8")
    jobs, page = [], 1
    while True:
        endpoint = f"{base}/jobs?per_page={JOBS_PAGE}&page={page}"
        code, out, err = gh_call(["api", endpoint])
        if code != 0:
            raise Failure(f"gh api {endpoint} exited {code}: {go_cpu_record.last_line(err)}")
        try:
            payload = json.loads(out)
        except ValueError as error:
            raise Failure(f"gh api {endpoint} printed no JSON: {error}") from error
        batch = payload.get("jobs") if isinstance(payload, dict) else None
        total = payload.get("total_count") if isinstance(payload, dict) else None
        if not isinstance(batch, list) or not isinstance(total, int):
            raise Failure(f"gh api {endpoint} gave no jobs list and total_count")
        (into / f"jobs-page-{page}.json").write_bytes(out)
        jobs.extend(job for job in batch if isinstance(job, dict))
        if len(jobs) >= total:
            break
        if not batch:
            raise Failure(f"gh api {endpoint} gave no jobs, with {len(jobs)} of the attempt's {total} read")
        page += 1
    record: dict = {"run": args.run, "attempt": args.attempt, "jobs": {}}
    if not any(str(raw.get("name")) == CHANGES_JOB for raw in jobs):
        record["changes"] = f"none: the attempt has no job named {CHANGES_JOB}"
    for raw in jobs:
        job_id, name = raw.get("id"), str(raw.get("name"))
        entry: dict = {}
        record["jobs"][str(job_id)] = entry
        if raw.get("conclusion") == "skipped":
            entry["events"] = "none: the job was skipped"
            continue
        plan = JobPlan(repo, name)
        entry["events"] = download(args.run, f"go-test-events-{job_id}", into / f"go-test-events-{job_id}")
        if plan.suite == PI_LEGION_SUITE:
            entry["bun"] = download(args.run, f"bun-test-reports-{job_id}", into / f"bun-test-reports-{job_id}")
        if name == CHANGES_JOB or any(SKIP_HARNESS in str(step.get("run") or "") for step in plan.steps()):
            log, why = read_log_waiting(job_id)
            if log is None:
                entry["log"] = f"none: {why}"
            else:
                (into / f"job-{job_id}.log").write_text(log, encoding="utf-8")
                entry["log"] = "downloaded"
    (into / "collected.json").write_text(json.dumps(record, indent=1, sort_keys=True) + "\n", encoding="utf-8")
    fetched = sum(1 for entry in record["jobs"].values() if entry.get("events") == "downloaded")
    print(f"collect: run {args.run} attempt {args.attempt}: {len(jobs)} jobs, {fetched} go test events artifacts, "
          f"into {into}")
    return 0


def download(run: int, name: str, into: Path) -> str:
    code, _, err = gh_call(["run", "download", str(run), "-R", REPO, "-n", name, "-D", str(into)])
    if code == 0:
        return "downloaded"
    if go_cpu_record.NO_ARTIFACT in err:
        return f"none: no artifact {name}"
    last = go_cpu_record.last_line(err)
    if re.search(r"\bHTTP 5\d\d\b", last):
        # GitHub holds the artifact and will not serve it: the job is listed as read with no
        # events, and its packages are read from another attempt.
        return f"{REFUSED_DOWNLOAD}{name}: {last}"
    raise Failure(f"gh run download {run} -R {REPO} -n {name} exited {code}: {last}")


def read_log_waiting(job_id: int) -> tuple[str | None, str | None]:
    for _ in range(RATE_LIMIT_TRIES):
        log, why = go_cpu_record.read_log(job_id)
        if log is not None or not rate_limited(why or ""):
            return log, why
        wait_for_reset()
    return log, why


# ------------------------------------------------------------------------------------------ CLI


def positive(text: str) -> int:
    if not text.isdigit() or int(text) <= 0:
        raise argparse.ArgumentTypeError(f"{text!r} is no positive number")
    return int(text)


def parse(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(prog="database_cost.py", description="Read what the Go tests' databases cost in one CI run.")
    sub = parser.add_subparsers(dest="command", required=True)
    collect = sub.add_parser("collect")
    collect.add_argument("--run", type=positive, required=True)
    collect.add_argument("--attempt", type=positive, required=True)
    collect.add_argument("--into", required=True)
    collect.add_argument("--repo", default=".")
    report = sub.add_parser("report")
    report.add_argument("--into", required=True)
    report.add_argument("--users", required=True)
    report.add_argument("--run", type=positive, required=True)
    report.add_argument("--repo", default=".")
    report.add_argument("--second")
    report.add_argument("--dispositions")
    report.add_argument("--carried")
    report.add_argument("--detail")
    check = sub.add_parser("check")
    check.add_argument("--doc", required=True)
    check.add_argument("--users", required=True)
    check.add_argument("--into", required=True)
    check.add_argument("--repo", default=".")
    check.add_argument("--second")
    check.add_argument("--detail")
    for measured in (report, check):
        # Each cut and its runs, the i-th --cut taking the i-th --before and --after (measure_cuts).
        measured.add_argument("--cut", nargs=3, action="append", metavar=("NAME", "PACKAGE", "JOB"))
        measured.add_argument("--before", action="append")
        measured.add_argument("--after", action="append")
        # The cuts whose record is a WAL trial (measure_cuts, wal_trial_run), each named as its --cut is.
        measured.add_argument("--wal-trial", action="append", metavar="NAME")
    kept = sub.add_parser("kept")
    kept.add_argument("--before", required=True)
    kept.add_argument("--after", required=True)
    kept.add_argument("--package", required=True)
    kept.add_argument("--job", required=True)
    kept.add_argument("--repo", default=".")
    return parser.parse_args(argv)


COMMANDS = {"collect": collect_command, "report": report_command, "check": check_command, "kept": kept_command}


def main(argv: list[str]) -> int:
    args = parse(argv)
    try:
        return COMMANDS[args.command](args)
    except (Failure, go_cpu_record.Failure) as error:
        print(f"database_cost.py {args.command}: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
