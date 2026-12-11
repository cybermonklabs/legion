#!/usr/bin/env python3
"""Read what the databases of the Go tests cost in one CI run, write it as database-cost.md, and hold
that document to the run's artifacts.

    database_cost.py collect --run <id> --attempt <n> --into <dir> [--repo <dir>] [--log <job>]...
    database_cost.py report --into <dir> --users <users.txt> --run <id> [--repo <dir>] [--second <dir>]
        [--users-head <sha>] [--cut <name> <package> <job> --before <dir> --after <dir>]...
        [--full-users <source-head-sha> <full-users.txt>]...
        [--wal-trial <name>]... [--trial <name>]... [--dispositions <file>] [--carried <file>]
        [--detail <file>] > database-cost.md
    database_cost.py check --doc <file> --users <users.txt> --into <dir> [--repo <dir>] [--second <dir>]
        [--users-head <sha>] [--cut <name> <package> <job> --before <dir> --after <dir>]...
        [--full-users <source-head-sha> <full-users.txt>]...
        [--wal-trial <name>]... [--trial <name>]... [--detail <file>]
    database_cost.py kept --before <dir> --after <dir> --package <p> --job <j> [--repo <dir>]

The reader checks retained native records and current Bazel records.

`collect` reads run <id>'s attempt <n> of cybermonklabs/legion through gh and writes into <dir>:
the run, which `gh api repos/cybermonklabs/legion/actions/runs/<id>/attempts/<n>` gives, cut to
its id, name, event, head_sha, head_branch, run_attempt, status, conclusion and times, as
run.json; each page of 100
of its jobs as jobs-page-<p>.json (`.../runs/<id>/attempts/<n>/jobs?per_page=100&page=<p>`, as
GitHub sends it, until the pages hold the attempt's total_count), each job's go test events
artifact into go-test-events-<job id>/ (`gh run download <id> -R cybermonklabs/legion -n
go-test-events-<job id> -D <dir>/go-test-events-<job id>`), the historical bun test report of each job of
ci.yaml's pi-legion job into bun-test-reports-<job id>/ (artifact bun-test-reports-<job id>),
the source-bound Bazel leg artifacts into bazel-bep-<job>-<unit>-<leg>/ (whose BEP-named test.xml
supplies pi-legion's main Bun report when the historical artifact is absent),
and the log of the job named `changes`, of a retained native control job, and of each job a cache restore step of whose workflow
plan may have run, as the jobs page shows it (ran_restores: any the page does not show skipped; the
reading restore_rows takes, whose outcome is in that log alone), and of each job a --log names
besides (its jobs API name or its suite) as
job-<job id>.log, read with go_cpu_record.py's read_log (`gh api --allow-escape-sequences
.../actions/jobs/<job id>/logs`; gh refuses a log that holds escape sequences without the flag,
and the skip counter's does). A skipped job is asked for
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
  * users.txt, the output of .github/scripts/database-users.sh --rule: each line a package's
    directory and the rule that lists it, `deps`, `name` or `both`, and a line of any other shape
    an input error (exit 2) naming its number; the document names the SHA-256 of its bytes and the
    commit --users-head states it was made at (`not read` without one: the file names none), and
    check holds both to the file and the flag it is given;
  * optional --full-users <source-head-sha> <file> inputs, each an operator-provided complete
    database-users.sh --rule population, separate from the reporting cohort. The reader records
    their digests and stated provenance, not verified generation or completeness. Only a job
    whose recorded head matches an input can use it to establish a peer as a non-user; repeat
    the flag for different source heads. Without it, cohort absence proves nothing;
  * the bun test report of the pi-legion job, and the log of each job whose log the run holds: the
    skip counter's case lines, each job's checkout and its cache restores.

For Bazel, live/<row id>.jsonl is joined to cpu/<row id>.json by id, then to one BEP
testResult by unit, leg, target, configuration-specific test.xml, run, shard, attempt and window.
An omitted environment attempt stays null with its reason; only a unique BEP result resolves it.
The post-converted bazel-*.jsonl files are untimed coverage/result records, not timelines.
They are never counted beside their live copy.
Source metadata is exported from the run's exact Git object available through --repo.
Missing source, selection, expansion, target, BEP provenance, live Time, CPU, spans, counters or
upload evidence remains a named gap.
Cache-served test results are not fresh measurements.

The join. A binary is one row of class `test` (or `outside`, a test binary of a copy of the
tree, whose package is the path after the copy's packages/ or tools/). go test writes a
package's start event before it starts the binary and its terminal event after the binary ends,
so the row's window lies inside the package execution: the row's events are those of an
execution of its package (its cwd mapped to an import path by the go.mod above it at --repo),
in the job's event files, whose start is at or before the row's start and whose terminal event
(no Test; pass, fail or skip, with Elapsed) is at or after the row's end, within 1 ms. Where a
job runs two binaries of one package at once, more than one execution can enclose a row. Go
runs a top-level test only where -test.run admits it, so where the row's args hold -test.run
only the executions each of whose top-level tests that ran the pattern admits are kept
(run_patterns reads the pattern as Go's testing package does, and reads none that Go's regexp
and Python's re could read differently; a pattern that admits none of them keeps them all). Of
several left, the row's is the one that encloses it most tightly, with the least time before
the row's start and after its end; those within 1 ms of that cannot be told apart, and the
latest to start of them is taken. Rows left one execution are paired first, then the rest from
the tightest fit, so the order of the rows in the artifact decides no pairing, and a row whose
execution already holds a row is a lack (two rows in one execution). An execution is a start
event and the terminal event after it, each with its Time; one with no terminal is a binary with
no end. A row whose args hold -test.list lists tests and runs none: it is no execution; a row
with a parent (a wrapper below a test binary) is counted in its parent.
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

Checkpoint requests come from each ordered attrs.statements entry, never the helper's error or
attempts attribute. A successful file_copy CREATE requests two, wal_log zero; it opens a
lifetime even when migration or JIT later fails. Each successful DROP that ends that lifetime
requests one. A successful DROP of a named database with no current established lifetime in the
job, on its established server, requests 0 or 1, since dropdb's one return before its
RequestCheckpoint is IF EXISTS of a database that does not exist: it reads `0–1 (bound: a
successful drop of a name with no lifetime in the job)`. Here no lifetime means no current
established lifetime on that server, not that no CREATE was attempted; an earlier unknown-outcome
operation keeps its own gap. A successful DROP ends any lifetime of its name and establishes no
absence, since SQL that no span records may create the name again: a later successful DROP of it
with no recorded CREATE between reads the bound again. A DROP after a CREATE of its name refused at
the verified source site createdb-55006-source-in-use counts 0, since createdb raises 55006 only
after its duplicate-name check passed; that is the one absence the reader keeps, and the next
successful DROP of the name ends it. A CREATE refused at the verified source site
createdb-42P04-database-exists shows the name existed: it clears that absence, so a later
successful DROP of the name reads the bound, while a live lifetime stays live and its DROP counts
one. A 55006 or 42P04 SQLSTATE without its verified site is a gap, as every unverified failure is.
A count or sum that holds a bound reads as its labelled range, each reason named once
(`bound: straddling statements` too), and a gap in it still makes it a gap.
Renames carry lifetimes on the same established server. No Statement call is
not run, not a failed attempt. A failed statement is zero only when its exact recorded build
or explicitly mapped pinned image, SQLSTATE, file, routine and ereport START line match
database_cost_pg_sites.json. Missing outcomes, unknown strategies, builds or locations are gaps.
Historical successful envelopes remain readable; historical failed envelopes establish no zero.

A source-bound table beside it, database_cost_no_server.json, reviewed with it, gives five more
exact readings. First, a binary with no request evidence reads 0 requests when its entry shows
three things at the run's pin: its test binary links no testdbcost; its test files hold no
connection call (no Connect, sql.Open, pgx or pool call, and no call into a linked package beyond
constants and types), with two allowances whose entry binds each named function by hash at the
pin — a pgx function that only parses from the closed list pgx.ParseConfig, pgxpool.ParseConfig
and pgconn.ParseConfig (bound by its module's go.sum line), and a call into a function of a
linked package whose transitive reach, read and listed, holds no connection call, no statement and
no pool or connection constructor; and neither a package-level variable initializer nor an init
function of any package it links, with their transitive work, opens a connection or sends a
statement (initialization whose reach is unresolved keeps the entry a gap). The entry binds each
of its test files by SHA-256 (they must be the package's every _test.go file), every non-test .go
file of each linked repository package and each reached function body, and gives the reason in
words. No entry is admitted without these linked source bindings. Such a binary still needs its
wrapper observation and must have recorded no span; it then adds 0 to other binaries' requests on
every server, which name it:
`<requests>, with row
<id> at 0 (exact: database_cost_no_server.json <entry>, no server)`. Second, a drop span reads as
work on no server, with no request and no failed outcome, when its entry shows two things. The
first is that the span is tied to a named fake: by its own `writes` diagnostic naming a fake
Execer type, at a pin whose recorder writes it (tie `writes`, the recorder's code bound too), or by
a real (not a synctest bubble's virtual) time inside a named test's run window in the binary's go
test events while no other test of the binary ran (tie `window`: every occurrence of every test, as
its events give it, runs from its run event to its result, paused or not, and a test with an
occurrence that has no start, or whose occurrences overlap, makes no tie). The second is that the
type is declared in a _test.go file and makes no network call. The entry binds the type's body and
the body of each test that uses it by hash: every declaration of the package's test files that
names the type is bound, one of them is a test that constructs it (a composite literal whose own
type is the type, `T{` or `&T{`, never `[]T{`, `[]*T{` or `map[K]T{`), and beside the type's
methods and what they reach, each package-level const or var those bodies read is bound wherever it
is declared. Each statement of such a span reads the server `no server:
database_cost_no_server.json <entry>` and 0 requests and moves no lifetime; its seconds stay drop
seconds. A span that names its server, or a statement of which names a PostgreSQL source file that
a verified site names, is tied by no entry. Third, "server by variable": a span that names no
server, in a row of two or more service entries, where it would read `not read: ambiguous server`,
is on the service entry that a named environment variable gives, when its entry shows three things
at the run's pin. The first is that the helper that recorded the span takes its server from that
variable alone: the entry binds by hash each body that starts a span of a key it names (the key is
a string literal of that body), the function that reads the variable, the constant that names it,
and each function on the path from that read to the connection the span's statement runs on, and
none of those bodies reads any other environment variable (a Getenv or LookupEnv of anything but
the variable or its constant, or any Environ). The second is that a search of every .go file of the
repository at the pin, which the reader runs, finds no in-process setter of the variable in a
package the binary links: its hits (a Setenv( or Unsetenv( on a line that names the variable or its
constant, any Clearenv(, and a line that names either with the word Env, a child's environment) are
exactly those the entry rules out for that pin, each with its reason. The third is that the row's
environment names the variable: exactly one of its postgres entries lists it in its vars, on an
established instance. The entry names the test binaries it reads, and the span then reads that
entry's server, `service:<instance>`, as a span of a row with one service entry does. A span that
names its server or lies in an own-server window keeps that server, and every other case stays
ambiguous.
A selector-dependent span needs valid postgres_selector and an admitted source entry for its key, pin and binary, even when the chosen variable matches the sole service.
Missing is unrecorded, never unset; malformed, unsupported, contradicted and unmatched records stay ambiguous.
Unset, empty and named-empty choose the default variable; named-nonempty chooses its named variable.
There is no fallback on parse failure, and exactly one established same-execution service is required.
Selector-dependence discovery is separate from source admission; this validator proves no complete helper-chain discovery or independence by absence.
Exact historical direct-variable proofs remain unchanged.
Bindings cover the chooser, reader, constants, connection path, producer, joins, consumer, root test files and bound directories' non-test files.
The entry's test_binaries roots, never the current execution package, decide which test files enter compiled-context scans.
Dependency-only tests leave those scans, not existing bindings or the whole-pin key-site and setter searches.
Unknown roots, source or imports refuse.
Only chooser-package declarations are caller-containment roots, not hash-bound foreign generic helpers.
Their own reads and connection-field writes remain checked.
Per-pin origins are individually bound exported package functions recomputed from the actual reverse reference closure, wrappers included.
Only proven origins may have unbound chooser-package callers.
Complete signatures check nested input types and callback direction, not the connection ownership of an origin's result.
Every non-plumbing input has an ordered name/type account of its use and why it cannot select the URL or supply the operation connection.
Every key names its bound span-start body and chain-opened statement connection, with separate provenance for callback work and its own keys.
Unresolved flow, mutable escape, aliases, getters, constructors and cached connection history remain gaps.
Connection fields must be unexported, and root-test writes are checked.
Outside the chooser, only exported qualified identifiers through resolved chooser imports, and conservative exported-method references, enter containment.
Dot imports of bound packages and go:linkname refuse in the compiled scope, scanned conservatively over the pin's non-test superset.
Bound directories and selector-mention files retain every blank/dot-import refusal except exact standard-library `_ "embed"`.
The setter search still includes the default variable, selector, admitted selected variables and unresolved setters/function values.
Explicit server identity and established own-server windows keep precedence; only source facts are cached, never an execution's choice or service.
Caller-supplied or unresolved spans cannot use the sole-service shortcut.
Their classification reads emitter, wrapper and connection code in the actual compiled binary context.
A separate caller_variable_servers entry may prove an independent caller's constant, URL transformations, pool choice, aliases and captured cleanup connection.
It binds competing paths and matches each occurrence's package, exec_row, PID, kind, key and database.
Per-test mode also matches the full test; closed-wrapper mode proves every compiled caller without selecting a root test name.
An empty test is allowed only for a proved ownerless closed-wrapper operation.
Only variable_service on that occurrence's own execution row resolves a service; matching entries that disagree remain ambiguous.
No selected service or occurrence match is cached, and no caller entry is admitted.
Fourth, "unset job": a Go target of a package of
users.txt that a job runs with no test database and no wrapper, in a job that keeps no go test events,
reads its package's row of that job
from the Bazel result's test.xml, when an `unset_jobs` entry naming the job (its jobs API name) and
the target shows three things at the run's pin: the job's workflow sets none of the variables of the
pinned wrapper's PG_VARS, the binary's database helpers skip without them, and the binary starts no
PostgreSQL of its own. The entry binds by SHA-256 the job's workflow file and each test file and
helper body a reading cites (`files` and `bodies`), and gives the readings in words. The reader
checks the first itself too, from the job's plan at the run's pin: a job whose workflow env, job or
step (its env, run or with, a Bazel step's flags among them) names one of those variables, or that
has a Postgres service, refuses the entry, a lack that names the variable or the service. Where the
entry holds, each Bazel result of the target that is no cache hit gives its tests passed, failed
and skipped, the top-level cases of its test.xml by outcome (a <failure> or <error> child a
failure, a <skipped> child a skip, else a pass), its subtests, the cases whose name holds a `/`,
each name counted once, and its elapsed s, the BEP result's own attempt duration, or, where it
gives none, the span of the test.xml's suites from the earliest suite's timestamp to the latest
suite's end; its span, checkpoint and server figures, servers, database wall s, other binaries and
their requests and counter read windows are 0, and its server deltas are what a binary with no
server gives. A test.xml that is missing, does not parse, holds a suite whose counts are not its
cases, or whose failed cases disagree with the result's status (PASSED with a failure, FAILED with
none, or any other status) gives `not read: <reason>`, never 0, as a cache hit does. Such a row is
given only where an entry names a target of the package in the job, and each other target of the
package there reads `not read`, naming why: no entry for the job and target, an entry its plan
refuses, one that names no pin of the run, one whose bound hash differs (with its path), a cache
hit, or its test.xml. A job's missing go-test-events artifact is no lack where every result of
every Go target of a listed package it ran is read so, and the method names each job whose rows
come from a test.xml.
Fifth, "build owner": a create span that names no server, of a build that a rename turns into a
final name, is on the server of the test that owns that final name, when a `build_owners` entry
shows three things at the run's pin: the helper that made the build renames it to that final name
(the helper bodies bound by hash, holding the create and rename keys as string literals); in the
same binary, a test-owned span of that final name after the build's create establishes its server;
and no other server holds a database of that final name within the binary's run window (every
observation of that final name in the window, and any prior un-dropped lifetime of it in the job,
lies on that same server). The rename receives the same server so the build's lifetime moves to
the final name. Otherwise the create stays a gap. For a serverless renamed-build create, the
single-service fallback applies only when complete own-server coverage and timing prove that no
own server could host the create throughout its possible operation interval; otherwise this
reading must establish its server, or the create stays a gap.

An entry names each pin it holds at with the hashes of that pin's own source, and a run is checked
only against its own pin's: its jobs' head_sha. Its bound files, and the search, are read at that
pin alone, never at another: the pin's Git objects where the git repository at --repo holds its
commit, else the plain tree at --repo only where every run the invocation reads (--into, --second,
each --before and --after) has that one head_sha. So a caller passes as --repo a git repository
holding each pin's commit; one plain tree serves only an invocation whose runs are all of that
tree's pin, and an invocation that reads runs of two pins (a cut's two sides) with a plain tree gets
no reading from the table. An entry whose bound hash differs at the run's pin gives nothing, and
every case it does not name stays a gap.

Explicit span servers, unique own-server windows, a single established service (guarded for
serverless renamed-build creates by complete own-server coverage and timing), the third reading's
variable, or the fifth reading's build owner identify the server. Ambiguity never selects the
first service or a lifetime on another server.
Other binaries' requests are finite L–U: operations wholly inside the union window contribute
to L and U; edge-straddling operations only to U. Each physical statement counts once across
that union. Equal bounds are labelled exact. PostgreSQL records no internal request instant,
so a straddling operation cannot supply a point. Unknown relevant work remains a gap.
Raw server counter deltas and actual read_start/read_end windows are separate observations.
They are coalesced whole-server counters, never requests or time caused by one binary.
Counter windows that overlap are never added; the total stays not summed.

The server log during a binary is the same: the bytes between the WAL insertion positions
(wal_insert_lsn, a pg_lsn's text) of the two readings of one server, which the whole server wrote
in the binary's window, never the binary alone. It is listed for each server beside that count of
overlapping binaries and summed nowhere, the package rows and their total included. It is `not
read: <why>`, never 0, for readings that hold no position (written before the readers took it), a
position that is null (a server in recovery) or no pg_lsn, two readings of different runs of the
server (two instance ids), and an after position below the one before.

Each job's own service over its tests: pg-service-readings.py reads the servers the job's
variables name right before the job's first test and right after its last, so the two readings
span its test steps and none of its setup. Every server named on either side or in either record's
names is required on both sides. The figure is the bytes of log between its positions; a missing
name, a reading not taken, a missing pg-service/ file or an invalid record is `not read: <why>`.
Servers are joined by variable coverage and validated instance identity, never by first position.
The jobs listed are those whose workflow job has a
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

The document, in this order: Method and sources (the run, attempt, event, head, the users file's
SHA-256 and stated head, each read job's checkout where its log shows it, each read job's workload
and cache restores, the sources and what counts as what, the recorder's own cost, the database
users only build-tagged files make); the table
(API parallel phase rows first, then the legionfacts seed and dispatch/store migration tests,
then one row per package of users.txt and ci.yaml job that ran its
binary, its legs summed, then the total); the phase rows in detail; Executions (one line per
job, leg and binary) and their servers; what the artifacts lack; the suites over 8 minutes and
each database cost on their jobs over the bar, with the tests whose spans explain less than half
their elapsed; the cuts, with their whole-suite trials and each run's method facts; the carried
costs. A completed observation of no work is 0; missing
evidence is `not read: <reason>`, never 0.

The phases: (1) one row for each execution of internal/dispatch/api in envoy-go-race-api,
labelled by Bazel target then share, with no sum across their separate runners; a run before
the Bazel cutover keeps its single leg-3 row; (2) the seed spans of the tests of
internal/dispatch/legionfacts's plans_test.go that call its seed helper (read from that file at
--repo), with each test's own figure; (3) the top-level tests of internal/dispatch/store that
migrated a database they created, each test once and each second once, serial and parallel
apart, in each leg. The phase details list the API targets each share's saved workload reached;
an unreached target has no phase row, and a reached target without a completed, binary-running
execution or a share execution without a readable Bazel target is `not read: <why>`, never 0.

The suites: a job's time is its work (Job.work), from the start of its first step to the end of
its last step, as the jobs page gives them, its setup, compilation and teardown inside it and the
wait before its first step and the delay after its last outside it; with --second <dir>
(a directory of another attempt's jobs-page-*.json, as collect writes them), each job's time is
the slower of its run here and its run there, the job matched by its name. Only a run that is a
measurement, status `completed` and conclusion `success` (Job.measurable), with steps whose times
the page gives, gives a time: a job with no such run in either attempt is in no chain, the
document lists each job of the run and of the second attempt that was not skipped and whose run
is no measurement, with its status and conclusion, a fact of the run that decides no cut, and a
measurement of this run whose steps have no times is a lack. A suite's work path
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
decides, the time that decides is the job's after time at the last measured cut on it, with every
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
two of them (the run and its re-run). A side's time is the slower of its recorded runs, for the
package's binary elapsed in that job and for the job's work time. An ordinary diagnostic cut may
have one run per side. Record a cut with no timing run in prose as unmeasured, without measurement
flags or invented timing cells. Design trials still need two distinct attempts per side; only a
complete two-attempt observation supplies an after time to R2 work selection.
No timing figure awards merge permission. The two sides of a measured cut are pull requests
opened at one moment, so that each run tests its head merged with the same `main` tip: a run's
main tip is the first parent of the merge commit it checked out, the <base> of the `HEAD is now
at <sha> Merge <head> into <base>` line that actions/checkout prints in each job-*.log of the run
that shows a merge checkout (the changes job's, whose log collect always reads; a log collected
for a cache restore or a merge group's skip counter shows none and names no tip). The table of
cuts names the one main tip of each cut's runs. report and check fail, naming the cut, when no
log of a run shows such a line, the logs of one run name two tips, or the cut's runs name more
than one tip, each run listed with its tip.
Each selected job must be a measurement (Job.measurable: status `completed` and conclusion
`success`), including for an ordinary diagnostic comparison.
report and check refuse any other or missing value before they report a measurement.
The refusal names the cut, side, run, attempt, job, status and conclusion.
They refuse too, naming the attempt and the job, a selected job that lacks any evidence its own
steps and executions call for (job_evidence: the lacks check names, listed below, as one reading
serves report, check and the cuts), and one whose execution of the cut's package ran no binary
(cached, `[no test files]`, a failed build): only complete executions that ran their binary
give a cut its times.
A failed workflow or unrelated job, and another job's lacks, do not disqualify a successful
selected job.
Diagnostic reports without cuts still read failed and unfinished jobs.
Each attempt directory is read once, by its canonical path, however many cuts name it: its jobs
pages, and the artifacts of the jobs those cuts select there and of no other job (of every job,
where a whole-suite trial names it).
A cut's tests are required evidence: kept's comparison (kept_names, kept_differences) of each
before attempt with each after attempt over the cut's package in its job (for a whole-suite trial,
over each package of users.txt in each affected job, each test named after its package's
directory) must find nothing; a cut where it finds a lost occurrence, a new skip or failure or a
changed result is `not a measurement`, and check names each difference. A
new passing test is free.
`--trial <name>` declares the cut a whole-suite trial: a trial that changes every test database, as
the plan's WAL_LOG and tmpfs trials do. The reader takes that declaration as given, never proves it
from the change, and so takes every package of users.txt as affected: every job of the cut's runs
that ran one (trial_jobs) is affected, each measured as the cut's job is, over every such package,
and a job that ran with no artifact while another run shows it affected, or whose steps call for
evidence its run lacks, refuses the trial rather than leave the sum; each side's time of a job is
the slower of its work times (Job.work, its first step's start to its last step's end) on the
side's two runs. A side with other than two runs, a run with no measured run of an affected
job, or a job whose steps have no times refuses. The per-job figures and their sum are
diagnostic only; neither a positive saving nor a new 480 s crossing decides acceptance.
The cut's own package and job also give its row of Cuts.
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
again from those runs, each cut's package, job, main tip, times and evidence; a cut the document
holds with no --cut of its name fails as a cut with no evidence, and so does each side of a cut
that is not finished evidence: two distinct attempts of CI (each its run id and attempt number)
whose measured job names one head_sha, the plan's two runs of one commit (report measures a side
of one run too, as a preview), each difference of its tests (above), each fact of its runs'
method that is not read (a measured job's cache restore, the runner-minutes of a re-run's unread
jobs), and each run of each side of a WAL trial that lacks its log: an
applicable job figure, or a window of a binary of the cut's package, that is `not read`. The
dispositions and the carried costs, which come from elsewhere, are not compared: the S6 outcomes
are reckoned again from the dispositions the document itself holds and from the kept cuts
measured again. It also names, with --second, each job over the bar that holds database work and
whose run here, or whose run in the second attempt, is none or no measurement, whose line it
cannot read; and each lack of evidence: a binary with no
end; a line of an event file that is no event (a truncated file); a row no execution encloses (a
binary with no events); in a job that runs the wrapper, an execution that ran a test binary with
no row; each file or package execution a job's own steps that ran name and its artifact lacks,
and, for a job that ran such a step and whose artifact the run does not hold, that whole artifact
where the step may run a package of users.txt (a missing reading no other job stands in for)
(each `gotestsum --jsonfile
"$RUNNER_TEMP/go-test-events/<name>.jsonl" ... -- go test -json ... <packages>` line, and each
run of a script of SCRIPT_TABLE, read from the workflow at --repo and the step conclusions of
the jobs page; a step fed its packages by xargs names its file alone); each script a workflow
step runs that writes into go-test-events and that SCRIPT_TABLE lacks; each execution of a
deps-rule package with no span file; each `child` line whose copy left no file; each own
server lacking one before or one after reading; each test of plans_test.go's seed that ran with
no seed span; a pi-legion job with no result report or no kept-helper execution, including each
batch the source-bound rig inventory requires; and a retained native control case whose log
establishes a real go test but whose artifact holds no execution.
Current expected work comes from the pinned source's `bazel/bazel-select.sh units`,
the run's `bazel-reached` selection and each leg's saved `targets.txt`, never from terminal events.
The remaining native legs use `go_legs.py` and `.github/go-legs.yaml`.
Each required cache restore of a
job the document measures (whose go test events it reads) that is not read, whether or not the run
holds the job's log or collect asked for it. Each named job the
document names that the artifacts lack fails as a row the artifacts do not give.

The method. The document writes, from each attempt's run.json, jobs pages, workflow plan, events
and logs, never from fixed text: the run's event, head and attempt; each read job's workload,
the WORKLOAD variables its workflow, job or a step that ran sets, valued for the run's event as
GitHub evaluates their expressions, an operand after the one that decides a `||` or `&&` unread
(lane_value), and `not read` where a value that decides them, such as the job's inputs, is in no
record of the run;
each cache restore (restore_rows: an actions/cache restore, a setup-go whose cache input is not
false, or a local action whose steps the reader cannot read, an unknown) of each job it measures,
required, and of each other job whose log the run holds, read from its step's group of the log as
the pinned actions print it (CACHE_ACTIONS, SETUP_GO): an exact hit, a hit on a fallback key, a
miss, a miss that failed the step under fail-on-cache-miss, a lookup that restored nothing, `did
not run` only where the jobs page shows the step skipped or, for a step of a local action, where
the runner's `##[start-action …]`/`##[end-action …;outcome=skipped;…]` record of that step in the
log, taken in the log's order, has it skipped (a step either shows started, cancelled or not, is
read from its group), or `not read: <why>` where the log or the page shows no outcome; and,
for each run of each cut, its event and head, each measured job's workload, the tests and subtests
of the packages it measures that it ran to a result and its cache restores, and, for a whole re-run,
the jobs it ran that no cut reads there (whatever logs collect kept of them) and their
runner-minutes, by their work time.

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

Exit 2 is a usage error (a --users-head that is no commit among them), an unreadable input (a
users.txt line with no rule, runs of a cut, or of kept, that do not name one main tip among them,
or whose measured job is no measurement or lacks evidence, or whose execution ran no binary), or
a gh call that failed outright, with the reason on stderr. The standard library, PyYAML (which
ci_router_outputs.py, the expression reader, imports), gh, and git for a pinned run's source.
"""

import argparse
import ast
import atexit
import bisect
import calendar
import hashlib
import json
import math
import os
import posixpath
import re
import shlex
import subprocess
import sys
import time
import xml.etree.ElementTree as ElementTree
from collections import Counter, defaultdict
from pathlib import Path
from urllib.parse import urlsplit

# No __pycache__ beside the scripts this one loads: it writes nothing but collect's files.
sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_router_outputs  # noqa: E402
import go_cpu_record  # noqa: E402
import database_cost_bazel  # noqa: E402
import bun_test_record  # noqa: E402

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
# Frozen pre-K10/native metadata; current sources supply their wrapper's canonical PG_VARS.
DB_VARS = ("DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN", "DISPATCH_BENCH_DATABASE_URL")
RUN_FIELDS = ("id", "name", "event", "head_sha", "head_branch", "run_attempt", "status", "conclusion",
              "created_at", "run_started_at", "updated_at")
NOT_COLLECTED = "not collected"
REFUSED_DOWNLOAD = "none: GitHub refused the download of "
# The retained native decoder owns its historical control-harness spelling.
# Current jobs use the source-bound selector and go_legs contracts instead.
SKIP_HARNESS_PATH = go_cpu_record.SKIP_HARNESS
SKIP_HARNESS = posixpath.basename(SKIP_HARNESS_PATH)
# The checkout log of this job identifies the merge commit a run tested.
CHANGES_JOB = "changes"
PI_LEGION_SUITE = "pi-legion"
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
# of a retained pre-cutover run with no such attribute is a file copy, as every create of the helpers
# named strategy file_copy then, which each module's internal/textcheck held them to.
# A create span of a current-source run names its strategy from the SQL its emitter ran: with none,
# its requests are a gap, never the retained default.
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
    ".github/scripts/go-cpu.test.sh": {"writes": "rows under a RUNNER_TEMP of its own"},
    ".github/scripts/go-test-step-expansion.test.sh": {"writes": "nothing there: the name is fixture text"},
    ".github/scripts/go_cpu_record.test.sh": {"writes": "nothing there: it reads artifacts a stand-in gh serves"},
    ".github/scripts/race_memory.test.sh": {"writes": "events under a RUNNER_TEMP of its own"},
    ".github/scripts/database_cost.test.sh": {"writes": "nothing there: it reads artifacts a stand-in gh serves"},
    "packages/envoy/scripts/forced-order.test.sh": {"writes": "events under a RUNNER_TEMP of its own"},
    ".github/scripts/label-texts-kept.sh": {"writes": "nothing there: it reads whether the directory is there for each "
                                                      "batch label-texts.sh marked"},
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

# The rules .github/scripts/database-users.sh --rule gives a package: each line of users.txt names
# one, after its directory.
USER_RULES = ("deps", "name", "both")
# A commit, as --users-head states the one users.txt was made at.
SHA = re.compile(r"[0-9a-f]{40}")

# The cache restores a job's log shows, read only as each action's one pinned version prints them.
# actions/cache's src/restoreImpl.ts at 55cc8345 (which actions/cache/restore and actions/cache both
# run) prints RESTORED for a hit, and the step's key tells an exact hit from a hit on a restore key
# as its isExactKeyMatch does, ignoring case; LOOKED_UP for an entry found with lookup-only set, which
# restores nothing; CACHE_MISS for a miss; and for a miss with fail-on-cache-miss set, FAILED_MISS,
# the error that fails the step, before any CACHE_MISS. setup-go's src/cache-restore.ts at b7ad1dad,
# which restores only where its `cache` input is true (its default) and the cache service answers,
# passes its one key and no restore key, so its RESTORED is an exact hit, and prints SETUP_GO_MISS for
# a miss. A restore that prints none of these (the service unavailable, an event with no ref, a
# failure) has no outcome the reader reads, which is never a miss.
CACHE_ACTIONS = ("actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9",
                 "actions/cache@55cc8345863c7cc4c66a329aec7e433d2d1c52a9")
SETUP_GO = "actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e"
RESTORED = "Cache restored from key: "
LOOKED_UP = "Cache found and can be restored from key: "
CACHE_MISS = "Cache not found for input keys: "
FAILED_MISS = "Failed to restore cache entry. Exiting as fail-on-cache-miss is set. Input key: "
SETUP_GO_MISS = "Cache is not found"
# The line a job log starts each step's group with, before what the step runs or uses.
LOG_GROUP = "##[group]Run "
# The records the runner writes around each step of a local action (log_groups).
ACTION_START = "##[start-action "
ACTION_END = "##[end-action "
NO_RESTORE = "no restore step"
NO_JOB_LOG = "not read: the run holds no log of the job"

# The variables of a job's environment that set how much of a test's workload it runs, each with what
# it counts; an empty value leaves the count the Go source holds. A value's ${{ }} expressions are
# evaluated as GitHub evaluates them (Lane) over what the run's own records give.
WORKLOAD = (("LEGION_KEPT_PROPERTY_RUNS", "kept-property seeds"), ("LEGION_RUN_FUZZ_ITERS", "fuzz iterations"))
UNSET_WORKLOAD = "unset: the Go source's own count"

COLUMNS = (
    "tests passed", "tests failed", "tests skipped", "subtests",
    "clones from template", "clones from empty", "clone s", "background clones", "background clone s",
    "templates made", "template s",
    "seed s", "migration s", "scratch boot s", "tests that migrated their own database",
    "drops on a test's path", "drop s", "background drops", "background drop s",
    "checkpoints requested", "servers", "server num_done delta", "server num_requested delta",
    "server write ms", "server sync ms", "other binaries on the server",
    "other binaries' checkpoint requests", "counter read windows",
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
# What a server whose version has no num_done gives for it (Counters.NumDone is nil before 18).
NO_NUM_DONE = "not read: no num_done before PostgreSQL 18"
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
    try:
        return isinstance(value, (int, float)) and not isinstance(value, bool) and math.isfinite(value)
    except OverflowError:
        return False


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
        self._seeds: list[str] | None = None
        self.bazel = (self.root / "bazel/bazel-select.sh").is_file()
        self.origin_root = self.root
        self._source = None
        self._db_vars = None
        self._pinned: dict[str, "Repo"] = {}
        self.source_head: str | None = None
        # Whether each entry of NO_SERVER_FILE holds at a pin, by (pin, entry id, the check that reads it): bound
        # reads it once, and no check's answer stands for another's.
        self.bound_entries: dict[tuple[str, str, str], bool] = {}
        # Immutable source/grep facts only; none of these caches holds an execution's selector choice.
        self.pin_modules: dict[str, list[tuple[str, str]] | None] = {}
        self.go_sources: dict[str, list[str] | None] = {}
        self.grep_facts: dict[tuple, list[tuple[str, str]] | None] = {}
        self.selector_source: dict[str, set[str] | None] = {}
        self.string_sites: dict[tuple, list[tuple[str, int, int]] | None] = {}
        self.selector_emissions: dict[tuple[str, str], bool] = {}
        # Compiled source and caller-supplied classification, never occurrence matches or services.
        self.caller_contexts: dict[tuple[str, str], dict | None] = {}
        self.caller_spans: dict[tuple[str, str, str], str] = {}
        self.caller_strings: dict[str, "GoStrings"] = {}
        self.caller_files: dict[tuple[str, str], tuple | None] = {}
        self.caller_directories: dict[tuple[str, str], dict[bool, tuple | None]] = {}
        self.caller_emission_sites: dict[tuple[str, str], list[tuple] | None] = {}
        # The head_sha of every run the invocation reads (invocation_heads), None where it is not known:
        # pin_source reads the plain tree at --repo for a pin only where this is that pin alone.
        self.run_heads: set[str] | None = None


    def pinned(self, head: str | None) -> "Repo":
        """Pin through the original checkout; snapshots share its immutable-source cache."""
        if (not self.bazel and self.source_head is None) or (head is not None and self.source_head == head):
            return self
        if not isinstance(head, str) or not SHA.fullmatch(head):
            raise Failure("not read: no exact run source head")
        if head not in self._pinned:
            try:
                holder = database_cost_bazel.source_snapshot(self.origin_root, head)
            except (OSError, ValueError) as error:
                raise Failure(str(error)) from error
            source = Repo(holder.name)
            source.origin_root = self.origin_root
            source._pinned = self._pinned
            source._snapshot = holder
            source.source_head = head
            self._pinned[head] = source
        return self._pinned[head]

    def bazel_source(self):
        if self._source is None:
            self._source = database_cost_bazel.Source(self)
        return self._source

    @property
    def db_vars(self):
        if not self.bazel:
            return DB_VARS
        if self._db_vars is None:
            try:
                wrapper = database_cost_bazel.load_module(self.root / ".github/scripts/go-cpu-exec.py", "database_cost_wrapper")
            except (OSError, ImportError, ValueError) as error:
                raise Failure(f"not read: pinned wrapper PG_VARS unavailable ({type(error).__name__})") from error
            if hasattr(wrapper, "PG_VARS"):
                self._db_vars = wrapper.PG_VARS
            elif self.source_head is not None and getattr(getattr(self, "_snapshot", None), "pre_k10", False):
                self._db_vars = DB_VARS
            else:
                raise Failure("not read: pinned current wrapper has no canonical PG_VARS")
        return self._db_vars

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

    def action(self, uses: str) -> tuple[dict | None, str]:
        """The action.yml (or action.yaml) of the local action a step's `uses: ./<dir>` names, read
        from the tree at --repo, and an empty why; or None and why, where the tree holds neither, the
        file cannot be read, or it holds no mapping: the action's steps are then not known."""
        rel = posixpath.normpath(uses[2:])
        for name in ("action.yml", "action.yaml"):
            if (self.root / rel / name).is_file():
                try:
                    action = self.workflow(f"{rel}/{name}")
                except Failure as error:
                    return None, f"the local action {uses} cannot be read ({error})"
                if not action:
                    return None, f"the local action {uses} holds no mapping in {rel}/{name}"
                return action, ""
        return None, f"the tree at --repo holds no action.yml or action.yaml of the local action {uses}"

    def plans_seeds(self) -> list[str]:
        """plans_seed_tests of this tree, read once."""
        if self._seeds is None:
            self._seeds = plans_seed_tests(self)
        return self._seeds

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
        self.repo = repo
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

    @property
    def resolved(self) -> bool:
        """Whether the job's workflow and its job of that workflow are both found at --repo."""
        return self.workflow is not None and self.job_id is not None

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
        """Whether the job gives its tests a Postgres service or uses a server variable from its
        source's variable contract in its environment or steps."""
        if self.job.get("services"):
            return True
        return any(var in json.dumps(self.job) for var in self.repo.db_vars)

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

    def postgres_image(self, row: dict | None, key: str) -> str | None:
        """An exact image digest bound by the resolved plan and recorded variable coverage.
        Missing or conflicting endpoints, multiple Postgres services and unpinned images prove
        no build. A reading's unproduced service_image field is not a source binding."""
        if not self.resolved or row_service(row) != key:
            return None
        services = self.job.get("services")
        if not isinstance(services, dict) or any(not isinstance(value, dict) for value in services.values()):
            return None
        candidates = [(name, service) for name, service in services.items()
                      if any(word in f"{name} {service.get('image', '')}".lower() for word in POSTGRES_WORDS)]
        if len(candidates) != 1:
            return None
        name, service = candidates[0]
        image = service.get("image")
        metadata = self.repo.workflow(".github/ci-images.yaml")
        registry = metadata.get("registry")
        if not isinstance(image, str) or not isinstance(registry, str) or not image.startswith(registry + "@"):
            return None
        digest = image[len(registry) + 1:]
        if (not re.fullmatch(r"sha256:[0-9a-f]{64}", digest) or
                sum(isinstance(entry, dict) and entry.get("digest") == digest for entry in metadata.get("images") or []) != 1):
            return None
        environment = {}
        for holder in (self.repo.workflow(self.workflow), self.job):
            fields = holder.get("env") or {}
            if not isinstance(fields, dict):
                return None
            environment.update(fields)
        entry = row["postgres"][0]
        variables = entry.get("vars")
        if not isinstance(variables, list) or not variables or any(var not in self.repo.db_vars for var in variables):
            return None
        for variable in variables:
            values = [environment.get(variable)]
            for step in self.steps():
                fields = step.get("env") or {}
                if not isinstance(fields, dict):
                    return None
                if variable in fields:
                    values.append(fields[variable])
            for value in values:
                if not isinstance(value, str) or "${{" in value:
                    return None
                try:
                    url = urlsplit(value)
                    port = url.port or 5432
                except ValueError:
                    return None
                if url.scheme not in ("postgres", "postgresql") or url.query and any(
                        part.partition("=")[0] in ("host", "hostaddr", "port", "service") for part in url.query.split("&")):
                    return None
                if self.job.get("container"):
                    if url.hostname != name or port != 5432:
                        return None
                elif url.hostname not in ("localhost", "127.0.0.1", "::1") or f"{port}:5432" not in (service.get("ports") or []):
                    return None
        return digest


def api_step_of(job_steps: list[dict], step: dict) -> dict | None:
    """The jobs API's step for a workflow step with a name (its name, its `${{ }}` parts any text) or
    a run: (`Run <first line>`), or None where the jobs page shows none."""
    name = step.get("name")
    run = step.get("run")
    pattern = display_pattern(name) if isinstance(name, str) and name else None
    first = run.strip().split("\n", 1)[0].strip() if pattern is None and isinstance(run, str) else None
    for api_step in job_steps:
        api_name = str(api_step.get("name") or "")
        if pattern is not None:
            matched = pattern.match(api_name)
        elif first is not None:
            matched = api_name.startswith("Run ") and first.startswith(api_name[4:].rstrip(". ")[:60])
        else:
            matched = False
        if matched:
            return api_step
    return None


def step_ran(job_steps: list[dict], step: dict) -> bool:
    """Whether the jobs API shows the workflow step ran (success or failure)."""
    api_step = api_step_of(job_steps, step)
    return api_step is not None and api_step.get("conclusion") in ("success", "failure")


def shown_step(job_steps: list[dict], plan_steps: list[dict], step: dict) -> dict | None:
    """The jobs API's step for a workflow step: api_step_of's for a step with a name or a run:, and,
    for a step of a uses: alone, which the jobs API names `Run <uses>`, the API step of that name at
    the same place among the job's steps of those uses. None where the page shows none."""
    if step.get("name") or step.get("run"):
        return api_step_of(job_steps, step)
    uses = step.get("uses")
    same = [other for other in plan_steps if other.get("uses") == uses and not other.get("name") and not other.get("run")]
    place = next((index for index, other in enumerate(same) if other is step), None)
    shown = [api for api in job_steps if str(api.get("name") or "") == f"Run {uses}"]
    return shown[place] if place is not None and place < len(shown) else None


def step_state(job_steps: list[dict], plan_steps: list[dict], step: dict) -> str:
    """What the jobs page proves of a workflow step (shown_step): `skipped`, where it shows the step
    skipped, which ran nothing; `absent`, where it shows no step of it, which proves nothing; else
    `started`: it ran or may have, whatever its conclusion (a cancelled step can have done part of its
    work, and printed it to the log)."""
    api_step = shown_step(job_steps, plan_steps, step)
    if api_step is None:
        return "absent"
    return "skipped" if api_step.get("conclusion") == "skipped" else "started"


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
    """Read the kept helper's compile command, or the pinned native tree's script declaration."""
    helper = "packages/pi-legion/scripts/skill-scenarios/label-texts.sh"
    text = repo.text(helper)
    if text is not None:
        found = re.search(r"(?m)^\s*go test -c(?: -tags \S+)? -o \S+ (.+)$", text)
        if found:
            return [path for package in package_args(words(found[1])) or []
                    if (path := repo.import_path(posixpath.normpath(posixpath.join("packages/daemon", package))))]
    # A retained metadata-only tree predates the script capture. Its declaration is read
    # from that tree, without importing a retired router from the current checkout.
    for path in sorted((repo.root / ".github").glob("*/pi-legion.py")):
        text = repo.text(path.relative_to(repo.root).as_posix()) or ""
        found = re.search(r'(\w+),\s*\[([^\]]*)\],\s*mode="test"', text)
        if not found:
            continue
        for constants_file in sorted((repo.root / ".github/scripts").glob("*.py")):
            constants = dict(re.findall(r'^(\w+) = "([^"]+)"', constants_file.read_text(), re.M))
            module_dir = constants.get(found[1])
            if module_dir:
                return [path for package in re.findall(r'"([^"]+)"', found[2])
                        if (path := repo.import_path(posixpath.normpath(posixpath.join(module_dir, package))))]
    raise Failure(f"{helper}: no source-bound kept-helper package declaration")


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


# ------------------------------------------------------------------ a job's restores and workload


def restore_steps(repo: Repo, plan: JobPlan) -> list[dict] | None:
    """Each step of the job's workflow plan that restores a cache: an actions/cache restore, and a
    setup-go whose `cache` input is not false, among the job's steps and those of each local
    composite action a step uses, read from the tree at --repo. Each is the step, the job's step the
    jobs API names for it, its kind, and why its log is not read, where the reader knows no lines of
    its action's version or cannot tell its input. A local action whose steps the reader cannot know
    (the tree holds no action.yml or action.yaml of it, it cannot be read, it is no composite, or it
    uses itself again) is one entry of kind `local` that says why: it may restore a cache, so it is
    an unknown, never no restore. None where the plan is not resolved, so its steps are not known."""
    if not plan.resolved:
        return None
    out: list[dict] = []

    def visit(steps: list[dict], anchor: dict | None, seen: frozenset) -> None:
        for step in steps:
            uses = step.get("uses")
            if not isinstance(uses, str):
                continue
            entry = {"step": step, "api": anchor if anchor is not None else step, "uses": uses, "unread": None}
            inputs = step.get("with") if isinstance(step.get("with"), dict) else {}
            if uses.startswith(("actions/cache/restore@", "actions/cache@")):
                entry["kind"] = "cache"
                if uses not in CACHE_ACTIONS:
                    entry["unread"] = f"not read: the reader reads the lines of {' and '.join(CACHE_ACTIONS)} alone"
                out.append(entry)
            elif uses.startswith("actions/setup-go@"):
                cache = str(inputs.get("cache", "true")).strip()
                if cache.lower() == "false":
                    continue
                entry["kind"] = "setup-go"
                if cache.lower() != "true":
                    entry["unread"] = f"not read: its cache input {cache!r} is no value the reader evaluates"
                elif uses != SETUP_GO:
                    entry["unread"] = f"not read: the reader reads the lines of {SETUP_GO} alone"
                out.append(entry)
            elif uses.startswith("./"):
                if uses in seen:
                    why = f"the local action {uses} uses itself again"
                    inner = None
                else:
                    action, why = repo.action(uses)
                    runs = action.get("runs") if action is not None else None
                    inner = runs.get("steps") if isinstance(runs, dict) and runs.get("using") == "composite" else None
                    if action is not None and not isinstance(inner, list):
                        using = runs.get("using") if isinstance(runs, dict) else None
                        why = f"the local action {uses} runs {using!r}, no composite whose steps the reader reads"
                if isinstance(inner, list):
                    visit([one for one in inner if isinstance(one, dict)], entry["api"], seen | {uses})
                else:
                    entry["kind"] = "local"
                    entry["unread"] = f"not read: {why}, so whether it restores a cache is not known"
                    out.append(entry)

    visit(plan.steps(), None, frozenset())
    return out


def ran_restores(repo: Repo, plan: JobPlan, job_steps: list[dict]) -> bool:
    """Whether a restore step of the job's plan (restore_steps) may have run, as the jobs page shows
    it (step_state: any but `skipped`): its outcome is then in the job's log alone, which collect
    reads for it."""
    return any(step_state(job_steps, plan.steps(), entry["api"]) != "skipped" for entry in restore_steps(repo, plan) or [])


def log_groups(log: Path) -> tuple[list[dict], list[dict]]:
    """Each step's group of a job log as GitHub serves it, from its `##[group]Run <what>` line: what
    the step runs or uses, the inputs its `with:` lines print (a value that runs on over lines with no
    time of their own keeps them), and, for a step that uses an action, the lines after its
    `##[endgroup]` up to the next step's group. Beside them, each record the runner writes around a
    step of a local action: before the step, `##[start-action display=<display>;id=<scope>.<step>]`,
    its display the step's name, else `Run <what>`; after it, `##[end-action id=<the same>;outcome=…]`
    and more fields, with nothing between the two for a step it skipped. A record keeps its display,
    id, the group it runs under (the last group opened outside any record: the local action's own
    `##[group]Run ./<path>`), its outcome, None where the log holds no end of it, and the first group
    opened inside it. Both groups are indices, or None when missing.
    The log is read a line at a time, as read_spans reads a span file, so only the groups and the
    records stay in memory, never the log's text. It reads in text mode: UTF-8
    with replacement decoding, and a line ending at a \\n, a \\r\\n or a \\r. The text
    after the last line end is one line more, an empty one where the log ends at a line end or holds
    no text. A log that cannot be read to its end holds none of either."""
    groups: list[dict] = []
    records: list[dict] = []
    opened: list[dict] = []
    group: dict | None = None
    top: int | None = None
    inputs, name = False, None
    try:
        with log.open(encoding="utf-8", errors="replace") as lines:
            while True:
                raw = lines.readline()
                ended = raw.endswith("\n")
                if ended:
                    raw = raw[:-1]
                stamped = LOG_STAMP.match(raw) is not None
                line = LOG_STAMP.sub("", raw.replace("\x1b", "")).rstrip("\r")
                if line.startswith(ACTION_START) and line.endswith("]"):
                    display, sep, ident = line[len(ACTION_START):-1].rpartition(";id=")
                    if sep and display.startswith("display="):
                        record = {"display": display[len("display="):], "id": ident,
                                  "under": top, "outcome": None, "group": None}
                        records.append(record)
                        opened.append(record)
                elif line.startswith(ACTION_END) and line.endswith("]"):
                    fields = dict(part.split("=", 1) for part in line[len(ACTION_END):-1].split(";") if "=" in part)
                    closed = next((record for record in reversed(opened) if record["id"] == fields.get("id")), None)
                    if closed is not None:
                        closed["outcome"] = fields.get("outcome")
                        opened.remove(closed)
                if line.startswith(LOG_GROUP):
                    what = line[len(LOG_GROUP):].strip()
                    group = {"header": what, "with": {}, "lines": [], "open": True,
                             "keep": what.startswith("actions/"), "nested": bool(opened)}
                    groups.append(group)
                    inputs, name = False, None
                    if not opened:
                        top = len(groups) - 1
                    elif opened[-1]["group"] is None:
                        opened[-1]["group"] = len(groups) - 1
                elif group is not None and group["open"]:
                    if line.startswith("##[endgroup]"):
                        group["open"] = False
                    elif stamped and not line.startswith(" "):
                        inputs, name = line == "with:", None
                    elif inputs and stamped:
                        name, _, value = line.strip().partition(":")
                        group["with"][name] = value
                    elif inputs and name is not None:
                        group["with"][name] += "\n" + line
                elif group is not None and group["keep"]:
                    group["lines"].append(line)
                if not ended:
                    break
    except OSError:
        return [], []
    for group in groups:
        group["with"] = {key: value.strip() for key, value in group["with"].items()}
    return groups, records


def local_step_records(entries: list[dict], groups: list[dict], records: list[dict], states: dict) -> dict:
    """Match local-action restore entries to runner records, in source and log order.

    Each started local action needs one top-level group of its uses; repeated calls need the same
    number of groups, so a missing invocation cannot shift later records onto an earlier call.
    Within each invocation, take records whose display matches a restore entry (its name, with
    expressions matched as display_pattern does, else `Run <uses>`). Their count and order must
    agree with the entries before any skip is read. Missing or duplicate records give no match,
    never a skip inferred from the next step with the same display. Older logs keep group-only
    decoding. The result is keyed by entry identity, since one action definition may be used twice.
    """
    anchors = {}
    for entry in entries:
        anchor = entry["api"]
        if anchor is not entry["step"] and states[id(anchor)] == "started":
            anchors.setdefault(id(anchor), []).append(entry)
    calls = {}
    for anchor_entries in anchors.values():
        calls.setdefault(anchor_entries[0]["api"]["uses"], []).append(anchor_entries)
    matched = {}
    for uses, invocations in calls.items():
        roots = [index for index, group in enumerate(groups) if not group["nested"] and group["header"] == uses]
        if len(roots) != len(invocations):
            continue
        for root, invocation in zip(roots, invocations, strict=True):
            displays = [display_pattern(str(entry["step"].get("name") or f"Run {entry['uses']}"))
                        for entry in invocation]
            candidates = [record for record in records if record["under"] == root
                          and any(pattern.fullmatch(record["display"]) for pattern in displays)]
            if len(candidates) != len(invocation):
                continue
            if all(pattern.fullmatch(record["display"]) for pattern, record in zip(displays, candidates, strict=True)):
                matched.update((id(entry), record) for entry, record in zip(invocation, candidates, strict=True))
    return matched


def restore_outcome(entry: dict, group: dict) -> str:
    """What a restore's group of the log shows, as CACHE_ACTIONS and SETUP_GO print it."""
    key = group["with"].get("key", "")
    for line in group["lines"]:
        if line.startswith(RESTORED):
            matched = line[len(RESTORED):].strip()
            if entry["kind"] == "setup-go" or matched.casefold() == key.casefold():
                return f"exact hit: {matched}"
            return f"hit on a fallback key: {matched}"
        if entry["kind"] == "cache" and line.startswith(LOOKED_UP):
            return f"lookup only: an entry of {line[len(LOOKED_UP):].strip()} was found and not restored"
        if entry["kind"] == "cache" and line.startswith(CACHE_MISS):
            return "miss: no entry of its key or its restore keys"
        if entry["kind"] == "cache" and FAILED_MISS in line:
            return "miss, which failed the step: fail-on-cache-miss is set"
        if entry["kind"] == "setup-go" and line.strip() == SETUP_GO_MISS:
            return "miss: no entry of its key"
    return "not read: no restore line"


def restore_rows(repo: Repo, job: "Job") -> list[dict]:
    """Each restore's inputs and outcome, from its log group or its source configuration.

    A job step the jobs page shows skipped reads `did not run`. A local-action sub-step reads the
    same only when its matched runner record (local_step_records) says skipped and contains no
    group. Other records use their own group, regardless of outcome; success alone proves no hit
    or miss. A skipped record containing a group is contradictory and stays `not read`.
    Without records, keep group-only decoding. A missing job step, log, group or known action
    version stays `not read`; a resolved job with no restore gets one `no restore step` row.
    """
    entries = restore_steps(repo, job.plan)
    if entries is None:
        return [{"step": "", "key": "", "restore keys": "", "fail on miss": "",
                 "outcome": "not read: its workflow job is not resolved"}]
    if not entries:
        return [{"step": "none", "key": "", "restore keys": "", "fail on miss": "", "outcome": NO_RESTORE}]
    groups, records = log_groups(job.log) if job.log is not None else (None, [])
    plan_steps = job.plan.steps()
    states = {id(entry["api"]): step_state(job.steps, plan_steps, entry["api"]) for entry in entries}
    local_records = local_step_records(entries, groups or [], records, states)
    used: set[int] = set()
    labels: Counter = Counter()
    rows = []
    for entry in entries:
        step = entry["step"]
        inputs = step.get("with") if isinstance(step.get("with"), dict) else {}
        label = str(step.get("name") or entry["uses"])
        labels[label] += 1
        if labels[label] > 1:
            label += f" ({labels[label]})"
        cache = entry["kind"] == "cache"
        template = str(inputs.get("key") or "")
        row = {"step": label,
               "key": template if cache else "setup-go's own" if entry["kind"] == "setup-go" else "",
               "restore keys": str(inputs.get("restore-keys") or "") if cache else "",
               "fail on miss": str(inputs.get("fail-on-cache-miss") or "false") if cache else ""}
        state = states[id(entry["api"])]
        if state == "skipped":
            row["outcome"] = "did not run"
        elif state == "absent":
            row["outcome"] = "not read: the jobs page shows no step of it"
        elif entry["unread"]:
            row["outcome"] = entry["unread"]
        elif groups is None:
            row["outcome"] = NO_JOB_LOG + (f" ({job.log_status[len('none: '):]})"
                                           if job.log_status and job.log_status.startswith("none: ") else "")
        else:
            pattern = display_pattern(template)
            fitting = [index for index, group in enumerate(groups) if index not in used
                       and group["header"] == entry["uses"]
                       and (not cache or not template or pattern.match(group["with"].get("key", "")))]
            record = local_records.get(id(entry))
            if record is None:
                found = fitting[0] if fitting else None
            else:
                found = record["group"] if record["group"] in fitting else None
            if record is not None and record["outcome"] == "skipped":
                row["outcome"] = ("did not run" if record["group"] is None else
                                  "not read: the runner's record has the step skipped and holds a group of the log")
            elif found is None:
                row["outcome"] = "not read: the job's log holds no group of the step"
            else:
                used.add(found)
                group = groups[found]
                if cache:
                    row["key"] = group["with"].get("key", template)
                    row["restore keys"] = ", ".join(part for part in group["with"].get("restore-keys", "").split("\n") if part)
                    row["fail on miss"] = group["with"].get("fail-on-cache-miss", row["fail on miss"])
                row["outcome"] = restore_outcome(entry, group)
        rows.append(row)
    return rows


def restore_gap(row: dict) -> str:
    """A restore row whose outcome is not read, as a lack names it."""
    what = f"the cache restore of step {row['step']}" if row["step"] else "its cache restores"
    return f"{what}: {row['outcome']}"


class Lane(ci_router_outputs.Evaluator):
    """The router's evaluator over a run's recorded context, with GitHub's short circuit: the
    operand after a `||` whose left is truthy, or after a `&&` whose left is falsy, is parsed and
    never read, as actions/runner's Or and And stop at the operand that decides
    (src/Sdk/Expressions/Sdk/Operators/Or.cs and And.cs). The router's own reads every operand,
    so a value the run's records do not give, on a side that cannot change the result, would
    refuse it. A repository variable is not known here, where the router reads one as unset."""

    def __init__(self, context):
        super().__init__(context)
        self.skipping = 0

    def either(self):
        left = self.both()
        while self.peek() == "||":
            self.take()
            if ci_router_outputs.truthy(left):
                self.skip(self.both)
            else:
                left = self.both()
        return left

    def both(self):
        left = self.compare()
        while self.peek() == "&&":
            self.take()
            if ci_router_outputs.truthy(left):
                left = self.compare()
            else:
                self.skip(self.compare)
        return left

    def skip(self, operand):
        self.skipping += 1
        try:
            operand()
        finally:
            self.skipping -= 1

    def lookup(self, path):
        if self.skipping:
            return None
        if path.split(".", 1)[0].lower() == "vars":
            raise ci_router_outputs.Unresolved("no record of the run gives the repository's variables")
        return super().lookup(path)

    def call(self, function):
        if not self.skipping:
            return super().call(function)
        self.take("(")
        if self.peek() != ")":
            self.either()
            while self.peek() == ",":
                self.take()
                self.either()
        self.take(")")
        return None


def lane_value(value: object, event: object) -> str:
    """A workload variable's value for the run: its text, the value its ${{ }} expressions take
    (Lane) where the run's event (run.json) is all they read of the run that decides them, or
    UNSET_WORKLOAD for an empty one; `not read: <why>` where a value that decides them, the job's
    inputs among them, is not recorded, or where the router's evaluator reads no such expression."""
    text = str(value).strip()
    if "${{" not in text:
        return text or UNSET_WORKLOAD
    github = ({"event_name": event} if isinstance(event, str) and event
              else ci_router_outputs.Unknown("no run.json gives the run's event"))
    inputs = ci_router_outputs.Unknown("the value depends on the job's inputs, which no record of the run gives")
    try:
        chosen = ci_router_outputs.text_of(ci_router_outputs.interpolate(text, Lane({"github": github, "inputs": inputs})))
    except ci_router_outputs.Unresolved as error:
        return f"not read: {error}: {text}"
    except ci_router_outputs.Refused as error:
        return f"not read: the reader evaluates no expression of this form: {text} ({error})"
    return chosen or UNSET_WORKLOAD


def workload(repo: Repo, job: "Job", event: object) -> list[tuple[str, str, str]] | None:
    """Each WORKLOAD variable the job's workflow or job sets, and each one a step of it that ran
    sets: (the variable, or the variable in that step, what it counts, its value for the run's event,
    lane_value). None where the job's plan is not resolved."""
    plan = job.plan
    if not plan.resolved:
        return None
    workflow_env = repo.workflow(plan.workflow).get("env")
    job_env = plan.job.get("env")
    envs = [env for env in (job_env, workflow_env) if isinstance(env, dict)]
    out = []
    for variable, counts in WORKLOAD:
        holder = next((env for env in envs if variable in env), None)
        if holder is not None:
            out.append((variable, counts, lane_value(holder[variable], event)))
        for step in plan.steps():
            env = step.get("env")
            if isinstance(env, dict) and variable in env and step_ran(job.steps, step):
                where = step.get("name") or str(step.get("run") or step.get("uses") or "").strip().split("\n", 1)[0]
                out.append((f"{variable} in step \"{where}\"", counts, lane_value(env[variable], event)))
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
        # The job's work (Job.work): from its first step's start to its last step's end, as the jobs
        # page gives them; its own started_at and completed_at, which hold the wait for a runner and
        # the delay after its last step, time nothing. Each step that was not skipped needs both
        # times: a step that ran with no start or no end holds work no time observed, so the job's
        # interval is not read at all, never taken from its other steps. A skipped step needs none.
        executed = [step for step in self.steps if step.get("conclusion") != "skipped"]
        times = [(parse_time(step.get("started_at")), parse_time(step.get("completed_at"))) for step in executed]
        self.untimed_steps = [str(step.get("name") or f"number {step.get('number')}")
                              for step, (start, end) in zip(executed, times, strict=True) if start is None or end is None]
        timed = times if times and not self.untimed_steps else []
        self.work_started = min(start for start, _ in timed) if timed else None
        self.work_ended = max(end for _, end in timed) if timed else None
        self.run_attempt = raw.get("run_attempt")
        self.ran = self.conclusion not in ("skipped", None) and parse_time(raw.get("started_at")) is not None
        self.artifact: Path | None = None
        self.events_status = NOT_COLLECTED
        self.bun: Path | None = None
        # pg-service-readings.py's two readings of the job's own service, by phase: its record,
        # None where the artifact holds none, or why the file is no reading (read_service_readings).
        self.service: dict[str, dict | str | None] = {}
        self.log: Path | None = None
        # What collected.json says of the job's log: `downloaded`, `none: <why>`, or None where
        # collect asked for none or the run holds no collected.json.
        self.log_status: str | None = None
        self.head_sha = raw.get("head_sha")
        # The template databases and corpus templates its spans name (template_databases).
        self.templates: set[str] = set()
        self.corpora: set[str] = set()

    @property
    def work(self) -> float | None:
        """The job's work time, the one time every reader of a job's time takes (Model.bar,
        SecondAttempt.runtime, measure_cuts, unread_work): from the start of its first step to the end
        of its last step, its setup, compilation and teardown inside it, and the wait before its first
        step and the delay after its last outside it. None where the jobs page gives it no step that
        ran, or gives a step that ran no start or no end (no_work names it): no job time, no time of
        its other steps and no 0 stands in for it."""
        if self.work_started is None or self.work_ended is None or self.work_ended < self.work_started:
            return None
        return float(self.work_ended - self.work_started)

    @property
    def no_work(self) -> str:
        """Why work gives the job no time."""
        if self.untimed_steps:
            steps = ", ".join(self.untimed_steps)
            which = f"its step {steps}, which was" if len(self.untimed_steps) == 1 else f"its steps {steps}, which were"
            return f"the jobs page gives no start or no end of {which} not skipped, so its work time is not read"
        return "the jobs page gives it no step that was not skipped, so its work time is not read"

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
        # Each test's entry: whether it ran and paused, its last result, elapsed and end, and its
        # occurrences, counted as kept_attempt counts them (a run that reaches no terminal event is
        # `unfinished`), so a name that runs twice keeps both. Its runs keep each occurrence's start (its
        # run event's Time) and end (its result's), None where the events give none.
        self.tests: dict[str, dict] = {}
        self.running: set[str] = set()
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
        # Each physical statement, in recorder order, with one shared request attribution.
        self.operations: list[dict] = []
        self.operation_hull: tuple[float, float] | None = None
        self.bazel: dict | None = None
        self.timeline_gap: str | None = None

    @property
    def ran_binary(self) -> bool:
        return not (self.failed_build or self.no_tests or self.cached)

    @property
    def no_binary(self) -> str | None:
        """Why the execution ran no test binary, and so gives no time (ran_binary): None where it ran one."""
        if self.cached:
            return "is cached"
        if self.no_tests:
            return "has no test files"
        if self.failed_build:
            return "did not build"
        return None

    @property
    def label(self) -> str:
        if self.row:
            return f"row {self.row['id']}"
        return f"{self.file} at {self.start:.3f}"


def read_event_file(job: Job, path: Path, rel: str, case: str | None,
                    live: bool = False) -> tuple[list[Execution], list[str]]:
    """Read timed executions; an untimed replay never supplies a live measurement window."""
    executions, problems = [], []
    open_ones: dict[str, Execution] = {}
    seen = set()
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
                if live:
                    digest = hashlib.sha256(raw).digest()
                    if digest in seen:
                        problems.append(f"{job.name}: not read: duplicate live event in {rel} record {number_}")
                    seen.add(digest)
                    if moment is None:
                        reason = f"not read: missing live Time in {rel} record {number_} ({action} {test or package})"
                        problems.append(f"{job.name}: {reason}")
                        if package in open_ones:
                            open_ones[package].timeline_gap = reason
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
                                                              "elapsed": None, "start": None, "end": None, "occurrences": Counter(),
                                                              "runs": []})
                    if action == "run":
                        entry["ran"] = True
                        entry["start"] = moment
                        entry["occurrences"]["unfinished"] += 1
                        entry["runs"].append([moment, None])
                        execution.running.add(test)
                    elif action == "pause":
                        entry["paused"] = True
                    elif action == "cont" and "/" not in test:
                        if execution.first_cont is None and moment is not None:
                            execution.first_cont = moment
                    elif action in ("pass", "fail", "skip"):
                        entry["result"], entry["end"] = action, moment
                        entry["elapsed"] = event.get("Elapsed") if number(event.get("Elapsed")) else None
                        if test in execution.running:
                            entry["occurrences"]["unfinished"] -= 1
                            entry["runs"][-1][1] = moment
                            execution.running.discard(test)
                        else:
                            entry["runs"].append([None, moment])
                        entry["occurrences"][action] += 1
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
    text. It reads in text mode, as go_cpu_record.json_events reads events: UTF-8 with replacement
    decoding, and a record ending at a \\n, a \\r\\n or a \\r. A file that cannot be read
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
                        span["_line"] = number_
                        span["_identity"] = (rel, span.get("pid"), number_)
                        span["_index"] = len(spans) + len(kept)
                        span.setdefault("seconds", 0)
                        if not number(span["seconds"]) or span["seconds"] < 0:
                            lacks.append(f"{rel} record {number_}: invalid span seconds")
                            span["seconds"] = 0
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
        """The job's work time in this attempt (Job.work), or None where the attempt holds no run of
        it that is a measurement (Job.measurable) whose steps have times; no_time says why."""
        job = self.jobs.get(name)
        if job is None or not job.measurable or not job.ran:
            return None
        return job.work

    def no_time(self, name: str) -> str:
        """Why runtime gives the job no time: the attempt holds no run of it, the run it holds is no
        measurement, named by its status and conclusion, or its steps have no times."""
        job = self.jobs.get(name)
        if job is not None and not job.measurable:
            return f"the second attempt holds no successful run of it: its run there has {job.result}"
        if job is not None and job.ran and job.work is None:
            return f"in the second attempt {job.no_work}"
        return "the second attempt holds no run of it"


# The regexp syntax that Go's regexp and Python's re with re.ASCII read alike: word characters and
# the ASCII punctuation that is no metacharacter of either, `.`, `^`, `$`, `|`, plain and `(?:`
# groups, a `*`, `+` or `?` with at most one lazy `?` after it, and a backslash before ASCII
# punctuation or one of dDwWbB. The rest is not read: a class, a count in braces, a flag or other
# `(?` group, a backreference, `\pL`, `\z`, a possessive `*+`, white space (which Go's testing
# package rewrites to `_`).
GO_PORTABLE_RE = re.compile(r"(?:\w|[!\"#%&',\-/:;<=>@`~]|\\[dDwWbB!-/:-@\[-`{-~]|[.^$|)]|\((?!\?)|\(\?:"
                            r"|[*+?]\??(?![*+?]))*")


def run_patterns(args: list[str]) -> list[re.Pattern] | None:
    """The regexps by which a binary's -test.run admits a top-level test, read as Go's testing
    package reads the flag (its match.go): the pattern is split at each `|` and each `/` outside
    brackets and parentheses, and a top-level name is admitted where the first element of one of
    its alternatives matches it, unanchored, as regexp.MatchString matches. None where the args
    hold no -test.run, or where the reader cannot read it as Go does: a first element not of the
    syntax both engines read alike (GO_PORTABLE_RE), or one Python cannot compile."""
    pattern = go_cpu_record.test_run_arg(args)
    if pattern == "-":
        return None
    firsts, first, brackets, parens, i = [], None, 0, 0, 0
    while i < len(pattern):
        char = pattern[i]
        if char == "[":
            brackets += 1
        elif char == "]":
            brackets = max(brackets - 1, 0)
        elif char == "(" and not brackets:
            parens += 1
        elif char == ")" and not brackets:
            parens -= 1
        elif char == "\\":
            i += 1
        elif char in "/|" and not brackets and not parens:
            first = pattern[:i] if first is None else first
            if char == "|":
                firsts.append(first)
                first = None
            pattern, i = pattern[i + 1:], 0
            continue
        i += 1
    firsts.append(pattern if first is None else first)
    if not all(GO_PORTABLE_RE.fullmatch(first) for first in firsts):
        return None
    try:
        return [re.compile(first, re.ASCII) for first in firsts]
    except re.error:
        return None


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
        # What loading and joining each job's artifact found it lacks, by job id (job_evidence).
        self.lacks: dict[int, list[str]] = defaultdict(list)
        # The jobs with no go test events whose every Go target of a listed package is read from its Bazel
        # test.xml (unset_reads), whose missing artifact is so no lack (database_cost_bazel's job_gaps).
        self.test_xml_jobs: set[int] = set()
        self.collected = read_json(self.into / "collected.json") if (self.into / "collected.json").is_file() else None
        metadata = read_json(self.into / "run.json") if (self.into / "run.json").is_file() else {}
        repo = repo.pinned(metadata.get("head_sha"))
        self.repo = repo
        self.selected = selected
        self.meta, self.jobs, self.total_jobs, self.run_id, self.attempt = read_attempt(self.into, repo)
        self.executions: list[Execution] = []
        self.rows: dict[int, list[tuple[str, dict]]] = {}
        self.spans: dict[int, list[dict]] = {}
        self.cases: dict[int, dict[str, list[Execution]]] = {}
        self.case_dirs: dict[int, set[str]] = {}
        self.recorder = {"readings": 0, "read_s": 0.0, "span_lines": 0}
        self.bazel = database_cost_bazel.Evidence(self, sys.modules[__name__]) if repo.bazel else None
        if self.bazel is not None:
            for job in self.jobs:
                if job.head_sha != self.meta.get("head_sha"):
                    self.lacks[job.id].append(f"{job.name}: not read: job source identity differs from run.json")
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
                self.lacks[job.id].append(f"{job.name}: collected.json says its artifact was downloaded and "
                                          f"go-test-events-{job.id}/ is not there")
            elif isinstance(status, str) and status.startswith(REFUSED_DOWNLOAD):
                # A refused artifact is no reading: the job's packages are measured only from a
                # run of the job whose artifact GitHub served.
                self.lacks[job.id].append(f"{job.name}: {status[len('none: '):]}; this run holds no reading of the job")
        bun = self.into / f"bun-test-reports-{job.id}"
        job.bun = bun if bun.is_dir() else None
        if job.bun is None and self.bazel is not None and job.suite == PI_LEGION_SUITE and job.ran:
            report, problems = self.bazel.bun_report(job, RIG_TEST)
            self.lacks[job.id].extend(problems)
            if report is not None:
                path, directory, result = report
                rows, failed, why = bun_test_record.read_report(path, "test.xml")
                if why is None and failed:
                    why = "; ".join(failed)
                if why is None:
                    failures = any(row["status"] == "fail" for row in rows)
                    if result.get("status") not in ("PASSED", "FAILED") or (result["status"] == "PASSED") == failures:
                        why = "the Bun XML outcomes disagree with its BEP result"
                    elif any(sum(row["file"] == posixpath.relpath(RIG_TEST, directory)
                                 and row["name"].split(" > ")[-1] == batch["test"] for row in rows) != 1
                             for batch in RIG_BATCHES):
                        why = "the Bun XML has missing or ambiguous source rig rows"
                if why is None:
                    job.bun = path
                else:
                    self.lacks[job.id].append(f"{job.name}: not read: Bun report: {why}")
        log = self.into / f"job-{job.id}.log"
        job.log = log if log.is_file() else None
        status = record.get("log")
        job.log_status = status if isinstance(status, str) else None
        if job.artifact is None:
            return
        rows, _ = go_cpu_record.read_rows(str(job.artifact / "cpu"))
        job.service = read_service_readings(job.artifact)
        self.rows[job.id] = rows
        spans, _, span_problems = read_spans(job.artifact, job.artifact)
        self.spans[job.id] = spans
        self.lacks[job.id].extend(f"{job.name}: {problem}" for problem in span_problems)
        self.recorder["span_lines"] += len(spans)
        for _, row in rows:
            for entry in row.get("postgres") or []:
                if isinstance(entry, dict) and number(entry.get("read_s")):
                    self.recorder["readings"] += 1
                    self.recorder["read_s"] += entry["read_s"]
        files = sorted(path for path in job.artifact.glob("*.jsonl") if path.is_file())
        for path in files:
            if self.bazel is not None and path.name.startswith("bazel-"):
                continue
            executions, problems = read_event_file(job, path, path.name, None)
            self.executions.extend(executions)
            self.lacks[job.id].extend(problems)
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
                self.lacks[job.id].extend(problems)
            cases[case_dir.name] = found
            self.executions.extend(found)
        self.cases[job.id] = cases
        self.case_dirs[job.id] = dirs
        if self.bazel is not None:
            self.bazel.load_live(job)

    # ------------------------------------------------------------------------------- the join

    def package_of_cwd(self, cwd: str) -> str | None:
        directory = package_directory(cwd)
        return self.repo.import_path(directory) if directory is not None else None

    def wrapped(self, job: Job) -> bool:
        return job.artifact is not None and (job.artifact / "cpu").is_dir()

    def join(self) -> None:
        by_job: dict[int, list[Execution]] = defaultdict(list)
        for execution in self.executions:
            by_job[execution.job.id].append(execution)
            if execution.end is None:
                self.lacks[execution.job.id].append(f"{execution.job.name}: {execution.package} in {execution.file}: "
                                                    f"a binary with no end (a start event and no terminal event)")
        for job in self.jobs:
            if job.artifact is None:
                continue
            executions = by_job.get(job.id, [])
            claims = []
            for kind, row in self.rows.get(job.id, []):
                # An outside row is a copy's; one that lists its tests runs none, as a list row.
                if kind not in ("test", "outside") or any(arg == "-test.list" or arg.startswith("-test.list=")
                                                         for arg in row["args"]):
                    continue
                if self.bazel is not None and "target" in row:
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
                    self.lacks[job.id].append(f"{job.name}: row {row.get('id')} ({package or row['cwd']}, "
                                              f"{row.get('binary')}): a binary with no events (no package execution "
                                              f"encloses its window)")
                    continue
                patterns = run_patterns(row["args"])
                if patterns is not None:
                    # Go runs a top-level test only where -test.run admits it, so the row lies in no
                    # execution that ran a test its pattern does not admit. A pattern that admits none of
                    # them (-test.run=^$ beside -test.bench) says nothing of where the row lies: it keeps all.
                    matches = [ex for ex in matches if all(any(regexp.search(name) for regexp in patterns)
                                                            for name, test in ex.tests.items()
                                                            if test["ran"] and "/" not in name)] or matches
                # A candidate's slack is the time it runs before the row starts and after the row ends;
                # the tightest is taken. Candidates within EPS of the least slack cannot be told apart, and
                # of those the latest to start is taken, so two rows that fit both take the same one and
                # keep the lack below.
                slack = [(start - ex.start) + (ex.end - end) for ex in matches]
                least = min(slack)
                chosen = max((ex for ex, gap in zip(matches, slack) if gap <= least + EPS), key=lambda ex: ex.start)
                claims.append(((len(matches) > 1, least, start, str(row.get("id"))), row, package, chosen))
            # Rows left one candidate are paired first, then the rest from the tightest fit, so the order
            # of the rows in the artifact decides no pairing. A row whose execution already holds a row
            # is a lack: the two rows cannot be told apart.
            for _, row, package, chosen in sorted(claims, key=lambda claim: claim[0]):
                if chosen.row is not None:
                    self.lacks[job.id].append(f"{job.name}: rows {chosen.row.get('id')} and {row.get('id')} both lie "
                                              f"in the execution of {package} in {chosen.file}")
                    continue
                chosen.row = row
            if self.wrapped(job):
                for execution in executions:
                    if execution.row is None and execution.end is not None and execution.ran_binary:
                        where = f"case {execution.case} " if execution.case else ""
                        self.lacks[job.id].append(f"{job.name}: {where}{execution.package} in {execution.file} ran a "
                                                  f"test binary and has no row (a package execution with no row)")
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


def package_directory(cwd: str) -> str | None:
    """The same repository-relative directory for wrapper rows and full-population scope checks."""
    if os.path.isabs(cwd):
        cut = max(cwd.rfind("/packages/"), cwd.rfind("/tools/"))
        if cut < 0:
            return None
        cwd = cwd[cut + 1:]
    return cwd


class Users:
    """users.txt, as .github/scripts/database-users.sh --rule writes it: each line a package's
    directory and the rule that lists it (USER_RULES), and the SHA-256 of the file's bytes, which the
    document names (Document.method) so that check holds it to the file it was written with."""

    def __init__(self, path: str, repo: Repo, flag: str = "--users"):
        self.repo = repo
        self.full_populations: dict[str, "Users"] = {}
        # Read only the existing inventory generator's declared module scope, never run it.
        self.inventory_scope = set(inventory_scope(repo))
        try:
            data = Path(path).read_bytes()
        except OSError as error:
            raise Failure(f"{flag} {path} cannot be read: {error}") from error
        try:
            lines = data.decode("utf-8").split("\n")
        except UnicodeDecodeError as error:
            raise Failure(f"{flag} {path} is no UTF-8 text: {error}") from error
        self.digest = hashlib.sha256(data).hexdigest()
        self.dirs: list[str] = []
        self.rule: dict[str, str] = {}
        self.path_of: dict[str, str] = {}
        self.dir_of: dict[str, str] = {}
        for number_, line in enumerate(lines, 1):
            parts = line.split()
            if not parts:
                continue
            if len(parts) != 2 or parts[1] not in USER_RULES:
                raise Failure(f"{flag} {path} line {number_}: {line.strip()!r} is no package directory and rule: each "
                              f"line names a directory and one of {', '.join(USER_RULES)}, as database-users.sh --rule "
                              f"writes it")
            directory = parts[0].strip("/")
            self.dirs.append(directory)
            self.rule[directory] = parts[1]
            path_ = repo.import_path(directory)
            if path_:
                self.path_of[directory] = path_
                self.dir_of[path_] = directory
        if not self.dirs:
            raise Failure(f"{flag} {path} names no package")
        self.dirs = sorted(set(self.dirs))

    def wants_spans(self, package: str) -> bool:
        return self.rule.get(self.dir_of.get(package, ""), "") in ("deps", "both")

    def known_nonuser(self, execution: Execution) -> bool:
        """Only an explicitly supplied complete R1 population at this job's recorded head can
        establish a non-user. A reporting cohort is not a closed-world inventory."""
        head = execution.job.head_sha
        population = self.full_populations.get(head) if isinstance(head, str) else None
        if population is None or execution.package in self.dir_of or execution.package in population.dir_of:
            return False
        row = execution.row
        if not row or not isinstance(row.get("postgres"), list):
            return False
        cwd = row.get("cwd")
        directory = package_directory(cwd) if isinstance(cwd, str) else None
        if directory is None:
            return False
        module = self.repo.module(directory)
        return bool(module and module[0] in self.inventory_scope and self.repo.import_path(directory) == execution.package)


def span_end(span: dict) -> float:
    return span["start"] + (span.get("seconds") or 0)


def made_ahead(span: dict) -> bool:
    """A create of a clone a template's stock made before a test asked for it: background=true
    and no test. The test that takes it records a take."""
    return span.get("kind") == "create" and bool((span.get("attrs") or {}).get("background")) and not span.get("test")


def database_owners(spans: list[dict], by_span: dict[int, list[dict]]) -> tuple[dict[str, str], dict[str, float]]:
    """Each test database's test and handoff time, from the same ordered CREATE outcomes as counts,
    or from the take of a clone made ahead, whatever the order of their lines."""
    owner: dict[str, str] = {}
    held: dict[str, float] = {}
    takes = []
    for span in spans:
        attrs = span.get("attrs") or {}
        if not attrs.get("db"):
            continue
        count = created_count(by_span.get(span["_index"], [])) if span.get("kind") == "create" else 0
        if span.get("kind") == "create" and attrs.get("database") == "test" and number(count) and count > 0:
            owner[attrs["db"]] = top_test(span.get("test") or "")
            held[attrs["db"]] = span_end(span)
        elif span.get("kind") == "take":
            takes.append(span)
    for span in takes:
        owner[span["attrs"]["db"]] = top_test(span.get("test") or "")
        held[span["attrs"]["db"]] = span_end(span)
    return owner, held


def span_intervals(spans: list[dict]) -> dict[int, list[tuple[float, float]]]:
    """Rule 4's exclusive intervals: nested work is removed once, on its process and database."""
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
            out[outer["_index"]] = subtract_intervals([(a, b)], inner)
    return out


def self_seconds(spans: list[dict]) -> dict[int, float]:
    return {index: union_length(parts) for index, parts in span_intervals(spans).items()}


def service_keys(row: dict | None) -> list[str]:
    """Established instances in the binary's service readings, never a first-entry fallback."""
    keys = []
    for entry in (row or {}).get("postgres") or []:
        if not isinstance(entry, dict):
            continue
        before, after = entry.get("before") or {}, entry.get("after") or {}
        instance = before.get("instance_id")
        if instance and instance == after.get("instance_id") and entry.get("instance_id", instance) == instance:
            key = f"service:{instance}"
            if key not in keys:
                keys.append(key)
    return keys


# A span with no established server remains a gap. Legacy direct-variable entries and the separate
# caller-scoped reading may establish one; neither a selector-dependent nor an unresolved caller
# may borrow the row's sole service.
AMBIGUOUS_SERVER = "not read: ambiguous server"


def row_service(row: dict | None) -> str:
    entries = (row or {}).get("postgres")
    keys = service_keys(row)
    if isinstance(entries, list) and len(entries) == 1 and len(keys) == 1:
        return keys[0]
    return AMBIGUOUS_SERVER if entries and len(entries) > 1 else "not read: no established server"


def create_interval(span: dict) -> tuple[float, float]:
    """A create span's possible operation interval: its envelope, widened to any valid statement interval."""
    lo, hi = span["start"], span_end(span)
    for entry in (span.get("attrs") or {}).get("statements") or ():
        if (isinstance(entry, dict) and number(entry.get("stmt_start"))
                and number(entry.get("stmt_seconds")) and entry["stmt_seconds"] >= 0):
            lo = min(lo, entry["stmt_start"])
            hi = max(hi, entry["stmt_start"] + entry["stmt_seconds"])
    return lo, hi


def server_of_spans(execution: Execution) -> dict[int, str]:
    """Use actual own-read intervals, not the later server_reading line's start."""
    windows: dict[str, list] = defaultdict(list)
    own_seen: set[str] = set()
    owners: dict[str, set[str]] = defaultdict(set)
    for span in execution.spans:
        attrs = span.get("attrs") or {}
        test = top_test(span.get("test") or "")
        if attrs.get("db") and test:
            owners[attrs["db"]].add(test)
        if span.get("kind") == "server_reading" and attrs.get("server"):
            phase = attrs.get("phase")
            interval = read_interval(attrs.get("reading") or {})
            boundary = (interval[1] if phase == "before" else interval[0]) if interval and not span.get("error") else None
            outer = (interval[0] if phase == "before" else interval[1]) if interval and not span.get("error") else None
            server = str(attrs["server"])
            own_seen.add(server)
            windows[server].append((phase, boundary, test, outer))
        elif str(attrs.get("server") or "").startswith("own:"):
            own_seen.add(str(attrs["server"]))
    own, own_span = {}, {}
    own_tests = {owner for marks in windows.values() for _, _, owner, _ in marks}
    for server, marks in windows.items():
        befores, afters = ([mark for mark in marks if mark[0] == phase] for phase in SERVICE_PHASES)
        if (len(befores) == len(afters) == 1 and number(befores[0][1]) and number(afters[0][1])
                and befores[0][1] <= afters[0][1] and server != "own:unread"):
            own[server] = (befores[0][1], afters[0][1], befores[0][2])
            own_span[server] = (befores[0][3], afters[0][3])
    out = {}
    services = service_keys(execution.row)
    entries = (execution.row or {}).get("postgres")
    one_service = isinstance(entries, list) and len(entries) == 1 and len(services) == 1
    by_variable: dict[str, str] | None = None
    # The selector reading of this execution, computed lazily at the first selector-dependent span and never
    # cached across executions.
    by_selector: tuple[dict[str, str], str] | None = None
    renamed = {attrs["old_db"] for entry in execution.spans
               if entry.get("kind") == "rename" and (attrs := entry.get("attrs") or {}).get("old_db") and attrs.get("new_db")}
    for span in execution.spans:
        attrs = span.get("attrs") or {}
        if attrs.get("server"):
            key = str(attrs["server"])
            out[span["_index"]] = (key if (key.startswith("own:") and key != "own:unread") or key in services
                                   else "not read: explicit server has no matching identity")
            continue
        candidates = owners.get(attrs.get("db") or attrs.get("old_db"), set())
        test = top_test(span.get("test") or "") or (next(iter(candidates)) if len(candidates) == 1 else "")
        found = [server for server, (a, b, owner) in own.items()
                 if (not test or owner == test) and a <= span["start"] and span_end(span) <= b]
        if len(found) > 1 or (not test and found and one_service):
            key = "not read: ambiguous own/service server"
        elif len(found) == 1:
            key = found[0]
        elif (test and test in own_tests) or (not test and len(own) != len(windows)):
            key = "not read: no established own-server read window"
        else:
            repo, head = execution.job.plan.repo, execution.job.head_sha
            dependence = span_selector_dependence(repo, head, execution.package, span.get("key"))
            supply = "direct"
            if dependence == "unreadable":
                key = AMBIGUOUS_SERVER
            elif dependence == "dependent":
                # Historical direct-variable proofs keep their exact reading; a current selector-reading
                # chain cannot pass variable_holds' unchanged single-variable read check.
                if by_variable is None:
                    by_variable = variable_servers(execution)
                if span.get("key") in by_variable:
                    key = by_variable[span["key"]]
                else:
                    if by_selector is None:
                        by_selector = selector_servers(execution)
                    key = by_selector[0].get(span.get("key"), AMBIGUOUS_SERVER)
                    if not key.startswith("service:"):
                        key = AMBIGUOUS_SERVER
            elif (span.get("kind") in CALLER_SPAN_KINDS
                  and (supply := span_caller_supplied(repo, head, execution.package, span.get("key"))) != "direct"):
                if by_variable is None:
                    by_variable = variable_servers(execution)
                key = by_variable.get(span.get("key")) or caller_variable_server(execution, span) or AMBIGUOUS_SERVER
            else:
                key = row_service(execution.row)
            if key.startswith("service:") and span.get("kind") == "create" and attrs.get("db") in renamed:
                lo, hi = create_interval(span)
                if (len(own) != len(own_seen)
                        or any(intersects(lo, hi, [bounds]) for bounds in own_span.values())):
                    key = "not read: renamed build has possible own-server work"
            if key == AMBIGUOUS_SERVER and dependence == "legacy" and supply == "direct":
                if by_variable is None:
                    by_variable = variable_servers(execution)
                key = by_variable.get(span.get("key"), key)
        out[span["_index"]] = key
    return out


def statement_operations(execution: Execution, servers: dict[int, str] | None = None) -> list[dict]:
    """Consume ordered Statement entries without letting a helper's later error erase an outcome."""
    operations = []
    servers = server_of_spans(execution) if servers is None else servers
    for span in execution.spans:
        if span.get("kind") not in ("create", "drop"):
            continue
        attrs = span.get("attrs") or {}
        outcome = "created" if span["kind"] == "create" else "dropped"
        entries = attrs.get("statements")
        state = attrs.get("statement")
        if entries == [] and state == "not run":
            continue
        if "statements" in attrs:
            if not isinstance(entries, list) or not entries or state != "ran":
                entries = [{"_gap": "inconsistent statements array and statement marker"}]
        elif state == "not run":
            continue
        elif state is not None:
            entries = [{"_gap": "statement marker has no ordered statements array"}]
        elif attrs.get("reused"):
            continue
        else:
            # Historical success records remain useful. A failed envelope establishes no
            # statement outcome, and no helper attempts count can supply one.
            entries = [{outcome: True}] if span.get("error") is False else [
                {"_gap": "historical helper failure has no statement outcome"}]
        legacy = "statements" not in attrs and state is None
        for index, entry in enumerate(entries):
            entry = entry if isinstance(entry, dict) else {"_gap": "statement entry is no object"}
            a, duration = entry.get("stmt_start"), entry.get("stmt_seconds")
            timing_gap = None
            if legacy:
                a, b = span["start"], span_end(span)
            elif number(a) and number(duration) and duration >= 0 and span["start"] - EPS <= a and a + duration <= span_end(span) + EPS:
                b = a + duration
            else:
                a, b = span["start"], span_end(span)
                timing_gap = "missing or invalid statement interval"
            success = entry.get(outcome)
            gap = entry.get("_gap") or (None if type(success) is bool else f"no {outcome} outcome")
            operations.append({"id": (span.get("_identity", (span.get("_file"), span.get("pid"), span["_index"])), index),
                               "span": span, "index": index, "kind": span["kind"], "entry": entry,
                               "server": servers[span["_index"]], "start": a, "end": b,
                               "success": success if type(success) is bool else None,
                               "gap": gap, "timing_gap": timing_gap, "requests": None})
    return operations


PG_SITES = json.loads(Path(__file__).with_name("database_cost_pg_sites.json").read_text(encoding="utf-8"))
PRE_CHECKPOINT_SITES = {tuple(row[1:]): row[0] for row in PG_SITES["sites"]}


def pre_checkpoint_site(execution: Execution, operation: dict) -> str | None:
    """A source-bound refusal, not a SQLSTATE whitelist or an upstream-version guess."""
    key, entry = operation["server"], operation["entry"]
    readings = []
    if key.startswith("service:"):
        readings = [side for server in (execution.row or {}).get("postgres") or []
                    if isinstance(server, dict) and f"service:{server.get('instance_id')}" == key
                    for side in (server.get("before") or {}, server.get("after") or {})]
    elif key.startswith("own:"):
        readings = [(span.get("attrs") or {}).get("reading") or {} for span in execution.spans
                    if span.get("kind") == "server_reading" and (span.get("attrs") or {}).get("server") == key]
    if len(readings) != 2 or any(not isinstance(reading, dict) for reading in readings) or reading_pair_gap(*readings):
        return None
    if any(reading.get("instance_id") != key.partition(":")[2] for reading in readings):
        return None
    if any(reading.get("server_version") is not None and not isinstance(reading["server_version"], str) for reading in readings):
        return None
    versions = {reading.get("server_version") for reading in readings}
    image = execution.job.plan.postgres_image(execution.row, key) if key.startswith("service:") and versions <= {None, ""} else None
    build = next((candidate for candidate in PG_SITES["builds"]
                  if candidate.get("status", "").startswith("accepted") and
                  (versions == {candidate.get("server_version")} or image and image in candidate.get("images", []))), None)
    version_num = build.get("server_version_num") if build else None
    if type(version_num) is not int or any(type(reading.get("server_version_num")) is not int or
                                          reading["server_version_num"] != version_num for reading in readings):
        return None
    location = entry.get("pg_line")
    if not isinstance(location, int) or isinstance(location, bool):
        return None
    return PRE_CHECKPOINT_SITES.get((operation["kind"], entry.get("sqlstate"), entry.get("pg_file"),
                                     entry.get("pg_routine"), location))


def operation_gap(operation: dict, reason: str) -> str:
    span = operation["span"]
    return (f"not read: {span.get('_file', 'span')} line {span.get('_line', span['_index'])} "
            f"{operation['kind']} statement {operation['index']}: {reason}")


# ---------------------------------------------------------------- the source-bound no-server table

# database_cost_no_server.json, reviewed with database_cost_pg_sites.json, gives five exact readings: two
# of work that reached no server (K3 of the plan), the server, by a named environment variable, of a span
# that names none in a row of two or more service entries, the row, read from a Bazel test.xml, of a
# package a job with no test database and no go test events ran, and the server, by build owner, of a
# serverless renamed-build create. Each entry names the pins it holds at
# and binds its source by SHA-256, read at the run's pin through --repo (pin_source). An entry whose pin
# the run is not, or whose bound hash differs there, gives nothing, and every case no entry names stays a
# gap.
NO_SERVER_FILE = "database_cost_no_server.json"
NO_SERVER = json.loads(Path(__file__).with_name(NO_SERVER_FILE).read_text(encoding="utf-8"))
# The server of each statement of a span that a fake_spans entry ties to its fake: the entry's id
# follows it.
NO_SERVER_PREFIX = f"no server: {NO_SERVER_FILE} "
# The PostgreSQL source files the verified sites name: a statement whose refusal names one came from a
# server, so no entry ties its span to a fake.
PG_SITE_FILES = frozenset(row[3] for row in PG_SITES["sites"])
# A top-level func declaration (Type.Method for a method), type declaration, or const or var declaration
# (a group's opening parenthesis, or the names of one spec) of a gofmt'd Go file.
GO_DECLARATION = re.compile(r"(?m)^(?:func[ \t]+(?:\([ \t]*(?:\w+[ \t]+)?\*?[ \t]*(\w+)(?:\[[^\]\n]*\])?[ \t]*\)"
                            r"[ \t]*)?(\w+)|type[ \t]+(\w+)|(?:const|var)[ \t]+(\(|[A-Za-z_]\w*(?:[ \t]*,[ \t]*[A-Za-z_]\w*)*))")
# The names a spec of a const or var group starts with.
GO_SPEC = re.compile(r"[ \t]*([A-Za-z_]\w*(?:[ \t]*,[ \t]*[A-Za-z_]\w*)*)")
# A func's body brace after a struct or interface result type on the same line.
GO_BODY_AFTER_RESULT = re.compile(r"[ \t]*\{")


def git_at(repo: Repo, *args: str) -> subprocess.CompletedProcess:
    return subprocess.run(["git", "-C", str(repo.origin_root), *args], capture_output=True)


class PinObjects:
    """One `git cat-file --batch` in the git repository at --repo, which reads the objects of one pin for the
    reader's whole run (pin_blob): a commit's objects never change, so one process serves every file read at
    that pin, where a git of its own for each read costs a process start. It keeps no object's bytes."""

    def __init__(self, root: Path):
        self.process = subprocess.Popen(["git", "-C", str(root), "cat-file", "--batch"], stdin=subprocess.PIPE,
                                        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)

    def blob(self, name: bytes) -> bytes | None:
        """The bytes of the object that name (one batch line) names where it is a blob, as `git cat-file blob
        <name>` prints them; None where git answers that the name is missing or ambiguous, or names no blob.
        An OSError where git gives no answer of the batch's form, or ends inside one."""
        self.process.stdin.write(name + b"\n")
        self.process.stdin.flush()
        header = self.process.stdout.readline()
        if header in (name + b" missing\n", name + b" ambiguous\n"):
            return None
        fields = header.split(b" ")
        if len(fields) != 3 or not fields[2].endswith(b"\n") or not fields[2][:-1].isdigit():
            raise OSError(f"git cat-file --batch answered {header[:200]!r}")
        size = int(fields[2])
        data = self.process.stdout.read(size)
        if len(data) != size or self.process.stdout.read(1) != b"\n":
            raise OSError("git cat-file --batch ended inside an object")
        return data if fields[1] == b"blob" else None

    def close(self) -> None:
        """Close both pipes, which ends git whether it reads or writes, and reap it."""
        for pipe in (self.process.stdin, self.process.stdout):
            try:
                pipe.close()
            except OSError:
                pass
        try:
            self.process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            self.process.kill()
            self.process.wait()


# The PinObjects of each pin that a git repository at --repo holds, by the repository's root and the pin's
# exact commit (pin_blob), open until the reader exits. No byte of a plain tree is kept: each read reads the
# tree again.
PIN_OBJECTS: dict[tuple[str, str], PinObjects] = {}


def close_pin_objects() -> None:
    """End every PinObjects, as the reader exits."""
    while PIN_OBJECTS:
        PIN_OBJECTS.popitem()[1].close()


atexit.register(close_pin_objects)

# A path that one input line of git cat-file --batch cannot carry as `git cat-file blob <pin>:<path>` reads it:
# one with a control character (a newline ends the line, and git drops a carriage return before it), or one
# that starts with ./ or ../, which git reads from its working directory and, in a repository with no working
# tree or for a path that leads out of it, refuses by ending the batch.
BATCH_UNSAFE = re.compile(r"[\x00-\x1f\x7f]|\A\.\.?/")


def pin_commit(repo: Repo, head: str) -> bool:
    """Whether the git repository at --repo holds the pin's commit: it does where pin_blob keeps the pin's
    PinObjects open, which it opens only after this answered yes."""
    return ((str(repo.origin_root), head) in PIN_OBJECTS
            or git_at(repo, "cat-file", "-e", f"{head}^{{commit}}").returncode == 0)


def pin_blob(repo: Repo, head: str, rel: str) -> bytes | None:
    """The bytes of rel in the pin's commit, which the git repository at --repo holds (pin_commit), or None
    where it holds no blob there. Where head is an exact commit and rel fits one batch line (BATCH_UNSAFE), the
    pin's PinObjects reads it, opened at the first such read; else, and where that process fails, a
    `git cat-file blob` of its own reads it, and the failed process is closed and dropped."""
    name = f"{head}:{rel}"
    if SHA.fullmatch(head) and not BATCH_UNSAFE.search(rel):
        key, line = (str(repo.origin_root), head), os.fsencode(name)
        objects = PIN_OBJECTS.get(key)
        try:
            if objects is None:
                objects = PIN_OBJECTS[key] = PinObjects(repo.origin_root)
            return objects.blob(line)
        except BaseException as error:
            if objects is not None:
                PIN_OBJECTS.pop(key, None)
                objects.close()
            if not isinstance(error, OSError):
                raise
    done = git_at(repo, "cat-file", "blob", name)
    return done.stdout if done.returncode == 0 else None


def pin_source(repo: Repo, head: str, rel: str) -> bytes | None:
    """The bytes of rel at the run's pin (head), read through --repo and never at another pin: the pin's
    Git object where the git repository at --repo holds that commit (pin_blob; for a Bazel run, the checkout
    Repo.pinned pins its source from); else the plain tree at --repo, read again at each call, only where
    every run the invocation reads has that head_sha, one --repo per pin (Repo.run_heads). None where neither
    gives it."""
    if pin_commit(repo, head):
        return pin_blob(repo, head, rel)
    if repo.run_heads != {head}:
        return None
    try:
        return (repo.root / rel).read_bytes()
    except OSError:
        return None


def pin_directory_files(repo: Repo, head: str, directory: str) -> list[str] | None:
    """Every file blob of directory at the run's pin, read as pin_source reads a file, or None."""
    if pin_commit(repo, head):
        done = git_at(repo, "ls-tree", "-z", "--full-name", head, "--", f"{directory}/")
        if done.returncode:
            return None
        names = [path.decode("utf-8", "replace") for meta, _, path in
                 (record.partition(b"\t") for record in done.stdout.split(b"\0")) if meta.split()[1:2] == [b"blob"]]
    elif repo.run_heads == {head}:
        try:
            names = [f"{directory}/{entry.name}" for entry in (repo.root / directory).iterdir() if entry.is_file()]
        except OSError:
            return None
    else:
        return None
    return sorted(names)


def pin_go_files(repo: Repo, head: str, directory: str, tests: bool) -> list[str] | None:
    """Every _test.go file of directory at the run's pin (tests), or every other .go file of it, read as
    pin_source reads a file, or None where the pin is not read there."""
    names = pin_directory_files(repo, head, directory)
    if names is None:
        return None
    return [name for name in names if name.endswith(".go") and name.endswith("_test.go") == tests]


def pin_test_files(repo: Repo, head: str, directory: str) -> list[str] | None:
    """Every _test.go file of directory at the run's pin (pin_go_files)."""
    return pin_go_files(repo, head, directory, True)


GO_CODE_SPAN = re.compile(
    r'//[^\n]*'
    r'|/\*[\s\S]*?(?:\*/|\Z)'
    r'|"(?:\\[\s\S]?|[^"\\\n])*(?:"|\Z|(?=\n))'
    r"|'(?:\\[\s\S]?|[^'\\\n])*(?:'|\Z|(?=\n))"
    r'|`[^`]*(?:`|\Z)'
)
GO_NON_NEWLINE = re.compile(r"[^\n]")


def go_code(text: str) -> str:
    """Go source with each comment, and the inside of each string and rune literal, blanked, its newlines
    and the literals' delimiters kept, so that no brace or name inside one counts."""
    def blank(match: re.Match) -> str:
        span = match.group(0)
        first = span[0]
        if first == "/":
            return GO_NON_NEWLINE.sub(" ", span)
        if first == "`":
            if len(span) >= 2 and span[-1] == "`":
                return "`" + GO_NON_NEWLINE.sub(" ", span[1:-1]) + "`"
            return "`" + GO_NON_NEWLINE.sub(" ", span[1:])
        if len(span) >= 2 and span[-1] == first:
            slashes, index = 0, len(span) - 2
            while index >= 1 and span[index] == "\\":
                slashes += 1
                index -= 1
            if slashes % 2 == 0:
                return first + GO_NON_NEWLINE.sub(" ", span[1:-1]) + first
        return first + GO_NON_NEWLINE.sub(" ", span[1:])
    return GO_CODE_SPAN.sub(blank, text)


def go_in_raw(code: str, index: int) -> bool:
    """Whether a position of blanked Go code (go_code) lies inside a raw string literal: go_code keeps a
    raw string's two backticks and blanks every other backtick (in comments and in other literals), so an
    odd count of them before the position opens one."""
    return code.count("`", 0, index) % 2 == 1


def go_statement_ends(code: str, newline: int) -> bool:
    """Whether a newline of blanked Go code (go_code) ends a statement, as Go inserts a semicolon there:
    outside a raw string literal, after an identifier, keyword or literal, a closing bracket, ++ or --."""
    line = code[code.rfind("\n", 0, newline) + 1:newline].rstrip()
    return (bool(line) and not go_in_raw(code, newline)
            and (line[-1].isalnum() or line[-1] in "_\"'`)]}" or line.endswith(("++", "--"))))


def go_declared(code: str) -> list[tuple[list[str], int, int | None]]:
    """Each top-level declaration of Go code that go_code blanked, in its order: the names it declares and its
    span from the start of its line, its end None where it has none. A func (Type.Method for a method) or
    type runs to its closing brace, or to the end of its line where its top level holds no brace, outside any
    raw string literal. A const or var spec runs to the end of the line where its statement ends
    (go_statement_ends), so past every raw string literal of it; a const or var group runs to its closing
    parenthesis and declares the names of each of its specs."""
    declared = []
    for match in GO_DECLARATION.finditer(code):
        depth, end, names = 0, None, []
        if match[4] is None:
            names = [match[3] or (f"{match[1]}.{match[2]}" if match[1] else match[2])]
            braces = 0
            for index in range(match.end(), len(code)):
                char = code[index]
                if char in "([":
                    depth += 1
                elif char in ")]":
                    depth -= 1
                elif depth == 0 and char == "{":
                    braces += 1
                elif depth == 0 and char == "}":
                    braces -= 1
                    # A struct or interface result type closes before the body opens on the same line.
                    if braces == 0 and not (code.startswith("func", match.start())
                                            and GO_BODY_AFTER_RESULT.match(code, index + 1)):
                        end = index + 1
                        break
                elif depth == 0 and braces == 0 and char == "\n" and not go_in_raw(code, index):
                    end = index
                    break
        elif match[4] == "(":
            depth, ended = 1, True
            for index in range(match.end(), len(code)):
                char = code[index]
                if char in "([{":
                    depth += 1
                elif char in ")]}":
                    depth -= 1
                    if depth == 0:
                        end = index + 1
                        break
                elif char == "\n" and depth == 1:
                    if code.rfind("\n", 0, index) >= match.end() and code[code.rfind("\n", 0, index) + 1:index].strip():
                        ended = go_statement_ends(code, index)
                    spec = GO_SPEC.match(code, index + 1) if ended else None
                    if spec:
                        names += re.split(r"[ \t]*,[ \t]*", spec[1])
        else:
            names = re.split(r"[ \t]*,[ \t]*", match[4])
            for index in range(match.end(), len(code)):
                char = code[index]
                if char in "([{":
                    depth += 1
                elif char in ")]}":
                    depth -= 1
                elif char == "\n" and depth == 0 and go_statement_ends(code, index):
                    end = index
                    break
        declared.append((names, match.start(), end))
    return declared


def go_declarations(code: str) -> dict[str, tuple[int, int] | None]:
    """Each top-level declaration of Go code that go_code blanked, by name, with its span (go_declared): each
    name of a const or var group maps to the whole group. A name declared twice, or one with no end, maps to
    None."""
    found: dict[str, tuple[int, int] | None] = {}
    for names, start, end in go_declared(code):
        for name in names:
            found[name] = None if name in found or end is None else (start, end)
    return found


def bound_bodies(repo: Repo, head: str, group: dict[str, dict[str, str]]) -> dict[str, tuple[str, list, str]] | None:
    """A group of bound declarations ({file: {name: SHA-256 of its body}}) at the run's pin: each file's
    blanked code (go_code), the span and name of each declaration, and the file's text, or None where a
    file or a declaration is not there or a body's SHA-256 differs. A body is a declaration's text as
    go_declarations spans it, in UTF-8."""
    out = {}
    for rel, bodies in group.items():
        data = pin_source(repo, head, rel)
        try:
            text = data.decode("utf-8") if data is not None else None
        except UnicodeDecodeError:
            text = None
        if text is None:
            return None
        code = go_code(text)
        found = go_declarations(code)
        spans = []
        for name, digest in bodies.items():
            where = found.get(name)
            if where is None or hashlib.sha256(text[where[0]:where[1]].encode("utf-8")).hexdigest() != digest:
                return None
            spans.append((where[0], where[1], name))
        out[rel] = (code, spans, text)
    return out


def binary_holds(repo: Repo, head: str, binding: dict, entry: dict) -> bool:
    """Whether a `binaries` entry holds at the pin by what it binds for this pin: the test files are the
    package's every _test.go file at the pin, each of its SHA-256 there, so an added, removed or changed test
    file gives nothing; and links_hold checks the required linked source and reach bindings."""
    files = pin_test_files(repo, head, entry["package"])
    return files == sorted(binding["test_files"]) and all(
        (data := pin_source(repo, head, rel)) is not None and hashlib.sha256(data).hexdigest() == digest
        for rel, digest in binding["test_files"].items()) and links_hold(repo, head, binding, entry)


# The pgx functions that only parse a connection string and open nothing, which the first reading lets
# a test file or a function it reaches call where the entry binds each by its module's go.sum line at the pin
# (`parsers`): by its import path and name, its module.
PARSE_ONLY = {"github.com/jackc/pgx/v5.ParseConfig": "github.com/jackc/pgx/v5",
              "github.com/jackc/pgx/v5/pgxpool.ParseConfig": "github.com/jackc/pgx/v5",
              "github.com/jackc/pgx/v5/pgconn.ParseConfig": "github.com/jackc/pgx/v5"}
# The database and network packages whose connect, open, dial and new functions open a connection or build a
# pool or a connection, by import path or its prefix. A test file of the first reading calls no pgx
# function but PARSE_ONLY's.
CONNECTING_PACKAGES = ("database/sql", "net", "github.com/jackc/")
CONNECTING_FUNCTION = re.compile(r"(?:Connect|Open|New|Dial)")
PGX_PACKAGES = "github.com/jackc/"
# A method call that opens or uses a connection, whatever its receiver: a connect, an acquire, a statement, a
# transaction or a ping.
GO_CONNECTING_METHOD = re.compile(r"\.\s*(?:Connect|Acquire|Exec|Query|SendBatch|Prepare|CopyFrom|Begin|Ping)\w*\s*\(")
# The calls of Go code that go_code blanked: a bare name's (a function of the code's own package, a builtin or a
# conversion), a qualified one's (an imported package's function, or a method of a named value), and each
# method's, whatever its receiver.
GO_PLAIN_CALL = re.compile(r"(?<![\w.])([A-Za-z_]\w*)\s*\(")
GO_QUALIFIED_CALL = re.compile(r"(?<![\w.])([A-Za-z_]\w*)\s*\.\s*([A-Za-z_]\w*)\s*\(")
GO_METHOD_CALL = re.compile(r"\.\s*([A-Za-z_]\w*)\s*\(")
# Pure standard-library functions permitted inside a package-level var initializer or init function of a
# linked package without making its initialization reach unresolved.
PURE_INIT_CALLS = frozenset({"errors.New", "fmt.Errorf", "regexp.MustCompile", "strings.NewReplacer",
                             "time.Date", "time.FixedZone"})
GO_BUILTINS = frozenset({"append", "cap", "clear", "close", "complex", "copy", "delete", "imag", "len",
                         "make", "max", "min", "new", "panic", "print", "println", "real", "recover",
                         "bool", "byte", "complex64", "complex128", "error", "float32", "float64",
                         "int", "int8", "int16", "int32", "int64", "rune", "string",
                         "uint", "uint8", "uint16", "uint32", "uint64", "uintptr"})
GO_BUILTIN_TYPES = frozenset({"bool", "byte", "complex64", "complex128", "error", "float32", "float64",
                              "int", "int8", "int16", "int32", "int64", "rune", "string",
                              "uint", "uint8", "uint16", "uint32", "uint64", "uintptr"})
GO_KEYWORDS = frozenset({"break", "case", "chan", "const", "continue", "default", "defer", "else",
                         "fallthrough", "for", "func", "go", "goto", "if", "import", "interface", "map",
                         "package", "range", "return", "select", "struct", "switch", "type", "var"})


def go_package(code: str) -> str | None:
    """The package clause's identifier in masked Go source, or None if it is unresolved."""
    match = re.match(r"\s*package\s+([A-Za-z_]\w*)\b", code)
    return match[1] if match is not None else None


def testdbcost_aliases(specs: list[tuple[str, str]]) -> set[str]:
    """Usable import qualifiers for the database-cost recorder."""
    return {alias for alias, path in specs if path.endswith("/testdbcost") and alias not in ("_", ".")}


def go_import_specs(text: str, code: str | None = None) -> list[tuple[str, str]]:
    """Each import's code name and decoded Go string path, preserving repeated aliases; invalid literals refuse."""
    code, imports = (go_code(text) if code is None else code), []
    for found in re.finditer(r"(?m)^[ \t]*import\b[ \t]*(\()?", code):
        stop = code.find(")" if found[1] else "\n", found.end())
        if found[1] and stop < 0:
            raise Failure("not read: unresolved Go import path")
        stop = len(code) if stop < 0 else stop
        position, before = found.end(), len(imports)
        while position < stop:
            separator = re.match(r"[\s;]*", code[position:stop])
            position += separator.end()
            if position == stop:
                break
            spec = re.match(r'(?:([A-Za-z_]\w*|\.)\s*)?("[^"\n]*"|`[^`]*`)', code[position:stop])
            if spec is None:
                raise Failure("not read: unresolved Go import path")
            start, end = (position + index for index in spec.span(2))
            path = go_string_literal(text[start:end])
            if not path or re.search(r'[\s"\\]', path):
                raise Failure("not read: unresolved Go import path")
            parts = path.split("/")
            name = spec[1] or (parts[-2] if len(parts) > 1 and re.fullmatch(r"v\d+", parts[-1]) else parts[-1])
            imports.append((name, path))
            position += spec.end()
        if not found[1] and len(imports) != before + 1:
            raise Failure("not read: unresolved Go import path")
    return imports


def go_imports(text: str, code: str | None = None) -> dict[str, str]:
    """Each import of a Go file, by the name its code calls it by, to its path: its alias, else its path's
    last element, or the one before it where that is a major version (`pgx` of github.com/jackc/pgx/v5)."""
    return dict(go_import_specs(text, code))


def inventory_scope(repo: Repo) -> list[str]:
    """The module directories database-users.sh reads (its modules), from the tree at --repo, never run."""
    scope = re.search(r"(?m)^modules=\(([\w./ -]+)\)$", repo.text(".github/scripts/database-users.sh") or "")
    return scope[1].split() if scope else []


def repository_package(repo: Repo, path: str) -> str | None:
    """The directory of the repository's package of an import path, a package of one of the modules of
    inventory_scope; None for any other path (the standard library's, another module's)."""
    for directory in inventory_scope(repo):
        module = repo.module(directory)
        if module and (path == module[1] or path.startswith(module[1] + "/")):
            return posixpath.normpath(posixpath.join(module[0], path[len(module[1]):].lstrip("/")))
    return None


def links_hold(repo: Repo, head: str, binding: dict, entry: dict) -> bool:
    """The first reading's required checks, at the pin, of what a `binaries` entry's test binary links and
    calls. Every entry must bind its linked source; prose alone gives nothing. Each repository package the
    binary links, its own among them (`linked`), is bound by each of its non-test .go
    files' SHA-256, and they are its every such file; every repository package a bound file imports is one of
    them, and none is testdbcost. The work that may run is read through the calls of Go code that go_code
    blanked: the whole of each test file, each package-level var declaration and init function of each linked
    file, and each function they reach (`reach`, bound as bodies says). That work holds no method call that
    connects, acquires, runs a statement, begins a transaction or pings, and no connect, open, dial or new
    function of a database or network package (CONNECTING_PACKAGES); a test file calls no pgx function, and
    any work no pgx function, but a PARSE_ONLY one bound by its module's go.sum line (`parsers`); and each
    function of a linked package it calls by name, qualified name or method name (any method of that name) is
    bound in reach, so that initialization or a call whose reach is not read keeps the entry a gap. So does a
    blank or dot import in any test file or linked file, refused before any work is read: the reading follows
    neither the imported package's initialization nor its unqualified names."""
    linked = binding.get("linked")
    if not linked or entry["package"] not in linked:
        return False
    texts = {}
    for directory, files in linked.items():
        if posixpath.basename(directory) == "testdbcost" or pin_go_files(repo, head, directory, False) != sorted(files):
            return False
        for rel, digest in files.items():
            data = pin_source(repo, head, rel)
            if data is None or hashlib.sha256(data).hexdigest() != digest:
                return False
            texts[rel] = data.decode("utf-8", "replace")
    tests = {rel: pin_source(repo, head, rel).decode("utf-8", "replace") for rel in binding["test_files"]}
    imports = {rel: go_imports(text) for rel, text in (*texts.items(), *tests.items())}
    if any("." in imported or "_" in imported for imported in imports.values()):
        return False
    reach = bound_bodies(repo, head, binding.get("reach", {}))
    if reach is None or any(rel not in texts for rel in reach):
        return False
    bound = {(posixpath.dirname(rel), name): (rel, start, end)
             for rel, (_, spans, _) in reach.items() for start, end, name in spans}
    initialization: set[tuple[str, str]] = set()
    functions: dict[str, set[str]] = defaultdict(set)
    methods: dict[str, set[tuple[str, str]]] = defaultdict(set)
    for rel, text in texts.items():
        code = go_code(text)
        for names, start, _ in go_declared(code):
            if code.startswith("func", start):
                for name in names:
                    functions[posixpath.dirname(rel)].add(name)
                    if "." in name:
                        methods[name.partition(".")[2]].add((posixpath.dirname(rel), name))
    module = repo.module(entry["package"])
    sums = pin_source(repo, head, posixpath.join(module[0], "go.sum")) if module else None
    lines = set(sums.decode("utf-8", "replace").split("\n")) if sums is not None else set()
    parsers = binding.get("parsers", {})
    if any(name not in PARSE_ONLY or line not in lines or line.split()[:1] != [PARSE_ONLY[name]]
           or len(line.split()) != 3 or line.split()[1].endswith("/go.mod") for name, line in parsers.items()):
        return False

    def work_holds(rel: str, code: str, start: int, end: int, test: bool, init_work: bool = False) -> bool:
        directory, imported = posixpath.dirname(rel), imports[rel]
        if GO_CONNECTING_METHOD.search(code, start, end):
            return False
        package_calls = set()
        for found in GO_QUALIFIED_CALL.finditer(code, start, end):
            path = imported.get(found[1])
            if path is None:
                if init_work:
                    return False
                continue
            package_calls.add(found.start(2))
            package, name = repository_package(repo, path), f"{path}.{found[2]}"
            if package is not None:
                if package not in linked or (found[2] in functions[package] and (package, found[2]) not in bound):
                    return False
                if init_work:
                    if found[2] not in functions[package]:
                        return False
                    initialization.add((package, found[2]))
            elif name in PARSE_ONLY:
                if name not in parsers:
                    return False
            elif init_work:
                if name not in PURE_INIT_CALLS:
                    return False
            elif (path.startswith(CONNECTING_PACKAGES) and CONNECTING_FUNCTION.match(found[2])) or (
                    test and path.startswith(PGX_PACKAGES)):
                return False
        for found in GO_PLAIN_CALL.finditer(code, start, end):
            if found[1] in GO_KEYWORDS:
                continue
            if found[1] in functions[directory]:
                if (directory, found[1]) not in bound:
                    return False
                if init_work:
                    initialization.add((directory, found[1]))
            elif init_work and found[1] not in GO_BUILTINS:
                return False
        for found in GO_METHOD_CALL.finditer(code, start, end):
            owners = methods[found[1]]
            if any(owner not in bound for owner in owners):
                return False
            if init_work and found.start(1) not in package_calls:
                if not owners:
                    return False
                initialization.update(owners)
        return True

    for rel, text in tests.items():
        code = go_code(text)
        if not work_holds(rel, code, 0, len(code), True):
            return False
    for rel, text in (*texts.items(), *tests.items()):
        code = go_code(text)
        for names, start, end in go_declared(code):
            if code.startswith("var", start):
                if end is None or not work_holds(rel, code, start, end, False, init_work=True):
                    return False
            elif names == ["init"] and code.startswith("func", start):
                body = code.find("{", start, end) if end is not None else -1
                if end is None or body < 0 or not work_holds(rel, code, body, end, False, init_work=True):
                    return False
    for rel, (code, spans, _) in reach.items():
        if not all(work_holds(rel, code, start, end, False) for start, end, _ in spans):
            return False
    checked_init = set()
    while pending := initialization - checked_init:
        owner = next(iter(pending))
        checked_init.add(owner)
        rel, start, end = bound[owner]
        if not work_holds(rel, reach[rel][0], start, end, False, init_work=True):
            return False
    return all(repository_package(repo, path) in (None, *linked) for imported in imports.values()
               for path in imported.values())


def constructs(code: str, start: int, end: int, name: str) -> bool:
    """Whether code[start:end] holds a composite literal whose own type is name, `name{...}` or
    `&name{...}`: never one of which name is only the element or value type (`[]name{`, `[]*name{`,
    `[N]name{`, `map[K]name{`), nor a qualified name or a func's result type before its body."""
    for found in re.finditer(rf"\b{re.escape(name)}[ \t]*\{{", code[start:end]):
        if not code[start:start + found.start()].rstrip().endswith(("]", "*", ".", ")")):
            return True
    return False


def fake_holds(repo: Repo, head: str, binding: dict, entry: dict) -> bool:
    """Whether a `fake_spans` entry holds at the pin, by what it binds for this pin: each body has its
    SHA-256 there (in `fake`, the fake type's declaration, its methods, what they reach, and each
    package-level const or var they read, each in a file of the package; in `users`, each declaration
    of the package's test files that names the type; and, for a tie by `writes`, in `recorder`, the
    code that writes that diagnostic); the type is declared in one _test.go file of the package; every
    other mention of it in the package's test files lies in a bound body, so every test that uses it
    is bound; each user names it; and a bound test constructs it (constructs)."""
    name = entry["type"].rpartition(".")[2]
    word = re.compile(rf"\b{re.escape(name)}\b")
    files = pin_test_files(repo, head, entry["package"])
    fake, users = bound_bodies(repo, head, binding["fake"]), bound_bodies(repo, head, binding["users"])
    if (files is None or fake is None or users is None or entry["type"] not in entry["writes"]
            or entry["tie"] not in ("writes", "window")
            or (entry["tie"] == "writes" and bound_bodies(repo, head, binding["recorder"]) is None)
            or not set(users) <= set(files) or any(posixpath.dirname(rel) != entry["package"] for rel in fake)
            or [rel for rel, (_, spans, _) in fake.items() for *_, declared in spans if declared == name]
            not in ([rel] for rel in files)):
        return False
    constructed = False
    for code, spans, _ in users.values():
        for start, end, user in spans:
            if not word.search(code, start, end):
                return False
            constructed = constructed or (user.startswith("Test") and "." not in user
                                          and constructs(code, start, end, name))
    if not constructed:
        return False
    for rel in files:
        code, held = None, []
        for group in (fake, users):
            if rel in group:
                code = group[rel][0]
                held += [(start, end) for start, end, _ in group[rel][1]]
        if code is None:
            data = pin_source(repo, head, rel)
            try:
                code = go_code(data.decode("utf-8")) if data is not None else None
            except UnicodeDecodeError:
                code = None
            if code is None:
                return False
        if any(not any(start <= found.start() and found.end() <= end for start, end in held)
               for found in word.finditer(code)):
            return False
    return True


def bound(repo: Repo, head: object, entry: dict, holds) -> bool:
    """Whether the entry gives its reading at the run's pin (head): a pin it names, at which holds finds
    every hash the entry binds for that pin and for no other, read once for each pin."""
    binding = entry["pins"].get(head) if isinstance(head, str) else None
    if binding is None:
        return False
    key = (head, entry["id"], holds.__name__)
    if key not in repo.bound_entries:
        repo.bound_entries[key] = holds(repo, head, binding, entry)
    return repo.bound_entries[key]


def no_server_binary(execution: Execution) -> str | None:
    """K3's first reading: the id of the `binaries` entry that reads this binary, which has no request
    evidence, as 0 requests on every server, or None. The entry holds at the run's pin (its jobs'
    head_sha) as binary_holds reads it: it binds each of its test files and what the binary links
    (`linked`, with `reach` and `parsers`). links_hold reads there that the binary links no testdbcost,
    that its test files and the functions they reach hold no connection call, that no test or linked file
    holds a blank or dot import, and that no package-level var initializer or init function of a package
    it links, with what it reaches, opens a connection or leaves its reach unresolved. Missing linked
    source bindings give nothing. The binary still needs its wrapper observation (a row with its postgres
    list), and one that recorded any span is no binary with no request evidence."""
    row = execution.row
    if execution.spans or not row or not isinstance(row.get("postgres"), list):
        return None
    repo = execution.job.plan.repo
    return next((entry["id"] for entry in NO_SERVER["binaries"]
                 if execution.package == repo.import_path(entry["package"])
                 and bound(repo, execution.job.head_sha, entry, binary_holds)), None)


def alone_in_test(execution: Execution, span: dict, name: str) -> bool:
    """Whether the span lies, by its real time, inside a run of test name in the binary's go test events
    (from its run event to its result), while no other test of the binary ran. It reads every occurrence
    of every test, as read_event_file keeps them (runs): a test with an occurrence that has no start,
    or whose occurrences overlap, makes no tie, and an occurrence with no result runs to the end. A
    synctest bubble's virtual time lies inside no run."""
    a, b = span["start"], span_end(span)
    if top_test(span.get("test") or "") not in ("", name):
        return False
    inside = False
    for test, entry in execution.tests.items():
        runs = entry.get("runs")
        if not runs or any(not number(start) for start, _ in runs):
            return False
        times = sorted((start, end if number(end) else math.inf) for start, end in runs)
        if any(later[0] < earlier[1] for earlier, later in zip(times, times[1:])):
            return False
        if test == name:
            inside = any(start <= a and b <= end < math.inf for start, end in times)
        elif top_test(test) != name and any(start < b and a < end for start, end in times):
            return False
    return inside


def no_server_spans(execution: Execution) -> dict[int, str]:
    """K3's second reading: each drop span of the execution that a `fake_spans` entry ties to a named
    fake at the run's pin, by its index, with the entry's id, so that it reads as work on no server,
    with no request and no failed outcome. An entry of tie `writes` ties a span whose own `writes`
    diagnostic is the entry's, naming the fake Execer type, where the pin's recorder that writes it is
    bound; one of tie `window` ties a span alone_in_test puts in the run of a test the entry binds for
    the run's pin, whose `writes`, where it has one, is the entry's. A span that names its server, or a
    statement of which names a PostgreSQL source file a verified site names, came from a server, and no
    entry ties it."""
    repo, head = execution.job.plan.repo, execution.job.head_sha
    entries = [entry for entry in NO_SERVER["fake_spans"]
               if execution.package == repo.import_path(entry["package"]) and bound(repo, head, entry, fake_holds)]
    tied: dict[int, str] = {}
    for span in execution.spans if entries else ():
        attrs = span.get("attrs") or {}
        statements = attrs.get("statements")
        if (span.get("kind") != "drop" or attrs.get("server") or any(
                isinstance(entry, dict) and entry.get("pg_file") in PG_SITE_FILES
                for entry in (statements if isinstance(statements, list) else ()))):
            continue
        writes = attrs.get("writes")
        for entry in entries:
            if ((entry["tie"] == "writes" and writes == entry["writes"])
                    or (entry["tie"] == "window" and writes in (None, entry["writes"]) and any(
                        alone_in_test(execution, span, user) for users in entry["pins"][head]["users"].values()
                        for user in users
                        if user.startswith("Test") and "." not in user))):
                tied[span["_index"]] = entry["id"]
                break
    return tied


# An environment read in Go code that go_code blanked, by the name of the function that reads: os.Getenv
# and os.LookupEnv read one variable, os.Environ the whole environment.
GO_ENV_READ = re.compile(r"\b(?:Getenv|LookupEnv|Environ)\b")
# What makes a line of a .go file that names a variable a setter of it in a process (setter_hits):
# Setenv( or Unsetenv(, or the word Env, a child's environment.
GO_SETTER = re.compile(r"\b(?:Setenv|Unsetenv)\(|\bEnv\b")
# Selector entries also inspect spaced calls and function values. Only a complete, unescaped literal environment
# name makes a setter's first argument resolved; constants, concatenation and escaped names stay unresolved.
GO_SELECTOR_SETTER = re.compile(r"\b(?:Setenv|Unsetenv|Clearenv|Env)\b")
GO_LITERAL_SETTER_ARGUMENT = re.compile(r'\s*\(\s*(?:"[A-Z][A-Z0-9_]*"|`[A-Z][A-Z0-9_]*`)\s*[,)]')


def computed_setter(line: str) -> bool:
    """Whether a setter call's first argument is unresolved, or a setter is used as a function value."""
    return any(found[0] == "Clearenv" or GO_LITERAL_SETTER_ARGUMENT.match(line, found.end()) is None
               for found in GO_SELECTOR_SETTER.finditer(line) if found[0] != "Env")


def go_literal(text: str, code: str, start: int, end: int, value: str) -> bool:
    """Whether text[start:end] holds the interpreted string literal of value, "value", outside any comment:
    code is text blanked by go_code, which keeps the two quotes of a literal and blanks a comment's."""
    quoted = f'"{value}"'
    index = text.find(quoted, start, end)
    while index >= 0:
        if code[index] == '"' and code[index + len(quoted) - 1] == '"':
            return True
        index = text.find(quoted, index + 1, end)
    return False


def env_reads(text: str, code: str, start: int, end: int) -> list[tuple[str, str | None]]:
    """Each environment read of code[start:end] (GO_ENV_READ), of a file whose text is text: its source, to the
    end of its call, and the text of its one argument, None for Environ or a Getenv or LookupEnv that is not
    called."""
    reads = []
    for found in GO_ENV_READ.finditer(code, start, end):
        opened, closed, depth = found.end(), None, 0
        while opened < end and code[opened] in " \t":
            opened += 1
        if found[0] != "Environ" and code.startswith("(", opened):
            for index in range(opened, end):
                if code[index] in "([{":
                    depth += 1
                elif code[index] in ")]}":
                    depth -= 1
                    if depth == 0:
                        closed = index
                        break
        argument = text[opened + 1:closed].strip() if closed is not None else None
        reads.append((text[found.start():found.end() if closed is None else closed + 1], argument))
    return reads


def variable_reads(text: str, code: str, start: int, end: int, entry: dict, own_package: bool) -> tuple[int, list[str]]:
    """The environment reads of one bound body, code[start:end] of a file whose text is text: how many read
    the entry's variable, by a Getenv or LookupEnv whose one argument is the variable's literal or, in the
    package that declares the entry's constant (own_package), that constant; and the source of each other
    read: of any other argument, or of the whole environment (Environ, or a Getenv or LookupEnv that is not
    called)."""
    own, other = 0, []
    for source, argument in env_reads(text, code, start, end):
        if (argument in (f'"{entry["variable"]}"', f"`{entry['variable']}`")
                or (own_package and argument == entry["constant"])):
            own += 1
        else:
            other.append(source)
    return own, other


def pin_grep(repo: Repo, head: str, patterns: list[str], directory: str | None = None) -> list[tuple[str, str]] | None:
    """Each line of a .go file of the repository (or directory, where given) at the run's pin that git grep
    finds with patterns (its options and -e patterns), as its path and its text. It reads the pin as pin_source
    does: git grep at the pin's commit where the git repository at --repo holds it, else git grep of the plain
    tree at --repo, every file, only where every run the invocation reads has that head_sha. None where neither
    reads the pin."""
    cache_key = (head, tuple(patterns), directory)
    if cache_key in repo.grep_facts:
        return repo.grep_facts[cache_key]
    pathspec = f"{directory}/*.go" if directory and directory != "." else "*.go"
    search = ["grep", "-z", "-n", "-I", "--no-color", "--no-column", *patterns]
    if pin_commit(repo, head):
        done, prefix = git_at(repo, *search, "--full-name", head, "--", pathspec), f"{head}:"
    elif repo.run_heads == {head}:
        if directory and directory != "." and not (repo.root / directory).is_dir():
            return []
        done = subprocess.run(["git", "-C", str(repo.root), *search, "--no-index", "--no-exclude-standard", "--", pathspec],
                              capture_output=True)
        prefix = ""
    else:
        return None
    if done.returncode not in (0, 1):
        return None
    found = []
    for record in done.stdout.decode("utf-8", "replace").split("\n"):
        path, separator, rest = record.partition("\0")
        if separator:
            found.append((path.removeprefix(prefix), rest.partition("\0")[2]))
    repo.grep_facts[cache_key] = found
    return found


def setter_hits(repo: Repo, head: str, names: tuple[str, ...], computed: bool = False) -> list[tuple[str, str]] | None:
    """Each line of a .go file of the repository at the run's pin that may set one of the variables names
    names (each variable, or a constant that names one) in a process, as its path and its text trimmed of
    surrounding whitespace, sorted: a Setenv( or Unsetenv( on a line that names one of names, any Clearenv(, a
    line that names one with the word Env (a child's environment), and, where computed, unresolved setter
    calls and function values (computed_setter). A hit holds no line number, so an
    edit that moves it changes nothing, and two equal lines of one file are two hits. It reads the pin as
    pin_grep does. None where it does not read the pin."""
    patterns = ["-F", *(part for name in names for part in ("-e", name)), "-e", "Clearenv("]
    if computed:
        patterns += ["-e", "Setenv", "-e", "Unsetenv", "-e", "Clearenv"]
    found = pin_grep(repo, head, patterns)
    if found is None:
        return None
    named = re.compile("|".join(rf"\b{re.escape(name)}\b" for name in names))
    setters = GO_SELECTOR_SETTER if computed else GO_SETTER
    return sorted((path, line.strip()) for path, line in found
                  if "Clearenv(" in line or (computed and computed_setter(line))
                  or (named.search(line) and setters.search(line)))


def source_setter_hits(repo: Repo, head: str, names: tuple[str, ...]) -> list[tuple[str, str]] | None:
    """Refine the conservative raw search with complete pinned files, only for the new proof routes.

    Keep executable computed calls and function values, even beside comments or literals.
    Raw hit identities and multiplicity stay unchanged for the executable candidates.
    """
    candidates = setter_hits(repo, head, names, computed=True)
    if candidates is None:
        return None
    strings, found, seen = GoStrings(repo, head), [], []
    wanted = set(candidates)
    named = re.compile("|".join(rf"\b{re.escape(name)}\b" for name in names))
    try:
        for rel in sorted({rel for rel, _ in candidates}):
            source = strings.file(rel)
            if source is None:
                return None
            text, code = source[:2]
            # go_code masks incomplete literals too; they cannot establish non-code.
            for span in GO_CODE_SPAN.finditer(text):
                value = span[0]
                if value.startswith("//"):
                    continue
                if value.startswith("/*"):
                    if not value.endswith("*/"):
                        return None
                elif (len(value) < 2 or value[-1] != value[0]
                      or (value[0] != "`" and ("\n" in value or
                          (len(value[:-1]) - len(value[:-1].rstrip("\\"))) % 2))):
                    return None
            offset = 0
            for line in text.splitlines(keepends=True):
                hit = rel, line.strip()
                end = offset + len(line)
                if hit in wanted:
                    seen.append(hit)
                    for setter in GO_SELECTOR_SETTER.finditer(code, offset, end):
                        literal = GO_LITERAL_SETTER_ARGUMENT.match(text, setter.end())
                        if (setter[0] == "Clearenv"
                                or (setter[0] == "Env" and named.search(line))
                                or (setter[0] != "Env" and (literal is None or named.search(literal[0])))):
                            found.append(hit)
                            break
                offset = end
    except (UnicodeError, Failure):
        return None
    return sorted(found) if sorted(seen) == candidates else None


def variable_holds(repo: Repo, head: str, binding: dict, entry: dict) -> bool:
    """Whether a `variable_servers` entry holds at the pin, by what it binds for this pin: each body has its
    SHA-256 there (bound_bodies), among them the one declaration of the constant, which holds the
    variable's literal; some bound body reads the variable, and none reads any other part of the
    environment (variable_reads); each key the entry names is a string literal of a bound body, the one
    that starts its spans; and the search for an in-process setter of the variable (setter_hits) finds at
    the pin exactly the hits the entry rules out there, each as many times as the entry lists it, matched
    by file and line text."""
    bodies = bound_bodies(repo, head, binding["bodies"])
    if bodies is None:
        return False
    constants = [(rel, start, end) for rel, (_, spans, _) in bodies.items() for start, end, name in spans
                 if name == entry["constant"]]
    if len(constants) != 1:
        return False
    home, start, end = constants[0]
    if not go_literal(bodies[home][2], bodies[home][0], start, end, entry["variable"]):
        return False
    reads, keys = 0, set()
    for rel, (code, spans, text) in bodies.items():
        for start, end, _ in spans:
            own, other = variable_reads(text, code, start, end, entry, posixpath.dirname(rel) == posixpath.dirname(home))
            if other:
                return False
            reads += own
            keys |= {key for key in entry["keys"] if go_literal(text, code, start, end, key)}
    ruled_out = sorted((hit["file"], hit["text"]) for hit in binding["ruled_out"])
    return (reads > 0 and keys == set(entry["keys"])
            and setter_hits(repo, head, (entry["variable"], entry["constant"])) == ruled_out)


def variable_service(row: dict | None, variable: str) -> str | None:
    """The service entry of a row whose environment names the variable: where exactly one of its postgres
    entries lists the variable in its vars, that entry's established instance (service_keys), one of the
    row's service keys; else None."""
    holders = [entry for entry in (row or {}).get("postgres") or []
               if isinstance(entry, dict) and isinstance(entry.get("vars"), list) and variable in entry["vars"]]
    keys = service_keys({"postgres": holders})
    return keys[0] if len(holders) == 1 and len(keys) == 1 and keys[0] in service_keys(row) else None


def variable_servers(execution: Execution) -> dict[str, str]:
    """K3's third reading, "server by variable": by span key, the service entry that a `variable_servers`
    entry gives the spans of that key that name no server, in a row of two or more service entries
    (AMBIGUOUS_SERVER). The entry reads the test binaries it names, and shows three things at the run's pin
    (its jobs' head_sha): the helper that records the spans takes its server from the variable alone
    (variable_holds, which binds each body on the path from the read of the variable to the connection
    the spans' statements run on); a search of every .go file finds no in-process setter of the variable
    in a package the binary links, each hit it finds being one the entry rules out (setter_hits); and the
    row's environment names the variable, on exactly one of its service entries (variable_service). A key
    two entries give different services gets none."""
    repo, head = execution.job.plan.repo, execution.job.head_sha
    given: dict[str, set[str]] = defaultdict(set)
    for entry in NO_SERVER["variable_servers"]:
        if execution.package not in {repo.import_path(rel) for rel in entry["test_binaries"]}:
            continue
        service = variable_service(execution.row, entry["variable"])
        if service is not None and bound(repo, head, entry, variable_holds):
            for key in entry["keys"]:
                given[key].add(service)
    return {key: services.pop() for key, services in given.items() if len(services) == 1}


# The variable whose value names the variable that names a test binary's server in place of the default one
# (storetest's DatabaseURLFromEnv). go-cpu-exec.py records what the binary's environment held in it as the row's
# postgres_selector (`.github/scripts/go-cpu-exec.py#postgres_selector`).
SELECTOR_VARIABLE = "DISPATCH_TEST_DATABASE_URL_FROM"
# The wrapper's declarations at the pin that record postgres_selector, which a selector entry binds by hash: PG_VARS,
# the only variables it records as named; SELECTOR, the variable it reads; postgres_selector, which reads it; and
# run_and_record, which reads it from the environment it gives the binary, before the binary starts.
SELECTOR_PRODUCER = (".github/scripts/go-cpu-exec.py", ("PG_VARS", "SELECTOR", "postgres_selector", "run_and_record"))
# The producer and the CPU/Bazel joins and consumer whose file bytes a selector entry binds at the same pin.
SELECTOR_IO = frozenset((".github/scripts/go-cpu-exec.py", ".github/scripts/go-cpu-runner.py",
                         ".github/scripts/go_cpu_record.py", ".github/scripts/database_cost.py",
                         ".github/scripts/database_cost_bazel.py"))
# The fields of each state of a postgres_selector record.
SELECTOR_FIELDS = {"unset": {"state"}, "empty": {"state"}, "unsupported": {"state"},
                   "named": {"state", "variable", "named_nonempty"}}




def pin_modules(repo: Repo, head: str) -> list[tuple[str, str]] | None:
    """Each (module_dir, module_path) of every go.mod at head, longest module path first so nested modules
    match before enclosing ones. None where the pin cannot be read."""
    if head in repo.pin_modules:
        return repo.pin_modules[head]
    if pin_commit(repo, head):
        done = git_at(repo, "ls-tree", "-r", "-z", "--full-name", head)
        if done.returncode:
            repo.pin_modules[head] = None
            return None
        paths = [path.decode("utf-8", "replace") for meta, _, path in
                 (record.partition(b"\t") for record in done.stdout.split(b"\0"))
                 if meta.split()[1:2] == [b"blob"]]
    elif repo.run_heads == {head}:
        paths = [path.relative_to(repo.root).as_posix() for path in repo.root.rglob("go.mod")
                 if ".git" not in path.parts]
    else:
        repo.pin_modules[head] = None
        return None
    modules = []
    for rel in sorted(paths):
        if rel != "go.mod" and not rel.endswith("/go.mod"):
            continue
        data = pin_source(repo, head, rel)
        if data is None:
            continue
        found = go_cpu_record.GO_MODULE.search(data.decode("utf-8", "replace"))
        if found:
            modules.append((posixpath.dirname(rel) or ".", found.group(1)))
    modules.sort(key=lambda item: (-len(item[1]), item[0]))
    repo.pin_modules[head] = modules
    return modules


def pin_package_dir(repo: Repo, head: str, import_path: str) -> str | None:
    """Repository-relative package directory for import_path at head, or None for stdlib/external packages."""
    modules = pin_modules(repo, head)
    if modules is None:
        return None
    for mod_dir, mod_path in modules:
        if import_path == mod_path or import_path.startswith(mod_path + "/"):
            suffix = import_path[len(mod_path):].lstrip("/")
            return posixpath.normpath(posixpath.join(mod_dir, suffix)) if suffix else mod_dir
    return None


def pin_import_path(repo: Repo, head: str, rel_dir: str) -> str | None:
    """Go import path of rel_dir at head from its nearest pinned go.mod, or None."""
    modules = pin_modules(repo, head)
    if modules is None:
        return None
    rel_dir = posixpath.normpath(rel_dir.strip("/")) if rel_dir.strip("/") else "."
    best = sorted(modules, key=lambda item: (-len(item[0]) if item[0] != "." else -1, item[0]))
    for mod_dir, mod_path in best:
        if mod_dir == ".":
            return mod_path if rel_dir == "." else f"{mod_path}/{rel_dir}"
        if rel_dir == mod_dir:
            return mod_path
        if rel_dir.startswith(mod_dir + "/"):
            return f"{mod_path}/{rel_dir[len(mod_dir) + 1:]}"
    return None


# A lexical scanner for Go string expressions, not a Go call graph or connection/data-flow evaluator.
GO_STRING_TOKEN = re.compile(r'//[^\n]*|/\*.*?\*/|"(?:\\.|[^"\\\n])*"|`[^`]*`|'
                             r"'(?:\\.|[^'\\\n])*'|[A-Za-z_]\w*|:=|==|[^\s]", re.S)
GO_STRING_ASSIGN = re.compile(r"(?m)^[ \t]*(?:(?:const|var)[ \t]+)?"
                              r"([A-Za-z_]\w*(?:[ \t]*,[ \t]*[A-Za-z_]\w*)*)"
                              r"(?:[ \t]+string)?[ \t]*(?::=|=(?!=))[ \t]*")


def go_string_literal(literal: str) -> str | None:
    """Decode one Go interpreted/raw string, including byte/octal/Unicode escapes; reject invalid forms."""
    if len(literal) < 2 or literal[0] != literal[-1]:
        return None
    if literal[0] == "`":
        return literal[1:-1].replace("\r", "")
    if literal[0] != '"':
        return None
    value = bytearray()
    index, end = 1, len(literal) - 1
    escapes = {"a": 7, "b": 8, "f": 12, "n": 10, "r": 13, "t": 9, "v": 11, "\\": 92, '"': 34}
    try:
        while index < end:
            char = literal[index]
            index += 1
            if char != "\\":
                if char in "\r\n":
                    return None
                value.extend(char.encode("utf-8"))
                continue
            char = literal[index]
            index += 1
            if char in escapes:
                value.append(escapes[char])
            elif char in "xXuU" and char != "X":
                width = {"x": 2, "u": 4, "U": 8}[char]
                digits = literal[index:index + width]
                if len(digits) != width or not re.fullmatch(r"[0-9a-fA-F]+", digits):
                    return None
                number_ = int(digits, 16)
                if char == "x":
                    value.append(number_)
                else:
                    if number_ > 0x10ffff or 0xd800 <= number_ <= 0xdfff:
                        return None
                    value.extend(chr(number_).encode("utf-8"))
                index += width
            elif char in "01234567":
                digits = char + literal[index:index + 2]
                if len(digits) != 3 or not re.fullmatch(r"[0-7]{3}", digits):
                    return None
                value.append(int(digits, 8))
                index += 2
            else:
                return None
        return value.decode("utf-8")
    except (IndexError, ValueError, UnicodeError):
        return None


def pin_go_sources(repo: Repo, head: str) -> list[str] | None:
    """Every Go source path at the exact pin, or None when neither supported source route reads it."""
    if head not in repo.go_sources:
        if pin_commit(repo, head):
            done = git_at(repo, "ls-tree", "-r", "-z", "--name-only", head)
            paths = (sorted(path.decode("utf-8") for path in done.stdout.split(b"\0") if path.endswith(b".go"))
                     if done.returncode == 0 else None)
        elif repo.run_heads == {head}:
            paths = sorted(path.relative_to(repo.root).as_posix() for path in repo.root.rglob("*.go")
                           if ".git" not in path.parts)
        else:
            paths = None
        repo.go_sources[head] = paths
    return repo.go_sources[head]


class GoStrings:
    """Resolve only Go literal/constant-alias/concatenation expressions in pinned source.

    Local string assignments are possible alternatives, not execution or connection facts. Unsupported
    expressions stay unresolved. No call, interface, callback or cached connection is evaluated here.
    """

    def __init__(self, repo: Repo, head: str, retain_source: bool = False):
        self.repo, self.head, self.retain_source = repo, head, retain_source
        self.raw: dict[str, str | None] = {}
        self.files: dict[str, tuple] = {}
        self.values: dict[tuple, set[str]] = {}
        self.dir_decls: dict[tuple[str, bool], dict[str, list[str]] | None] = {}
        self.import_specs: dict[str, list[tuple[str, str]]] = {}

    def text(self, rel: str) -> str | None:
        if rel not in self.raw:
            if not self.retain_source and len(self.raw) >= 2048:
                self.raw.clear()
            data = pin_source(self.repo, self.head, rel)
            try:
                self.raw[rel] = data.decode("utf-8") if data is not None else None
            except UnicodeError:
                self.raw[rel] = None
        return self.raw[rel]

    def global_files(self, directory: str, include_tests: bool) -> dict[str, list[str]] | None:
        key = (directory, include_tests)
        if key not in self.dir_decls:
            paths = pin_go_files(self.repo, self.head, directory, False)
            if paths is not None and include_tests:
                tests = pin_go_files(self.repo, self.head, directory, True)
                paths = (paths + tests) if tests is not None else None
            if paths is None:
                self.dir_decls[key] = None
            else:
                index: dict[str, list[str]] = defaultdict(list)
                decl_hint = re.compile(r"(?m)^[ \t]*(?:const|var)\b")
                for rel in paths:
                    raw = self.text(rel)
                    if raw is None or not decl_hint.search(raw):
                        continue
                    cached = self.files.get(rel) if self.retain_source else None
                    code = cached[1] if cached is not None else go_code(raw)
                    declarations = cached[2] if cached is not None else go_declared(code)
                    for names, start, end in declarations:
                        if end is not None and code.startswith(("const", "var"), start):
                            for declared in names:
                                index[declared].append(rel)
                self.dir_decls[key] = dict(index)
        return self.dir_decls[key]

    def file(self, rel: str) -> tuple | None:
        if rel not in self.files:
            if not self.retain_source and len(self.files) >= 512:
                self.files.clear()
            text = self.text(rel)
            if text is None:
                return None
            code = go_code(text)
            specs = go_import_specs(text, code)
            self.files[rel] = text, code, go_declared(code), dict(specs)
            if self.retain_source:
                self.import_specs[rel] = specs
        return self.files[rel]

    def tokens(self, text: str, start: int = 0, end: int | None = None) -> list[tuple[str, int, int]]:
        stop = len(text) if end is None else end
        return [(m[0], m.start(), m.end()) for m in GO_STRING_TOKEN.finditer(text, start, stop)
                if not m[0].startswith(("//", "/*"))]

    def expression(self, tokens: list, rel: str, position: int, seen: frozenset = frozenset()) -> set[str]:
        """Possible fully resolved string values of a literal/name/+ expression; nothing for other syntax."""
        if not tokens:
            return set()
        index = 0

        def atom() -> set[str]:
            nonlocal index
            if index >= len(tokens):
                return set()
            word = tokens[index][0]
            index += 1
            if word == "(":
                result = concat()
                if index >= len(tokens) or tokens[index][0] != ")":
                    return set()
                index += 1
                return result
            if word.startswith(('"', "`")):
                value = go_string_literal(word)
                return {value} if value is not None else set()
            if not re.fullmatch(r"[A-Za-z_]\w*", word):
                return set()
            if index + 1 < len(tokens) and tokens[index][0] == ".":
                member = tokens[index + 1][0]
                index += 2
                source = self.file(rel)
                path = source[3].get(word) if source else None
                directory = pin_package_dir(self.repo, self.head, path) if path else None
                if directory is None:
                    return set()
                return self.name(directory, member, None, seen)
            return self.name(posixpath.dirname(rel) or ".", word, (rel, position), seen)

        def concat() -> set[str]:
            nonlocal index
            result = atom()
            while index < len(tokens) and tokens[index][0] == "+":
                index += 1
                right = atom()
                result = {a + b for a in result for b in right}
            return result

        result = concat()
        return result if index == len(tokens) else set()

    def name(self, directory: str, name: str, local: tuple | None, seen: frozenset) -> set[str]:
        if local and local[1] >= 0:
            source = self.file(local[0])
            if source is not None:
                scope = next(((start, end) for _, start, end in source[2]
                              if end is not None and start <= local[1] < end), None)
                if scope is not None:
                    if source[1].startswith(("const", "var"), scope[0]):
                        global_scope = (local[0], -1) if local[0].endswith("_test.go") else None
                        return self.name(directory, name, global_scope, seen)
                    text, code = source[:2]
                    assignments = [match for match in GO_STRING_ASSIGN.finditer(code, *scope)
                                   if name in [item.strip() for item in match[1].split(",")]]
                    if not assignments:
                        header = code[scope[0]:code.find("{", scope[0], scope[1])]
                        if re.search(rf"\b{re.escape(name)}\b", header):
                            return set()
                        global_scope = (local[0], -1) if local[0].endswith("_test.go") else None
                        return self.name(directory, name, global_scope, seen)
                    local = (local[0], scope[0])
        is_local = bool(local and local[1] >= 0)
        include_tests = bool(local and local[0].endswith("_test.go"))
        marker = (directory, name, local) if is_local else (directory, name, include_tests)
        if marker in self.values:
            return self.values[marker]
        if marker in seen:
            return set()
        seen = seen | {marker}
        if is_local:
            paths: list[str] | None = [local[0]]
        else:
            index = self.global_files(directory, include_tests)
            if index is None:
                return set()
            paths = index.get(name, ())
        values: set[str] = set()
        for rel in paths:
            source = self.file(rel)
            if source is None:
                continue
            text, code, declarations, _ = source
            for names, start, end in declarations:
                if end is None:
                    continue
                global_ = (not is_local) and code.startswith(("const", "var"), start)
                if global_ and name not in names:
                    continue
                local_ = is_local and rel == local[0] and start <= local[1] < end
                if not (global_ or local_):
                    continue
                for assignment in GO_STRING_ASSIGN.finditer(code, start, end):
                    lhs = [item.strip() for item in assignment[1].split(",")]
                    if name not in lhs:
                        continue
                    expressions, current, depth = [], [], 0
                    for token in self.tokens(text, assignment.end(), end):
                        word = token[0]
                        if current and depth == 0 and ("\n" in text[current[-1][2]:token[1]]
                                                      and current[-1][0] != "+"):
                            break
                        if depth == 0 and word in (",", ";", "}"):
                            expressions.append(current)
                            current = []
                            if word != ",":
                                break
                            continue
                        current.append(token)
                        depth += 1 if word == "(" else (-1 if word == ")" else 0)
                    if current:
                        expressions.append(current)
                    which = lhs.index(name)
                    if which < len(expressions):
                        values |= self.expression(expressions[which], rel, assignment.start(), seen)
        self.values[marker] = values
        return values


def selector_source(repo: Repo, head: str) -> set[str] | None:
    """Packages with a resolved selector-name environment read, including initializers and closures.

    This is positive discovery only. Failure to resolve another expression is not an independence proof.
    The separate compiled-context caller classifier narrows row_service for caller-supplied or unresolved
    spans; this lexical scanner itself never infers a connection.
    """
    if head not in repo.selector_source:
        found = pin_grep(repo, head, ["-E", "-e", r"\b(Getenv|LookupEnv|Environ)\b"])
        if found is None:
            return None
        strings, packages = GoStrings(repo, head), set()
        # No declarations, calls or connection carriers are traversed: only the name supplied to env reads.
        for rel in sorted({path for path, _ in found}):
            source = strings.file(rel)
            if source is None:
                return None
            text, code, _, imports = source
            matches = list(GO_ENV_READ.finditer(code))
            for match, (_, argument) in zip(matches, env_reads(text, code, 0, len(code)), strict=True):
                if argument is None:
                    continue
                receiver = re.search(r"([A-Za-z_]\w*)\s*\.\s*$", code[:match.start()])
                module = imports.get(receiver[1]) if receiver else imports.get(".")
                if module not in ("os", "syscall"):
                    continue
                tokens = [(m[0], m.start(), m.end()) for m in GO_STRING_TOKEN.finditer(argument)
                          if not m[0].startswith(("//", "/*"))]
                if SELECTOR_VARIABLE in strings.expression(tokens, rel, match.start()):
                    packages.add(posixpath.dirname(rel) or ".")
        repo.selector_source[head] = packages
    return repo.selector_source[head]


def selector_emits(repo: Repo, head: str, key: str, directories: set[str]) -> bool | None:
    """Find a resolved key in Start's third argument in selector-reading packages, including local alternatives."""
    cache_key = (head, tuple(sorted(directories)))
    if cache_key not in repo.selector_emissions:
        strings, keys = GoStrings(repo, head), set()
        for directory in cache_key[1]:
            paths = pin_go_files(repo, head, directory, False)
            tests = pin_go_files(repo, head, directory, True)
            if paths is None or tests is None:
                return None
            for rel in paths + tests:
                raw = strings.text(rel)
                if raw is None:
                    return None
                if "Start(" not in raw and "Start " not in raw and "Start\t" not in raw:
                    continue
                source = strings.file(rel)
                if source is None:
                    return None
                text, code, _, imports = source
                aliases = {alias for alias, path in imports.items() if path.endswith("/testdbcost")}
                own_pkg = go_package(code) == "testdbcost"
                if not aliases and not own_pkg:
                    continue
                tokens = strings.tokens(text)
                for index, token in enumerate(tokens):
                    if token[0] != "Start" or index + 1 == len(tokens) or tokens[index + 1][0] != "(":
                        continue
                    qualified = index >= 2 and tokens[index - 1][0] == "." and tokens[index - 2][0] in aliases
                    own = own_pkg and not (index and tokens[index - 1][0] == ".")
                    if not (qualified or own):
                        continue
                    depth, argument, start = 0, 0, index + 2
                    for stop in range(index + 2, len(tokens)):
                        word = tokens[stop][0]
                        if depth == 0 and word in (",", ")"):
                            if argument == 2:
                                keys |= strings.expression(tokens[start:stop], rel, token[1])
                                break
                            argument += 1
                            start = stop + 1
                            if word == ")":
                                break
                        elif word in ("(", "[", "{"):
                            depth += 1
                        elif word in (")", "]", "}"):
                            depth -= 1
        repo.selector_emissions[cache_key] = keys
    return key in repo.selector_emissions[cache_key]


def pin_string_sites(repo: Repo, head: str, value: str) -> list[tuple[str, int, int]] | None:
    """Resolved literal/alias/concatenation sites of value for conservative whole-pin containment."""
    cache_key = (head, value)
    if cache_key in repo.string_sites:
        return repo.string_sites[cache_key]
    paths = pin_go_sources(repo, head)
    if paths is None:
        return None
    strings, sites = GoStrings(repo, head), []
    for rel in paths:
        source = strings.file(rel)
        if source is None:
            return None
        tokens = strings.tokens(source[0])

        def atom_end(index: int) -> int:
            if index >= len(tokens):
                return index
            if tokens[index][0] == "(":
                depth = 1
                index += 1
                while index < len(tokens) and depth:
                    depth += 1 if tokens[index][0] == "(" else (-1 if tokens[index][0] == ")" else 0)
                    index += 1
                return index
            index += 1
            if index + 1 < len(tokens) and tokens[index][0] == ".":
                index += 2
            return index
        # Only the literal/name/+ grammar is interpreted. Every resolved alternative is retained.
        for index, token in enumerate(tokens):
            word, start, end = token
            if not (word == "(" or word.startswith(('"', "`")) or re.fullmatch(r"[A-Za-z_]\w*", word)):
                continue
            if word.startswith(('"', "`")) and go_string_literal(word) == value:
                sites.append((rel, start, end))
            stop = atom_end(index)
            while stop + 1 < len(tokens) and tokens[stop][0] == "+":
                stop = atom_end(stop + 1)
            # Resolving every unrelated identifier across a pin is neither needed nor a Go evaluator.
            # Names are considered at concatenations, assignments, environment reads and call arguments.
            previous = tokens[index - 1][0] if index else ""
            if stop > index + 1 or previous in ("=", ":=", "(", ",", "return"):
                if value in strings.expression(tokens[index:stop], rel, start):
                    sites.append((rel, start, tokens[stop - 1][2]))
    repo.string_sites[cache_key] = sorted(set(sites))
    return repo.string_sites[cache_key]


def span_selector_dependence(repo: Repo, head: object, bin_pkg: str, span_key: object) -> str:
    """Known selector keys validate first; other spans pass through the separate compiled-context caller
    classifier before row_service, without an independence-by-absence claim."""
    if not isinstance(head, str) or pin_go_sources(repo, head) is None:
        return "unreadable"
    if any(span_key in entry["keys"] for entry in NO_SERVER["selector_servers"]):
        return "dependent"
    packages = selector_source(repo, head)
    if packages is None:
        return "unreadable"
    if not isinstance(span_key, str) or not packages:
        return "legacy"
    emitted = selector_emits(repo, head, span_key, packages)
    if emitted is None:
        return "unreadable"
    return "dependent" if emitted else "legacy"




def selector_choice(row: dict | None, supported: tuple[str, ...]) -> tuple[str | None, str | None]:
    """What the row's postgres_selector (`.github/scripts/go-cpu-exec.py#postgres_selector`) shows the bound chooser
    took: (None, None) for its default variable, where the record is `unset` or `empty` or names a variable whose
    own value is empty; (variable, None) for a named variable of supported (the pinned wrapper's PG_VARS) whose own
    value is not empty; else (None, why), naming none of the record's values. A row with no record is unrecorded,
    never unset. A record that is no object, whose state is none of the four or whose fields are not its state's,
    an `unsupported` one, and a named one that the row's postgres entries contradict give no choice: the wrapper
    lists in vars every variable of PG_VARS whose value is not empty, and no other, so named_nonempty must be
    whether an entry lists the named variable."""
    if not isinstance(row, dict) or "postgres_selector" not in row:
        return None, "not read: the row records no postgres_selector"
    record = row["postgres_selector"]
    state = record.get("state") if isinstance(record, dict) else None
    if not isinstance(state, str) or set(record) != SELECTOR_FIELDS.get(state):
        return None, "not read: malformed postgres_selector"
    if state == "unsupported":
        return None, "not read: postgres_selector holds an unsupported value"
    if state != "named":
        return None, None
    variable, nonempty = record["variable"], record["named_nonempty"]
    if not isinstance(variable, str) or variable not in supported or type(nonempty) is not bool:
        return None, "not read: malformed postgres_selector"
    entries = row.get("postgres")
    if not isinstance(entries, list) or nonempty != any(
            isinstance(entry, dict) and isinstance(entry.get("vars"), list) and variable in entry["vars"] for entry in entries):
        return None, "not read: postgres_selector contradicts the row's postgres entries"
    return (variable if nonempty else None), None


def python_declarations(repo: Repo, head: str, group: dict[str, dict[str, str]]) -> dict[str, dict[str, ast.stmt]] | None:
    """A group of bound top-level declarations of Python files ({file: {name: SHA-256 of its text}}) at the run's
    pin: each file's bound declarations by name, or None where a file is not there or does not parse, a name is
    not declared there once, or a declaration's SHA-256 differs. A declaration's text is its source segment
    (ast.get_source_segment): a def or class from its keyword to its last line, an assignment whole, in UTF-8."""
    out = {}
    for rel, digests in group.items():
        data = pin_source(repo, head, rel)
        try:
            text = data.decode("utf-8") if data is not None else None
            tree = ast.parse(text) if text is not None else None
        except (UnicodeDecodeError, SyntaxError, ValueError):
            tree = None
        if tree is None:
            return None
        found: dict[str, ast.stmt | None] = {}
        for node in tree.body:
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                names = [node.name]
            elif isinstance(node, ast.Assign):
                names = [target.id for target in node.targets if isinstance(target, ast.Name)]
            elif isinstance(node, ast.AnnAssign) and isinstance(node.target, ast.Name):
                names = [node.target.id]
            else:
                names = []
            for name in names:
                found[name] = None if name in found else node
        for name, digest in digests.items():
            node = found.get(name)
            if node is None or hashlib.sha256(ast.get_source_segment(text, node).encode("utf-8")).hexdigest() != digest:
                return None
        out[rel] = {name: found[name] for name in digests}
    return out


def go_type_tokens(text: str) -> list[str]:
    """Tokens for the bounded signature/type reader, with Go's inserted field semicolons.

    Declaration spans, comment/literal masking and import decoding remain the shared Go readers'.
    This reader checks types and reviewed inputs, not execution or connection flow.
    """
    code = go_code(text)
    tokens, previous = [], 0
    for match in re.finditer(r"\.\.\.|<-|[A-Za-z_]\w*|\d+|[^\s]", code):
        newline = code.find("\n", previous, match.start())
        if newline >= 0 and go_statement_ends(code, newline):
            tokens.append(";")
        tokens.append(match[0])
        previous = match.end()
    return tokens


def go_type_group(tokens: list[str], start: int = 0) -> tuple[list[str], int]:
    """One balanced group and the first token after it; mismatched or missing closers refuse."""
    pairs, stack = {"(": ")", "[": "]", "{": "}"}, []
    if start >= len(tokens) or tokens[start] not in pairs:
        raise Failure("not read: unresolved Go signature group")
    for index in range(start, len(tokens)):
        token = tokens[index]
        if token in pairs:
            stack.append(pairs[token])
        elif token in (")", "]", "}"):
            if not stack or token != stack.pop():
                break
            if not stack:
                return tokens[start + 1:index], index + 1
    raise Failure("not read: unbalanced Go signature")


def go_type_split(tokens: list[str], delimiter: str = ",") -> list[list[str]]:
    """Split only outside balanced groups; unlike a depth counter, reject mismatched delimiters."""
    parts, start, index = [], 0, 0
    while index < len(tokens):
        if tokens[index] in ("(", "[", "{"):
            _, index = go_type_group(tokens, index)
            continue
        if tokens[index] in (")", "]", "}"):
            raise Failure("not read: unbalanced Go type")
        if tokens[index] == delimiter:
            parts.append(tokens[start:index])
            start = index + 1
        index += 1
    parts.append(tokens[start:])
    return parts


def go_parameters(tokens: list[str]) -> list[tuple[str, list[str]]]:
    """Complete parameters in signature order, expanding grouped names and retaining unnamed inputs."""
    if not tokens:
        return []
    result, pending, named = [], [], None
    parts = go_type_split(tokens)
    for index, part in enumerate(parts):
        if not part and index == len(parts) - 1:
            continue
        if not part or len(go_type_split(part, ";")) != 1:
            raise Failure("not read: unresolved Go parameter")
        identifier = re.fullmatch(r"[A-Za-z_]\w*", part[0]) is not None
        has_name = (identifier and part[0] not in ("func", "map", "chan", "struct", "interface")
                    and len(part) > 1 and part[1] not in (".", "|")
                    and (part[1] != "[" or go_type_group(part, 1)[1] < len(part)))
        if has_name:
            if named is False:
                raise Failure("not read: mixed named and unnamed Go parameters")
            result.extend((name, part[1:]) for name in [*pending, part[0]])
            pending, named = [], True
        elif len(part) == 1 and identifier:
            pending.append(part[0])
        else:
            if pending:
                if named is True:
                    raise Failure("not read: missing grouped Go parameter type")
                result.extend(("", [name]) for name in pending)
                pending = []
            if named is True:
                raise Failure("not read: mixed named and unnamed Go parameters")
            result.append(("", part))
            named = False
    if pending:
        if named is True:
            raise Failure("not read: missing grouped Go parameter type")
        result.extend(("", [name]) for name in pending)
    names = [name for name, _ in result if name and name != "_"]
    if len(names) != len(set(names)) or any(
            kind[0] == "..." and index != len(result) - 1
            for index, (_, kind) in enumerate(result)):
        raise Failure("not read: unresolved variadic or repeated Go parameter")
    return result


def go_type_node(tokens: list[str], depth: int = 0) -> tuple:
    """Parse type structure completely, including callback inputs/results and generic arguments."""
    if not tokens or depth > 64 or len(tokens) > 4096:
        raise Failure("not read: unresolved or oversized Go type")
    nested = lambda part: go_type_node(part, depth + 1)
    union = go_type_split(tokens, "|")
    if len(union) > 1:
        return "union", tuple(nested(part) for part in union)
    first = tokens[0]
    if first in ("*", "...", "~"):
        return first, nested(tokens[1:])
    if first == "(":
        inner, stop = go_type_group(tokens)
        if stop != len(tokens):
            raise Failure("not read: unresolved parenthesized Go type")
        return nested(inner)
    if first == "[":
        length, stop = go_type_group(tokens)
        if any(token in (";", "{", "}") for token in length):
            raise Failure("not read: unresolved Go array length")
        return ("array" if length else "slice"), nested(tokens[stop:])
    if first in ("chan", "<-"):
        start = 2 if tokens[:2] in (["<-", "chan"], ["chan", "<-"]) else 1
        if first == "<-" and start != 2:
            raise Failure("not read: unresolved Go channel")
        direction = "recv" if first == "<-" else ("send" if start == 2 else "both")
        return "chan", direction, nested(tokens[start:])
    if first == "map":
        key, stop = go_type_group(tokens, 1)
        if tokens[1] != "[":
            raise Failure("not read: unresolved Go map")
        return "map", nested(key), nested(tokens[stop:])
    if first == "func":
        parameters, stop = go_type_group(tokens, 1)
        if tokens[1] != "(":
            raise Failure("not read: unresolved Go function type")
        arguments = tuple((name, nested(kind)) for name, kind in go_parameters(parameters))
        results = tokens[stop:]
        if results and results[0] == "(":
            result_parameters, stop = go_type_group(results)
            if stop != len(results):
                raise Failure("not read: unresolved Go function results")
            returned = tuple(nested(kind) for _, kind in go_parameters(result_parameters))
        else:
            returned = (nested(results),) if results else ()
        return "func", arguments, returned
    if first in ("struct", "interface"):
        members, stop = go_type_group(tokens, 1)
        if tokens[1] != "{" or stop != len(tokens):
            raise Failure("not read: unresolved Go aggregate type")
        fields = []
        for part in go_type_split(members, ";"):
            if not part:
                continue
            # go_code keeps tag delimiters, but their contents have no type meaning.
            if len(part) >= 2 and part[-1] in ('"', "`") and part[-2] == part[-1]:
                part = part[:-2]
            if first == "interface" and len(part) > 1 and part[1] == "(":
                fields.append((part[0], nested(["func", *part[1:]])))
            elif first == "interface":
                fields.append(("", nested(part)))
            else:
                fields.extend((name, nested(kind)) for name, kind in go_parameters(part))
        return first, tuple(fields)
    if not re.fullmatch(r"[A-Za-z_]\w*", first) or first in GO_KEYWORDS:
        raise Failure("not read: unresolved Go named type")
    qualifier, name, stop = "", first, 1
    if len(tokens) > 1 and tokens[1] == ".":
        if len(tokens) < 3 or not re.fullmatch(r"[A-Za-z_]\w*", tokens[2]):
            raise Failure("not read: unresolved Go qualified type")
        qualifier, name, stop = first, tokens[2], 3
    arguments = ()
    if stop < len(tokens) and tokens[stop] == "[":
        inner, stop = go_type_group(tokens, stop)
        arguments = tuple(nested(part) for part in go_type_split(inner))
    if stop != len(tokens):
        raise Failure("not read: unresolved Go type suffix")
    return "name", qualifier, name, arguments


def go_origin_signature(source: str, name: str) -> tuple[list, dict]:
    """Parse a complete package function signature; results are syntax, not incoming connections."""
    name = name.partition("@")[0]
    tokens = go_type_tokens(source)
    if tokens[:2] != ["func", name]:
        raise Failure("not read: origin is not a package function")
    index, generics = 2, {}
    if index < len(tokens) and tokens[index] == "[":
        parameters, index = go_type_group(tokens, index)
        for parameter, kind in go_parameters(parameters):
            if not parameter:
                raise Failure("not read: unresolved Go type parameter")
            generics[parameter] = go_type_node(kind)
    parameters, index = go_type_group(tokens, index)
    parsed = [(parameter, " ".join(kind), go_type_node(kind)) for parameter, kind in go_parameters(parameters)]
    # Find the body only after consuming the entire result, which may itself contain braces.
    rest = tokens[index:]
    stop, cursor = None, 0
    while cursor < len(rest):
        if rest[cursor] in ("(", "[", "{"):
            _, after = go_type_group(rest, cursor)
            if rest[cursor] == "{" and after == len(rest):
                stop = cursor
                break
            cursor = after
        else:
            cursor += 1
    if stop is None:
        raise Failure("not read: unresolved origin body")
    results = rest[:stop]
    if results and results[0] == "(":
        result_parameters, end = go_type_group(results)
        if end != len(results):
            raise Failure("not read: unresolved origin results")
        for _, kind in go_parameters(result_parameters):
            go_type_node(kind)
    elif results:
        go_type_node(results)
    return parsed, generics


class GoOriginTypes:
    """Fail-closed input types, with callback direction and source-bound local type declarations."""

    def __init__(self, context: dict, bodies: dict, directory: str):
        self.context, self.bodies = context, bodies
        self.types = defaultdict(list)
        for rel, (text, code, _) in context["files"].items():
            if ((posixpath.dirname(rel) or ".") == directory
                    and go_package(code) == context["package"]):
                for names, start, end in go_declared(code):
                    if code.startswith("type", start):
                        for name in names:
                            self.types[name].append((rel, start, end))

    def local(self, name: str, arguments: tuple) -> tuple:
        declarations = self.types.get(name, ())
        if len(declarations) != 1:
            raise Failure("not read: unresolved origin parameter type")
        rel, start, end = declarations[0]
        if end is None or rel not in self.bodies or (start, end, name) not in self.bodies[rel][1]:
            raise Failure("not read: unbound origin parameter type")
        tokens = go_type_tokens(self.context["files"][rel][0][start:end])
        index, parameters = 2, []
        if len(tokens) > 2 and tokens[2] == "[":
            generic, index = go_type_group(tokens, 2)
            parameters = go_parameters(generic)
        if len(parameters) != len(arguments):
            raise Failure("not read: unresolved origin generic type")
        alias = index < len(tokens) and tokens[index] == "="
        return (rel, go_type_node(tokens[index + int(alias):]),
                {parameter: argument for (parameter, _), argument in zip(parameters, arguments)}, alias)

    def owns_connection(self, node: tuple, rel: str) -> bool:
        """Whether a direct foreign named type is a known connection owner, using this file's aliases."""
        if node[0] != "name" or not node[1] or node[3]:
            return False
        _, qualifier, name, _ = node
        imported = dict(self.context["files"][rel][2]).get(qualifier)
        return bool(imported and (
            imported in ("net/url", "database/sql")
            or imported.startswith("github.com/jackc/pgx")
            or (imported.rsplit("/", 1)[-1] in ("store", "testdb", "testpool")
                and name in ("Store", "Pool", "Conn", "Connection", "AdminPool", "Config"))))

    def check(self, node: tuple, rel: str, generics: dict, incoming: bool = True,
              seen: frozenset = frozenset(), path: str = "") -> list[str]:
        """Return callback paths; callback arguments go out, callback results come in.

        A callback receiving the chain's Store is not a caller supplying a Store.
        Its bound account must still prove the argument's origin and exclude redirection.
        Mutable outgoing containers are also inputs: the callback can write a replacement through them.
        """
        if len(seen) > 128:
            raise Failure("not read: oversized origin type proof")
        kind, *parts = node
        if kind in ("*", "slice", "map", "chan", "func", "..."):
            seen = seen | {("guard", item) for item in seen if item[0] == "type"}
        if kind == "scope":
            home, definition, parameters = parts
            return self.check(definition, home, dict(parameters), incoming, seen, path)
        if kind == "name":
            qualifier, name, arguments = parts
            if qualifier:
                imports = dict(self.context["files"][rel][2])
                imported = imports.get(qualifier)
                if imported is None:
                    raise Failure("not read: unresolved origin type import")
                if (imported, name) in (("testing", "TB"), ("testing", "T"), ("testing", "B"),
                                         ("testing", "F"), ("testing", "M"), ("context", "Context")):
                    return []
                if self.owns_connection(node, rel) and not incoming:
                    return []
                raise Failure("not read: connection-owning or unresolved origin input")
            if name in generics:
                if arguments:
                    raise Failure("not read: invalid generic type parameter input")
                marker = ("generic", rel, name, generics[name], incoming)
                if marker in seen:
                    raise Failure("not read: unresolved recursive generic input")
                return self.check(generics[name], rel, generics, incoming, seen | {marker}, path)
            if name not in self.types:
                if name in GO_BUILTIN_TYPES:
                    if arguments:
                        raise Failure("not read: invalid generic builtin input")
                    return []
                if name in ("any", "comparable"):
                    raise Failure("not read: unconstrained origin input")
                raise Failure("not read: unresolved origin parameter type")
            home, definition, substitutions, alias = self.local(name, arguments)
            marker = ("alias" if alias else "type", name, arguments, incoming)
            if marker in seen:
                if alias or ("guard", marker) not in seen:
                    raise Failure("not read: unresolved recursive origin type")
                return []
            if not alias:
                seen = frozenset(item for item in seen if item[0] != "alias")
            # Type arguments keep the caller's aliases and generic bindings, not the declaration's.
            substitutions = {parameter: ("scope", rel, argument, tuple(generics.items()))
                             for parameter, argument in substitutions.items()}
            return self.check(definition, home, substitutions, incoming, seen | {marker}, path)
        if kind == "func":
            parameters, results = parts
            callbacks = [path]
            for index, (name, parameter) in enumerate(parameters):
                callbacks += self.check(parameter, rel, generics, not incoming, seen,
                                        f"{path}.argument:{name or index}")
            for index, result in enumerate(results):
                callbacks += self.check(result, rel, generics, incoming, seen, f"{path}.result:{index}")
            return callbacks
        if kind in ("struct", "interface"):
            fields = parts[0]
            if kind == "interface" and not fields:
                raise Failure("not read: unconstrained origin interface")
            return [callback for name, field in fields for callback in
                    self.check(field, rel, generics, incoming, seen, f"{path}.{name}" if name else path)]
        if kind == "chan":
            direction, element = parts
            return self.check(element, rel, generics, incoming or direction != "recv", seen, path)
        if not incoming and kind in ("*", "slice", "map", "..."):
            # A direct Store pointer is needed by Fill; pointers to containers or to another pointer are not.
            incoming = kind != "*" or not self.owns_connection(parts[0], rel)
        children = parts[0] if kind == "union" else parts
        return [callback for child in children for callback in
                self.check(child, rel, generics, incoming, seen, path)]

    def plumbing(self, node: tuple, rel: str, seen: frozenset = frozenset()) -> bool:
        pointer = node[0] == "*"
        inner = node[1] if pointer else node
        if inner[0] != "name" or inner[3]:
            return False
        _, qualifier, name, _ = inner
        if qualifier:
            imported = dict(self.context["files"][rel][2]).get(qualifier)
            return ((not pointer and (imported, name) in (("testing", "TB"), ("context", "Context")))
                    or (pointer and imported == "testing" and name in ("T", "B", "F", "M")))
        if name in seen or name not in self.types:
            return False
        home, definition, _, alias = self.local(name, ())
        return alias and self.plumbing(("*", definition) if pointer else definition, home, seen | {name})


def entry_roots(entry: dict) -> list[str]:
    """Validate the unique, normalized binary-root directories owned by an entry."""
    roots = entry.get("test_binaries")
    if (not isinstance(roots, list) or not roots
            or any(not isinstance(root, str) or posixpath.normpath(root) != root for root in roots)
            or len(set(roots)) != len(roots)):
        raise Failure("unresolved")
    return roots


def files_hold(repo: Repo, head: str, digests: dict[str, str]) -> bool:
    """Whether every bound whole-file digest matches this exact source pin."""
    for rel, digest in digests.items():
        data = pin_source(repo, head, rel)
        if data is None or hashlib.sha256(data).hexdigest() != digest:
            return False
    return True


def go_source_refused(text: str, code: str, specs: list[tuple[str, str]],
                      bound_imports: set[str], strict: bool) -> bool:
    """Reject linkname directives and unsafe imports without mistaking raw-string text for a directive."""
    return (any(not go_in_raw(code, match.start())
                for match in re.finditer(r"(?m)^[ \t]*//go:linkname\b", text))
            or any(alias == "." and path in bound_imports for alias, path in specs)
            or (strict and any(alias == "." or (alias == "_" and path != "embed") for alias, path in specs)))


def declares(bodies: dict, rel: str, name: str) -> bool:
    """Whether the bound file contains the named declaration."""
    return rel in bodies and any(declared == name for _, _, declared in bodies[rel][1])


def evidence_has_literal(bodies: dict, evidence: list[dict], literal: str) -> bool:
    """Whether an individually cited bound declaration contains this Go string literal."""
    return any(go_literal(bodies[item["file"]][2], bodies[item["file"]][0], start, end, literal)
               for item in evidence for start, end, name in bodies[item["file"]][1] if name == item["name"])


def selector_context(repo: Repo, head: str, entry: dict, bodies: dict) -> dict:
    """Resolve entry-owned binary roots, and bindable source in roots and bound directories.

    Dependency tests are not compiled into an importing binary.
    Unknown roots, missing files, duplicate import names and unresolved repository imports refuse.
    """
    roots = entry_roots(entry)
    directories = {entry["package"], *(posixpath.dirname(rel) or "." for rel in bodies), *roots}
    files = {}
    checked: set[str] = set()
    for directory in sorted(directories):
        imported = pin_import_path(repo, head, directory)
        sources, tests = pin_go_files(repo, head, directory, False), []
        if directory in roots:
            tests = pin_test_files(repo, head, directory)
        if (imported is None or pin_package_dir(repo, head, imported) != directory or sources is None
                or tests is None or not sources + tests or (directory in roots and not tests)):
            raise Failure("not read: unresolved selector compilation context")
        for rel in sources + tests:
            data = pin_source(repo, head, rel)
            try:
                text = data.decode("utf-8") if data is not None else None
            except UnicodeError:
                text = None
            if text is None:
                raise Failure("not read: unreadable selector source")
            code = go_code(text)
            specs = go_import_specs(text, code)
            if go_package(code) is None:
                raise Failure("not read: unresolved selector source package")
            aliases = [alias for alias, _ in specs if alias != "_"]
            if len(aliases) != len(set(aliases)):
                raise Failure("not read: unresolved selector import aliases")
            for _, path in specs:
                dependency = pin_package_dir(repo, head, path)
                if dependency is not None and dependency not in checked:
                    if not pin_go_files(repo, head, dependency, False):
                        raise Failure("not read: unresolved selector repository import")
                    checked.add(dependency)
            files[rel] = text, code, specs
    chooser_files = [rel for rel, (_, spans, _) in bodies.items() if (posixpath.dirname(rel) or ".") == entry["package"]
                     and any(name == entry["chooser"] for _, _, name in spans)]
    if len(chooser_files) != 1 or chooser_files[0] not in files:
        raise Failure("not read: unresolved chooser source context")
    package = go_package(files[chooser_files[0]][1])
    return {"roots": set(roots), "directories": directories, "files": files, "package": package}


def selector_evidence(evidence: object, bodies: dict, required: tuple[str, str] | None = None) -> bool:
    """Reviewed accounts cite individual bound declarations, never just a filename or an origin name."""
    if not isinstance(evidence, list) or not evidence:
        return False
    references = []
    for item in evidence:
        if not isinstance(item, dict) or set(item) != {"file", "name"}:
            return False
        rel, name = item["file"], item["name"]
        if (not isinstance(rel, str) or not isinstance(name, str) or not declares(bodies, rel, name)):
            return False
        references.append((rel, name))
    return required is None or required in references


def origin_inputs(types: GoOriginTypes, parameters: list, rel: str, generics: dict) -> list[tuple]:
    """Check every input type and retain ordered non-plumbing inputs with their callback paths."""
    expected = []
    for parameter, spelling, node in parameters:
        callbacks = types.check(node, rel, generics, path=parameter)
        if not types.plumbing(node, rel):
            expected.append((parameter, spelling, callbacks))
    return expected


def selector_origins(entry: dict, binding: dict, bodies: dict, context: dict) -> set[str]:
    """Recompute the chooser's reverse reference closure at this pin, including production wrappers.

    Compiled tests may call proven origins without binding their own bodies.
    References to any other closure declaration require binding, in tests as in production.
    """
    declarations, held = {}, set()
    for rel, (_, code, _) in context["files"].items():
        if ((posixpath.dirname(rel) or ".") != entry["package"]
                or go_package(code) != context["package"]):
            continue
        for names, start, end in go_declared(code):
            if not code.startswith(("func", "var"), start):
                continue
            for name in names:
                if name in declarations or end is None:
                    raise Failure("not read: unresolved chooser declaration")
                declarations[name] = rel, start, end
                if rel in bodies and (start, end, name) in bodies[rel][1]:
                    held.add(name)
    closure = {entry["chooser"], entry["reader"]}
    for rel, (code, spans, text) in bodies.items():
        if (posixpath.dirname(rel) or ".") == entry["package"]:
            closure.update(name for start, end, name in spans if code.startswith("func", start)
                           and any(go_literal(text, code, start, end, key) for key in entry["keys"]))
    if not closure <= declarations.keys():
        raise Failure("not read: unresolved chooser reference roots")
    while True:
        previous = set(closure)
        for name, (rel, start, end) in declarations.items():
            targets = closure
            if rel.endswith("_test.go"):
                targets = {target for target in closure if "." in target or not target[:1].isupper()}
            pattern = "|".join(rf"\b{re.escape(target.rpartition('.')[2])}\b" for target in targets)
            if pattern and re.search(pattern, context["files"][rel][1][start:end]):
                closure.add(name)
        if previous == closure:
            break
    if any(name[:1].isupper() and context["files"][declarations[name][0]][1].startswith("var", declarations[name][1])
           for name in closure):
        raise Failure("not read: exported selector variable escapes caller containment")
    origins = {name for name in closure if "." not in name and name[:1].isupper()}
    proofs = binding.get("origins")
    if not closure <= held or not isinstance(proofs, dict) or set(proofs) != origins:
        raise Failure("not read: unbound or changed selector origin closure")
    types = GoOriginTypes(context, bodies, entry["package"])
    for name in sorted(origins):
        rel, start, end = declarations[name]
        proof = proofs[name]
        if (not isinstance(proof, dict) or proof.get("file") != rel
                or not isinstance(proof.get("connection"), str) or not proof["connection"].strip()
                or not selector_evidence(proof.get("evidence"), bodies, (rel, name))):
            raise Failure("not read: missing bound origin connection account")
        parameters, generics = go_origin_signature(context["files"][rel][0][start:end], name)
        expected = origin_inputs(types, parameters, rel, generics)
        accounts = proof.get("parameters")
        if not isinstance(accounts, list) or len(accounts) != len(expected):
            raise Failure("not read: incomplete selector origin parameter account")
        for account, (parameter, spelling, callbacks) in zip(accounts, expected):
            if (not isinstance(account, dict) or (account.get("name"), account.get("type")) != (parameter, spelling)
                    or any(not isinstance(account.get(field), str) or not account[field].strip()
                           for field in ("use", "not_url", "not_connection"))
                    or not selector_evidence(account.get("evidence"), bodies, (rel, name))):
                raise Failure("not read: changed or unproved selector origin parameter")
            reviewed = account.get("callbacks", [])
            if (not isinstance(reviewed, list) or any(not isinstance(item, dict) for item in reviewed)
                    or [item.get("path") for item in reviewed] != callbacks):
                raise Failure("not read: incomplete selector callback provenance")
            for callback in reviewed:
                if (callback.get("work") != "separate-keys"
                        or any(not isinstance(callback.get(field), str) or not callback[field].strip()
                               for field in ("arguments", "no_redirect"))
                        or not selector_evidence(callback.get("evidence"), bodies, (rel, name))):
                    raise Failure("not read: unresolved selector callback connection")
    return origins


def go_field_writes(field: str, code: str) -> list[tuple[int, int]]:
    """Field mutations/escapes in complete masked Go source, with conservative unknown comma uses.

    Balanced argument and statement context separates tuple targets from value-list reads.
    A function literal's body is a boundary: an enclosing call cannot hide its writes.
    """
    candidates = list(re.finditer(rf"\.\s*{re.escape(field)}\b|[{{,]\s*{re.escape(field)}\s*:(?!=)", code))
    if not candidates:
        return []
    tokens = [(match[0], match.start(), match.end()) for match in GO_STRING_TOKEN.finditer(code)]
    words = [token[0] for token in tokens]
    positions = {token[1]: index for index, token in enumerate(tokens)}
    groups, parents, stack = {}, {}, []
    for index, word in enumerate(words):
        parents[index] = stack[-1] if stack else None
        if word in ("(", "[", "{"):
            _, stop = go_type_group(words, index)
            groups[index] = stop
            stack.append(index)
        elif word in (")", "]", "}"):
            if not stack or groups[stack.pop()] != index + 1:
                raise Failure("not read: unbalanced Go field context")
    starts = {stop - 1: opened for opened, stop in groups.items()}
    writes = []

    def call_group(opened):
        return (words[opened] == "(" and opened > 0 and
                (words[opened - 1] in (")", "]") or (
                    re.fullmatch(r"[A-Za-z_]\w*", words[opened - 1])
                    and words[opened - 1] not in ("func", "if", "for", "switch", "select", "return"))))

    def target_end(stop):
        while stop < len(words):
            if words[stop] == "[":
                stop = groups[stop]
            elif (words[stop] == "." and stop + 1 < len(words)
                  and re.fullmatch(r"[A-Za-z_]\w*", words[stop + 1])):
                stop += 2
            else:
                break
        return stop

    for match in candidates:
        if code[match.start()] != ".":
            writes.append(match.span())
            continue
        index = positions[match.start()]
        if index == 0:
            writes.append(match.span())
            continue
        stop = target_end(index + 2)  # Dot and field identifier.
        # Find the receiver's primary expression, skipping balanced calls and indexes.
        begin = index - 1
        while begin >= 0:
            if words[begin] in (")", "]"):
                opened = starts[begin]
                begin = opened - 1 if words[begin] == "]" or call_group(opened) else opened
                if begin < opened:
                    continue
            if begin >= 2 and words[begin - 1] == ".":
                begin -= 2
            else:
                break
        if begin < 0 or not (words[begin] == "(" or re.fullmatch(r"[A-Za-z_]\w*", words[begin])):
            writes.append((match.start(), tokens[stop - 1][2]))
            continue
        # Parentheses preserve an assignment target or an address-taking operand.
        while True:
            operand = begin
            while operand and words[operand - 1] == "*":
                operand -= 1
            if (not operand or words[operand - 1] != "(" or call_group(operand - 1)
                    or groups[operand - 1] != stop + 1):
                break
            begin = operand - 1
            stop = target_end(stop + 1)
        end = tokens[stop - 1][2]
        if ((operand and words[operand - 1] == "&")
                or re.match(r"\s*(?:=(?!=)|(?:[+*/%&|^\-]|<<|>>|&\^)=|\+\+|--)", code[end:])):
            writes.append((match.start(), end))
            continue
        if stop >= len(words) or words[stop] != ",":
            continue
        parent, argument_read = parents[begin], False
        while parent is not None and words[parent] != "{":
            if call_group(parent):
                arguments, _ = caller_arguments(tokens, parent, words)
                # Unknown assignment syntax in an argument is not a value-list proof.
                argument_read = all(len(go_type_split([token[0] for token in argument], operator)) == 1
                                    for argument in arguments for operator in ("=", ":="))
                break
            parent = parents[parent]
        if argument_read:
            continue
        # Only the innermost block supplies statement context, never an outer callback's call.
        while parent is not None and words[parent] != "{":
            parent = parents[parent]
        start = tokens[parent][2] if parent is not None else 0
        # Include the receiver token so tokenization retains a semicolon inserted just before it.
        prefix = go_type_tokens(code[start:tokens[begin][2]])[:-1]
        prefix = go_type_split(prefix, ";")[-1]
        if (prefix and prefix[0] == "return") or any(
                len(go_type_split(prefix, operator)) > 1 for operator in ("=", ":=")):
            continue
        writes.append((match.start(), end))
    return writes


def selector_held(repo: Repo, head: str, binding: dict, entry: dict, bodies: dict, context: dict) -> bool:
    """Whole-pin key sites and chooser-only caller containment, in the entry's compiled-test context.

    Foreign helpers are not containment roots.
    Their bound reads and every bound directory's connection writes are still checked.
    """
    paths = pin_go_sources(repo, head)
    try:
        if paths is None:
            return False
        origins = selector_origins(entry, binding, bodies, context)
        mentions = pin_string_sites(repo, head, SELECTOR_VARIABLE)
    except Failure:
        return False
    directories = context["directories"]
    if mentions is None:
        return False
    mention_files = {rel for rel, _, _ in mentions}

    def contained(rel: str, begin: int, finish: int) -> bool:
        return rel in bodies and any(start <= begin and finish <= end for start, end, _ in bodies[rel][1])

    for key in entry["keys"]:
        try:
            sites = pin_string_sites(repo, head, key)
        except Failure:
            return False
        if not sites or any((posixpath.dirname(rel) or ".") != entry["package"] or not contained(rel, start, end)
                            for rel, start, end in sites):
            return False
    held_declarations = [name for rel, (code, spans, _) in bodies.items()
                         if (posixpath.dirname(rel) or ".") == entry["package"]
                         for start, _, name in spans if code.startswith(("func", "var"), start) and name not in origins]
    home_import = pin_import_path(repo, head, entry["package"])
    bound_imports = {pin_import_path(repo, head, directory) for directory in directories}
    if home_import is None or None in bound_imports or any(
            not isinstance(field, str) or not re.fullmatch(r"[a-z_]\w*", field)
            for field in entry["connection_fields"]):
        return False
    # Tuple targets and address-taking refuse conservatively rather than hiding an indirect write.
    for rel in paths:
        directory = posixpath.dirname(rel) or "."
        if rel.endswith("_test.go") and directory not in context["roots"]:
            continue
        if rel in context["files"]:
            text, code, specs = context["files"][rel]
        else:
            data = pin_source(repo, head, rel)
            try:
                text = data.decode("utf-8") if data is not None else None
                if text is None:
                    return False
                code = go_code(text)
                specs = go_import_specs(text, code)
            except (UnicodeError, Failure):
                return False
        # The pin-wide non-test superset is conservative when build tags cannot be resolved.
        if go_source_refused(text, code, specs, bound_imports, directory in directories or rel in mention_files):
            return False
        if directory in directories:
            pattern = rf"\b(?:{re.escape(entry['chooser'])}|{re.escape(entry['reader'])})\b"
            if (any(not contained(rel, match.start(), match.end()) for match in re.finditer(pattern, code))
                    or any(not contained(rel, start, end) for field in entry["connection_fields"]
                           for start, end in go_field_writes(field, code))):
                return False
        aliases = [alias for alias, path in specs if path == home_import and alias not in ("_", ".")]
        for name in held_declarations:
            bare = name.rpartition(".")[2]
            if directory == entry["package"] and go_package(code) == context["package"]:
                pattern = rf"\b{re.escape(bare)}\b"
            elif not bare[:1].isupper():
                continue
            elif "." in name:
                # Exported methods can be used through a value without a direct package import.
                pattern = rf"\.\s*{re.escape(bare)}\b"
            elif aliases:
                pattern = rf"\b(?:{'|'.join(re.escape(alias) for alias in aliases)})\s*\.\s*{re.escape(bare)}\b"
            else:
                continue
            if any(not contained(rel, match.start(), match.end()) for match in re.finditer(pattern, code)):
                return False
    return True


def selector_operations(repo: Repo, head: str, binding: dict, entry: dict, bodies: dict) -> bool:
    """Check per-key reviewed connection accounts against their exact bound span-start declarations.

    Accounts are source review evidence, not a data-flow inference from a key or a body hash.
    Callback work has separate keys, even when the chain supplies its URL or Store.
    """
    operations = binding.get("operations")
    if not isinstance(operations, dict) or set(operations) != set(entry["keys"]):
        return False
    callbacks = {(origin, callback["path"]) for origin, proof in binding["origins"].items()
                 for parameter in proof["parameters"] for callback in parameter.get("callbacks", [])}
    strings = GoStrings(repo, head)
    for key, proof in operations.items():
        if not isinstance(proof, dict):
            return False
        rel, name = proof.get("file"), proof.get("body")
        if (rel not in bodies or (posixpath.dirname(rel) or ".") != entry["package"]
                or proof.get("flow") != "chain-opened" or proof.get("mutable_escape") != "none"
                or any(not isinstance(proof.get(field), str) or not proof[field].strip()
                       for field in ("connection", "statements", "no_redirect"))
                or not selector_evidence(proof.get("evidence"), bodies, (rel, name))):
            return False
        reviewed = proof.get("callbacks")
        if (not isinstance(reviewed, list) or any(not isinstance(item, dict) for item in reviewed)
                or len(reviewed) != len(callbacks)
                or {(item.get("origin"), item.get("path")) for item in reviewed} != callbacks):
            return False
        code, spans, text = bodies[rel]
        homes = [(start, end) for start, end, declared in spans if declared == name and code.startswith("func", start)]
        if len(homes) != 1:
            return False
        start, end = homes[0]
        aliases = testdbcost_aliases(go_import_specs(text, code))
        tokens = strings.tokens(text, start, end)
        words = [token[0] for token in tokens]
        found = False
        for index, token in enumerate(tokens):
            if (token[0] != "Start" or index < 2 or tokens[index - 1][0] != "."
                    or tokens[index - 2][0] not in aliases or index + 1 >= len(tokens)
                    or tokens[index + 1][0] != "("):
                continue
            arguments, _ = caller_arguments(tokens, index + 1, words)
            found |= len(arguments) >= 3 and key in strings.expression(arguments[2], rel, token[1])
        if not found:
            return False
    return True


def selector_holds(repo: Repo, head: str, binding: dict, entry: dict) -> bool:
    """Whether a `selector_servers` entry holds at the pin, by what it binds for this pin. Each Go body has its
    SHA-256 there (bound_bodies): among them, in the entry's package, the one declaration of the default
    variable's constant, which holds that variable's literal, the one of the selector's constant, which holds
    SELECTOR_VARIABLE's, and the one of each of the chooser and the reader. The environment reads of each bound
    body are exactly the ones `reads` lists for it, by their argument's text, and none reads the whole
    environment; the chooser reads the selector's constant. Each key is a string literal of a bound body, and
    selector_held finds no key literal, mention of the chooser or reader, or connection field write outside them.
    Its files bind the producer, joins, consumer, root test files and non-test files of every bound directory.
    selector_origins recomputes and checks each origin's signature and ordered source-bound input accounts.
    selector_operations requires each key's bound span starter and chain-opened statement/callback provenance.
    Added or changed source, types, inputs or wrappers invalidate the entry.
    The producer, the wrapper's SELECTOR_PRODUCER declarations, has its SHA-256 there too: its SELECTOR is the
    selector, and its PG_VARS holds the default variable and each selected one. The search for a setter
    (source_setter_hits) of the default variable, the selector, their constants and each selected variable,
    computed setters too, finds exactly the executable hits the entry rules out, with their multiplicity."""
    bodies = bound_bodies(repo, head, binding["bodies"])
    if bodies is None:
        return False
    try:
        context = selector_context(repo, head, entry, bodies)
    except Failure:
        return False
    files = binding.get("files") or {}
    required_files = SELECTOR_IO | context["files"].keys()
    if not required_files <= set(files):
        return False
    if not files_hold(repo, head, files):
        return False
    producer = python_declarations(repo, head, binding["producer"])
    if producer is None or entry["selector"] != SELECTOR_VARIABLE:
        return False
    declared = [(rel, start, end, name) for rel, (_, spans, _) in bodies.items() for start, end, name in spans]
    for name, value in ((entry["constant"], entry["variable"]), (entry["selector_constant"], entry["selector"]),
                        (entry["chooser"], None), (entry["reader"], None)):
        homes = [(rel, start, end) for rel, start, end, declared_name in declared
                 if declared_name == name and posixpath.dirname(rel) == entry["package"]]
        if len(homes) != 1 or (value is not None and not go_literal(bodies[homes[0][0]][2], bodies[homes[0][0]][0],
                                                                    homes[0][1], homes[0][2], value)):
            return False
        if value is not None and not bodies[homes[0][0]][0].startswith("const", homes[0][1]):
            return False
    reads = entry["reads"]
    if not set(reads) <= {name for *_, name in declared} or entry["selector_constant"] not in reads.get(entry["chooser"], ()):
        return False
    keys = set()
    for rel, (code, spans, text) in bodies.items():
        for start, end, name in spans:
            arguments = [argument for _, argument in env_reads(text, code, start, end)]
            if None in arguments or sorted(arguments) != sorted(reads.get(name, [])):
                return False
            keys |= {key for key in entry["keys"] if go_literal(text, code, start, end, key)}
    try:
        if (keys != set(entry["keys"]) or not selector_held(repo, head, binding, entry, bodies, context)
                or not selector_operations(repo, head, binding, entry, bodies)):
            return False
    except Failure:
        return False
    wrapper, required = SELECTOR_PRODUCER
    declarations = producer.get(wrapper, {})
    if not set(required) <= set(declarations):
        return False
    try:
        variables = ast.literal_eval(declarations["PG_VARS"].value)
        selector = ast.literal_eval(declarations["SELECTOR"].value)
    except (AttributeError, ValueError, TypeError, SyntaxError):
        return False
    if (not isinstance(variables, tuple) or selector != entry["selector"].encode()
            or not {entry["variable"], *entry["selected"]} <= set(variables)):
        return False
    ruled_out = sorted((hit["file"], hit["text"]) for hit in binding["ruled_out"])
    names = (entry["variable"], entry["constant"], entry["selector"], entry["selector_constant"], *entry["selected"])
    return source_setter_hits(repo, head, names) == ruled_out


def selector_servers(execution: Execution) -> tuple[dict[str, str], str]:
    """Resolve observed choices only for keys whose exact entry passes strict source containment.
    Unbound cross-package caller-supplied keys receive no positive selector attribution.

    A record selector_choice gives no choice for (missing, malformed, unsupported or contradicted) is every
    dependent key's gap, whatever entry or service count the row has. Otherwise each entry that names the binary
    in its test_binaries and holds at the pin (selector_holds) gives each of its keys the service
    variable_service finds on this execution's own row for the variable the record shows the chooser took: the
    entry's default variable for `unset`, `empty` or a named variable whose value is empty, the named variable
    for one whose value is not empty, which the entry must admit in `selected`. There is no fallback: a chosen
    variable on no one established service, as where its URL did not parse, is a gap. The choice and the service
    are read for each execution, from its own row, and never kept by head, package or target; only source facts
    are kept, by pin (selector_source, span_selector_dependence, bound). A key two entries give different
    servers gets a gap."""
    repo, head, row = execution.job.plan.repo, execution.job.head_sha, execution.row
    variable, gap = selector_choice(row, repo.db_vars)
    if gap is not None:
        return {}, gap
    given: dict[str, set[str]] = defaultdict(set)
    for entry in NO_SERVER["selector_servers"]:
        if (execution.package not in {pin_import_path(repo, head, rel) for rel in entry["test_binaries"]}
                or not bound(repo, head, entry, selector_holds)):
            continue
        chosen = variable or entry["variable"]
        if chosen != entry["variable"] and chosen not in entry["selected"]:
            service = f"not read: the selector chose {chosen}, which selector entry {entry['id']} does not admit"
        else:
            service = (variable_service(row, chosen)
                       or f"not read: {chosen}, which the selector chose, is on no one established service of the row")
        for key in entry["keys"]:
            given[key].add(service)
    return ({key: services.pop() if len(services) == 1 else "not read: selector entries give the key different servers"
             for key, services in given.items()}, "not read: no bound selector entry gives the span's key")


def pinned_fact(cache: dict, marker: object, compute):
    """Memoize an immutable source fact, including failure, without caching execution decisions."""
    if marker not in cache:
        try:
            cache[marker] = compute()
        except (Failure, UnicodeError):
            cache[marker] = None
    if cache[marker] is None:
        raise Failure("unresolved")
    return cache[marker]


def caller_source_file(repo: Repo, head: str, rel: str) -> tuple:
    """Parse immutable caller source once per pin, shared by every compiled binary context."""
    def compute():
        if head not in repo.caller_strings:
            repo.caller_strings[head] = GoStrings(repo, head, retain_source=True)
        strings = repo.caller_strings[head]
        source = strings.file(rel)
        if source is None:
            raise Failure("unresolved")
        text, code, declared, _ = source
        package = go_package(code)
        if package is None:
            raise Failure("unresolved")
        specs = strings.import_specs[rel]
        aliases = [alias for alias, _ in specs if alias != "_"]
        if len(aliases) != len(set(aliases)):
            raise Failure("unresolved")
        declarations = {}
        for names, start, end in declared:
            if end is None:
                raise Failure("unresolved")
            for name in names:
                if (rel, name) in declarations:
                    if name not in ("init", "_"):
                        raise Failure("unresolved")
                    name = f"{name}@{start}"
                declarations[rel, name] = start, end
        emits = package == "testdbcost" or bool(testdbcost_aliases(specs))
        return text, code, specs, package, declarations, emits

    return pinned_fact(repo.caller_files, (head, rel), compute)


def caller_source_directory(repo: Repo, head: str, directory: str, tests: bool) -> tuple:
    """Cache source and test import edges separately: dependency-only tests stay outside the binary."""
    modes = repo.caller_directories.setdefault((head, directory), {})

    def compute():
        paths = pin_go_files(repo, head, directory, tests)
        if paths is None:
            raise Failure("unresolved")
        dependencies = []
        for rel in paths:
            for _, path in caller_source_file(repo, head, rel)[2]:
                dependency = pin_package_dir(repo, head, path)
                if dependency is not None:
                    dependencies.append(dependency)
        return paths, dependencies

    return pinned_fact(modes, tests, compute)


def caller_context(repo: Repo, head: str, bin_pkg: str) -> dict:
    """The binary root's source/tests and transitive repository dependencies' source, at one pin.

    As with selector_context, dependency tests are not compiled into the root.
    Build constraints are conservatively over-included; no Go driver or package initialization runs.
    """
    def compute():
        root = pin_package_dir(repo, head, bin_pkg)
        if root is None or pin_import_path(repo, head, root) != bin_pkg:
            raise Failure("unresolved")
        files, declarations, by_file, emitting_files = {}, {}, {}, set()
        by_dir_decls, by_dir_func, by_dir_vars = defaultdict(dict), defaultdict(dict), defaultdict(set)
        pending, directories = [root], set()
        while pending:
            directory = pending.pop()
            if directory in directories:
                continue
            directories.add(directory)
            sources, dependencies = caller_source_directory(repo, head, directory, False)
            tests, test_dependencies = caller_source_directory(repo, head, directory, True) if directory == root else ([], [])
            if not sources + tests or (directory == root and not tests):
                raise Failure("unresolved")
            pending.extend(dependencies)
            pending.extend(test_dependencies)
            for rel in sources + tests:
                facts = caller_source_file(repo, head, rel)
                files[rel] = facts[:3]
                declarations.update(facts[4])
                by_file[rel] = facts[4]
                by_dir_decls[directory].update(facts[4])
                for home, (start, _) in facts[4].items():
                    base_name = home[1].partition("@")[0]
                    if facts[1].startswith("var", start):
                        by_dir_vars[directory].add(base_name)
                    if "." not in base_name and facts[1].startswith("func", start):
                        functions = by_dir_func[directory]
                        functions[base_name] = None if base_name in functions else home
                if facts[5]:
                    emitting_files.add(rel)
        return {"roots": {root}, "directories": directories, "files": files, "strings": repo.caller_strings[head],
                "declarations": declarations, "by_file": by_file, "by_dir_decls": by_dir_decls,
                "by_dir_func": by_dir_func, "by_dir_vars": by_dir_vars, "emitting_files": emitting_files,
                "imports": {directory: pin_import_path(repo, head, directory) for directory in directories},
                "signatures": {}, "references": {}, "types": {}, "taints": {}, "decl_tokens": {},
                "body_tokens": {}, "literals": {}, "blocks": {}, "result_types": {}, "receiver_generics": {},
                "literal_bindings": {}, "param_at": {}}
    return pinned_fact(repo.caller_contexts, (head, bin_pkg), compute)


def caller_arguments(tokens: list, opened: int, words: list[str] | None = None) -> tuple[list[list], int]:
    """Call arguments using the shared balanced Go group reader, retaining original token positions."""
    if words is None:
        words = [token[0] for token in tokens]
    inner, stop = go_type_group(words, opened)
    arguments, start = [], opened + 1
    for part in go_type_split(inner):
        arguments.append(tokens[start:start + len(part)])
        start += len(part) + 1
    if not arguments[-1]:
        arguments.pop()
    return arguments, stop


def caller_signature(context: dict, home: tuple[str, str]) -> tuple[list, dict, str | None]:
    """Reuse the complete signature reader, with a method receiver represented as an extra input."""
    cache = context.setdefault("signatures", {})
    if home in cache:
        return cache[home]
    rel, name = home
    name = name.partition("@")[0]
    start, end = context["declarations"][home]
    text = context["files"][rel][0]
    source, receiver = text[start:end], None
    if "." in name:
        tokens = go_type_tokens(source)
        group, _ = go_type_group(tokens, 1)
        parameters = go_parameters(group)
        if len(parameters) != 1:
            raise Failure("unresolved")
        receiver = parameters[0][0] if parameters[0][0] not in ("", "_") else None
        # Only the receiver prefix is removed; go_origin_signature still parses the entire result/body.
        match = re.match(r"func\s*\([^)]*\)\s*", source)
        if match is None:
            raise Failure("unresolved")
        source = "func " + source[match.end():]
    parsed, generics = go_origin_signature(source, name.rpartition(".")[2])
    cache[home] = parsed, generics, receiver
    return cache[home]


def caller_name_pattern(context: dict, file: str, code: str, specs: list[tuple[str, str]],
                        target_rel: str, bare: str, method: bool) -> tuple[bool, str | None]:
    """Build the source reference pattern for a declaration in one compiled file, or None."""
    directory = posixpath.dirname(target_rel) or "."
    package = go_package(context["files"][target_rel][1])
    own = (posixpath.dirname(file) or ".") == directory and go_package(code) == package
    if own:
        return own, rf"(?<![\w.]){re.escape(bare)}\b" if not method else rf"\.\s*{re.escape(bare)}\b"
    if not bare[:1].isupper():
        return False, None
    if method:
        return False, rf"\.\s*{re.escape(bare)}\b"
    aliases = [alias for alias, path in specs
               if alias not in ("_", ".") and path == context["imports"][directory]]
    if not aliases:
        return False, None
    return False, rf"\b(?:{'|'.join(re.escape(alias) for alias in aliases)})\s*\.\s*{re.escape(bare)}\b"


def caller_references(context: dict, target: tuple[str, str]) -> list[tuple[tuple[str, str], int, list | None]]:
    """References, including function values, to a declaration in this binary's compiled context."""
    cache = context.setdefault("references", {})
    if target in cache:
        return cache[target]
    rel, name = target
    name = name.partition("@")[0]
    bare, method = name.rpartition(".")[2], "." in name
    found = []
    by_file = context["by_file"]
    for file, (source, code, specs) in context["files"].items():
        if bare not in code:
            continue
        own, pattern = caller_name_pattern(context, file, code, specs, rel, bare, method)
        if pattern is None:
            continue
        for home, (start, end) in by_file.get(file, {}).items():
            if code.find(bare, start, end) < 0:
                continue
            if own and not method and code.startswith("func", start):
                parameters, _, receiver = caller_signature(context, home)
                if receiver == bare or any(parameter == bare for parameter, _, _ in parameters):
                    continue
            body_start = code.find("{", start, end) if code.startswith("func", start) else start
            if body_start < 0:
                continue
            for match in re.finditer(pattern, code[body_start:end]):
                position = body_start + match.start()
                after = body_start + match.end()
                arguments = None
                if re.match(r"\s*\(", code[after:end]):
                    tokens = context["strings"].tokens(source, after, end)
                    arguments = caller_arguments(tokens, 0)[0] if tokens and tokens[0][0] == "(" else None
                found.append((home, position, arguments))
    cache[target] = found
    return found


def caller_types(context: dict, rel: str) -> GoOriginTypes:
    """Reuse the bound type reader for immutable declarations in one compiled package."""
    directory = posixpath.dirname(rel) or "."
    package = go_package(context["files"][rel][1])
    marker = directory, package
    cache = context.setdefault("types", {})
    if marker not in cache:
        bodies = {}
        for file, (text, code, _) in context["files"].items():
            if (posixpath.dirname(file) or ".") == directory:
                spans = [(start, end, name) for (_, name), (start, end) in context["by_file"].get(file, {}).items()]
                bodies[file] = code, spans, text
        cache[marker] = GoOriginTypes({**context, "package": package}, bodies, directory)
    return cache[marker]


def caller_inputs(context: dict, home: tuple[str, str], expression: str) -> set[str]:
    """Conservative parameter dependencies through local aliases and URL/config transformations.

    This discovers possible caller inputs, not a positive connection-flow proof.
    An unresolved input can only narrow attribution; reviewed bound accounts supply positive proof.
    """
    cache = context.setdefault("taints", {})
    if home not in cache:
        rel, _ = home
        parsed, _, receiver = caller_signature(context, home)
        types = caller_types(context, rel)
        names = {name for name, _, node in parsed if not types.plumbing(node, rel)}
        if receiver:
            names.add(receiver)
        start, end = context["declarations"][home]
        code = context["files"][rel][1]
        taints = {name: {name} for name in names}
        assignments = list(re.finditer(r"(?m)(?<![\w.])([A-Za-z_]\w*(?:\.\w+)?"
                                       r"(?:[ \t]*,[ \t]*[A-Za-z_]\w*)*)[ \t]*(?::=|=(?!=))[ \t]*([^\n;]+)",
                                       code[start:end]))
        for _ in range(len(assignments) + 1):
            changed = False
            for match in assignments:
                inputs = set().union(*(taints.get(word, taints.get(word.split(".")[0], set()))
                                       for word in re.findall(r"\b[A-Za-z_]\w*(?:\.\w+)*", match[2])))
                for name in re.split(r"\s*,\s*", match[1]):
                    old = taints.setdefault(name, set())
                    if not inputs <= old:
                        old.update(inputs)
                        changed = True
            if not changed:
                break
        cache[home] = names, taints
    _, taints = cache[home]
    return set().union(*(taints.get(word, set()) | taints.get(word.split(".")[0], set())
                        for word in re.findall(r"\b[A-Za-z_]\w*(?:\.\w+)*", go_code(expression))))


def caller_emitter_sites(repo: Repo, head: str, rel: str) -> list[tuple]:
    """Every recorder call or function-value reference, including initializers and nested functions.

    A function value is deliberately not assigned the arguments of some nearby call.
    Until its complete use is resolved it can emit any key and kind.
    """
    def compute():
        text, code, specs, package, declarations, emits = caller_source_file(repo, head, rel)
        sites = []
        if emits:
            strings = repo.caller_strings[head]
            aliases = testdbcost_aliases(specs)
            own = package == "testdbcost"
            for home, (start, end) in declarations.items():
                if not code.startswith(("func", "var"), start):
                    continue
                tokens = strings.tokens(text, start, end)
                words = [token[0] for token in tokens]
                for index, token in enumerate(tokens):
                    if token[0] not in ("Start", "Migration"):
                        continue
                    qualified = index >= 2 and words[index - 1] == "." and words[index - 2] in aliases
                    if not qualified and not (own and (index == 0 or words[index - 1] != ".")):
                        continue
                    if index and words[index - 1] == "func":
                        continue
                    if not qualified and index + 1 < len(tokens) and words[index + 1] == ":":
                        continue
                    arguments = None
                    if index + 1 < len(tokens) and words[index + 1] == "(":
                        arguments, _ = caller_arguments(tokens, index + 1, words)
                        if len(arguments) < (3 if token[0] == "Start" else 5):
                            raise Failure("unresolved")
                    sites.append((home, token[0], token[1], arguments))
        return sites

    return pinned_fact(repo.caller_emission_sites, (head, rel), compute)


def token_text(text: str, tokens: list) -> str:
    """The source slice covered by positioned tokens, or an empty string for no tokens."""
    return text[tokens[0][1]:tokens[-1][2]] if tokens else ""


def receiver_chain(tokens: list, index: int) -> int:
    """The first token of the dotted receiver preceding this method token."""
    start = index - 2
    while start >= 2 and tokens[start - 1][0] == ".":
        start -= 2
    return start


def caller_name_shadowed(context: dict, home: tuple, name: str) -> bool:
    """A local/closure binding cannot borrow the meaning of a file's import alias."""
    a, b = context["declarations"][home]
    code = context["files"][home[0]][1]
    if code.startswith("func", a):
        parameters, _, receiver = caller_signature(context, home)
        if receiver == name or any(parameter == name for parameter, _, _ in parameters):
            return True
    escaped = re.escape(name)
    return bool(re.search(
        rf"\b(?:var|const)\s+(?:\(\s*)?{escaped}\b|(?<![\w.]){escaped}"
        rf"(?:\s*,\s*[A-Za-z_]\w*)*\s*:=|\bfunc\s*\([^)]*\b{escaped}\b", code[a:b]))


def caller_closure_parameter(context: dict, home: tuple, identifier: str, position: int,
                             seen: frozenset) -> set[str] | None:
    """Resolve a parameter of a single non-escaping local closure from all direct calls in home."""
    rel, _ = home
    start, end = context["declarations"][home]
    text, code, _ = context["files"][rel]
    body = code[start:end]
    strings = context["strings"]
    enclosing = []
    for match in re.finditer(r"(?<![\w.])([A-Za-z_]\w*)\s*:=\s*func\s*\(([^)]*)\)", body):
        brace = body.find("{", match.end())
        if brace < 0:
            continue
        depth, finish = 0, None
        for cursor in range(brace, len(body)):
            char = body[cursor]
            if char == "{":
                depth += 1
            elif char == "}":
                depth -= 1
                if depth == 0:
                    finish = cursor + 1
                    break
        if finish is not None and start + brace <= position < start + finish:
            if re.search(rf"\b{re.escape(identifier)}\b", match[2]):
                enclosing.append((match[1], match[2], match.start(), brace, finish))
    if len(enclosing) != 1:
        return None
    closure_var, params_text, decl_start, brace, finish = enclosing[0]
    closure_body = body[brace:finish]
    if any(re.search(rf"\b{re.escape(identifier)}\b", nested[1])
           for nested in re.finditer(r"\bfunc\s*\(([^)]*)\)", closure_body)):
        return None
    if re.search(rf"&\s*{re.escape(identifier)}\b|(?<![\w.]){re.escape(identifier)}\s*(?::=|=(?!=)|[+*/%&|^\-]=)",
                 closure_body):
        return None
    parameters = go_parameters(go_type_tokens(params_text))
    positions = [index for index, (param, _) in enumerate(parameters) if param == identifier]
    if len(positions) != 1:
        return None
    if code.startswith("func", start):
        outer_params, _, receiver = caller_signature(context, home)
        if receiver == closure_var or any(param == closure_var for param, _, _ in outer_params):
            return None
    if re.search(rf"&\s*{re.escape(closure_var)}\b", body):
        return None
    result, calls = set(), 0
    for occurrence in re.finditer(rf"(?<![\w.]){re.escape(closure_var)}\b", body):
        if occurrence.start() == decl_start:
            continue
        after = occurrence.end()
        while after < len(body) and body[after].isspace():
            after += 1
        if after >= len(body) or body[after] != "(":
            return None  # Escaping function value or reassignment.
        call_tokens = strings.tokens(text, start + after, end)
        if not call_tokens or call_tokens[0][0] != "(":
            return None
        arguments, _ = caller_arguments(call_tokens, 0)
        if positions[0] >= len(arguments):
            return None
        values = caller_emitter_values(context, home, arguments[positions[0]], seen)
        if values is None:
            return None
        result.update(values)
        calls += 1
    return result if calls else None


def caller_emitter_values(context: dict, home: tuple, tokens: list,
                          seen: frozenset = frozenset()) -> frozenset[str] | None:
    """Complete string alternatives, or unknown; partial literal hits never prove disjointness.

    Fields, call results, shadowed closure inputs, mutable globals and escaping local aliases remain
    unknown. Parameter forwarding requires every compiled reference, not just the resolvable calls.
    """
    if seen:
        return _caller_emitter_values(context, home, tokens, seen)
    cache = context.setdefault("emitter_values", {})
    marker = home, tuple(tokens)
    if marker not in cache:
        cache[marker] = _caller_emitter_values(context, home, tokens, seen)
    return cache[marker]


def _caller_emitter_values(context: dict, home: tuple, tokens: list,
                           seen: frozenset) -> frozenset[str] | None:
    """Resolve alternatives without caching results that depend on an active recursion path."""
    strings = context["strings"]
    rel, name = home
    marker = home, tuple(token[0] for token in tokens)
    if not tokens or marker in seen or len(seen) > 64:
        return None
    seen = seen | {marker}
    words = [token[0] for token in tokens]
    if words[0] == "(":
        _, stop = go_type_group(words)
        if stop == len(words):
            return caller_emitter_values(context, home, tokens[1:-1], seen)
    parts = go_type_split(words, "+")
    if len(parts) > 1:
        result, offset = {""}, 0
        for part in parts:
            values = caller_emitter_values(context, home, tokens[offset:offset + len(part)], seen)
            if values is None:
                return None
            result = {left + right for left in result for right in values}
            offset += len(part) + 1
        return frozenset(result)
    if len(tokens) == 1 and words[0].startswith(('"', "`")):
        value = go_string_literal(words[0])
        return frozenset((value,)) if value is not None else None
    if len(tokens) not in (1, 3) or not re.fullmatch(r"[A-Za-z_]\w*", words[-1]):
        return None
    text, code, specs = context["files"][rel]
    start, end = context["declarations"][home]
    identifier = words[-1]
    if len(tokens) == 3:
        if caller_name_shadowed(context, home, words[0]):
            return None
        imported = dict(specs).get(words[0]) if words[1] == "." else None
        directory = pin_package_dir(strings.repo, strings.head, imported) if imported else None
        if directory is None:
            return None
    else:
        directory = posixpath.dirname(rel) or "."
        body = code[start:end]
        # A nested function may bind the same spelling to a different parameter or local.
        if any(re.search(rf"\b{re.escape(identifier)}\b", match[1])
               for match in re.finditer(r"\bfunc\s*\(([^)]*)\)", body)):
            values = caller_closure_parameter(context, home, identifier, tokens[0][1], seen)
            return frozenset(values) if values is not None else None
        if re.search(rf"(?m)\bvar\s+{re.escape(identifier)}\b[^\n=;]*(?:$|\n|;)", body):
            return None
        assign_re = re.compile(
            r"(?<![\w.])([A-Za-z_]\w*(?:[ \t]*,[ \t]*[A-Za-z_]\w*)*)"
            r"(?:[ \t]+string)?[ \t]*(?::=|=(?!=))[ \t]*"
        )
        assignments = [match for match in assign_re.finditer(body)
                       if identifier in [part.strip() for part in match[1].split(",")]]
        assigned_values: set[str] = set()
        if assignments:
            if re.search(rf"&\s*{re.escape(identifier)}\b|\b{re.escape(identifier)}\s*(?:\+\+|--|[+*/%&|^\-]=)", body):
                return None
            for assignment in assignments:
                lhs = [part.strip() for part in assignment[1].split(",")]
                which = lhs.index(identifier)
                expressions, current, depth = [], [], 0
                for token in strings.tokens(text, start + assignment.end(), end):
                    word = token[0]
                    if (depth == 0 and current and "\n" in text[current[-1][2]:token[1]]
                            and current[-1][0] != "+"):
                        break
                    if depth == 0 and word in (",", ";", "}"):
                        expressions.append(current)
                        current = []
                        if word != ",":
                            break
                        continue
                    current.append(token)
                    depth += int(word in ("(", "[", "{")) - int(word in (")", "]", "}"))
                if current:
                    expressions.append(current)
                if len(expressions) != len(lhs):
                    return None
                values = caller_emitter_values(context, home, expressions[which], seen)
                if values is None:
                    return None
                assigned_values.update(values)
        if code.startswith("func", start):
            parameters, _, receiver = caller_signature(context, home)
            positions = [index for index, (parameter, _, _) in enumerate(parameters) if parameter == identifier]
            if receiver == identifier:
                return None
            if positions:
                if len(positions) != 1:
                    return None
                references = caller_references(context, home)
                if not references:
                    base = name.partition("@")[0]
                    pkg_import = context["imports"].get(directory)
                    dot_imported = any(alias == "." and path == pkg_import
                                       for _, _, file_specs in context["files"].values()
                                       for alias, path in file_specs)
                    if ("." in base or base in ("init", "main")
                            or base.startswith(("Test", "Benchmark", "Fuzz", "Example"))
                            or dot_imported):
                        return None
                    return frozenset(assigned_values)
                result = set(assigned_values)
                for caller, _, arguments in references:
                    if arguments is None or positions[0] >= len(arguments):
                        return None
                    values = caller_emitter_values(context, caller, arguments[positions[0]], seen)
                    if values is None:
                        return None
                    result.update(values)
                return frozenset(result)
        if assignments:
            return frozenset(assigned_values) if assigned_values else None
    constants = [(target, a, b) for target, (a, b) in context["by_dir_decls"].get(directory, {}).items()
                 if target[1] == identifier and context["files"][target[0]][1].startswith("const", a)]
    if len(constants) != 1:
        return None
    target, a, b = constants[0]
    source, target_code = context["files"][target[0]][:2]
    spec = re.search(rf"(?m)(?:^|[\s(;])(?:const\s+)?{re.escape(identifier)}(?:\s+string)?\s*=(?!=)\s*",
                     target_code[a:b])
    if spec is None:
        return None
    expr_tokens, depth = [], 0
    for token in strings.tokens(source, a + spec.end(), b):
        word = token[0]
        if depth == 0 and (word in (";", ")", "}")
                           or (expr_tokens and "\n" in source[expr_tokens[-1][2]:token[1]]
                               and expr_tokens[-1][0] != "+")):
            break
        expr_tokens.append(token)
        depth += int(word in ("(", "[", "{")) - int(word in (")", "]", "}"))
    return caller_emitter_values(context, target, expr_tokens, seen)


def caller_matching_sites(context: dict, key: str, kinds: list[str] | None = None) -> list[tuple]:
    """All possibly matching sites; an unresolved key/kind/reference refuses either proof mode."""
    result = []
    for rel in sorted(context["emitting_files"]):
        for home, operation, position, arguments in caller_emitter_sites(
                context["strings"].repo, context["strings"].head, rel):
            if arguments is None:
                raise Failure("unresolved recorder function value")
            keys = ({"direct"} if operation == "Migration"
                    else caller_emitter_values(context, home, arguments[2]))
            actual_kinds = ({"migrate"} if operation == "Migration"
                            else caller_emitter_values(context, home, arguments[1]))
            if keys is not None and key not in keys:
                continue
            if actual_kinds is not None and kinds is not None and not actual_kinds.intersection(kinds):
                continue
            if keys is None or actual_kinds is None:
                raise Failure("unresolved possible recorder emitter")
            result.append((home, operation, position, arguments, actual_kinds))
    return result


def caller_key_parameter(context: dict, home: tuple, argument: list) -> int | None:
    """Locate a recorder key that is exactly one parameter of its enclosing function."""
    if len(argument) != 1 or not re.fullmatch(r"[A-Za-z_]\w*", argument[0][0]):
        return None
    start, _ = context["declarations"][home]
    if not context["files"][home[0]][1].startswith("func", start):
        return None
    parameters, _, _ = caller_signature(context, home)
    positions = [index for index, (name, _, _) in enumerate(parameters) if name == argument[0][0]]
    return positions[0] if len(positions) == 1 else None


def caller_emitters(context: dict, key: str, kinds: list[str] | None = None) -> set[tuple[str, str]]:
    """Every compiled matching emitter; absence and unresolved discovery never establish independence."""
    marker = key, tuple(sorted(kinds)) if kinds is not None else None
    cache = context.setdefault("emitters", {})
    if marker in cache:
        return cache[marker]
    sites = caller_matching_sites(context, key, kinds)
    emitted, projected, emission_bodies = set(), {}, set()

    def forwarded(home: tuple, argument: list, seen: frozenset) -> list[list[tuple]]:
        position = caller_key_parameter(context, home, argument)
        if position is None:
            return []
        step = home, argument[0][0]
        if step in seen:
            return []
        chains = []
        for caller, _, arguments in caller_references(context, home):
            if arguments is None or len(arguments) <= position:
                raise Failure("unresolved forwarded key reference")
            argument = arguments[position]
            edge = home, caller, arguments
            resolved = caller_emitter_values(context, caller, argument)
            if resolved is None:
                raise Failure("unresolved forwarded key")
            if key not in resolved:
                continue
            sub = forwarded(caller, argument, seen | {step})
            if sub:
                chains.extend([edge, *chain] for chain in sub)
            else:
                chains.append([edge])
        return chains

    for home, operation, _, arguments, _ in sites:
        if operation == "Start" and caller_key_parameter(context, home, arguments[2]) is not None:
            chains = forwarded(home, arguments[2], frozenset())
            if chains:
                needed = caller_connection_inputs(context, home)
                for chain in chains:
                    inputs = needed
                    for target, caller, call_arguments in chain:
                        target_params, _, _ = caller_signature(context, target)
                        source = context["files"][caller[0]][0]
                        supplied_inputs = set()
                        for index, (parameter, _, _) in enumerate(target_params):
                            if (parameter in inputs and index < len(call_arguments)
                                    and call_arguments[index]):
                                supplied_inputs |= caller_inputs(
                                    context, caller, token_text(source, call_arguments[index]))
                        inputs = supplied_inputs
                    projected.setdefault(caller, set()).update(inputs)
                    emitted.add(caller)
                emission_bodies.update(target for chain in chains for target, _, _ in chain)
                continue
        emitted.add(home)
    context.setdefault("emitter_inputs", {})[marker] = projected
    context.setdefault("emission_bodies", {})[marker] = emission_bodies
    cache[marker] = emitted
    return emitted


def caller_callback_timed(context: dict, home: tuple[str, str], parameter: str) -> bool:
    """Locate callback work inside recorded intervals, not an enclosing helper's lifecycle callbacks."""
    rel, _ = home
    start, end = context["declarations"][home]
    text, code, specs = context["files"][rel]
    tokens = context["strings"].tokens(text, start, end)
    words = [token[0] for token in tokens]
    aliases = testdbcost_aliases(specs)
    own = go_package(code) == "testdbcost"
    deferred = []
    for index, word in enumerate(words[:-1]):
        if word != "defer" or words[index + 1] != "func":
            continue
        cursor = index + 2
        while cursor < len(tokens) and words[cursor] != "{":
            if words[cursor] in ("(", "["):
                _, cursor = go_type_group(words, cursor)
            else:
                cursor += 1
        if cursor < len(tokens):
            _, stop = go_type_group(words, cursor)
            deferred.append((tokens[cursor][1], tokens[stop - 1][2]))
    invocations = [token[1] for index, token in enumerate(tokens[:-1])
                   if token[0] == parameter and words[index + 1] == "("
                   and (index == 0 or words[index - 1] != ".")]
    for index, token in enumerate(tokens[:-1]):
        word = token[0]
        if words[index + 1] != "(":
            continue
        qualified = index >= 2 and words[index - 1] == "." and words[index - 2] in aliases
        recorder = qualified or (own and (index == 0 or words[index - 1] != "."))
        if word == "Statement" or (word == "Migration" and recorder):
            arguments, _ = caller_arguments(tokens, index + 1, words)
            if any(item[0] == parameter for argument in arguments for item in argument):
                return True
        if word != "Start" or not recorder or (index and words[index - 1] == "func"):
            continue
        _, stop = caller_arguments(tokens, index + 1, words)
        prefix = index - 2 if qualified else index
        span = words[prefix - 2] if prefix >= 2 and words[prefix - 1] in (":=", "=") else None
        finish = end
        if span is not None:
            for other in range(stop, len(tokens) - 1):
                if (words[other] != "End" or other < 2 or words[other - 2:other] != [span, "."]
                        or words[other + 1] != "("):
                    continue
                if ((other >= 3 and words[other - 3] == "defer")
                        or any(a <= tokens[other][1] < b for a, b in deferred)):
                    continue
                finish = tokens[other][1]
                break
        if any(tokens[stop - 1][2] <= position < finish for position in invocations):
            return True
    return False


def parameter_role(context: dict, home: tuple, parameter: str, node: tuple,
                   types: GoOriginTypes, generics: dict, body: str) -> str | None:
    """Classify a used non-plumbing input without treating lifecycle callbacks as timed work."""
    rel = home[0]
    called = re.search(rf"(?<![\w.]){re.escape(parameter)}\s*\(", body)
    if node[0] == "func":
        try:
            types.check(node, rel, generics)
        except Failure:
            return "needed"
        return "needed" if caller_callback_timed(context, home, parameter) else None
    try:
        if not types.check(node, rel, generics):
            return None
        timed = called and caller_callback_timed(context, home, parameter)
    except Failure:
        return "needed" if called else "suspect"
    return "needed" if timed else "suspect"


def caller_connection_inputs(context: dict, home: tuple[str, str]) -> set[str]:
    """Possible incoming connection suppliers, following constructors and local helper calls."""
    cache = context.setdefault("connection_inputs", {})
    if home in cache:
        return cache[home]
    # A recursive path remains unresolved rather than being assigned a connection by absence.
    visiting = context.setdefault("connection_visiting", set())
    if home in visiting:
        raise Failure("unresolved")
    visiting.add(home)
    try:
        rel, _ = home
        start, end = context["declarations"][home]
        text, code, specs = context["files"][rel]
        directory = posixpath.dirname(rel) or "."
        types = caller_types(context, rel)
        parsed, generics, receiver = caller_signature(context, home)
        body = code[code.find("{", start, end):end]
        plumbing_names = {parameter for parameter, _, node in parsed if parameter and types.plumbing(node, rel)}
        needed, suspect = set(), set()
        for parameter, _, node in parsed:
            if not parameter or not re.search(rf"\b{re.escape(parameter)}\b", body) or parameter in plumbing_names:
                continue
            role = parameter_role(context, home, parameter, node, types, generics, body)
            if role == "needed":
                needed.add(parameter)
            elif role == "suspect":
                suspect.add(parameter)
        tokens = context["strings"].tokens(text, start, end)
        words = [token[0] for token in tokens]
        imported = dict(specs)
        for index in range(2, len(tokens) - 1):
            qualifier, dot, member = (tokens[index - 2][0], tokens[index - 1][0], tokens[index][0])
            if dot != "." or tokens[index + 1][0] != "(":
                continue
            path = imported.get(qualifier, "")
            if (path.startswith("github.com/jackc/pgx") or path == "database/sql") and member.startswith((
                    "Connect", "Open", "New")):
                arguments, _ = caller_arguments(tokens, index + 1, words)
                for argument in arguments:
                    expression = token_text(text, argument)
                    needed |= caller_inputs(context, home, expression)
            elif not path and member in ("Exec", "Query", "QueryRow", "Acquire", "Begin", "SendBatch",
                                         "Prepare", "CopyFrom", "Ping"):
                receiver_start = receiver_chain(tokens, index)
                expression = text[tokens[receiver_start][1]:tokens[index - 1][1]]
                inputs = caller_inputs(context, home, expression)
                if not inputs:
                    base = tokens[receiver_start][0]
                    if base in context["by_dir_vars"].get(directory, ()):
                        raise Failure("unresolved")
                needed |= inputs
            elif not path and suspect:
                receiver_start = receiver_chain(tokens, index)
                base = tokens[receiver_start][0]
                if base not in plumbing_names:
                    expression = text[tokens[receiver_start][1]:tokens[index - 1][1]]
                    needed |= caller_inputs(context, home, expression) & suspect
                    arguments, _ = caller_arguments(tokens, index + 1, words)
                    for argument in arguments:
                        if argument:
                            arg_expr = token_text(text, argument)
                            needed |= caller_inputs(context, home, arg_expr) & suspect
            elif suspect and (("." in path.split("/")[0] and not path.endswith("/testdbcost"))
                              or path in ("database/sql", "net")):
                arguments, _ = caller_arguments(tokens, index + 1, words)
                for argument in arguments:
                    if argument:
                        arg_expr = token_text(text, argument)
                        needed |= caller_inputs(context, home, arg_expr) & suspect
        # Resolve only bare calls actually present in this body, not reverse references across the binary.
        functions = context["by_dir_func"].get(directory, {})
        shadowed = {parameter for parameter, _, _ in parsed}
        if receiver:
            shadowed.add(receiver)
        body_start = code.find("{", start, end)
        for index, token in enumerate(tokens[:-1]):
            callee = token[0]
            if (token[1] < body_start or tokens[index + 1][0] != "("
                    or (index and tokens[index - 1][0] in (".", "func"))
                    or callee in shadowed or callee not in functions):
                continue
            target = functions[callee]
            if target is None:
                raise Failure("unresolved")
            if target == home:
                continue
            target_inputs = caller_connection_inputs(context, target)
            parameters, _, _ = caller_signature(context, target)
            arguments, _ = caller_arguments(tokens, index + 1, words)
            for position, (parameter, _, _) in enumerate(parameters):
                if parameter in target_inputs and position < len(arguments) and arguments[position]:
                    argument = arguments[position]
                    needed |= caller_inputs(context, home, token_text(text, argument))
        cache[home] = needed
        return needed
    finally:
        visiting.remove(home)


def supplied(context: dict, home: tuple, needed: set[str], seen: frozenset) -> bool:
    """Follow incoming connection inputs through this binary's immutable caller context."""
    if not needed:
        return False
    if home in seen:
        raise Failure("unresolved")
    rel, name = home
    name = name.partition("@")[0]
    parsed, _, receiver = caller_signature(context, home)
    directory = posixpath.dirname(rel) or "."
    if receiver and receiver in needed:
        # Resolve private receiver storage from its package's actual assignments.
        receiver_type = name.partition(".")[0]
        fields = set()
        for (file, declared), (a, b) in context["by_dir_decls"].get(directory, {}).items():
            if declared != receiver_type:
                continue
            tokens = go_type_tokens(context["files"][file][0][a:b])
            definition = go_type_node(tokens[2:])
            if definition[0] != "struct":
                raise Failure("unresolved")
            for field, node in definition[1]:
                inner = node[1] if node[0] == "*" else node
                if (inner[0] == "name" and inner[1]
                        and dict(context["files"][file][2]).get(inner[1], "").startswith(
                            ("github.com/jackc/pgx", "database/sql"))):
                    fields.add(field)
        writes = set()
        for target, (a, b) in context["by_dir_decls"].get(directory, {}).items():
            target_code = context["files"][target[0]][1]
            if any(re.search(rf"\.\s*{re.escape(field)}\s*=(?!=)", target_code[a:b])
                   for field in fields):
                writes.add(target)
        if not writes or any(field[:1].isupper() for field in fields):
            return True
        if any(supplied(context, target, caller_connection_inputs(context, target), seen | {home})
               for target in writes if target != home):
            return True
        needed = needed - {receiver}
    if not needed:
        return False
    # An exported boundary can take a connection from any of this binary's callers.
    if name.rpartition(".")[2][:1].isupper():
        return True
    references = caller_references(context, home)
    if not references:
        raise Failure("unresolved")
    for caller, _, arguments in references:
        if arguments is None:
            raise Failure("unresolved")
        source = context["files"][caller[0]][0]
        inputs = set()
        for index, (parameter, _, _) in enumerate(parsed):
            if parameter in needed:
                if index >= len(arguments) or not arguments[index]:
                    raise Failure("unresolved")
                argument = arguments[index]
                inputs |= caller_inputs(context, caller, token_text(source, argument))
        if supplied(context, caller, inputs, seen | {home}):
            return True
    return False


def span_caller_supplied(repo: Repo, head: object, bin_pkg: str, span_key: object) -> str:
    """Narrow only pinned caller-supplied forms in this binary; unknown flow cannot use a sole service."""
    if not isinstance(head, str) or not isinstance(span_key, str) or not span_key:
        return "unresolved"
    marker = head, bin_pkg, span_key
    if marker in repo.caller_spans:
        return repo.caller_spans[marker]
    try:
        context = caller_context(repo, head, bin_pkg)
        emitted = caller_emitters(context, span_key)
        if not emitted:
            result = "unresolved"
        else:
            projected = context["emitter_inputs"][(span_key, None)]
            classifications = []
            for home in sorted(emitted):
                try:
                    inputs = projected[home] if home in projected else caller_connection_inputs(context, home)
                    if not inputs and home not in projected:
                        rel, _ = home
                        start, end = context["declarations"][home]
                        text, code, _ = context["files"][rel]
                        parameters, _, _ = caller_signature(context, home)
                        types = caller_types(context, rel)
                        possible_strings = any(node == ("name", "", "string", ()) and not types.plumbing(node, rel)
                                               for _, _, node in parameters)
                        if (possible_strings and GO_CONNECTING_METHOD.search(code, start, end) is None
                                and not env_reads(text, code, start, end)):
                            raise Failure("unresolved")
                    classifications.append("caller_supplied" if supplied(context, home, inputs, frozenset()) else "direct")
                except (Failure, IndexError, ValueError):
                    classifications.append("unresolved")
                if classifications[-1] == "caller_supplied":
                    break
            result = ("caller_supplied" if "caller_supplied" in classifications else
                      "unresolved" if "unresolved" in classifications else "direct")
    except (Failure, UnicodeError, IndexError, ValueError):
        result = "unresolved"
    repo.caller_spans[marker] = result
    return result


CALLER_SPAN_KINDS = frozenset(("create", "drop", "migrate", "seed", "prepare", "rename"))
CALLER_STATEMENT_METHODS = r"(?:Exec|Query|QueryRow|Acquire|Begin|SendBatch|Prepare|CopyFrom|Ping)\w*"
CALLER_PROOF_PARTS = frozenset(("caller", "url", "pool", "aliases", "cleanup", "emitter", "recorder",
                                "database", "competing"))


def same_identity(left: dict, right: dict) -> bool:
    """Whether two reviewed paths can name the same recorded test and database."""
    if left.get("test") != right.get("test"):
        return False
    if "db" in left and "db" in right:
        return left["db"] == right["db"]
    if left.get("db_format") == right.get("db_format") == "hex16":
        return left.get("db_prefix") == right.get("db_prefix")
    return True


def go_rebinds(identifier: str, code: str) -> bool:
    """Whether masked Go code addresses, assigns, redeclares or shadows identifier."""
    escaped = re.escape(identifier)
    if re.search(rf"&\s*{escaped}\b|(?<![\w.])(?:\w+\s*,\s*)*{escaped}(?:\s*,\s*\w+)*\s*"
                 rf"(?::=|=(?!=)|(?:[+*/%&|^\-]|<<|>>|&\^)=|\+\+|--)"
                 rf"|\b(?:var|const|type)\s+{escaped}\b"
                 rf"|\bfunc\s*\([^)]*\b{escaped}\b", code):
        return True
    return caller_name_in_decl_group(code, identifier)


def caller_name_in_decl_group(code: str, name: str) -> bool:
    """Whether name appears inside a grouped var/const/type declaration in masked Go code."""
    escaped = re.escape(name)
    for match in re.finditer(r"\b(?:var|const|type)\s*\(", code):
        depth, index = 1, match.end()
        while index < len(code) and depth:
            char = code[index]
            if char == "(":
                depth += 1
            elif char == ")":
                depth -= 1
            index += 1
        if re.search(rf"(?<![\w.]){escaped}\b", code[match.end():index - 1]):
            return True
    return False


def caller_struct_members(definition: tuple) -> set[str]:
    """Direct named and embedded member identifiers of a parsed struct type node."""
    if definition[0] != "struct":
        return set()
    return {member or (kind[1] if kind[0] == "*" else kind)[2] for member, kind in definition[1]}


def caller_import_directory(context: dict, path: str | None) -> str | None:
    """First compiled repository directory matching import path, or None."""
    if not path:
        return None
    return next((directory for directory, imported in context["imports"].items() if imported == path), None)


def caller_path_references(context: dict, home: tuple) -> list:
    """One reference view for a closed certificate, never a cached claim of reachability."""
    return [reference for reference in caller_references(context, home)
            if reference[0] not in context.get("unreachable", ())]


def caller_unreachable(context: dict, certificate: dict, bodies: dict, emitters: set) -> frozenset:
    """Recompute zero-reference free functions, with no native-entry or incomplete-file assumption."""
    accounts = certificate.get("unreachable", [])
    if not isinstance(accounts, list):
        raise Failure("invalid unreachable accounts")
    unreachable = set()
    for account in accounts:
        home = account.get("file"), account.get("name")
        if (home in unreachable or home not in context["declarations"] or home in emitters
                or not selector_evidence(account.get("evidence"), bodies, home)):
            raise Failure("unbound unreachable declaration")
        a, b = context["declarations"][home]
        code = context["files"][home[0]][1]
        name = home[1].partition("@")[0]
        if ("." in name or name in ("main", "init") or name.startswith(("Test", "Benchmark", "Fuzz", "Example"))
                or re.match(rf"func\s+{re.escape(name)}\s*[\[(]", code[a:b]) is None
                or caller_references(context, home)):
            raise Failure("declaration is not a zero-reference free function")
        unreachable.add(home)
    if not unreachable:
        return frozenset()
    repo, head = context["strings"].repo, context["strings"].head
    for directory in context["directories"]:
        names = pin_directory_files(repo, head, directory)
        if names is None:
            raise Failure("unreadable unreachable source membership")
        expected = [name for name in names if name.endswith(".go")
                    and (directory in context["roots"] or not name.endswith("_test.go"))]
        if set(expected) != {rel for rel in context["files"] if (posixpath.dirname(rel) or ".") == directory}:
            raise Failure("incomplete unreachable source membership")
        if any(posixpath.splitext(name)[1].lower() in (
                ".s", ".sx", ".c", ".h", ".hh", ".hpp", ".hxx", ".cc", ".cpp", ".cxx",
                ".m", ".mm", ".f", ".for", ".f90", ".syso", ".swig", ".swigcxx")
               for name in names):
            raise Failure("native entry cannot prove a dead end")
    for text, code, specs in context["files"].values():
        if (any(path in ("C", "unsafe") for _, path in specs)
                or any(not go_in_raw(code, match.start()) for match in re.finditer(
                    r"(?m)^[ \t]*//(?:export\b|go:(?:linkname|wasmexport)\b)", text))):
            raise Failure("foreign entry cannot prove a dead end")
    return frozenset(unreachable)


def caller_decl_tokens(context: dict, home: tuple) -> tuple[list, list[str]]:
    """Cached positioned tokens and word strings for an immutable declaration."""
    cache = context.setdefault("decl_tokens", {})
    if home not in cache:
        a, b = context["declarations"][home]
        tokens = context["strings"].tokens(context["files"][home[0]][0], a, b)
        cache[home] = tokens, [token[0] for token in tokens]
    return cache[home]


def caller_body_tokens(context: dict, home: tuple) -> list:
    """Positioned body tokens, cached per declaration, sharing the literal and balanced-group readers."""
    cache = context.setdefault("body_tokens", {})
    if home not in cache:
        tokens, words = caller_decl_tokens(context, home)
        # The final balanced brace group is the body, even after a brace-typed result.
        found = None
        for index, word in enumerate(words):
            if word == "{" and go_type_group(words, index)[1] == len(words):
                found = tokens[index + 1:-1]
                break
        if found is None:
            raise Failure("unresolved function body")
        cache[home] = found
    return cache[home]


def _caller_gap_ends_statement(code: str, left_end: int, right_start: int) -> bool:
    """Whether a statement-ending newline sits between two consecutive tokens in masked Go code."""
    newline = code.find("\n", left_end, right_start)
    return newline >= 0 and go_statement_ends(code, newline)


def _caller_scan_funcs(context: dict, home: tuple) -> tuple[list[tuple[int, int, int]], list[tuple[int, int]]]:
    """Cached function literals and all func-signature ranges inside a declaration body."""
    cache = context.setdefault("literals", {})
    if home not in cache:
        tokens = caller_body_tokens(context, home)
        code = context["files"][home[0]][1]
        words = [token[0] for token in tokens]
        literals, signatures = [], []
        for index, word in enumerate(words):
            if word != "func" or index + 1 == len(words) or words[index + 1] != "(":
                continue
            if index > 0 and words[index - 1] == ".":
                continue
            _, cursor = go_type_group(words, index + 1)
            is_type = (index > 0 and not _caller_gap_ends_statement(code, tokens[index - 1][2], tokens[index][1])
                       and (words[index - 1] in ("]", "chan")
                            or (re.fullmatch(r"[A-Za-z_]\w*", words[index - 1]) is not None
                                and words[index - 1] not in GO_KEYWORDS)))
            while cursor < len(words):
                if _caller_gap_ends_statement(code, tokens[cursor - 1][2], tokens[cursor][1]):
                    break
                current = words[cursor]
                if current == "{":
                    if is_type:
                        break
                    if cursor > index + 1 and words[cursor - 1] in ("struct", "interface"):
                        _, cursor = go_type_group(words, cursor)
                        continue
                    break
                if current in (";", ")", "]", "}", ",", "=", ":="):
                    break
                if current in ("(", "["):
                    _, cursor = go_type_group(words, cursor)
                else:
                    cursor += 1
            if (not is_type and cursor < len(words) and words[cursor] == "{"
                    and not _caller_gap_ends_statement(code, tokens[cursor - 1][2], tokens[cursor][1])):
                _, stop = go_type_group(words, cursor)
                literals.append((tokens[index][1], tokens[cursor][1], tokens[stop - 1][2]))
                signatures.append((tokens[index][1], tokens[cursor][1]))
            else:
                signatures.append((tokens[index][1], tokens[cursor - 1][2]))
        cache[home] = literals, signatures
    return cache[home]


def caller_literals(context: dict, home: tuple) -> list[tuple[int, int, int]]:
    """Function literals' signature start, body start and body end, in their enclosing declaration."""
    return _caller_scan_funcs(context, home)[0]


def caller_is_literal_argument(context: dict, home: tuple, argument: list) -> bool:
    """Whether a call argument is exactly one parsed function literal in home."""
    if not argument or argument[0][0] != "func":
        return False
    first, last = argument[0][1], argument[-1][2]
    return any(literal == first and end == last for literal, _, end in caller_literals(context, home))


def caller_argument_literals(context: dict, home: tuple, method: str) -> list[tuple[int, int, int]]:
    """Function literals passed as the sole leading argument of .<method>( inside home."""
    a, _ = context["declarations"][home]
    code = context["files"][home[0]][1]
    pattern = rf"\.\s*{re.escape(method)}\s*\(\s*$"
    return [(literal, begin, end) for literal, begin, end in caller_literals(context, home)
            if re.search(pattern, code[a:literal]) is not None]


def caller_methods(context: dict) -> dict[str, list[tuple[str, str]]]:
    """Compiled repository methods indexed once per binary context by member name."""
    index = context.get("methods")
    if index is None:
        index = defaultdict(list)
        for target in context["declarations"]:
            base = target[1].partition("@")[0]
            if "." in base:
                index[base.rpartition(".")[2]].append(target)
        context["methods"] = dict(index)
    return context["methods"]


def caller_receiver_generics(context: dict, home: tuple) -> frozenset[str]:
    """Type parameter identifiers declared on a method's receiver, if any."""
    cache = context.setdefault("receiver_generics", {})
    if home not in cache:
        rel, name = home
        base = name.partition("@")[0]
        found: set[str] = set()
        if "." in base:
            a, b = context["declarations"][home]
            tokens = go_type_tokens(context["files"][rel][0][a:b])
            if len(tokens) > 1 and tokens[1] == "(":
                group, _ = go_type_group(tokens, 1)
                parameters = go_parameters(group)
                if len(parameters) == 1:
                    kind = parameters[0][1]
                    if "[" in kind:
                        inner, _ = go_type_group(kind, kind.index("["))
                        for part in go_type_split(inner):
                            if len(part) == 1 and re.fullmatch(r"[A-Za-z_]\w*", part[0]):
                                found.add(part[0])
        cache[home] = frozenset(found)
    return cache[home]


def caller_type_parameters(context: dict, home: tuple) -> frozenset[str]:
    """All generic type parameter names in scope for home (function and receiver)."""
    a, _ = context["declarations"][home]
    if not context["files"][home[0]][1].startswith("func", a):
        return frozenset()
    _, generics, _ = caller_signature(context, home)
    return frozenset(generics) | caller_receiver_generics(context, home)


def caller_literal_bindings(context: dict, home: tuple) -> list[tuple[int, int, int, dict[str, tuple]]]:
    """Parameter and named-result bindings for every function literal in home."""
    cache = context.setdefault("literal_bindings", {})
    if home not in cache:
        text = context["files"][home[0]][0]
        items = []
        for literal, begin, end in caller_literals(context, home):
            tokens = go_type_tokens(text[literal:begin])
            bindings: dict[str, tuple] = {}
            if len(tokens) > 1 and tokens[1] == "(":
                params, cursor = go_type_group(tokens, 1)
                for param, kind in go_parameters(params):
                    if param and param != "_":
                        bindings[param] = go_type_node(kind)
                rest = tokens[cursor:]
                if rest and rest[0] == "(":
                    results, stop = go_type_group(rest)
                    if stop == len(rest):
                        for param, kind in go_parameters(results):
                            if param and param != "_":
                                bindings[param] = go_type_node(kind)
            items.append((literal, begin, end, bindings))
        cache[home] = items
    return cache[home]


def _caller_scope_rebinds(code: str, scope_start: int, scope_end: int, name: str,
                          excluded: list[tuple[int, int]]) -> bool:
    """Whether name is rebound in code[scope_start:scope_end] outside excluded nested literal ranges."""
    if not excluded:
        return go_rebinds(name, code[scope_start:scope_end])
    pieces, cursor = [], scope_start
    for start, end in sorted(excluded):
        if end <= cursor or start >= scope_end:
            continue
        clamped_start = max(start, scope_start)
        clamped_end = min(end, scope_end)
        if clamped_start > cursor:
            pieces.append(code[cursor:clamped_start])
        pieces.append(" " * (clamped_end - clamped_start))
        cursor = clamped_end
    if cursor < scope_end:
        pieces.append(code[cursor:scope_end])
    return go_rebinds(name, "".join(pieces))


def caller_parameter_at(context: dict, home: tuple, name: str, position: int) -> tuple[bool, tuple | None, str | None]:
    """Resolve whether name is a formal, receiver or literal parameter at position, refusing rebinds.

    Returns (is_parameter, type_node_or_None_if_rebound, kind) where kind is 'formal', 'receiver' or 'literal'.
    """
    if not name or not re.fullmatch(r"[A-Za-z_]\w*", name):
        return False, None, None
    a, b = context["declarations"][home]
    code = context["files"][home[0]][1]
    if not code.startswith("func", a):
        return False, None, None
    cache = context.setdefault("param_at", {})
    marker = home, name, position
    if marker in cache:
        return cache[marker]
    lit_bindings = caller_literal_bindings(context, home)
    enclosing = [(literal, begin, end, bindings[name]) for literal, begin, end, bindings in lit_bindings
                 if begin <= position < end and name in bindings]
    if enclosing:
        _, scope_start, scope_end, node = max(enclosing, key=lambda item: item[1])
        excluded = [(literal, end) for literal, begin, end, bindings in lit_bindings
                    if name in bindings and scope_start <= literal and end <= scope_end
                    and not (begin <= position < end)]
        rebound = _caller_scope_rebinds(code, scope_start, scope_end, name, excluded)
        result = (True, None if rebound else node, "literal")
    else:
        parameters, _, receiver = caller_signature(context, home)
        matched = [(node, "formal") for param, _, node in parameters if param == name]
        if not matched and receiver == name:
            matched = [(("name", "", home[1].partition(".")[0], ()), "receiver")]
        if not matched:
            result = (False, None, None)
        else:
            body = caller_body_tokens(context, home)
            body_start = body[0][1] if body else b
            excluded = [(literal, end) for literal, _, end, bindings in lit_bindings if name in bindings]
            rebound = _caller_scope_rebinds(code, body_start, b, name, excluded)
            node, kind = matched[0]
            result = (True, None if rebound else node, kind)
    cache[marker] = result
    return result


def caller_plumbing_owner(types: GoOriginTypes, node: tuple, rel: str,
                          seen: frozenset = frozenset()) -> tuple[str, str] | None:
    """Resolve a plumbing parameter node to its real stdlib (path, type) owner, or None."""
    pointer = node[0] == "*"
    inner = node[1] if pointer else node
    if inner[0] != "name" or inner[3]:
        return None
    _, qualifier, name, _ = inner
    if qualifier:
        imported = dict(types.context["files"][rel][2]).get(qualifier)
        if not pointer and (imported, name) in (("testing", "TB"), ("context", "Context")):
            return imported, name
        if pointer and imported == "testing" and name in ("T", "B", "F", "M"):
            return imported, name
        return None
    if name in seen or name not in types.types:
        return None
    home, definition, _, alias = types.local(name, ())
    if not alias:
        return None
    return caller_plumbing_owner(types, ("*", definition) if pointer else definition, home, seen | {name})


def caller_type_identity(context: dict, rel: str, node: tuple, generics: frozenset[str] = frozenset()) -> tuple:
    """Resolve a named type's owner; spelling alone never identifies a carrier."""
    while node[0] in ("*", "array", "slice"):
        node = node[1]
    if node[0] != "name" or node[3]:
        raise Failure("unresolved connection carrier ownership")
    _, qualifier, name, _ = node
    if not qualifier and name in generics:
        raise Failure("unresolved generic type parameter ownership")
    if not qualifier and name == "error":
        return "builtin", "error"
    directory = posixpath.dirname(rel) or "."
    if qualifier:
        path = dict(context["files"][rel][2]).get(qualifier)
        if path is None:
            raise Failure("unresolved carrier import")
        resolved = caller_import_directory(context, path)
        if resolved is None:
            return path, name
        directory = resolved
    matches = [home for home, (a, _) in context["by_dir_decls"].get(directory, {}).items()
               if home[1] == name and context["files"][home[0]][1].startswith("type", a)]
    if len(matches) != 1:
        raise Failure("unresolved connection carrier declaration")
    return matches[0]


def caller_result_types(context: dict, home: tuple) -> tuple[tuple, ...]:
    """All parsed result type nodes of a bound function, using the complete type grammar."""
    cache = context.setdefault("result_types", {})
    if home in cache:
        return cache[home]
    a, b = context["declarations"][home]
    tokens = go_type_tokens(context["files"][home[0]][0][a:b])
    cursor = 1
    if tokens[cursor] == "(":
        _, cursor = go_type_group(tokens, cursor)
    cursor += 1  # Function name.
    if cursor < len(tokens) and tokens[cursor] == "[":
        _, cursor = go_type_group(tokens, cursor)
    _, cursor = go_type_group(tokens, cursor)
    rest = tokens[cursor:]
    stop, pos = None, 0
    while pos < len(rest):
        if rest[pos] in ("(", "[", "{"):
            _, after = go_type_group(rest, pos)
            if rest[pos] == "{" and after == len(rest):
                stop = pos
                break
            pos = after
        else:
            pos += 1
    if stop is None:
        raise Failure("unresolved function body")
    results = rest[:stop]
    if not results:
        parsed: tuple[tuple, ...] = ()
    elif results[0] == "(":
        inner, end = go_type_group(results)
        if end != len(results):
            raise Failure("unresolved function results")
        parsed = tuple(go_type_node(kind) for _, kind in go_parameters(inner))
    else:
        parsed = (go_type_node(results),)
    cache[home] = parsed
    return parsed


def caller_result_type(context: dict, home: tuple, index: int = 0) -> tuple | None:
    """The index-th result type node of a bound function, or None."""
    results = caller_result_types(context, home)
    return results[index] if index < len(results) else None


def caller_receiver_start(tokens: list, dot: int) -> int:
    """A method receiver's balanced primary, including calls, literals and indexes."""
    cursor = dot - 1
    if cursor < 0:
        raise Failure("missing method receiver")
    pairs = {")": "(", "]": "[", "}": "{"}
    if tokens[cursor][0] in pairs:
        stack = [tokens[cursor][0]]
        cursor -= 1
        while cursor >= 0 and stack:
            word = tokens[cursor][0]
            if word in pairs:
                stack.append(word)
            elif word in ("(", "[", "{"):
                if word != pairs[stack.pop()]:
                    raise Failure("unbalanced method receiver")
            cursor -= 1
        if stack:
            raise Failure("unbalanced method receiver")
        cursor += 1
        if cursor and (re.fullmatch(r"[A-Za-z_]\w*", tokens[cursor - 1][0])
                       or tokens[cursor - 1][0] in (")", "]")):
            cursor = caller_receiver_start(tokens, cursor)
    while cursor >= 2 and tokens[cursor - 1][0] == ".":
        cursor = caller_receiver_start(tokens, cursor - 1)
    return cursor


def caller_calls(context: dict, home: tuple, start: int, end: int) -> list[dict]:
    """Calls with exact argument positions; repository targets use actual reference edges.

    Qualified external calls retain their import identity. A value call with unresolved ownership
    is not silently treated as an external method or a statement-free helper.
    """
    text, _, specs = context["files"][home[0]]
    _, b = context["declarations"][home]
    tokens, words = caller_decl_tokens(context, home)
    directory = posixpath.dirname(home[0]) or "."
    types = caller_types(context, home[0])
    imports = dict(specs)
    body = caller_body_tokens(context, home)
    body_start = body[0][1] if body else b
    methods = caller_methods(context)
    type_ranges = []
    for index, word in enumerate(words[:-1]):
        if word in ("interface", "struct") and words[index + 1] == "{":
            _, stop = go_type_group(words, index + 1)
            type_ranges.append((tokens[index][1], tokens[stop - 1][2]))
    _, signatures = _caller_scan_funcs(context, home)
    for index, token in enumerate(tokens[:-1]):
        if (body_start <= token[1] and start <= token[1] < end and words[index + 1] == "("
                and token[0] in (")", "]", "}")
                and not any(begin <= token[1] < finish for begin, finish in type_ranges + signatures)):
            raise Failure("unresolved callable-expression work")
    calls = []
    for index, token in enumerate(tokens[:-1]):
        word, position, _ = token
        if (not start <= position < end or position < body_start or words[index + 1] != "("
                or not re.fullmatch(r"[A-Za-z_]\w*", word)
                or (index and words[index - 1] == "func") or word in GO_KEYWORDS
                or any(begin <= position < finish for begin, finish in type_ranges)):
            continue
        arguments, stop = caller_arguments(tokens, index + 1, words)
        qualified = index >= 2 and words[index - 1] == "."
        begin = caller_receiver_start(tokens, index - 1) if qualified else index
        recv = token_text(text, tokens[begin:index - 1]) if qualified else ""
        path = imports.get(recv) if qualified else None
        if path is not None and caller_name_shadowed(context, home, recv):
            path = None
        plumbing, plumbing_owner = False, None
        if qualified and path is None and re.fullmatch(r"[A-Za-z_]\w*", recv):
            is_param, param_node, _ = caller_parameter_at(context, home, recv, position)
            if is_param and param_node is not None:
                plumbing_owner = caller_plumbing_owner(types, param_node, home[0])
                plumbing = plumbing_owner is not None
        targets, owner = [], None
        target_directory = caller_import_directory(context, path)
        if target_directory is not None:
            target = context["by_dir_func"].get(target_directory, {}).get(word)
            if target is not None:
                targets = [target]
        elif not qualified:
            target = context["by_dir_func"].get(directory, {}).get(word)
            if target is not None and not caller_name_shadowed(context, home, word):
                targets = [target]
        if qualified and path is None and not plumbing:
            # Private methods are package-scoped. Exported methods require a resolved receiver.
            candidates = [target for target in methods.get(word, ())
                          if (posixpath.dirname(target[0]) or ".") == directory or word[:1].isupper()]
            if candidates:
                owner = caller_value_owner(context, home, recv, position)
                targets = [target for target in candidates if target[1].partition(".")[0] == owner[1]
                           and (posixpath.dirname(target[0]) or ".") == (posixpath.dirname(owner[0]) or ".")]
                if owner[0] not in context["files"]:
                    path = owner[0]
        edge_offset = tokens[begin][1] if path else (
            tokens[index - 1][1] if qualified else position)
        # Every repository edge must match exactly one reference at this position.
        for target in targets:
            references = [(offset, args) for caller, offset, args in caller_path_references(context, target)
                          if caller == home and offset == edge_offset and args == arguments]
            if len(references) != 1:
                raise Failure("unbound repository call edge")
        calls.append(dict(home=home, offset=edge_offset, member=word, receiver=recv, path=path,
                          owner=owner, targets=targets, arguments=arguments, start=tokens[begin][1],
                          end=tokens[stop - 1][2], plumbing=plumbing, plumbing_owner=plumbing_owner))
    return calls


def caller_blocks(context: dict, home: tuple, position: int) -> tuple[int, ...]:
    """Lexical brace owners at a source position, cached per declaration over full declaration tokens."""
    cache = context.setdefault("blocks", {})
    if home not in cache:
        tokens, words = caller_decl_tokens(context, home)
        cache[home] = [(token[1], tokens[go_type_group(words, index)[1] - 1][2])
                       for index, token in enumerate(tokens) if token[0] == "{"]
    return tuple(start for start, end in cache[home] if start <= position < end)


def _caller_strip_trailing_index(expression: str) -> str | None:
    """Strip one balanced trailing [...] index from expression, or return None if not indexed."""
    if not expression.endswith("]"):
        return None
    depth, index = 0, len(expression) - 1
    while index >= 0:
        char = expression[index]
        if char == "]":
            depth += 1
        elif char == "[":
            depth -= 1
            if depth == 0:
                prefix = expression[:index].rstrip()
                return prefix or None
        index -= 1
    return None


def caller_value_owner(context: dict, home: tuple, expression: str, position: int,
                       seen: frozenset = frozenset(), result_index: int = 0) -> tuple:
    """Resolve receiver ownership from signatures and local constructions, not a name-wide field rule."""
    marker = home, expression, result_index
    if marker in seen or len(seen) > 32:
        raise Failure("unresolved receiver ownership")
    seen = seen | {marker}
    rel = home[0]
    a, b = context["declarations"][home]
    text, code, specs = context["files"][rel]
    expression = expression.strip()
    generics = caller_type_parameters(context, home)
    if result_index == 0:
        indexed = _caller_strip_trailing_index(expression)
        if indexed is not None:
            container = caller_value_owner(context, home, indexed, position, seen)
            if container[0] in context["files"]:
                definition = caller_types(context, container[0]).local(container[1], ())[1]
                if definition[0] != "struct":
                    raise Failure("unresolved indexed named container receiver")
            return container
        is_param, param_node, param_kind = caller_parameter_at(context, home, expression, position)
        if is_param:
            if param_node is None:
                raise Failure("shadowed or rebound parameter ownership")
            try:
                return caller_type_identity(context, rel, param_node, generics)
            except Failure:
                if param_kind != "formal":
                    raise
                forwarded = context.get("source_arguments", {}).get((home, expression))
                if forwarded is None:
                    raise
                caller, actual, offset = forwarded
                return caller_value_owner(context, caller, actual, offset, seen)
        if expression == "nil":
            raise Failure("nil receiver ownership")
        if expression == "error":
            return "builtin", "error"
        assertion = re.fullmatch(r"([\s\S]+)\.\s*\(([\s\S]+)\)", expression)
        if assertion:
            kind = go_type_node(go_type_tokens(assertion[2]))
            if kind[0] == "interface":
                operand = assertion[1].strip()
                is_operand_param, operand_node, _ = caller_parameter_at(context, home, operand, position)
                if is_operand_param and operand_node is not None and caller_types(context, rel).plumbing(operand_node, rel):
                    return caller_value_owner(context, home, operand, position, seen)
                raise Failure("unresolved asserted interface receiver")
            return caller_type_identity(context, rel, kind, generics)
        match = re.fullmatch(r"&?\s*(?:(\w+)\s*\.\s*)?(\w+)\s*\{[\s\S]*\}", expression)
        if match:
            return caller_type_identity(context, rel, ("name", match[1] or "", match[2], ()), generics)
    match = re.match(r"(?:(\w+)\s*\.\s*)?(\w+)\s*\(", expression)
    if match:
        expr_tokens = context["strings"].tokens(expression)
        expr_words = [token[0] for token in expr_tokens]
        opened = 3 if match[1] else 1
        if opened < len(expr_words) and expr_words[opened] == "(":
            _, closed = go_type_group(expr_words, opened)
        else:
            closed = -1
        if closed == len(expr_words):
            qualifier, name = match.groups()
            directory = posixpath.dirname(rel) or "."
            if qualifier:
                path = dict(specs).get(qualifier)
                if path is not None and caller_name_shadowed(context, home, qualifier):
                    path = None
                if path is None:
                    if result_index != 0:
                        raise Failure("unresolved tuple external method result")
                    owner = caller_value_owner(context, home, qualifier, position, seen)
                    if owner[0] not in context["files"]:
                        if owner[0] == "testing" and name == "Deadline":
                            return "time", "Time"
                        return owner[0], ""
                    raise Failure("unresolved constructor import")
                resolved = caller_import_directory(context, path)
                if resolved is None:
                    if result_index != 0:
                        raise Failure("unresolved tuple external call result")
                    return path, ""  # A result of an external API, not a repository carrier.
                directory = resolved
            elif caller_name_shadowed(context, home, name):
                raise Failure("shadowed call owner")
            target = context["by_dir_func"].get(directory, {}).get(name)
            if target is not None:
                node = caller_result_type(context, target, result_index)
                if node is not None:
                    return caller_type_identity(context, target[0], node, caller_type_parameters(context, target))
    if result_index != 0:
        raise Failure("unresolved tuple assignment target ownership")
    if "." in expression:
        prefix, _, field = expression.rpartition(".")
        owner = caller_value_owner(context, home, prefix, position, seen)
        if owner[0] not in context["files"]:
            return owner[0], ""
        definition = caller_types(context, owner[0]).local(owner[1], ())[1]
        if definition[0] == "struct":
            fields = [node for member, node in definition[1] if member == field]
            if len(fields) == 1:
                return caller_type_identity(context, owner[0], fields[0])
    if re.fullmatch(r"[A-Za-z_]\w*", expression):
        # All earlier declarations of this local must agree; a shadow or replacement is not guessed away.
        scope = caller_blocks(context, home, position)
        declared = [match[1] for match in re.finditer(
            rf"\bvar\s+{re.escape(expression)}\s+([*\w.]+)(?=\s*(?:[=;\n]))", code[a:position])
            if scope[:len(caller_blocks(context, home, a + match.start()))] ==
               caller_blocks(context, home, a + match.start())]
        owners = {caller_type_identity(context, rel, go_type_node(go_type_tokens(kind)), generics) for kind in declared}
        raw_assignments = list(re.finditer(
            rf"(?<![\w.]){re.escape(expression)}(?:\s*,\s*\w+)*\s*(?::=|=(?!=))\s*", code[a:position]))
        scoped = []
        for assignment in raw_assignments:
            blocks = caller_blocks(context, home, a + assignment.start())
            if scope[:len(blocks)] == blocks:
                scoped.append((assignment, blocks))
        declarations = [(assignment, blocks) for assignment, blocks in scoped if ":=" in assignment[0]]
        if declarations:
            nearest, _ = max(declarations, key=lambda item: (len(item[1]), item[0].start()))
            owners.clear()
            scoped = [(assignment, blocks) for assignment, blocks in scoped if assignment.start() >= nearest.start()]
        decl_tokens, decl_words = caller_decl_tokens(context, home)
        token_starts = [token[1] for token in decl_tokens]
        for assignment, _ in scoped:
            prefix_lhs = code[a:a + assignment.start()]
            if re.search(r",\s*$", prefix_lhs):
                before_match = re.search(r"((?:[A-Za-z_]\w*\s*,\s*)+)$", prefix_lhs)
                if before_match is None:
                    raise Failure("unresolved tuple assignment target")
                target_index = before_match[1].count(",")
            else:
                target_index = 0
            rhs_start = bisect.bisect_left(token_starts, a + assignment.end())
            stop = rhs_start
            while stop < len(decl_tokens):
                if decl_words[stop] in ("(", "[", "{"):
                    _, stop = go_type_group(decl_words, stop)
                elif decl_words[stop] in (",", ";", "}"):
                    break
                else:
                    stop += 1
                if stop < len(decl_tokens) and "\n" in text[decl_tokens[stop - 1][2]:decl_tokens[stop][1]]:
                    break
            if target_index and stop < len(decl_tokens) and decl_words[stop] == ",":
                raise Failure("unresolved multi-value assignment target")
            owners.add(caller_value_owner(
                context, home, token_text(text, decl_tokens[rhs_start:stop]), position, seen, target_index))
        if len(owners) == 1:
            return next(iter(owners))
        directory = posixpath.dirname(rel) or "."
        if not scoped and expression in context["by_dir_vars"].get(directory, ()):
            declarations = [(target, start, end) for target, (start, end) in context["by_dir_decls"][directory].items()
                            if target[1] == expression]
            if len(declarations) == 1:
                target, start, end = declarations[0]
                raw = context["files"][target[0]][0][start:end].partition("=")[2].strip()
                return caller_value_owner(context, target, raw, end, seen)
    raise Failure("unresolved receiver ownership")


def caller_key_references(context: dict, home: tuple, key_parameter: int | None, key: str) -> list:
    """Filter callers of a key-parameterized emitter to those capable of passing this entry's key."""
    references = caller_path_references(context, home)
    if key_parameter is None:
        return references
    matched = []
    for caller, offset, arguments in references:
        if arguments is None or key_parameter >= len(arguments):
            matched.append((caller, offset, arguments))
            continue
        values = caller_emitter_values(context, caller, arguments[key_parameter])
        if values is None or key in values:
            matched.append((caller, offset, arguments))
    return matched


def caller_ownerless(context: dict, home: tuple, argument: list, seen: frozenset = frozenset(),
                     key_parameter: int | None = None, key: str = "") -> bool:
    """Require a literal nil owner through every actual argument, never a borrowed recorded test."""
    words = [token[0] for token in argument]
    if words == ["nil"]:
        return True
    if len(words) != 1 or home in seen:
        return False
    parameters, _, _ = caller_signature(context, home)
    positions = [index for index, (name, _, _) in enumerate(parameters) if name == words[0]]
    if len(positions) != 1:
        return False
    a, b = context["declarations"][home]
    code = context["files"][home[0]][1][a:b]
    if re.search(rf"\b{re.escape(words[0])}\s*(?::=|=(?!=))|\bfunc\s*\([^)]*\b{re.escape(words[0])}\b", code):
        return False
    references = caller_key_references(context, home, key_parameter, key)
    return bool(references) and all(
        arguments is not None and positions[0] < len(arguments)
        and caller_ownerless(context, caller, arguments[positions[0]], seen | {home})
        for caller, _, arguments in references)


def caller_span_interval(context: dict, home: tuple, offset: int) -> tuple[str, int, int]:
    """Derive the assigned span and its lexical interval; a deferred End is not an early end."""
    tokens = caller_body_tokens(context, home)
    words = [token[0] for token in tokens]
    index = next(index for index, token in enumerate(tokens) if token[1] == offset)
    prefix = index - 2 if index >= 2 and words[index - 1] == "." else index
    if prefix < 2 or words[prefix - 1] != ":=" or not re.fullmatch(r"[A-Za-z_]\w*", words[prefix - 2]):
        raise Failure("unbound operation span")
    span = words[prefix - 2]
    _, stop = caller_arguments(tokens, index + 1, words)
    literals = caller_literals(context, home)
    enclosing = [(a, b) for _, a, b in literals if a <= offset < b]
    end = min((b for a, b in enclosing), default=context["declarations"][home][1])
    offset_blocks = caller_blocks(context, home, offset)
    for cursor in range(stop, len(tokens) - 1):
        position = tokens[cursor][1]
        if position >= end:
            break
        if (words[cursor] == "End" and words[cursor - 2:cursor] == [span, "."]
                and words[cursor + 1] == "(" and (cursor < 3 or words[cursor - 3] != "defer")
                and caller_blocks(context, home, position) == offset_blocks
                and not any(a <= position < b and not a <= offset < b for _, a, b in literals)):
            end = tokens[cursor - 2][1]
            break
    return span, tokens[stop - 1][2], end


def caller_formal_immutable(context: dict, home: tuple, identifier: str) -> None:
    """A delegated input is never rebound, shadowed, addressed or captured by an escaping closure."""
    _, b = context["declarations"][home]
    code = context["files"][home[0]][1]
    tokens = caller_body_tokens(context, home)
    start = tokens[0][1] if tokens else b
    if go_rebinds(identifier, code[start:b]):
        raise Failure("mutable or shadowed delegated formal")
    escaped = re.escape(identifier)
    statement_literals = {literal for literal, _, _ in caller_argument_literals(context, home, "Statement")}
    for literal, begin, end in caller_literals(context, home):
        if not re.search(rf"\b{escaped}\b", code[begin:end]):
            continue
        # Only Statement's synchronous literal may capture the operation's connection/span.
        if literal not in statement_literals:
            raise Failure("escaping delegated formal capture")


def caller_operation_uses(context: dict, home: tuple, uses: object, nodes: dict,
                          aliases: dict, allowed: set) -> set[int]:
    """Exact receiver uses, with graph nodes or call-scoped formal bindings."""
    if not isinstance(uses, list):
        raise Failure("missing operation uses")
    a, b = context["declarations"][home]
    code = context["files"][home[0]][1]
    covered = set()
    for use in uses:
        if type(use) is int:
            if len(aliases) != 1:
                raise Failure("ambiguous operation receiver")
            identifier, offset = next(iter(aliases)), use
        elif isinstance(use, dict):
            identifier, offset = use.get("node"), use.get("offset")
        else:
            raise Failure("invalid operation use")
        node = nodes.get(identifier)
        value = aliases.get(identifier, node["value"] if node and node["home"] == home else None)
        if (identifier not in allowed or value is None or type(offset) is not int or not a <= offset < b
                or (offset != a and re.match(r"[\w.]", code[offset - 1]))):
            raise Failure("unbound operation receiver")
        match = re.match(rf"{re.escape(value)}\s*(\.\s*{CALLER_STATEMENT_METHODS}\s*\()", code[offset:b])
        if match is None or offset + match.start(1) in covered:
            raise Failure("foreign or repeated operation receiver")
        covered.add(offset + match.start(1))
    return covered


def caller_free_call(context: dict, call: dict, bodies: dict, seen: frozenset) -> None:
    """Check one non-operation call in a statement-free helper or local helper literal."""
    if call["targets"]:
        for target in call["targets"]:
            caller_statement_free(context, target, bodies, seen, call)
    elif (re.fullmatch(CALLER_STATEMENT_METHODS, call["member"])
          or (call["path"] and call["path"].startswith(("github.com/jackc/pgx", "database/sql"))
              and call["member"].startswith(("Connect", "Open", "New")))):
        raise Failure("helper contains unaccounted connection work")
    else:
        caller_nonrepository_call(context, call, bodies, seen)


def caller_statement_free(context: dict, home: tuple, bodies: dict,
                          seen: frozenset = frozenset(), source: dict | None = None) -> None:
    """Recompute repository helper closure; no undiscovered SQL or function-value work is harmless."""
    if home in seen or len(seen) > 64 or not declares(bodies, *home):
        raise Failure("unbound statement-free helper")
    verified = context.get("verified_free")
    if source is None and not context.get("source_arguments") and verified is not None and home in verified:
        return
    if source is not None:
        parameters, _, _ = caller_signature(context, home)
        arguments = dict(context.get("source_arguments", {}))
        for (name, _, _), actual in zip(parameters, source["arguments"]):
            arguments[home, name] = (source["home"], token_text(context["files"][source["home"][0]][0], actual), source["start"])
        context = {**context, "source_arguments": arguments}
    a, b = context["declarations"][home]
    for call in caller_calls(context, home, a, b):
        caller_free_call(context, call, bodies, seen | {home})
    if source is None and not context.get("source_arguments") and verified is not None:
        verified.add(home)


# Only these resolved APIs are permitted without a direct repository callee body. Neither an arbitrary import
# nor an external receiver proves statement-freedom. APIs that can dispatch into repository code (fmt/plumbing
# formatters, errors.Is/As/Unwrap, builtin Error, context.With*, dynamic plumbing interfaces, pgx Scan) still
# resolve and check reachable repository methods or restrict destinations to provably basic builtin types;
# pgx Close requires a concrete declared pgx.Conn receiver. Acquisition and statement APIs remain covered by
# the operation's graph/uses. Keep paths, not qualifier spellings.
CALLER_NONSTATEMENT_APIS = {
    "context": frozenset(("Background", "TODO", "WithCancel", "WithDeadline", "WithTimeout", "WithValue")),
    "errors": frozenset(("New", "As", "Is", "Unwrap")),
    "fmt": frozenset(("Errorf", "Sprintf", "Sprint")),
    "strings": frozenset(("Contains", "ContainsAny", "ContainsRune", "HasPrefix", "HasSuffix", "Cut",
                           "CutPrefix", "CutSuffix", "Split", "Join", "Trim", "TrimLeft", "TrimSpace",
                           "TrimSuffix", "TrimLeftFunc", "ToLower", "IndexAny", "IndexByte",
                           "ReplaceAll", "String", "WriteByte")),
    "strconv": frozenset(("FormatInt", "Itoa", "Quote")),
    "slices": frozenset(("Contains",)),
    "regexp": frozenset(("MustCompile", "QuoteMeta", "MatchString", "FindStringIndex", "ReplaceAllString")),
    "net/url": frozenset(("Parse", "ParseQuery", "PathUnescape", "QueryUnescape", "String", "Password")),
    "net/netip": frozenset(("ParseAddr",)),
    "net": frozenset(("JoinHostPort",)),
    "time": frozenset(("Now", "Until", "Duration", "NewTimer", "Stop", "Add", "After", "Sub")),
    "testing": frozenset(("Deadline",)),
    "builtin": frozenset(("Error",)),
    # ParseConfig and Sanitize parse/quote values; Close requires a concrete declared pgx.Conn receiver;
    # Scan accepts only &x destinations of a provably basic builtin type.
    "github.com/jackc/pgx/v5": frozenset(("ParseConfig", "Sanitize", "Close", "Scan")),
    "github.com/jackc/pgx/v5/pgconn": frozenset(("ParseConfig",)),
    "github.com/jackc/pgx/v5/pgxpool": frozenset(("Conn", "Release", "Close")),
}
CALLER_RECEIVER_APIS = {
    ("github.com/jackc/pgx/v5", "Close"): ("github.com/jackc/pgx/v5", "Conn"),
}
CALLER_IMPLICIT_METHODS = {
    ("fmt", "Errorf"): ("Error", "String", "Format", "GoString"),
    ("fmt", "Sprintf"): ("Error", "String", "Format", "GoString"),
    ("fmt", "Sprint"): ("Error", "String", "Format", "GoString"),
    ("errors", "Is"): ("Is", "Unwrap"),
    ("errors", "As"): ("As", "Unwrap"),
    ("errors", "Unwrap"): ("Unwrap",),
    ("builtin", "Error"): ("Error",),
    ("context", "WithCancel"): ("Deadline", "Done", "Err", "Value"),
    ("context", "WithDeadline"): ("Deadline", "Done", "Err", "Value"),
    ("context", "WithTimeout"): ("Deadline", "Done", "Err", "Value"),
    ("context", "WithValue"): ("Deadline", "Done", "Err", "Value"),
}
CALLER_PLUMBING_CALLBACKS = {
    "Cleanup": (0,),
    "Run": (1,),
    "RunParallel": (0,),
    "Fuzz": (0,),
}
CALLER_PLUMBING_FORMATTERS = frozenset(("Error", "Errorf", "Fatal", "Fatalf", "Log", "Logf", "Skip", "Skipf"))
CALLER_DYNAMIC_INTERFACES = frozenset((("testing", "TB"), ("context", "Context"), ("builtin", "error")))
GO_BASIC_NONERROR_TYPES = GO_BUILTIN_TYPES - {"error"}
GO_NUMBER_LITERAL = re.compile(
    r"(?:0[xX][0-9a-fA-F_]+(?:\.[0-9a-fA-F_]*)?(?:[pP][+-]?[0-9_]+)?i?"
    r"|0[bB][01_]+i?|0[oO][0-7_]+i?"
    r"|[0-9][0-9_]*(?:\.[0-9_]*)?(?:[eE][+-]?[0-9_]+)?i?"
    r"|\.[0-9][0-9_]*(?:[eE][+-]?[0-9_]+)?i?)")


def caller_name_locally_bound(context: dict, home: tuple, name: str) -> bool:
    """Whether name is bound by a formal, receiver, type parameter, local declaration or literal parameter."""
    a, b = context["declarations"][home]
    code = context["files"][home[0]][1]
    if code.startswith("func", a):
        parameters, _, receiver = caller_signature(context, home)
        if (receiver == name or name in caller_type_parameters(context, home)
                or any(param == name for param, _, _ in parameters)):
            return True
        if any(name in bindings for _, _, _, bindings in caller_literal_bindings(context, home)):
            return True
    escaped = re.escape(name)
    if re.search(rf"\b(?:var|const|type)\s+{escaped}\b"
                 rf"|(?<![\w.])(?:\w+\s*,\s*)*{escaped}(?:\s*,\s*\w+)*\s*:="
                 rf"|\bfunc\s*\([^)]*\b{escaped}\b", code[a:b]):
        return True
    return caller_name_in_decl_group(code[a:b], name)


def caller_basic_type(context: dict, home: tuple, node: tuple) -> bool:
    """Whether node is a provably unshadowed basic builtin type other than error."""
    if node[0] != "name" or node[1] or node[3] or node[2] not in GO_BASIC_NONERROR_TYPES:
        return False
    name = node[2]
    directory = posixpath.dirname(home[0]) or "."
    if any(target[1].partition("@")[0] == name for target in context["by_dir_decls"].get(directory, ())):
        return False
    return not caller_name_locally_bound(context, home, name)


def caller_basic_identifier(context: dict, home: tuple, name: str, position: int) -> bool:
    """Whether identifier at position is provably a basic non-error builtin type without shadowing."""
    if not re.fullmatch(r"[A-Za-z_]\w*", name) or name in ("nil", "true", "false"):
        return False
    is_param, param_node, _ = caller_parameter_at(context, home, name, position)
    if is_param:
        return param_node is not None and caller_basic_type(context, home, param_node)
    a, b = context["declarations"][home]
    code = context["files"][home[0]][1]
    body = caller_body_tokens(context, home) if code.startswith("func", a) else []
    body_start = body[0][1] if body else a
    body_code = code[body_start:b]
    escaped = re.escape(name)
    if (name in caller_type_parameters(context, home)
            or any(name in bindings for _, _, _, bindings in caller_literal_bindings(context, home))
            or caller_name_in_decl_group(body_code, name)
            or re.search(rf"\b(?:const|type)\s+{escaped}\b", body_code)):
        return False
    var_matches = list(re.finditer(rf"\bvar\s+{escaped}\s+([A-Za-z_]\w*)\b", body_code))
    short_matches = list(re.finditer(rf"(?<![\w.])(?:\w+\s*,\s*)*{escaped}(?:\s*,\s*\w+)*\s*:=", body_code))
    if len(var_matches) == 1 and not short_matches:
        decl_pos = body_start + var_matches[0].start()
        scope = caller_blocks(context, home, position)
        decl_blocks = caller_blocks(context, home, decl_pos)
        return (decl_pos < position and scope[:len(decl_blocks)] == decl_blocks
                and caller_basic_type(context, home, ("name", "", var_matches[0][1], ())))
    return False


def caller_basic_operand(context: dict, home: tuple, argument: list, position: int) -> bool:
    """Whether an argument expression is provably a literal or basic non-error builtin value."""
    if not argument:
        return False
    words = [token[0] for token in argument]
    if len(words) == 1:
        word = words[0]
        if word.startswith(('"', "`", "'")):
            return True
        if word in ("true", "false", "nil"):
            directory = posixpath.dirname(home[0]) or "."
            return (not caller_name_locally_bound(context, home, word)
                    and not any(target[1].partition("@")[0] == word
                                for target in context["by_dir_decls"].get(directory, ())))
        if GO_NUMBER_LITERAL.fullmatch(word):
            return True
        return caller_basic_identifier(context, home, word, position)
    if len(words) == 2 and words[0] in ("+", "-") and GO_NUMBER_LITERAL.fullmatch(words[1]):
        return True
    return False


def caller_dynamic_methods(context: dict, names: tuple[str, ...], bodies: dict, seen: frozenset) -> None:
    """Require every compiled repository method matching names to be bound and statement-free."""
    methods = caller_methods(context)
    targets = [target for name in names for target in methods.get(name, ())]
    if not targets:
        return
    verified = context.get("verified_free")
    clean = {**context, "source_arguments": {}} if context.get("source_arguments") else context
    for target in targets:
        if verified is not None and target in verified:
            continue
        caller_statement_free(clean, target, bodies, seen)


def caller_implicit_methods(context: dict, call: dict, names: tuple[str, ...], bodies: dict,
                            seen: frozenset) -> None:
    """Verify implicit method dispatch targets unless every operand is provably literal or basic non-error."""
    if call["receiver"] and call["member"] == "Error" and call["path"] == "builtin":
        caller_dynamic_methods(context, names, bodies, seen)
        return
    if all(caller_basic_operand(context, call["home"], argument, call["start"]) for argument in call["arguments"]):
        return
    caller_dynamic_methods(context, names, bodies, seen)


def caller_scan_destinations(context: dict, call: dict) -> None:
    """Accept pgx Scan only when every destination is &x for a provably basic non-error identifier."""
    arguments = call["arguments"]
    if not arguments:
        raise Failure("unproved pgx Scan destination")
    for argument in arguments:
        words = [token[0] for token in argument]
        if len(words) != 2 or words[0] != "&" or not caller_basic_identifier(
                context, call["home"], words[1], call["start"]):
            raise Failure("unproved pgx Scan destination")


def caller_plumbing_call(context: dict, call: dict, bodies: dict, seen: frozenset) -> None:
    """Check callback literals, interface overrides and formatter dispatch on resolved plumbing calls."""
    home, member, arguments = call["home"], call["member"], call["arguments"]
    for index in CALLER_PLUMBING_CALLBACKS.get(member, ()):
        if index >= len(arguments) or not caller_is_literal_argument(context, home, arguments[index]):
            raise Failure("unresolved plumbing callback")
    if call.get("plumbing_owner") in CALLER_DYNAMIC_INTERFACES:
        caller_dynamic_methods(context, (member,), bodies, seen)
    if member in CALLER_PLUMBING_FORMATTERS:
        caller_implicit_methods(context, call, ("Error", "String", "Format", "GoString"), bodies, seen)


def caller_promoted_owner(context: dict, owner: tuple, member: str) -> tuple:
    """Resolve a promoted external member only when the struct has one embedded field, it is foreign,
    and no repository method or named field on the struct supplies member."""
    definition = caller_types(context, owner[0]).local(owner[1], ())[1]
    if definition[0] != "struct":
        raise Failure("unresolved repository method work")
    if any(field == member for field, _ in definition[1]):
        raise Failure("unresolved repository method work")
    owner_dir = posixpath.dirname(owner[0]) or "."
    if any(target[1].partition(".")[0] == owner[1] and (posixpath.dirname(target[0]) or ".") == owner_dir
           for target in caller_methods(context).get(member, ())):
        raise Failure("unresolved repository method work")
    embedded = [caller_type_identity(context, owner[0], node) for field, node in definition[1] if not field]
    if len(embedded) != 1 or embedded[0][0] in context["files"]:
        raise Failure("unresolved repository method work")
    return embedded[0]


def caller_nonrepository_call(context: dict, call: dict, bodies: dict, seen: frozenset) -> None:
    """Check the remaining call's source identity, including implicit dispatch and local helpers."""
    if call["plumbing"]:
        caller_plumbing_call(context, call, bodies, seen)
        return
    home = call["home"]
    directory = posixpath.dirname(home[0]) or "."
    if (not call["receiver"] and call["member"] in GO_BUILTINS
            and not caller_name_locally_bound(context, home, call["member"])
            and call["member"] not in context["by_dir_vars"].get(directory, ())
            and call["member"] not in context["by_dir_func"].get(directory, ())):
        return
    a, b = context["declarations"][home]
    _, code, specs = context["files"][home[0]]
    path, owner = call["path"], call.get("owner")
    if call["receiver"] and path is None:
        owner = caller_value_owner(context, home, call["receiver"], call["start"])
        if owner[0] not in context["files"]:
            path = owner[0]
        else:
            owner = caller_promoted_owner(context, owner, call["member"])
            path = owner[0]
    if path is not None:
        if path == "strings" and call["member"] == "TrimLeftFunc":
            arguments = call["arguments"]
            callback = [token[0] for token in arguments[1]] if len(arguments) == 2 else []
            if (len(callback) != 3 or callback[1:] != [".", "IsSpace"]
                    or dict(specs).get(callback[0]) != "unicode"
                    or caller_name_shadowed(context, home, callback[0])):
                raise Failure("unresolved external callback work")
        if call["member"] not in CALLER_NONSTATEMENT_APIS.get(path, ()):
            raise Failure("unproved external call work")
        required_owner = CALLER_RECEIVER_APIS.get((path, call["member"]))
        if required_owner is not None and owner != required_owner:
            raise Failure("unproved external receiver work")
        if path == "github.com/jackc/pgx/v5" and call["member"] == "Scan":
            caller_scan_destinations(context, call)
        if owner in CALLER_DYNAMIC_INTERFACES:
            caller_dynamic_methods(context, (call["member"],), bodies, seen)
        implicit = CALLER_IMPLICIT_METHODS.get((path, call["member"]))
        if implicit is not None:
            caller_implicit_methods(context, call, implicit, bodies, seen)
        return
    name = re.escape(call["member"])
    literals = [(literal, begin, end) for literal, begin, end in caller_literals(context, home)
                if re.search(rf"(?<![\w.]){name}\s*:=\s*$", code[a:literal])]
    if len(literals) == 1:
        literal, begin, end = literals[0]
        for occurrence in re.finditer(rf"(?<![\w.]){name}\b", code[a:b]):
            position = a + occurrence.start()
            if position < literal and re.match(r"\s*:=\s*func\b", code[a + occurrence.end():literal + 4]):
                continue
            if re.match(r"\s*\(", code[a + occurrence.end():b]) is None:
                raise Failure("escaping local helper")
        validated = context.get("validated_literals")
        marker = home, literal
        if validated is None or marker not in validated:
            for nested in caller_calls(context, home, begin, end):
                caller_free_call(context, nested, bodies, seen)
            if validated is not None and not context.get("source_arguments"):
                validated.add(marker)
        return
    # The second result of these standard-library functions is their cancellation function.
    aliases = [alias for alias, imported in specs if imported == "context"]
    if aliases and re.search(
            rf"\b\w+\s*,\s*{name}\s*(?::=|=(?!=))\s*"
            rf"(?:{'|'.join(map(re.escape, aliases))})\s*\.\s*With(?:Cancel|Deadline|Timeout)\s*\(", code[a:b]):
        assignments = list(re.finditer(rf"(?<![\w.])(?:\w+\s*,\s*)*{name}(?:\s*,\s*\w+)*\s*(?::=|=(?!=))", code[a:b]))
        if (len(assignments) != 1 or re.search(rf"&\s*{name}\b|\b(?:var|const)\s+{name}\b", code[a:b])
                or caller_name_in_decl_group(code[a:b], call["member"])
                or any(call["member"] in bindings for _, _, _, bindings in caller_literal_bindings(context, home))):
            raise Failure("mutable cancellation function")
        return
    if (not call["receiver"] and not caller_name_locally_bound(context, home, call["member"])
            and call["member"] not in context["by_dir_vars"].get(directory, ())
            and any(target[1] == call["member"] and context["files"][target[0]][1].startswith("type", start)
                    for target, (start, _) in context["by_dir_decls"].get(directory, {}).items())):
        return  # A type conversion, not a hidden function invocation.
    raise Failure("unresolved function-value work")


def caller_operation_work(context: dict, operation: dict, nodes: dict, bodies: dict) -> dict[tuple, set]:
    """Validate the exact timed call tree, without imposing one origin on a shared callee's other calls."""
    home = operation["file"], operation["name"]
    connection = nodes[operation["connection"]]
    allowed = set()

    def ancestors(identifier):
        if identifier not in allowed:
            allowed.add(identifier)
            for dependency in nodes[identifier]["inputs"]:
                ancestors(dependency)
    ancestors(connection["id"])
    covered = defaultdict(set)
    span, start, end = caller_span_interval(context, home, operation["offset"])
    work = 0

    def scope(current, account, aliases, span_value, begin, finish, parents):
        nonlocal work
        direct = caller_operation_uses(context, current, account.get("uses"), nodes, aliases, allowed)
        delegates = account.get("delegates", [])
        if not isinstance(delegates, list):
            raise Failure("invalid operation delegates")
        calls = caller_calls(context, current, begin, finish)
        # A registered cleanup is a later operation; its body cannot borrow this interval.
        delayed = [(a, b) for _, a, b in caller_argument_literals(context, current, "Cleanup")
                   if not a <= begin < b]
        calls = [call for call in calls if not any(a <= call["start"] < b for a, b in delayed)]
        direct = {offset for offset in direct if begin <= offset < finish
                  and not any(a <= offset < b for a, b in delayed)}
        covered[current].update(direct)
        work += len(direct)
        used_edges, used_calls, span_arguments, connection_arguments = set(), [], set(), set()
        for delegate in delegates:
            target = delegate.get("file"), delegate.get("name")
            offset = delegate.get("offset")
            if (target in parents or target not in context["declarations"]
                    or not selector_evidence(delegate.get("evidence"), bodies, target)):
                raise Failure("unbound operation delegate")
            if any(arguments is None for _, _, arguments in caller_path_references(context, target)):
                raise Failure("unresolved delegate function value")
            edges = [call for call in calls if call["offset"] == offset and call["targets"] == [target]]
            if len(edges) != 1 or offset in used_edges:
                raise Failure("wrong operation delegate edge")
            edge = edges[0]
            used_edges.add(offset)
            used_calls.append(edge)
            parsed, _, receiver = caller_signature(context, target)
            if receiver:
                raise Failure("delegated method requires an explicit value path")
            names = [name for name, _, _ in parsed]
            target_aliases, bound_parameters = {}, set()
            bindings = delegate.get("bindings")
            if not isinstance(bindings, list) or not bindings:
                raise Failure("missing delegate argument flow")
            for binding in bindings:
                parameter, identifier = binding.get("parameter"), binding.get("input")
                node = nodes.get(identifier)
                if parameter not in names or parameter in bound_parameters or identifier not in allowed or node is None:
                    raise Failure("unbound delegate connection argument")
                position = names.index(parameter)
                value = aliases.get(identifier, node["value"] if node["home"] == current else None)
                arguments = edge["arguments"]
                if value is None or position >= len(arguments) or token_text(
                        context["files"][current[0]][0], arguments[position]) != value:
                    raise Failure("foreign delegate connection argument")
                caller_formal_immutable(context, target, parameter)
                bound_parameters.add(parameter)
                target_aliases[identifier] = parameter
                connection_arguments.update(token[1] for token in arguments[position])
            span_parameter = delegate.get("span")
            target_span = None
            if span_parameter is not None:
                if span_parameter not in names or span_parameter in bound_parameters:
                    raise Failure("invalid delegated span formal")
                position = names.index(span_parameter)
                if position >= len(edge["arguments"]):
                    raise Failure("missing delegated span")
                actual = token_text(context["files"][current[0]][0], edge["arguments"][position])
                if actual not in (span_value, "nil"):
                    raise Failure("substituted delegated span")
                caller_formal_immutable(context, target, span_parameter)
                span_arguments.update(token[1] for token in edge["arguments"][position])
                target_span = span_parameter
            needed = caller_connection_inputs(context, target) - ({span_parameter} if span_parameter else set())
            if not needed <= bound_parameters:
                raise Failure("incomplete delegate connection inputs")
            _, tb = context["declarations"][target]
            body_tokens = caller_body_tokens(context, target)
            scope(target, delegate, target_aliases, target_span,
                  body_tokens[0][1] if body_tokens else tb, tb, parents | {target})
        for call in calls:
            if any(call is used for used in used_calls):
                continue
            # The recorder consumes its synchronous Statement literal, not a foreign callback.
            if call["receiver"] == span_value and call["member"] in ("End", "Statement"):
                if call["member"] == "Statement" and not (
                        call["arguments"] and all(
                            caller_is_literal_argument(context, current, argument)
                            for argument in call["arguments"])):
                    raise Failure("unknown statement callback")
                continue
            if call["targets"]:
                for target in call["targets"]:
                    caller_statement_free(context, target, bodies, source=call)
            elif re.fullmatch(CALLER_STATEMENT_METHODS, call["member"]):
                if not any(call["start"] <= offset < call["end"] for offset in direct):
                    raise Failure("uncovered operation statement")
            elif (call["path"] and call["path"].startswith(("github.com/jackc/pgx", "database/sql"))
                  and call["member"].startswith(("Connect", "Open", "New"))):
                if not any(node["home"] == current and node["id"] in allowed
                           and node["offset"] <= call["start"] < node["offset"] + len(node["expression"])
                           for node in nodes.values()):
                    raise Failure("unbound delegated acquisition")
            else:
                caller_nonrepository_call(context, call, bodies, frozenset(parents))
        if span_value is not None:
            code = context["files"][current[0]][1]
            for match in re.finditer(rf"(?<![\w.]){re.escape(span_value)}\b", code[begin:finish]):
                position = begin + match.start()
                if (position not in span_arguments and re.match(
                        r"\s*\.\s*(?:Statement|End)\s*\(", code[begin + match.end():finish]) is None):
                    raise Failure("unbound operation span use")
        if current != home:
            a, b = context["declarations"][current]
            code = context["files"][current[0]][1]
            actual = {a + match.start() for match in re.finditer(
                rf"\.\s*{CALLER_STATEMENT_METHODS}\s*\(", code[a:b])}
            if actual != direct:
                raise Failure("incomplete delegated statement coverage")
            # Connection-valued formals may only be receivers, graph construction inputs or bound delegates.
            for identifier, value in aliases.items():
                parameter = next(node for name, _, node in caller_signature(context, current)[0] if name == value)
                if parameter[0] != "*":
                    continue
                body_tokens = caller_body_tokens(context, current)
                for index, token in enumerate(body_tokens):
                    if token[0] != value or (index and body_tokens[index - 1][0] == "."):
                        continue
                    if (token[1] in connection_arguments or (index + 1 < len(body_tokens)
                            and body_tokens[index + 1][0] in (".", "!"))
                            or any(node["home"] == current and node.get("role") != "parameter"
                                   and node["offset"] <= token[1] < node["offset"] + len(node["expression"])
                                   for node in nodes.values())):
                        continue
                    raise Failure("escaping delegated connection formal")

    scope(home, operation, {connection["id"]: connection["value"]}, span, start, end, {home})
    if not work:
        raise Failure("operation has no covered work")
    return covered


def caller_operation_identity(context: dict, operation: dict, nodes: dict, bodies: dict,
                              sites: list, key: str) -> tuple:
    """Bind one operation to its actual recorder site, without selecting an occurrence."""
    home = operation.get("file"), operation.get("name")
    identity = home, operation.get("offset"), operation.get("kind")
    connection = nodes.get(operation.get("connection"))
    matches = [site for site in sites if (site[0], site[2]) == identity[:2] and identity[2] in site[4]]
    if (len(matches) != 1 or connection is None or connection["home"] != home
            or connection.get("role") not in ("connection", "parameter", "capture", "call")
            or not selector_evidence(operation.get("evidence"), bodies, home)
            or any(not isinstance(operation.get(field), str) or not operation[field].strip()
                   for field in ("statements", "cleanup", "no_redirect"))
            or type(operation.get("ownerless")) is not bool):
        raise Failure("unbound operation source identity")
    site = matches[0]
    parameter = caller_key_parameter(context, home, site[3][2]) if site[1] == "Start" else None
    if operation["ownerless"] and not caller_ownerless(
            context, home, site[3][0], key_parameter=parameter, key=key):
        raise Failure("unproved ownerless operation")
    return identity


def caller_carriers(context: dict, certificate: dict, nodes: dict, bodies: dict, entry: dict) -> set[tuple]:
    """Bind non-exposed carrier types and their values using the existing connection graph."""
    accounts = certificate.get("carriers", [])
    if not isinstance(accounts, list):
        raise Failure("invalid carrier accounts")
    auxiliary = certificate.get("carrier_operations", [])
    if not isinstance(auxiliary, list) or (auxiliary and not accounts):
        raise Failure("invalid auxiliary carrier operations")
    kinds = {operation.get("kind") for operation in auxiliary}
    if not kinds <= CALLER_SPAN_KINDS or kinds.intersection(entry["kinds"]):
        raise Failure("auxiliary operation cannot select an entry kind")
    auxiliary_sites = caller_matching_sites(context, entry["key"], sorted(kinds)) if auxiliary else []
    reviewed_auxiliary = set()
    for operation in auxiliary:
        identity = caller_operation_identity(context, operation, nodes, bodies, auxiliary_sites, entry["key"])
        if identity in reviewed_auxiliary:
            raise Failure("duplicate auxiliary carrier operation")
        reviewed_auxiliary.add(identity)
        # The exact same connection/call/nonescape proof applies. Discard its statement coverage:
        # this account proves a carrier use, not another selected kind or recorded occurrence.
        caller_operation_work(context, operation, nodes, bodies)
        if caller_closed_cleanup(context, [operation], nodes) is None:
            raise Failure("mutable auxiliary cleanup capture")
    established = set()
    if not accounts:
        if any(node.get("carrier") for node in nodes.values()):
            raise Failure("unaccounted connection carrier type")
        return established

    def bound_argument(caller, target, offset, parameter) -> set[tuple]:
        parameters, _, _ = caller_signature(context, target)
        names = [name for name, _, _ in parameters]
        actual = [arguments for source, position, arguments in caller_path_references(context, target)
                  if source == caller and position == offset and arguments is not None]
        if parameter not in names or len(actual) != 1 or names.index(parameter) >= len(actual[0]):
            raise Failure("unbound carrier argument use")
        return {(caller, token[1]) for token in actual[0][names.index(parameter)]}

    def delegate_arguments(caller, account) -> set[tuple]:
        positions: set[tuple] = set()
        for delegate in account.get("delegates", []):
            target = delegate["file"], delegate["name"]
            for binding in delegate.get("bindings", []):
                positions.update(bound_argument(caller, target, delegate["offset"], binding["parameter"]))
            positions.update(delegate_arguments(target, delegate))
        return positions

    primary_arguments: set[tuple] = set()
    for node in nodes.values():
        if node.get("role") == "parameter":
            _, _, receiver = caller_signature(context, node["home"])
            if node["value"] == receiver:
                continue
            for binding in node.get("bindings", []):
                primary_arguments.update(bound_argument(
                    (binding["file"], binding["name"]), node["home"], binding["offset"], node["value"]))
    for operation in certificate.get("operations", []):
        primary_arguments.update(delegate_arguments((operation["file"], operation["name"]), operation))
    auxiliary_arguments = [
        delegate_arguments((operation["file"], operation["name"]), operation) - primary_arguments
        for operation in auxiliary]
    argument_positions = primary_arguments.union(*auxiliary_arguments)
    used_auxiliary = set()
    for account in accounts:
        home = account.get("file"), account.get("name")
        if (home in established or home not in context["declarations"]
                or not selector_evidence(account.get("evidence"), bodies, home)):
            raise Failure("unbound private carrier type")
        definition = caller_types(context, home[0]).local(home[1], ())[1]
        if definition[0] != "struct":
            raise Failure("connection carrier is not a structure")
        member_names = caller_struct_members(definition)
        constructors = account.get("constructors")
        values = {identifier: node for identifier, node in nodes.items()
                  if node.get("carrier") == {"file": home[0], "name": home[1]}}
        if (not isinstance(constructors, list) or not constructors or not values
                or len(set(constructors)) != len(constructors) or not set(constructors) <= values.keys()):
            raise Failure("unbound carrier construction alternatives")
        construction_nodes = [nodes[identifier] for identifier in constructors]
        for node in construction_nodes:
            expression = node["expression"]
            tokens = context["strings"].tokens(expression)
            words = [token[0] for token in tokens]
            brace = words.index("{") if "{" in words else -1
            if (node["value"] != "return" or brace < 1
                    or caller_type_identity(context, node["file"], go_type_node(
                        words[int(words[0] == "&"):brace])) != home):
                raise Failure("foreign carrier constructor")
            fields, _ = go_type_group(words, brace)
            parts = [part for part in go_type_split(fields) if part]
            if (not parts or any(len(part) < 3 or part[1] != ":" for part in parts)
                    or any(part[0] not in member_names for part in parts)):
                raise Failure("keyless or unknown carrier construction")
        # Every type occurrence is a bound signature or one of these exact returned constructions.
        for rel, (_, code, specs) in context["files"].items():
            _, pattern = caller_name_pattern(context, rel, code, specs, home[0], home[1], False)
            if pattern is None:
                continue
            for match in re.finditer(pattern, code):
                if rel == home[0] and context["declarations"][home][0] <= match.start() < context["declarations"][home][1]:
                    continue
                if any(node["file"] == rel and node["offset"] <= match.start()
                       < node["offset"] + len(node["expression"]) for node in construction_nodes):
                    continue
                owners = [(target, a, b) for target, (a, b) in context["by_file"][rel].items()
                          if a <= match.start() < b]
                if len(owners) != 1:
                    raise Failure("unowned carrier occurrence")
                target, a, b = owners[0]
                if not declares(bodies, *target):
                    raise Failure("unbound carrier occurrence")
                if not code.startswith(("func", "var"), a):
                    raise Failure("carrier type alias or aggregate escape")
                if code.startswith("var", a):
                    once = [node for node in values.values() if node["home"] == target and node.get("role") == "once"]
                    if not once:
                        raise Failure("global carrier escape")
                    literal_start = code.find("func", a, b)
                    body_start = code.find("{", literal_start, b)
                    if not literal_start < match.start() < body_start:
                        raise Failure("non-signature carrier occurrence")
                    continue
                body = caller_body_tokens(context, target)
                body_start = body[0][1] if body else b
                if match.start() >= body_start:
                    raise Failure("unaccounted carrier construction, conversion or local")
                parameters, _, _ = caller_signature(context, target)
                is_method = target[1].startswith(home[1] + ".")
                if is_method:
                    continue
                # Only a graph-bound factory may return the carrier. No arbitrary input or exported signature.
                if (any(home[1] in spelling for _, spelling, _ in parameters)
                        or not any(node["home"] == target and node["value"] == "return" for node in values.values())
                        or (not home[1][:1].isupper() and target[1][:1].isupper())):
                    raise Failure("carrier signature exposure")
        # Every carrier-valued local stays in graph expressions, field reads, or calls of its own methods.
        for node in values.values():
            if (node["value"] == "return" or not re.fullmatch(r"[A-Za-z_]\w*", node["value"])
                    or node.get("role") == "once"):
                continue
            a, b = context["declarations"][node["home"]]
            code = context["files"][node["file"]][1]
            body = caller_body_tokens(context, node["home"])
            start = body[0][1] if body else b
            value = re.escape(node["value"])
            if re.search(rf"&\s*{value}\b|(?<![\w.]){value}(?:\s*,\s*\w+)*\s*=(?!=)", code[start:b]):
                raise Failure("mutable or escaping connection carrier")
            for occurrence in re.finditer(rf"(?<![\w.]){value}\b", code[start:b]):
                position = start + occurrence.start()
                after = code[start + occurrence.end():b]
                field = re.match(r"\s*\.\s*([A-Za-z_]\w*)", after)
                if field is not None:
                    tail = after[field.end():]
                    if (field[1] not in member_names or re.match(r"\s*(?:\.|[!=]=\s*nil\b)", tail)
                            or (node["home"], position) in argument_positions):
                        if (node["home"], position) not in primary_arguments:
                            used_auxiliary.update(index for index, positions in enumerate(auxiliary_arguments)
                                                  if (node["home"], position) in positions)
                        continue
                    raise Failure("escaping carrier connection field")
                if any(item["home"] == node["home"] and item.get("role") != "parameter"
                       and (item["offset"] <= position < item["offset"] + len(item["expression"])
                            or (item["value"] == node["value"] and re.match(
                                r"(?:\s*,\s*\w+)*\s*(?::=|=(?!=))\s*$",
                                code[start + occurrence.end():item["offset"]]) is not None))
                       for item in nodes.values()):
                    continue
                raise Failure("unaccounted carrier alias, capture or escape")
        established.add(home)
    if used_auxiliary != set(range(len(auxiliary))):
        raise Failure("unused auxiliary carrier operation")
    if any(node.get("carrier") and (not isinstance(node["carrier"], dict)
                                    or (node["carrier"].get("file"), node["carrier"].get("name")) not in established)
           for node in nodes.values()):
        raise Failure("unaccounted connection carrier type")
    return established


def caller_closed_cleanup(context: dict, operations: list, nodes: dict) -> str | None:
    """Derive capture identity, including drop-only entries, and check every captured origin for writes."""
    classifications = set()
    for drop in (operation for operation in operations if operation["kind"] == "drop"):
        home = drop["file"], drop["name"]
        _, code, _ = context["files"][home[0]]
        literals = [(literal, a, b) for literal, a, b in caller_argument_literals(context, home, "Cleanup")
                    if a <= drop["offset"] < b]
        if not literals:
            classifications.add("operation-local")
            continue
        if len(literals) != 1:
            return None
        registration, begin, finish = literals[0]
        creates = [operation for operation in operations
                   if operation["kind"] == "create" and (operation["file"], operation["name"]) == home]
        if len(creates) > 1 or (creates and not creates[0]["offset"] < registration):
            return None

        def acquisition(operation):
            pending, found, seen = [operation["connection"]], [], set()
            while pending:
                identifier = pending.pop()
                if identifier in seen:
                    continue
                seen.add(identifier)
                node = nodes[identifier]
                if (node["home"] == home and node["value"] != "return"
                        and re.match(r"(?:\w+\.)?\w+\s*\(", node["expression"])):
                    found.append(node)
                else:
                    pending.extend(node["inputs"])
            return found[0] if len(found) == 1 else None

        cleanup = acquisition(drop)
        captured = nodes[drop["connection"]]
        if cleanup is not None and begin <= cleanup["offset"] < finish:
            first = acquisition(creates[0]) if creates else None
            local_inputs = lambda node: {identifier for identifier in node["inputs"]
                                         if nodes[identifier]["home"] == home}
            if (not local_inputs(cleanup) or any(nodes[item]["offset"] >= registration
                                                for item in local_inputs(cleanup))):
                return None
            if creates and (first is None or not first["offset"] < registration
                    or first["id"] == cleanup["id"] or local_inputs(first) != local_inputs(cleanup)
                    or re.match(r"[\w.]+", first["expression"])[0] !=
                       re.match(r"[\w.]+", cleanup["expression"])[0]):
                return None
            arguments = context["strings"].tokens(cleanup["expression"])
            supplied, _ = caller_arguments(arguments, next(i for i, token in enumerate(arguments) if token[0] == "("))
            captures = {argument[0][0] for argument in supplied if argument
                        and re.fullmatch(r"[A-Za-z_]\w*", argument[0][0])
                        and argument[0][0] not in ("nil", "true", "false")}
            classifications.add("reacquired-same-origin")
        else:
            if (captured["home"] != home or captured["offset"] >= registration
                    or (creates and creates[0]["connection"] != drop["connection"])):
                return None
            captures = {captured["value"].split(".")[0]}
            classifications.add("same-connection")
        # Apply this to both physical-session reuse and reacquisition. A Go closure captures a variable,
        # not its value: later writes and closure-local shadows invalidate either form.
        for capture in captures:
            if go_rebinds(capture, code[registration:context["declarations"][home][1]]):
                return None
    return next(iter(classifications), "same-connection") if len(classifications) <= 1 else None


def caller_closed_connections(context: dict, certificate: dict, bodies: dict, entry: dict,
                              key_parameters: dict[tuple, int]) -> dict:
    """Validate a source-positioned connection graph, including actual arguments and pool lifetimes.

    Graph edges are values in source, not package membership or a declaration's coincidental read.
    Reviewed transformation accounts remain tied to their exact expressions and declarations.
    """
    accounts = certificate.get("connections")
    if not isinstance(accounts, list) or not accounts:
        raise Failure("missing closed connection graph")
    nodes = {}
    for node in accounts:
        identifier = node.get("id")
        home = node.get("file"), node.get("name")
        if (not isinstance(identifier, str) or not identifier or identifier in nodes
                or home not in context["declarations"] or not selector_evidence(node.get("evidence"), bodies, home)
                or any(not isinstance(node.get(field), str) or not node[field].strip()
                       for field in ("value", "expression", "no_redirect"))
                or not isinstance(node.get("inputs"), list)):
            raise Failure("unbound closed connection node")
        a, b = context["declarations"][home]
        text, code, _ = context["files"][home[0]]
        offset, expression = node.get("offset"), node["expression"]
        if (type(offset) is not int or not a <= offset < offset + len(expression) <= b
                or text[offset:offset + len(expression)] != expression):
            raise Failure("changed closed connection expression")
        role, value = node.get("role"), node["value"]
        if role != "parameter":
            before = code[a:offset]
            if value == "return":
                assigned = re.search(r"\breturn\s*$", before) is not None
            elif value == expression:
                assigned = True  # An inline expression, not an invented local alias.
            else:
                assigned = re.search(rf"(?<![\w.]){re.escape(value)}"
                                     rf"(?:\s*,\s*[A-Za-z_]\w*)*\s*(?::=|=(?!=))\s*$", before) is not None
            if not assigned:
                raise Failure("unbound closed connection alias")
        at = node.get("at")
        at_edge = None
        if at is not None:
            if not isinstance(at, dict) or set(at) != {"file", "name", "offset"} or type(at["offset"]) is not int:
                raise Failure("unbound or reverse-closure forward coordinate")
            caller = at["file"], at["name"]
            at_edge = caller, at["offset"]
            if (home in context["closed_reverse"] or caller not in context["declarations"]
                    or not declares(bodies, *caller)
                    or not any((source, position) == at_edge and arguments is not None
                               for source, position, arguments in caller_path_references(context, home))):
                raise Failure("unbound or reverse-closure forward coordinate")
        node = {**node, "home": home, "at_edge": at_edge}
        nodes[identifier] = node
    visiting, established = set(), set()

    def establish(identifier):
        if identifier in established:
            return
        if identifier not in nodes or identifier in visiting:
            raise Failure("unresolved closed connection graph")
        visiting.add(identifier)
        node = nodes[identifier]
        home, expression, role = node["home"], node["expression"], node.get("role")
        rel, _ = home
        dependencies = node["inputs"]
        if len(set(dependencies)) != len(dependencies):
            raise Failure("duplicate connection inputs")
        for dependency in dependencies:
            establish(dependency)
        if role == "variable":
            a, b = node["offset"], node["offset"] + len(expression)
            text, code, _ = context["files"][rel]
            reads = env_reads(text, code, a, b)
            if (dependencies or len(reads) != 1
                    or not re.fullmatch(r"[A-Za-z_]\w*\s*\.\s*(?:Getenv|LookupEnv)\s*\([\s\S]*\)", expression)):
                raise Failure("connection root is not the bound variable read")
            argument = reads[0][1]
            if caller_emitter_values(context, home, context["strings"].tokens(argument)) != {entry["variable"]}:
                raise Failure("foreign closed connection variable")
            qualifier = re.match(r"([A-Za-z_]\w*)\s*\.", expression)
            if (qualifier is None or dict(context["files"][rel][2]).get(qualifier[1]) != "os"
                    or caller_name_shadowed(context, home, qualifier[1])):
                raise Failure("unresolved environment-reader import")
        elif role == "parameter":
            parsed, _, receiver = caller_signature(context, home)
            parameters = [parameter for parameter, _, _ in parsed]
            value = node["value"]
            position = parameters.index(value) if value in parameters else "receiver" if receiver == value else None
            if position is None or expression != value or not dependencies:
                raise Failure("unresolved connection parameter")
            bindings = node.get("bindings")
            if not isinstance(bindings, list):
                raise Failure("missing actual connection arguments")
            actual = {(caller, offset): arguments for caller, offset, arguments in caller_key_references(
                context, home, key_parameters.get(home), entry["key"])}
            if node["at_edge"] is not None:
                actual = {edge: arguments for edge, arguments in actual.items() if edge == node["at_edge"]}
            reviewed = set()
            for binding in bindings:
                caller = binding.get("file"), binding.get("name")
                edge = caller, binding.get("offset")
                source = nodes.get(binding.get("input"))
                if (edge not in actual or edge in reviewed or source is None or source["home"] != caller
                        or binding["input"] not in dependencies or actual[edge] is None):
                    raise Failure("unbound actual connection argument")
                reviewed.add(edge)
                text = context["files"][caller[0]][0]
                if position == "receiver":
                    prefix = text[:edge[1]].rstrip()
                    if re.search(rf"(?<![\w.]){re.escape(source['value'])}$", prefix) is None:
                        raise Failure("foreign actual pool receiver")
                else:
                    arguments = actual[edge]
                    if position >= len(arguments) or token_text(text, arguments[position]) != source["value"]:
                        raise Failure("foreign actual connection argument")
            if reviewed != set(actual) or set(dependencies) != {item["input"] for item in bindings}:
                raise Failure("incomplete actual connection alternatives")
        elif role in ("derive", "connection", "capture", "call", "once"):
            if not dependencies:
                raise Failure("connection has no variable origin")
            for dependency in dependencies:
                source = nodes[dependency]
                if source["home"] == home and source["at_edge"] != node["at_edge"]:
                    raise Failure("mixed forward-call connection scopes")
                if source["home"] == home:
                    if source["value"] == "return" and role == "once":
                        if not re.search(rf"\breturn\s+{re.escape(source['expression'])}", expression):
                            raise Failure("pool does not capture its actual constructed connection")
                    elif source["value"] == "return" or not re.search(
                            rf"(?<!\w){re.escape(source['value'])}(?!\w)", expression):
                        raise Failure("connection expression does not use its origin")
                elif role in ("call", "connection", "derive", "capture") and (
                        source["value"] == "return" or source.get("role") == "once"):
                    if not any(caller == home and node["offset"] <= offset < node["offset"] + len(expression)
                               and arguments is not None and (source["at_edge"] is None
                                                              or source["at_edge"] == (caller, offset))
                               for caller, offset, arguments in caller_path_references(context, source["home"])):
                        raise Failure("connection result is not the bound factory call")
                else:
                    raise Failure("unresolved cross-declaration connection edge")
            # Repository factories and transformations need their actual bound return path too.
            tokens = context["strings"].tokens(expression)
            imports = dict(context["files"][rel][2])
            directory = posixpath.dirname(rel) or "."
            factory_ranges, factory_inputs = [], []
            for index, token in enumerate(tokens[:-1]):
                if tokens[index + 1][0] != "(" or not re.fullmatch(r"[A-Za-z_]\w*", token[0]):
                    continue
                # A containing expression (notably OnceValues) owns the already-established returned
                # expression's node, not its factory's return directly. Delegate only that exact source
                # interval; the child has independently checked its own factory edge and inputs.
                if any(nodes[dependency]["home"] == home and nodes[dependency]["value"] == "return"
                       and nodes[dependency]["offset"] <= node["offset"] + token[1] <
                           nodes[dependency]["offset"] + len(nodes[dependency]["expression"])
                       for dependency in dependencies):
                    continue
                if index and tokens[index - 1][0] == ".":
                    qualifier = tokens[index - 2][0] if index >= 2 else ""
                    path = imports.get(qualifier)
                    target_directory = pin_package_dir(context["strings"].repo, context["strings"].head, path) if path else None
                    if target_directory is None:
                        continue  # A bound operation account still covers external APIs and value methods.
                else:
                    target_directory = directory
                target = context["by_dir_func"].get(target_directory, {}).get(token[0])
                if target is not None and not any(
                        nodes[dependency]["home"] == target and nodes[dependency]["value"] == "return"
                        for dependency in dependencies):
                    raise Failure("unbound factory or transformation return path")
                if target is not None:
                    parameters, _, _ = caller_signature(context, target)
                    actual, stop = caller_arguments(tokens, index + 1)
                    required = caller_connection_inputs(context, target)
                    if any(position >= len(actual) for position, (name, _, _) in enumerate(parameters)
                           if name in required):
                        raise Failure("missing factory connection argument")
                    factory_inputs.extend(token_text(expression, actual[position])
                                          for position, (name, _, _) in enumerate(parameters) if name in required)
                    begin = tokens[index - 2][1] if index >= 2 and tokens[index - 1][0] == "." else token[1]
                    factory_ranges.append((begin, tokens[stop - 1][2]))
            # Check residual inputs compositionally. Established graph values already discharge their
            # local aliases. A bound factory supplies connection inputs from its source-derived formals,
            # not harmless diagnostic/name arguments. Other expressions keep the full conservative taints.
            if context["files"][rel][1].startswith("func", context["declarations"][home][0]):
                residual = list(go_code(expression))
                for begin, finish in factory_ranges:
                    residual[begin:finish] = " " * (finish - begin)
                flow = " ".join(("".join(residual), *factory_inputs))
                for dependency in dependencies:
                    source = nodes[dependency]
                    if source["home"] == home and source["value"] != "return":
                        flow = re.sub(rf"(?<![\w.]){re.escape(source['value'])}(?!\w)", " ", flow)
                needed = caller_inputs(context, home, flow)
                supplied_inputs = {item["value"] for item in nodes.values()
                                   if item["home"] == home and item.get("role") == "parameter"
                                   and item["at_edge"] == node["at_edge"]}
                if not needed <= supplied_inputs:
                    raise Failure("caller can redirect a closed connection")
        else:
            raise Failure("unknown closed connection role")
        visiting.remove(identifier)
        established.add(identifier)
    for node in nodes.values():
        if node["at_edge"] is None:
            continue
        group = {identifier for identifier, item in nodes.items()
                 if item["home"] == node["home"] and item["at_edge"] == node["at_edge"]}
        returns = {identifier for identifier in group if nodes[identifier]["value"] == "return"}
        consumed = {identifier for item in nodes.values() if item["home"] != node["home"]
                    for identifier in item["inputs"] if identifier in returns}
        reachable, pending = set(), list(consumed)
        while pending:
            identifier = pending.pop()
            if identifier not in reachable and identifier in group:
                reachable.add(identifier)
                pending.extend(nodes[identifier]["inputs"])
        if reachable != group:
            raise Failure("unused forward-call connection coordinate")

    for identifier in nodes:
        establish(identifier)
    # Account for every assignment to each connection-bearing local, including writes after acquisition.
    for node in nodes.values():
        if node["value"] == "return" or not re.fullmatch(r"[A-Za-z_]\w*", node["value"]):
            continue
        a, b = context["declarations"][node["home"]]
        code = context["files"][node["file"]][1]
        value = re.escape(node["value"])
        if re.search(rf"&\s*{value}\b|\b{value}\s*(?:\+\+|--|[+*/%&|^\-]=)", code[a:b]):
            raise Failure("mutable closed connection alias")
        assignments = list(re.finditer(rf"(?<![\w.]){value}(?:\s*,\s*[A-Za-z_]\w*)*"
                                      rf"\s*(?::=|=(?!=))\s*", code[a:b]))
        covered = {item["offset"] for item in nodes.values()
                   if item["home"] == node["home"] and item["value"] == node["value"]
                   and item.get("role") != "parameter"}
        if any(a + match.end() not in covered for match in assignments):
            raise Failure("unaccounted closed connection write")
    carriers = caller_carriers(context, certificate, nodes, bodies, entry)
    fields = certificate.get("fields", [])
    if not isinstance(fields, list):
        raise Failure("missing connection carrier field accounts")
    used_fields = set()
    for node in nodes.values():
        if re.fullmatch(r"[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)+", node["value"]):
            prefix, _, name = node["value"].rpartition(".")
            used_fields.add((caller_value_owner(context, node["home"], prefix, node["offset"]), name))
    for home in carriers:
        definition = caller_types(context, home[0]).local(home[1], ())[1]
        used_fields.update((home, member) for member in caller_struct_members(definition))
    if {((field.get("file"), field.get("name")), field.get("field")) for field in fields} != used_fields or len(fields) != len(used_fields):
        raise Failure("unbound connection carrier fields")
    for field in fields:
        home = field.get("file"), field.get("name")
        name = field["field"]
        if (not re.fullmatch(r"[A-Za-z_]\w*", name) or not selector_evidence(field.get("evidence"), bodies, home)
                or home not in context["declarations"] or not isinstance(field.get("initializers"), list)
                or (name[:1].isupper() and (home not in carriers or home[1][:1].isupper()))):
            raise Failure("unproved connection carrier type")
        definition = caller_types(context, home[0]).local(home[1], ())[1]
        if definition[0] != "struct" or name not in caller_struct_members(definition):
            raise Failure("missing actual connection field declaration")
        initializers = [nodes[identifier] for identifier in field["initializers"]]
        directory = posixpath.dirname(home[0]) or "."
        for rel, (text, code, _) in context["files"].items():
            if (posixpath.dirname(rel) or ".") != directory:
                continue  # Private field, or non-exposed private type, not a name-wide exemption.
            for start, end in go_field_writes(name, code):
                if any(node["file"] == rel and node["offset"] <= start
                       and end <= node["offset"] + len(node["expression"])
                       and node["value"] == "return" for node in initializers):
                    continue
                # Ignore a construction of a source-resolved other type, never an unknown owner.
                if code[start:start + 1] in ("{", ","):
                    prefix = code[:start + int(code[start:start + 1] == "{")]
                    enclosing = re.search(r"([A-Za-z_]\w*(?:\.\w+)?)\s*\{[^{}]*$", prefix)
                    if enclosing is not None:
                        owner = caller_type_identity(context, rel, go_type_node(go_type_tokens(enclosing[1])))
                        if owner != home:
                            continue
                targets = [target for target, (a, b) in context["by_file"][rel].items() if a <= start < b]
                if len(targets) == 1 and code[start:start + 1] == ".":
                    tokens = context["strings"].tokens(text, context["declarations"][targets[0]][0], start)
                    receiver_start = caller_receiver_start([*tokens, (".", start, start + 1)], len(tokens))
                    try:
                        owner = caller_value_owner(context, targets[0], token_text(text, tokens[receiver_start:]), start)
                    except Failure:
                        raise Failure("mutable or escaping connection carrier") from None
                    if owner != home:
                        continue
                raise Failure("mutable or escaping connection carrier")
    pools = certificate.get("pools")
    if not isinstance(pools, list):
        raise Failure("missing closed pool lifetime accounts")
    once_nodes = {identifier for identifier, node in nodes.items() if node.get("role") == "once"}
    if {pool.get("node") for pool in pools} != once_nodes or len(pools) != len(once_nodes):
        raise Failure("unaccounted closed pool lifetime")
    for pool in pools:
        node = nodes[pool["node"]]
        rel, name = node["home"]
        a, b = context["declarations"][node["home"]]
        _, code, specs = context["files"][rel]
        aliases = [alias for alias, path in specs if path == "sync" and alias not in ("_", ".")]
        if (name != node["value"] or name[:1].isupper() or not code.startswith("var", a)
                or not aliases or not re.fullmatch(
                    rf"(?:{'|'.join(map(re.escape, aliases))})\s*\.\s*OnceValues\s*\(\s*func\s*\(\s*\)"
                    rf"[\s\S]*\}}\s*\)", node["expression"])
                or any(not isinstance(pool.get(field), str) or not pool[field].strip()
                       for field in ("lifetime", "captured", "no_escape"))
                or not selector_evidence(pool.get("evidence"), bodies, node["home"])):
            raise Failure("unproved OnceValues initialization")
        returns = [item for item in nodes.values() if item["home"] == node["home"] and item["value"] == "return"]
        if (not returns or set(node["inputs"]) != {item["id"] for item in returns}
                or len(re.findall(r"\breturn\b", go_code(node["expression"]))) != len(returns)):
            raise Failure("incomplete OnceValues construction alternatives")
        # The function value must remain private and every use must invoke this exact immutable closure.
        for caller, offset, arguments in caller_path_references(context, node["home"]):
            if caller == node["home"] and offset < node["offset"]:
                continue  # Its own declaration identifier.
            if arguments != [] or not declares(bodies, *caller):
                raise Failure("mutable or escaping OnceValues pool")
    return nodes


def caller_closed_holds(binding: dict, entry: dict, bodies: dict, contexts: list[dict]) -> bool:
    """Prove each binary independently; stop reverse traversal only at proved wrappers."""
    certificates = binding.get("closed")
    if not isinstance(certificates, dict) or set(certificates) != set(entry_roots(entry)):
        return False
    for context in contexts:
        root = next(iter(context["roots"]))
        certificate = certificates[root]
        if (not isinstance(certificate, dict) or certificate.get("files") != sorted(context["files"])
                or not isinstance(certificate.get("wrappers"), list) or not certificate["wrappers"]):
            return False
        sites = caller_matching_sites(context, entry["key"], entry["kinds"])
        expected_sites = {(home, offset, kind) for home, _, offset, _, kinds in sites
                          for kind in kinds.intersection(entry["kinds"])}
        unreachable = caller_unreachable(context, certificate, bodies, {home for home, _, _ in expected_sites})
        context = {**context, "unreachable": unreachable, "verified_free": set(), "validated_literals": set()}
        reverse, pending = set(), [home for home, _, _ in expected_sites]
        wrapper_homes = {(wrapper.get("file"), wrapper.get("name")) for wrapper in certificate["wrappers"]}
        while pending:
            home = pending.pop()
            if home in reverse:
                continue
            reverse.add(home)
            if home not in wrapper_homes:
                pending.extend(caller for caller, _, _ in caller_path_references(context, home))
        context["closed_reverse"] = frozenset(reverse)
        key_parameters: dict[tuple, int] = {}
        for home, operation, _, arguments, _ in sites:
            position = caller_key_parameter(context, home, arguments[2]) if operation == "Start" else None
            if position is not None:
                key_parameters[home] = position
        nodes = caller_closed_connections(context, certificate, bodies, entry, key_parameters)
        wrappers = set()
        origin_types = {}
        for wrapper in certificate["wrappers"]:
            home = wrapper.get("file"), wrapper.get("name")
            if (home in wrappers or home not in context["declarations"] or "." in home[1]
                    or not selector_evidence(wrapper.get("evidence"), bodies, home)
                    or any(not isinstance(wrapper.get(field), str) or not wrapper[field].strip()
                           for field in ("connection", "no_redirect"))):
                return False
            wrappers.add(home)
            parameters, generics, receiver = caller_signature(context, home)
            directory = posixpath.dirname(home[0]) or "."
            package = go_package(context["files"][home[0]][1])
            marker = directory, package
            if marker not in origin_types:
                origin_types[marker] = GoOriginTypes({**context, "package": package}, bodies, directory)
            expected = origin_inputs(origin_types[marker], parameters, home[0], generics)
            accounts = wrapper.get("parameters")
            if receiver or not isinstance(accounts, list) or len(accounts) != len(expected):
                return False
            for account, (parameter, spelling, callbacks) in zip(accounts, expected):
                if (account.get("name") != parameter or account.get("type") != spelling or callbacks
                        or account.get("scope") not in ("operation-independent", "returned-dsn-only")
                        or any(not isinstance(account.get(field), str) or not account[field].strip()
                               for field in ("use", "not_connection", "no_redirect"))
                        or not selector_evidence(account.get("evidence"), bodies, home)):
                    return False
                if any(parameter in caller_inputs(context, home, node["expression"])
                       for node in nodes.values() if node["home"] == home):
                    return False
        operations, reviewed = certificate.get("operations"), set()
        covered_dot_offsets = defaultdict(set)
        if not isinstance(operations, list) or not expected_sites:
            return False
        for operation in operations:
            identity = caller_operation_identity(context, operation, nodes, bodies, sites, entry["key"])
            if identity not in expected_sites or identity in reviewed:
                return False
            reviewed.add(identity)
            for carried_home, offsets in caller_operation_work(context, operation, nodes, bodies).items():
                covered_dot_offsets[carried_home].update(offsets)
        if reviewed != expected_sites:
            return False
        captured = caller_closed_cleanup(context, operations, nodes)
        if captured is None or captured != binding["proof"]["cleanup"].get("captured"):
            return False
        pending, closure, reached, encountered = [home for home, _, _ in expected_sites], set(), set(), set()
        while pending:
            home = pending.pop()
            if home in closure:
                continue
            closure.add(home)
            if not declares(bodies, *home):
                return False
            if home in wrappers:
                reached.add(home)
                continue
            encountered.update(caller for caller, _, _ in caller_references(context, home) if caller in unreachable)
            references = caller_key_references(context, home, key_parameters.get(home), entry["key"])
            if not references:
                return False
            for caller, _, arguments in references:
                if arguments is None:
                    return False
                pending.append(caller)
        if reached != wrappers or encountered != set(unreachable):
            return False
        evidence = {(item["file"], item["name"]) for item in binding["proof"]["competing"]["evidence"]}
        if not closure | encountered <= evidence:
            return False
        # Every actual statement receiver in an emitter is covered, not just the first convenient use.
        for home in {home for home, _, _ in expected_sites} | set(covered_dot_offsets):
            a, b = context["declarations"][home]
            code = context["files"][home[0]][1]
            actual = {a + match.start() for match in re.finditer(
                rf"\.\s*{CALLER_STATEMENT_METHODS}\s*\(", code[a:b])}
            if actual != covered_dot_offsets[home]:
                return False
    return True


def caller_hex16_constructor(proof: dict, bodies: dict) -> bool:
    """Require a bound eight-byte hex database-name constructor with the separating underscore."""
    constructor = proof["database"].get("constructor")
    if not isinstance(constructor, dict) or not selector_evidence([constructor], bodies):
        return False
    code, spans, text = bodies[constructor["file"]]
    a, b, _ = next(span for span in spans if span[2] == constructor["name"])
    return (re.search(r"\[\s*8\s*\]\s*byte\b", code[a:b]) is not None
            and "EncodeToString" in code[a:b] and go_literal(text, code, a, b, "_"))


def caller_setters_hold(repo: Repo, head: str, binding: dict, entry: dict, bodies: dict, files: dict) -> bool:
    """Reject linked setters and require bound evidence for every excluded setter hit."""
    hits = binding.get("ruled_out")
    if (not isinstance(hits, list) or any(hit.get("file") in files
            or not isinstance(hit.get("reason"), str) or not hit["reason"].strip()
            or not selector_evidence(hit.get("evidence"), bodies) for hit in hits)):
        return False
    return source_setter_hits(repo, head, (entry["variable"], entry["constant"])) == sorted(
        (hit["file"], hit["text"]) for hit in hits)


def caller_variable_holds(repo: Repo, head: str, binding: dict, entry: dict) -> bool:
    """Separate caller-scoped reading 3: exact bodies, imports, competing paths and reviewed connection flow.

    Whole-file bindings freeze context; each flow account must also cite bound declarations.
    Neither hashes alone nor an emitter key establish a caller's connection provenance.
    """
    try:
        roots = entry_roots(entry)
        if (any(not isinstance(entry.get(field), str) or not entry[field] for field in (
                    "package", "emitter_package", "constant_package", "variable", "constant", "key"))
                or not re.fullmatch(r"[A-Z][A-Z0-9_]*", entry["variable"])
                or not re.fullmatch(r"[A-Za-z_]\w*", entry["constant"])
                or not isinstance(entry.get("kinds"), list) or not entry["kinds"]
                or not set(entry["kinds"]) <= CALLER_SPAN_KINDS):
            return False
        matches = entry.get("match")
        if not isinstance(matches, list) or not matches:
            return False
        if entry.get("mode", "per-test") not in ("per-test", "closed-wrapper"):
            return False
        bodies = bound_bodies(repo, head, binding.get("bodies", {}))
        if not bodies:
            return False
        # Compile each binary root's context as the span classifier does.
        contexts = [caller_context(repo, head, pin_import_path(repo, head, root) or "") for root in roots]
        files = {rel: source for context in contexts for rel, source in context["files"].items()}
        directories = {entry[field] for field in ("package", "emitter_package", "constant_package")}
        directories.update(posixpath.dirname(rel) or "." for rel in bodies)
        required = set()
        for directory in directories | set(roots):
            source = pin_go_files(repo, head, directory, False)
            tests = pin_test_files(repo, head, directory) if directory in roots else []
            if source is None or tests is None or not source + tests:
                return False
            required.update(source + tests)
        # Freeze the complete compiled context used to enumerate competitors.
        required.update(files)
        digests = binding.get("files", {})
        if not required <= digests.keys() or not bodies.keys() <= digests.keys():
            return False
        if not files_hold(repo, head, digests):
            return False
        bound_imports = {pin_import_path(repo, head, directory) for directory in directories}
        if None in bound_imports:
            return False
        hygiene = dict(files)
        for rel in required - files.keys():
            data = pin_source(repo, head, rel)
            if data is None:
                return False
            text = data.decode("utf-8")
            code = go_code(text)
            hygiene[rel] = text, code, go_import_specs(text, code)
        for rel, (text, code, specs) in hygiene.items():
            if go_source_refused(text, code, specs, bound_imports, (posixpath.dirname(rel) or ".") in directories):
                return False
        constants = [(rel, start, end) for rel, (code, spans, _) in bodies.items()
                     if (posixpath.dirname(rel) or ".") == entry["constant_package"]
                     for start, end, name in spans if name == entry["constant"] and code.startswith("const", start)]
        if len(constants) != 1:
            return False
        rel, start, end = constants[0]
        strings = GoStrings(repo, head)
        if strings.name(entry["constant_package"], entry["constant"], None, frozenset()) != {entry["variable"]}:
            return False
        if not go_literal(bodies[rel][2], bodies[rel][0], start, end, entry["variable"]):
            return False
        proof = binding.get("proof")
        if not isinstance(proof, dict) or set(proof) != CALLER_PROOF_PARTS:
            return False
        reads = binding.get("reads")
        if not isinstance(reads, dict) or set(reads) != set(bodies):
            return False
        own_reads = 0
        for rel, (code, spans, text) in bodies.items():
            if set(reads[rel]) != {name for _, _, name in spans}:
                return False
            specs = go_import_specs(text, code)
            aliases = [alias for alias, path in specs
                       if alias not in ("_", ".") and pin_package_dir(repo, head, path) == entry["constant_package"]]
            for start, end, name in spans:
                actual = [argument for _, argument in env_reads(text, code, start, end)]
                if None in actual or sorted(actual) != sorted(reads[rel][name]):
                    return False
                for argument in actual:
                    tokens = strings.tokens(argument)
                    values = strings.expression(tokens, rel, start)
                    if SELECTOR_VARIABLE in values or not values:
                        return False
                    if values != {entry["variable"]}:
                        recorder = proof["recorder"]
                        accounts = recorder.get("reads", {}).get(rel, {}).get(name, {})
                        if (len(values) != 1 or accounts.get(argument) != next(iter(values))
                                or go_package(code) != "testdbcost"
                                or not selector_evidence(recorder.get("evidence"), bodies, (rel, name))):
                            return False
                        continue
                    qualified = re.fullmatch(r"([A-Za-z_]\w*)\s*\.\s*([A-Za-z_]\w*)", argument)
                    if qualified:
                        if qualified[1] not in aliases or qualified[2] != entry["constant"]:
                            return False
                    elif argument == entry["constant"]:
                        if (posixpath.dirname(rel) or ".") != entry["constant_package"]:
                            return False
                    elif go_string_literal(argument) != entry["variable"]:
                        return False
                    own_reads += 1
        if not own_reads:
            return False
        for part in proof.values():
            if (not isinstance(part, dict) or not isinstance(part.get("account"), str) or not part["account"].strip()
                    or not selector_evidence(part.get("evidence"), bodies)):
                return False
        recorder_text = "\n".join(
            bodies[item["file"]][2][start:end] for item in proof["recorder"]["evidence"]
            for start, end, name in bodies[item["file"]][1] if name == item["name"])
        if any(re.search(rf"\b{field}\b", recorder_text) is None
               for field in ("package", "exec_row", "pid", "test", "db")):
            return False
        if (proof["pool"].get("origin") != "variable" or proof["aliases"].get("mutable_escape") != "none"
                or (entry.get("mode") != "closed-wrapper" and proof["cleanup"].get("captured") != "same-connection")
                or proof["competing"].get("complete") is not True):
            return False
        if entry.get("mode") == "closed-wrapper":
            for match in matches:
                if (not isinstance(match, dict) or {"test", "file", "name"}.intersection(match)
                        or not selector_evidence(match.get("evidence"), bodies)):
                    return False
                literal = match.get("db", match.get("db_prefix"))
                if (not isinstance(literal, str) or not literal
                        or not evidence_has_literal(bodies, match["evidence"], literal)):
                    return False
                if "db" in match:
                    if "db_prefix" in match or "db_format" in match:
                        return False
                elif match.get("db_format") != "hex16" or not caller_hex16_constructor(proof, bodies):
                    return False
            return (caller_closed_holds(binding, entry, bodies, contexts)
                    and caller_setters_hold(repo, head, binding, entry, bodies, files))
        caller = proof["caller"].get("source")
        if not isinstance(caller, dict) or not selector_evidence([caller], bodies):
            return False
        caller_home = caller["file"], caller["name"]
        if (posixpath.dirname(caller_home[0]) or ".") != entry["package"]:
            return False
        source_context = next((context for context in contexts if caller_home in context["declarations"]), None)
        if source_context is None:
            return False
        caller_package = go_package(source_context["files"][caller_home[0]][1])
        types = GoOriginTypes({**source_context, "package": caller_package}, bodies, entry["package"])
        parameters, _, receiver = caller_signature(source_context, caller_home)
        if "." in caller_home[1] or receiver or any(not types.plumbing(node, caller_home[0]) for _, _, node in parameters):
            return False
        # Package caches and injected globals are not fresh observations of this variable.
        a, b = source_context["declarations"][caller_home]
        caller_code = source_context["files"][caller_home[0]][1][a:b]
        for (file, name), (start, _) in source_context["declarations"].items():
            source_code = source_context["files"][file][1]
            base_name = name.partition("@")[0]
            if ((posixpath.dirname(file) or ".") == entry["package"] and source_code.startswith("var", start)
                    and re.search(rf"\b{re.escape(base_name)}\b", caller_code)):
                return False
        for match in matches:
            if (not isinstance(match, dict) or not isinstance(match.get("test"), str) or not match["test"]
                    or not selector_evidence(match.get("evidence"), bodies, (match.get("file"), match.get("name")))
                    or top_test(match["test"]) != match.get("name") or not match["name"].startswith("Test")
                    or (posixpath.dirname(match["file"]) or ".") not in roots):
                return False
            code, spans, text = bodies[match["file"]]
            a, b, _ = next(item for item in spans if item[2] == match["name"])
            if any(not go_literal(text, code, a, b, subtest) for subtest in match["test"].split("/")[1:]):
                return False
            if "db" in match:
                if not isinstance(match["db"], str) or not match["db"] or "db_prefix" in match:
                    return False
                literal = match["db"]
            else:
                if match.get("db_format") != "hex16" or not isinstance(match.get("db_prefix"), str) or not match["db_prefix"]:
                    return False
                literal = match["db_prefix"]
                if not caller_hex16_constructor(proof, bodies):
                    return False
            if not evidence_has_literal(bodies, match["evidence"], literal):
                return False
        for context in contexts:
            emitted = caller_emitters(context, entry["key"], entry["kinds"])
            if not emitted or any((posixpath.dirname(rel) or ".") != entry["emitter_package"] for rel, _ in emitted):
                return False
            marker = entry["key"], tuple(sorted(entry["kinds"]))
            if any(not declares(bodies, rel, name) for rel, name in context["emission_bodies"][marker]):
                return False
            pending, closure = list(emitted), set()
            while pending:
                home = pending.pop()
                if home in closure:
                    continue
                closure.add(home)
                rel, name = home
                if not declares(bodies, rel, name):
                    return False
                for caller, _, arguments in caller_references(context, home):
                    if arguments is None:
                        return False
                    pending.append(caller)
            # Every competing root/wrapper is source-bound, and reviewed individually, not just hashed.
            competing_evidence = {(item["file"], item["name"]) for item in proof["competing"]["evidence"]}
            if not closure <= competing_evidence:
                return False
            paths = proof["competing"].get("paths")
            if not isinstance(paths, list):
                return False
            root_sites = set()
            for target in closure:
                for home, position, _ in caller_references(context, target):
                    start, _ = context["declarations"][home]
                    code = context["files"][home[0]][1]
                    base_name = home[1].partition("@")[0]
                    if ((posixpath.dirname(home[0]) or ".") in context["roots"] and "." not in base_name
                            and (base_name == "init" or base_name.startswith(("Test", "Benchmark", "Fuzz", "Example"))
                                 or code.startswith("var", start))):
                        root_sites.add((home[0], home[1], position))
            reviewed_sites = set()
            for reviewed_path in paths:
                identity = reviewed_path.get("file"), reviewed_path.get("name"), reviewed_path.get("offset")
                if identity not in root_sites or identity in reviewed_sites:
                    return False
                reviewed_sites.add(identity)
                if (reviewed_path.get("flow") not in ("variable", "disjoint")
                        or not isinstance(reviewed_path.get("test"), str)
                        or top_test(reviewed_path["test"]) != reviewed_path["name"]
                        or not selector_evidence(reviewed_path.get("evidence"), bodies, identity[:2])):
                    return False
                if reviewed_path["flow"] == "variable":
                    if not any(same_identity(reviewed_path, match) for match in matches):
                        return False
                elif any(same_identity(reviewed_path, match) for match in matches):
                    return False
                literal = reviewed_path.get("db", reviewed_path.get("db_prefix"))
                if (not isinstance(literal, str) or not literal
                        or not evidence_has_literal(bodies, reviewed_path["evidence"], literal)):
                    return False
            if reviewed_sites != root_sites or not root_sites:
                return False
        return caller_setters_hold(repo, head, binding, entry, bodies, files)
    except (Failure, KeyError, TypeError, ValueError, IndexError, AttributeError, StopIteration):
        return False


def caller_variable_server(execution: Execution, span: dict) -> str | None:
    """Match recorded execution, process and database in per-test or closed-wrapper mode.

    Per-test mode matches the full test; proved wrappers do not select a root test name.
    An empty test requires a proved ownerless closed-wrapper operation, never a key-only match.
    """
    repo, head, row = execution.job.plan.repo, execution.job.head_sha, execution.row
    if (not isinstance(head, str) or row is None or not isinstance(row.get("id"), str) or not row["id"]
            or span.get("exec_row") != row["id"] or not isinstance(row.get("pid"), int)
            or span.get("pid") != row["pid"] or span.get("package") != execution.package):
        return None
    services = set()
    for entry in NO_SERVER["caller_variable_servers"]:
        if (span.get("kind") not in entry["kinds"] or span.get("key") != entry["key"]
                or execution.package not in {pin_import_path(repo, head, root) for root in entry["test_binaries"]}):
            continue
        database = (span.get("attrs") or {}).get("db")
        matched = False
        for match in entry["match"]:
            if ((entry.get("mode") != "closed-wrapper" and span.get("test") != match["test"])
                    or not isinstance(span.get("test"), str) or not isinstance(database, str) or not database):
                continue
            if "db" in match:
                matched |= database == match["db"]
            elif match.get("db_format") == "hex16":
                matched |= re.fullmatch(re.escape(match["db_prefix"]) + r"_[0-9a-f]{16}", database) is not None
        if matched and bound(repo, head, entry, caller_variable_holds):
            if entry.get("mode") == "closed-wrapper" and span["test"] == "":
                root = pin_package_dir(repo, head, execution.package)
                binding = entry["pins"][head]
                operations = binding["closed"][root]["operations"]
                possible = [operation for operation in operations if operation["kind"] == span["kind"]]
                if not possible or any(not operation["ownerless"] for operation in possible):
                    continue
            service = variable_service(row, entry["variable"])
            services.add(service)
    return next(iter(services)) if len(services) == 1 and None not in services else None


def build_holds(repo: Repo, head: str, binding: dict, entry: dict) -> bool:
    """Whether a build-owner entry's bound helpers hold at the pin and record its create and rename keys.
    The reviewed bodies show that the helper creates the build and renames it on the same connection."""
    bodies = bound_bodies(repo, head, binding["bodies"])
    return bodies is not None and all(
        any(go_literal(text, code, start, end, key) for code, spans, text in bodies.values()
            for start, end, _ in spans) for key in (entry["create_key"], entry["rename_key"]))


def holds_final_in_window(final: str, server: str, window: list[tuple[float, float]], rename: dict,
                          known: dict[Execution, dict[int, str]]) -> bool:
    """Whether any span of the job shows another server (or an unestablished server) holding database final
    during window: either a span naming final as db, old_db or new_db intersecting window on another or
    unknown server, or a lifetime of final opened before window on another or unknown server that no
    successful drop or rename on that server ended before window. A drop ends it only by a statement that
    statement_operations reads as successful with no gap and no timing gap: an inconsistent or malformed
    outcome or interval, or none, leaves the lifetime possibly held."""
    start = min(a for a, _ in window)
    prior = []
    for peer, servers in known.items():
        for span in peer.spans:
            if span is rename:
                continue
            attrs = span.get("attrs") or {}
            if final not in (attrs.get("db"), attrs.get("old_db"), attrs.get("new_db")):
                continue
            other = servers[span["_index"]]
            if intersects(span["start"], span_end(span), window):
                if not same_server(other, server):
                    return True
            elif span["start"] < start and not same_server(other, server):
                prior.append((span_end(span), span["_index"], span, other, peer))
    prior.sort(key=lambda item: item[:2])
    ended = {(peer, operation["span"]["_index"])
             for peer in {item[4] for item in prior if item[2].get("kind") == "drop"}
             for operation in statement_operations(peer, known[peer])
             if operation["kind"] == "drop" and operation["success"] is True
             and not (operation["gap"] or operation["timing_gap"])}
    held: dict[str, bool] = {}
    for _, _, span, other, peer in prior:
        attrs = span.get("attrs") or {}
        kind, inst = span.get("kind"), server_instance(other)
        if inst is None:
            if kind != "drop":
                return True
            continue
        if kind == "drop":
            if (peer, span["_index"]) in ended:
                held[inst] = False
        elif kind == "rename":
            if attrs.get("old_db") == final and span.get("error") is False:
                held[inst] = False
            if attrs.get("new_db") == final and span.get("error") is not True:
                held[inst] = True
        elif kind in ("create", "prepare", "migrate", "seed"):
            held[inst] = True
    return any(held.values())


def build_owner_servers(execution: Execution, known: dict[Execution, dict[int, str]]) -> dict[int, str]:
    """The fifth reading, build owner: attribute a serverless build create and its successful rename only
    through a bound helper and a later test-owned span of the final name on one established server. Every
    other observation of that final name in this binary's window, and any prior un-dropped lifetime of it in
    the job, must establish that same physical server (holds_final_in_window). An unknown observation, two
    servers, no later owner, an unsuccessful or non-unique rename, or conflicting entries gives nothing. The
    create's name alone never selects a server, and the rename receives the same server so only its
    established lifetime can move."""
    repo, head = execution.job.plan.repo, execution.job.head_sha
    entries = [entry for entry in NO_SERVER.get("build_owners", [])
               if execution.package in {repo.import_path(path) for path in entry["test_binaries"]}
               and bound(repo, head, entry, build_holds)]
    if not entries:
        return {}
    window = binary_window(execution)
    if not window:
        return {}
    given: dict[int, set[str]] = defaultdict(set)
    for create in execution.spans:
        attrs = create.get("attrs") or {}
        if (create.get("kind") != "create" or attrs.get("server") or attrs.get("reused") or not attrs.get("db")
                or not known[execution][create["_index"]].startswith("not read")):
            continue
        for entry in entries:
            if create.get("key") != entry["create_key"]:
                continue
            renames = [span for span in execution.spans
                       if span.get("kind") == "rename" and span.get("key") == entry["rename_key"]
                       and span.get("pid") == create.get("pid") and span.get("error") is False
                       and span["start"] >= span_end(create) - EPS
                       and (span.get("attrs") or {}).get("old_db") == attrs["db"]
                       and (span.get("attrs") or {}).get("new_db")]
            if len(renames) != 1:
                continue
            rename = renames[0]
            final = rename["attrs"]["new_db"]
            owners = {known[execution][span["_index"]] for span in execution.spans
                      if span is not rename and span.get("test")
                      and final in ((span.get("attrs") or {}).get("db"), (span.get("attrs") or {}).get("old_db"),
                                    (span.get("attrs") or {}).get("new_db"))
                      and span["start"] >= span_end(create) - EPS
                      and intersects(span["start"], span_end(span), window)}
            if len(owners) != 1:
                continue
            server = next(iter(owners))
            if server_instance(server) is None or holds_final_in_window(final, server, window, rename, known):
                continue
            explicit = (rename.get("attrs") or {}).get("server")
            if explicit and not same_server(known[execution][rename["_index"]], server):
                continue
            given[create["_index"]].add(server)
            given[rename["_index"]].add(server)
    return {index: next(iter(servers)) for index, servers in given.items() if len(servers) == 1}


def unset_refusal(plan: JobPlan) -> str | None:
    """Why the reader refuses an `unset_jobs` entry of the job, whatever the entry binds, from the job's
    plan at the run's pin: its workflow's env, its job (env, services, container) or a step of it (its env,
    run or with, a Bazel step's flags among them) names a variable of the pinned wrapper's PG_VARS
    (Repo.db_vars), each named with where, or the job has a Postgres service (JobPlan.postgres_service).
    A job that does not resolve at the pin is refused too. None where none of these holds."""
    if not plan.resolved:
        return "its workflow job does not resolve at the run's pin"
    places = [(f"the env of {plan.workflow}", plan.repo.workflow(plan.workflow).get("env")),
              (f"job {plan.job_id}", {key: value for key, value in plan.job.items() if key != "steps"})]
    places += [(f"step {step.get('name') or step.get('uses') or number} of job {plan.job_id}", step)
               for number, step in enumerate(plan.steps(), 1)]
    named = [f"{variable} in {where}" for where, value in places for variable in plan.repo.db_vars
             if re.search(rf"\b{re.escape(variable)}\b", json.dumps(value))]
    reasons = [f"its plan names {', '.join(named)}"] if named else []
    if plan.postgres_service():
        reasons.append(f"job {plan.job_id} of {plan.workflow} has a Postgres service")
    return "; ".join(reasons) or None


def unset_differs(repo: Repo, head: str, binding: dict, entry: dict) -> str | None:
    """Why an `unset_jobs` entry does not hold at the pin by what it binds for this pin, naming the path, or
    None where it holds: each file it binds (`files`: the job's workflow file, and each test file a reading
    cites) has its SHA-256 there, and so does each body (`bodies`: each helper body a reading cites, as
    bound_bodies reads a declaration)."""
    for rel, digest in (binding.get("files") or {}).items():
        data = pin_source(repo, head, rel)
        if data is None:
            return f"{rel} is not there"
        if hashlib.sha256(data).hexdigest() != digest:
            return f"the SHA-256 of {rel} differs"
    bodies = binding.get("bodies") or {}
    if bound_bodies(repo, head, bodies) is None:
        return next((f"the SHA-256 of {name} in {rel} differs, or it is not there" for rel, names in bodies.items()
                     for name, digest in names.items() if bound_bodies(repo, head, {rel: {name: digest}}) is None),
                    f"a file of {', '.join(bodies)} is no UTF-8 text there")
    return None


def unset_holds(repo: Repo, head: str, binding: dict, entry: dict) -> bool:
    """Whether an `unset_jobs` entry holds at the pin, for bound: unset_differs finds no hash that differs."""
    return unset_differs(repo, head, binding, entry) is None


def test_xml_cases(path: Path, rel: str) -> tuple[dict[str, str], float | None] | str:
    """Each case of a test.xml as rules_go's test wrapper writes it (a <testsuites> root, a <testsuite> of
    each top-level test with its cases, a test's and each of its subtests'), by name, the last where a name
    repeats: `fail` for a case with a <failure> or <error> child, `skip` for one with a <skipped> child,
    else `pass`; and the span of its suites, from the earliest suite's timestamp to the latest end of one
    (its timestamp and its time), None where a suite gives no timestamp or time. Why it is not read, where
    the file does not parse, its root is no <testsuites>, or a suite's tests, failures, errors or skipped
    are not what its own cases hold."""
    try:
        root = ElementTree.parse(path).getroot()
    except (ElementTree.ParseError, OSError, ValueError, LookupError) as error:
        return f"{rel} does not parse: {error}"
    if root.tag != "testsuites":
        return f"{rel} has the root <{root.tag}>, not <testsuites>"
    cases: dict[str, str] = {}
    starts, ends = [], []
    timed = True
    for suite in root.findall("testsuite"):
        held = suite.findall("testcase")
        for attribute, tag in (("tests", None), ("failures", "failure"), ("errors", "error"), ("skipped", "skipped")):
            count = sum(1 for case in held if tag is None or case.find(tag) is not None)
            if suite.get(attribute) != str(count):
                return f"{rel}: its suite {suite.get('name')} says {attribute}={suite.get(attribute)!r} and holds {count}"
        for case in held:
            if not case.get("name"):
                return f"{rel}: a case of its suite {suite.get('name')} has no name"
            failed = case.find("failure") is not None or case.find("error") is not None
            cases[case.get("name")] = "fail" if failed else "skip" if case.find("skipped") is not None else "pass"
        start = parse_time(suite.get("timestamp"))
        try:
            seconds = float(suite.get("time"))
        except (TypeError, ValueError):
            seconds = None
        if start is None or seconds is None or not math.isfinite(seconds) or seconds < 0:
            timed = False
        else:
            starts.append(start)
            ends.append(start + seconds)
    return cases, (max(ends) - min(starts) if timed and starts else None)


def xml_figures(run: Run, leg: "database_cost_bazel.Leg", key: tuple, result: dict) -> tuple[dict, dict[str, str], str] | str:
    """A Bazel result's figures, as COLUMNS names them, from its test.xml (test_xml_cases): its tests passed,
    failed and skipped, its top-level cases by outcome; its subtests, the cases whose name holds a `/`; its
    elapsed s, the BEP result's own attempt duration (bazel_events.attempt_seconds), or the test.xml's span
    where the result gives none; and every other figure 0, a binary that reached no server. Returns those
    figures with their observed case outcomes and XML path, so cuts keep the same test occurrences.
    `not read: <why>` where its one test.xml is not in the artifact or not read, or where its failed cases
    disagree with the result's status: PASSED with a failed case, FAILED with none, or any other status."""
    label = key[0]
    outputs = [entry.get("uri", "") for entry in result.get("testActionOutput") or [] if entry.get("name") == "test.xml"]
    if len(outputs) != 1:
        return f"not read: {label}: its BEP result names {len(outputs)} test.xml outputs"
    path = leg.output_path(outputs[0])
    rel = path.relative_to(run.into).as_posix()
    if not path.is_file():
        return f"not read: {label}: {rel} is not in the artifact"
    read = test_xml_cases(path, rel)
    if isinstance(read, str):
        return f"not read: {label}: {read}"
    cases, span = read
    status = result.get("status")
    failed = sum(1 for outcome in cases.values() if outcome == "fail")
    if status not in ("PASSED", "FAILED"):
        return f"not read: {label}: its BEP result's status {status!r} is neither PASSED nor FAILED"
    if (status == "PASSED") == bool(failed):
        return f"not read: {label}: {rel} holds {failed} failed cases, and its BEP result is {status}"
    figures: dict = {column: 0 for column in COLUMNS}
    tops = [outcome for name, outcome in cases.items() if "/" not in name]
    for column, outcome in (("tests passed", "pass"), ("tests failed", "fail"), ("tests skipped", "skip")):
        figures[column] = tops.count(outcome)
    figures["subtests"] = sum(1 for name in cases if "/" in name)
    identity = {"label": label, "run": key[2], "shard": key[3], "attempt": key[4]}
    try:
        figures["elapsed s"] = go_cpu_record.bazel_events.attempt_seconds(identity, result)
    except ValueError:
        figures["elapsed s"] = span if span is not None else f"not read: {label}: neither its BEP result nor {rel} gives a time"
    return figures, cases, rel


class XmlRead:
    """One Bazel result of a listed package's Go target in a job that keeps no go test events, as the
    fourth reading gives it (unset_reads): its figures (xml_figures), or each figure the one reason it is
    not read; the entries that name its job and target; and its servers, those server_figures gives a
    binary with no server, or one not read, so that summed adds it to its package's row as it adds an
    Execution."""

    case = None

    def __init__(self, job: Job, package: str, entries: list[dict], figures: dict | str, *,
                 cases: dict[str, str] | None = None, file: str | None = None, identity: tuple | None = None):
        self.job, self.package, self.entries = job, package, entries
        self.cases, self.file, self.identity = cases or {}, file, identity
        self.read = isinstance(figures, dict) and not any(isinstance(value, str) for value in figures.values())
        if isinstance(figures, str):
            self.figures = {column: figures for column in COLUMNS}
            self.servers = [{"server": figures, "missing": True, "why": figures,
                             "deltas": {key: figures for key in ("done", "requested", "write", "sync")}}]
        else:
            self.figures = figures
            self.servers = [{"server": "observed, no server", "none": True, "missing": False}]


def xml_read(run: Run, leg: "database_cost_bazel.Leg", key: tuple, result: dict, entries: list[dict],
             refused: dict[str, str]) -> XmlRead:
    """One Bazel result of a listed package's Go target in a job with no go test events, read from its
    test.xml (xml_figures) where the one `unset_jobs` entry that names its job and target holds: its plan
    is not refused (unset_refusal), it names the target's package, it binds the job's workflow file at the
    run's pin (its jobs' head_sha), and every hash it binds holds there (bound). Else, as for a cache hit
    (cache_served), each figure is `not read`, naming why."""
    job, label = leg.job, key[0]
    package, repo, head = leg.go_targets[label], job.plan.repo, job.head_sha
    why = None
    if not entries:
        why = f"no {NO_SERVER_FILE} unset_jobs entry names {job.name} and {label}"
    elif len(entries) > 1:
        why = f"{NO_SERVER_FILE} unset_jobs {', '.join(entry['id'] for entry in entries)} each name {job.name} and {label}"
    else:
        entry = entries[0]
        name = f"{NO_SERVER_FILE} unset_jobs {entry['id']}"
        binding = entry["pins"].get(head) if isinstance(head, str) else None
        if entry["id"] in refused:
            why = f"{name} is refused: {refused[entry['id']]}"
        elif repo.import_path(entry["package"]) != package:
            why = f"{name} names the package {entry['package']}, and {label} is of {package}"
        elif binding is None:
            why = f"{name} names no pin {head}"
        elif job.plan.workflow not in (binding.get("files") or {}):
            why = f"{name} binds no SHA-256 of the job's workflow file {job.plan.workflow} at the run's pin {head}"
        elif not bound(repo, head, entry, unset_holds):
            why = f"{name}: {unset_differs(repo, head, binding, entry)} at the run's pin {head}"
    if why is None and database_cost_bazel.cache_served(result, leg.summaries.get(key[:2]) or {}):
        why = f"{key}: cache-served result is not a fresh database measurement"
    reading = f"not read: {why}" if why else xml_figures(run, leg, key, result)
    if isinstance(reading, str):
        return XmlRead(job, package, entries, reading)
    figures, cases, file = reading
    return XmlRead(job, package, entries, figures, cases=cases, file=file, identity=(leg.unit, leg.leg, *key))


def unset_reads(run: Run, users: Users) -> tuple[list[XmlRead], list[str]]:
    """The fourth reading ("unset job"), for a Bazel run: each Bazel result of a listed package's Go target
    in a job that ran and keeps no go test events (xml_read), for each package and suite where an
    `unset_jobs` entry names one of the package's targets in such a job; a package and suite no entry
    names keeps its row as it was. And a lack for each entry, of a job the run ran, that unset_refusal
    refuses. It records in run.test_xml_jobs each such job, every leg of which has its saved targets, that
    has a Go target of a listed package and whose every Go target of a listed package has results, each of
    them read."""
    if run.bazel is None:
        return [], []
    entries = NO_SERVER["unset_jobs"]
    jobs = {job.name: job for job in run.jobs if job.ran}
    refused: dict[str, str] = {}
    lacks = []
    for entry in entries:
        job = jobs.get(entry["job"])
        why = unset_refusal(job.plan) if job is not None else None
        if why:
            refused[entry["id"]] = why
            lacks.append(f"{job.name}: {NO_SERVER_FILE} unset_jobs {entry['id']} is refused: {why}")
    groups: dict[tuple[str, str], list[XmlRead]] = defaultdict(list)
    by_job: dict[int, list[XmlRead]] = defaultdict(list)
    complete: dict[int, bool] = {}
    for leg in run.bazel.legs:
        job = leg.job
        if job.artifact is not None or not job.ran or leg.call["command"] != "test":
            continue
        listed = {label for label, package in leg.go_targets.items() if package in users.dir_of}
        complete[job.id] = complete.get(job.id, True) and leg.targets is not None and listed <= set(leg.results_by_label)
        for key, result in leg.results.items():
            if key[0] in listed:
                named = [entry for entry in entries if entry["job"] == job.name and entry["target"] == key[0]]
                read = xml_read(run, leg, key, result, named, refused)
                groups[(users.dir_of[read.package], job.suite)].append(read)
                by_job[job.id].append(read)
    for job_id, reads in by_job.items():
        if complete[job_id] and all(read.read for read in reads):
            run.test_xml_jobs.add(job_id)
    return [read for reads in groups.values() if any(read.entries for read in reads) for read in reads], lacks


# Why a request figure is a finite L–U and no point, in the order its label names them. dropdb's one
# return before its RequestCheckpoint is IF EXISTS of a database that does not exist, so a successful
# drop of a name with no current established lifetime in the job requested 0 or 1. PostgreSQL records
# no instant for a request, so an operation that straddles a window's edge may have made its requests
# on either side.
UNLIVED_DROP = "a successful drop of a name with no lifetime in the job"
STRADDLING = "straddling statements"
BOUND_REASONS = (UNLIVED_DROP, STRADDLING)


class RequestBound:
    """A request count L–U, L below U, that PostgreSQL's code bounds where no record gives the point,
    with each reason (BOUND_REASONS) it is no point. It adds to a count or to another bound and to
    nothing else, and has no number of its own, so no sum makes it a point. It is no `not read` text:
    it is complete evidence, and a gap in the same sum still makes the sum a gap."""

    __slots__ = ("low", "high", "reasons")

    def __init__(self, low: int, high: int, reasons: frozenset[str]):
        if (type(low) is not int or type(high) is not int or not 0 <= low < high or not reasons
                or not reasons <= set(BOUND_REASONS)):
            raise ValueError(f"no request bound: {low!r}–{high!r} {sorted(reasons)}")
        self.low, self.high, self.reasons = low, high, frozenset(reasons)

    def __add__(self, other: object) -> "RequestBound":
        if isinstance(other, RequestBound):
            return RequestBound(self.low + other.low, self.high + other.high, self.reasons | other.reasons)
        if type(other) is int:
            return RequestBound(self.low + other, self.high + other, self.reasons)
        return NotImplemented

    __radd__ = __add__

    def __str__(self) -> str:
        labels = "; ".join(f"bound: {reason}" for reason in BOUND_REASONS if reason in self.reasons)
        return f"{self.low}–{self.high} ({labels})"


UNLIVED_DROP_BOUND = RequestBound(0, 1, frozenset({UNLIVED_DROP}))


def straddled(requests: int | RequestBound) -> int | RequestBound:
    """What an operation that straddles a window's edge adds to that window: 0 to L, and to U all it
    may have requested."""
    if isinstance(requests, RequestBound):
        return RequestBound(0, requests.high, requests.reasons | {STRADDLING})
    return RequestBound(0, requests, frozenset({STRADDLING})) if requests else 0


def request_sum(operations: list[dict]) -> int | RequestBound | str:
    """The operations' requests: their gaps where any is one, else their count or labelled bound."""
    values = [operation["requests"] for operation in operations]
    gaps = [value for value in values if isinstance(value, str)]
    return "; ".join(dict.fromkeys(gaps)) if gaps else sum(values)


def server_instance(key: str | None) -> str | None:
    return key.partition(":")[2] if key and key.startswith(("service:", "own:")) else None


def same_server(first: str | None, second: str | None) -> bool:
    return first == second or bool(server_instance(first) and server_instance(first) == server_instance(second))


def compute_job_lifetimes(executions: list[Execution]) -> None:
    """One attribution for every statement across the job, on its established server only."""
    events = []
    known = {execution: server_of_spans(execution) for execution in executions}
    for execution in executions:
        servers = known[execution].copy()
        servers.update(build_owner_servers(execution, known))
        servers.update({index: NO_SERVER_PREFIX + entry for index, entry in no_server_spans(execution).items()})
        execution.operations = statement_operations(execution, servers)
        execution.operation_hull = ((min(op["start"] for op in execution.operations), max(op["end"] for op in execution.operations))
                                    if execution.operations else None)
        for operation in execution.operations:
            events.append((operation["end"], operation["span"]["_index"], operation["index"], execution, operation))
        for span in execution.spans:
            if span.get("kind") == "rename":
                events.append((span_end(span), span["_index"], -1, execution,
                               {"span": span, "kind": "rename", "server": servers[span["_index"]]}))
    events.sort(key=lambda event: event[:3])
    # True means a live database; False an absent name that a CREATE refused at the verified 55006
    # site established for that name alone, until a successful DROP or a rename of it. Uncertain
    # outcomes erase either fact. Never move a lifetime to another server just because its name is
    # unique.
    lifetimes: dict[tuple[str, str], bool] = {}
    for _, _, _, execution, operation in events:
        span = operation["span"]
        attrs = span.get("attrs") or {}
        server = operation["server"]
        if operation["kind"] == "rename":
            old, new = (server_instance(server), attrs.get("old_db")), (server_instance(server), attrs.get("new_db"))
            live = lifetimes.pop(old, None)
            # Only a live lifetime moves to the new name; a 55006 absence never does.
            if span.get("error") is False and live is True and not server.startswith("not read"):
                lifetimes[new] = True
            else:
                lifetimes.pop(new, None)
            continue
        if server.startswith(NO_SERVER_PREFIX):
            # K3's second reading: a statement to a named fake reached no server, so it requests nothing,
            # its outcome is no server's, and it moves no lifetime.
            operation["requests"] = 0
            continue
        name = attrs.get("db")
        key = (server_instance(server), name)
        gap = operation["gap"] or operation["timing_gap"]
        if server.startswith("not read"):
            gap = gap or server[10:]
        site = pre_checkpoint_site(execution, operation) if operation["success"] is False and not gap else None
        if gap:
            operation["requests"] = operation_gap(operation, gap)
            lifetimes.pop(key, None)
        elif operation["success"] is False:
            if site:
                operation["requests"] = 0
                operation["site"] = site
                if site == "createdb-55006-source-in-use":
                    lifetimes[key] = False
                elif site == "createdb-42P04-database-exists" and lifetimes.get(key) is False:
                    # The refusal shows the name existed: no absent mark survives it, a live one stays.
                    del lifetimes[key]
            else:
                operation["requests"] = operation_gap(operation, "failed outcome has no verified build and pre-checkpoint location")
                lifetimes.pop(key, None)
        elif operation["kind"] == "create":
            if "strategy" not in attrs and execution.job.plan.repo.bazel:
                operation["requests"] = operation_gap(operation, "create span of a current-source run records no strategy")
            else:
                strategy = str(attrs.get("strategy", DEFAULT_STRATEGY)).lower()
                operation["requests"] = CREATE_REQUESTS.get(strategy, operation_gap(operation, f"unknown strategy {strategy!r}"))
            if name:
                lifetimes[key] = True
        elif not name:
            # A drop that names no database is a gap. Its reason keeps its long-standing text, whose
            # second condition (absent name) is the one that holds; a named drop with no current
            # established lifetime in the job takes the bound below.
            operation["requests"] = operation_gap(operation, "successful drop has no established lifetime or absent name")
        else:
            # A DROP that ends a live lifetime requests one, and one after a verified 55006 refusal
            # none. Any other name with no current established lifetime requested 0 or 1
            # (UNLIVED_DROP). The DROP leaves no lifetime and no absence: SQL that no span records
            # may create the name again, so a later successful DROP of it reads the bound again.
            live = lifetimes.pop(key, None)
            operation["requests"] = UNLIVED_DROP_BOUND if live is None else int(live)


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
    if execution.timeline_gap:
        figures["elapsed s"] = figures["database wall s"] = execution.timeline_gap


def created_count(operations: list[dict]) -> int | str:
    """Successful physical creates, from ordered outcomes even if the helper later failed."""
    if any(op["gap"] or op["success"] is None for op in operations):
        return "not read: no create outcome"
    return sum(op["success"] is True for op in operations)


def drop_count(operations: list[dict]) -> int | str:
    """Recorded DROP attempts, including refusals, but not a malformed outcome marker."""
    return ("not read: no drop outcome" if any(op["gap"] or op["success"] is None for op in operations)
            else len(operations))


class SpanWork:
    """Fresh accounting shared by the windows and figures of one computation, never a stale cache."""

    def __init__(self, execution: Execution):
        self.by_span: dict[int, list[dict]] = defaultdict(list)
        for operation in execution.operations:
            self.by_span[operation["span"]["_index"]].append(operation)
        self.owners, self.held = database_owners(execution.spans, self.by_span)
        self.exclusive = span_intervals(execution.spans)
        self.first_migration: dict[str, float] = {}
        for span in execution.spans:
            if span.get("kind") == "migrate" and span.get("key") != SCRATCH_BOOT_KEY:
                database = (span.get("attrs") or {}).get("db")
                self.first_migration[database] = min(self.first_migration.get(database, span["start"]), span["start"])


def add_figure(figures: dict, column: str, value: int | float | RequestBound | str) -> None:
    """Propagate a gap rather than turn an absent count into zero."""
    if isinstance(value, str):
        figures[column] = value
    elif not isinstance(figures.get(column), str):
        figures[column] = figures.get(column, 0) + value


def span_figures(execution: Execution) -> None:
    figures = execution.figures
    spans = execution.spans
    work = SpanWork(execution)
    selfs = {index: union_length(parts) for index, parts in work.exclusive.items()}
    for column in SPAN_COLUMNS:
        figures[column] = 0
    creator, create_end = work.owners, work.held
    migrated: dict[str, dict] = {}
    test_db: dict[str, float] = defaultdict(float)
    test_spans: dict[str, float] = defaultdict(float)
    costs: dict[tuple[str, str], dict] = defaultdict(lambda: {"seconds": 0.0, "by_test": defaultdict(float)})
    paused = {name for name, entry in execution.tests.items() if "/" not in name and entry["paused"]}
    binary_db = 0.0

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
        cost["by_test"][test] += seconds

    for span in spans:
        kind = span.get("kind")
        attrs = span.get("attrs") or {}
        seconds = selfs.get(span["_index"], 0.0)
        if kind == "create":
            if attrs.get("database") == "template":
                add_figure(figures, "templates made", created_count(work.by_span[span["_index"]]))
                add("templates", "template s", span, seconds)
            elif made_ahead(span):
                add_figure(figures, "background clones", created_count(work.by_span[span["_index"]]))
                add("background clones", "background clone s", span, seconds, on_path=False)
            else:
                add_figure(figures, "clones from empty" if attrs.get("from") == "empty" else "clones from template",
                           created_count(work.by_span[span["_index"]]))
                add("clones", "clone s", span, seconds)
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
                test = creator[database]
                entry = migrated.setdefault(test, {"seed": 0.0, "migration": 0.0})
                entry["migration"] += seconds
        elif kind == "drop":
            if attrs.get("background"):
                add_figure(figures, "background drops", drop_count(work.by_span[span["_index"]]))
                add("background drops", "background drop s", span, seconds, on_path=False)
            else:
                add_figure(figures, "drops on a test's path", drop_count(work.by_span[span["_index"]]))
                add("drops", "drop s", span, seconds)
    for database, start in work.first_migration.items():
        if database not in creator:
            continue
        gap = start - create_end.get(database, start)
        if gap > 0:
            test = creator[database]
            figures["seed s"] += gap
            test_db[test] += gap
            test_spans[test] += gap
            migrated[test]["seed"] += gap
            cost = costs[("seeds", span_part({"attrs": {"db": database}}, execution.job))]
            cost["seconds"] += gap
            cost["by_test"][test] += gap
    figures["tests that migrated their own database"] = len([test for test in migrated if test])
    figures["checkpoints requested"] = request_sum(execution.operations)
    execution.test_db, execution.test_spans = test_db, test_spans
    execution.migrated_tests = migrated
    execution.binary_db = binary_db
    phase, parallel_elapsed = parallel_phase(execution)
    factor = min(1.0, phase / parallel_elapsed) if parallel_elapsed > 0 else 0.0

    execution.costs = {key: {"seconds": cost["seconds"],
                             "wall": sum(seconds * (factor if test in paused else 1.0)
                                         for test, seconds in cost["by_test"].items())}
                       for key, cost in costs.items()}
    figures["database wall s"] = sum(cost["wall"] for cost in execution.costs.values())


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


def own_servers(execution: Execution) -> list[dict]:
    """Each server a span of the execution names (a server its own test started, own:<instance id>),
    with its two readings (testdbcost.ServerReading), or why they are not read: it has not one good
    reading before and one after."""
    readings: dict[str, dict[str, list]] = defaultdict(lambda: {"before": [], "after": []})
    for span in execution.spans:
        attrs = span.get("attrs") or {}
        if span.get("kind") == "server_reading" and attrs.get("phase") in ("before", "after"):
            readings[str(attrs.get("server"))][attrs["phase"]].append(span)
        elif str(attrs.get("server") or "").startswith("own:"):
            readings[str(attrs["server"])]
    servers = []
    for server in sorted(readings):
        marks = readings[server]
        good = {phase: [span for span in marks[phase] if not span.get("error")] for phase in ("before", "after")}
        if len(good["before"]) == 1 and len(good["after"]) == 1:
            before = (good["before"][0].get("attrs") or {}).get("reading") or {}
            after = (good["after"][0].get("attrs") or {}).get("reading") or {}
            if before.get("instance_id") != server.partition(":")[2] or after.get("instance_id") != server.partition(":")[2]:
                servers.append({"server": server, "key": server, "missing": True, "own": True,
                                "before": before, "after": after,
                                "why": f"not read: {server} disagrees with its readings' instance_id"})
                continue
            servers.append({"server": server, "key": server, "before": before, "after": after,
                            "source": before.get("source"), "missing": False, "own": True})
        else:
            lacks = []
            for phase in ("before", "after"):
                if len(good[phase]) != 1:
                    if not good[phase] and marks[phase]:
                        reasons = [str(((span.get("attrs") or {}).get("reading") or {}).get("unread") or "failed")
                                   for span in marks[phase]]
                        lacks.append(f"0 successful {phase} readings ({', '.join(reasons)})")
                    else:
                        lacks.append(f"{len(good[phase])} {phase} readings")
            recorded = {phase: ((marks[phase][0].get("attrs") or {}).get("reading") or {}) if len(marks[phase]) == 1 else {}
                        for phase in SERVICE_PHASES}
            servers.append({"server": server, "key": server, "missing": True, "own": True,
                            "before": recorded["before"], "after": recorded["after"],
                            "why": f"not read: {server} has {' and '.join(lacks)}"})
    return servers


def reading_pair_gap(before: dict, after: dict) -> str | None:
    """The two observations must be of the same uninterrupted counter epoch."""
    for reading in (before, after):
        if reading.get("unread"):
            return f"not read: {reading['unread']}"
    if not isinstance(before.get("instance_id"), str) or not before["instance_id"] or before["instance_id"] != after.get("instance_id"):
        return "not read: the readings are of two runs of the server"
    for field in ("system_identifier", "server_version_num", "server_version", "source"):
        if before.get(field) != after.get(field):
            return f"not read: {field} changed between readings"
    if not isinstance(before.get("stats_reset"), str) or not isinstance(after.get("stats_reset"), str):
        return "not read: no stats_reset in both readings"
    if before["stats_reset"] != after["stats_reset"]:
        return "not read: stats_reset changed between readings"
    return None


def deltas(before: dict, after: dict) -> dict:
    gap = reading_pair_gap(before, after)
    for field in ("num_timed", "buffers_written"):
        a, b = before.get(field), after.get(field)
        if not gap and (not number(a) or not number(b) or a < 0 or b < 0 or int(a) != a or int(b) != b):
            gap = f"not read: missing or invalid {field}"
        elif not gap and b < a:
            gap = f"not read: {field} went back"

    def delta(name: str) -> int | float | str:
        if gap:
            return gap
        a, b = before.get(name), after.get(name)
        if name == "num_done" and number(before.get("server_version_num")) and before["server_version_num"] < 180000:
            return NO_NUM_DONE
        if not number(a) or not number(b) or a < 0 or b < 0:
            return f"not read: missing or invalid {name}"
        if name.startswith("num_") and (int(a) != a or int(b) != b):
            return f"not read: invalid non-integer {name}"
        if b < a:
            return f"not read: {name} went back"
        return b - a

    return {label: delta(field) for label, field in
            (("done", "num_done"), ("requested", "num_requested"), ("write", "write_time"), ("sync", "sync_time"))}


def read_interval(reading: dict) -> tuple[float, float] | None:
    a, b = reading.get("read_start"), reading.get("read_end")
    return (a, b) if number(a) and number(b) and a <= b else None


def counter_window(server: dict) -> tuple[float, float] | None:
    before, after = read_interval(server.get("before") or {}), read_interval(server.get("after") or {})
    return (before[0], after[1]) if before and after and before[1] <= after[0] else None


def windows_text(windows: list[tuple[float, float]]) -> str:
    return ", ".join(f"{a:.6f}..{b:.6f}" for a, b in windows)


def counter_times(server: dict) -> str:
    if server.get("none"):
        return "not applicable: no server"
    if server.get("attribution"):
        return "not applicable: a statement attribution gap, no counter reading"
    before, after = read_interval(server.get("before") or {}), read_interval(server.get("after") or {})
    if not before or not after:
        return "; ".join(f"{phase} {windows_text([interval])}" if interval else
                         f"{phase} not read: no actual counter read_start/read_end"
                         for phase, interval in zip(SERVICE_PHASES, (before, after), strict=True))
    if before[1] > after[0]:
        return f"not read: reversed/overlapping counter readings; before {windows_text([before])}; after {windows_text([after])}"
    for a, b in server.get("binary_window", []):
        if before[1] > a + EPS or after[0] < b - EPS:
            return "not read: counter readings do not enclose the binary"
    return f"before {windows_text([before])}; after {windows_text([after])}"


def counter_totals(servers: list[dict]) -> dict:
    """One subtraction/sum policy for binary and package figures, on physical server instances. A
    statement whose server is not established is a request-attribution gap, not a counter reading,
    so it leaves the counters to the readings. The first refusal names a figure; a later one never
    replaces it, and a server version's unavailable num_done never masks a refusal."""
    totals = {column: 0 for column in SERVER_COLUMNS}
    windows: dict[str, list[tuple[float, float] | None]] = defaultdict(list)
    unsummed = None
    for server in servers:
        if server.get("none") or server.get("attribution"):
            continue
        for column, key in zip(SERVER_COLUMNS, ("done", "requested", "write", "sync"), strict=True):
            value = (server.get("deltas") or {}).get(key, "not read: no counter delta")
            current = totals[column]
            if isinstance(value, str):
                if not isinstance(current, str) or current == NO_NUM_DONE:
                    totals[column] = value
            elif not isinstance(current, str):
                totals[column] = current + value
                if not number(totals[column]):
                    totals[column] = "not read: non-finite counter sum"
        instance = server_instance(server.get("key"))
        if not instance or server.get("missing"):
            continue
        window = counter_window(server)
        previous = windows[instance]
        if previous and (window is None or any(part is None for part in previous)):
            unsummed = f"not summed: no counter read windows on {server['server']}"
        elif window and any(intersects(*window, [part]) for part in previous):
            unsummed = f"not summed: overlapping windows on {server['server']}"
        previous.append(window)
    if unsummed:
        for column in SERVER_COLUMNS:
            if not (isinstance(totals[column], str) and "not read" in totals[column]):
                totals[column] = unsummed
    return totals


def server_figures(execution: Execution, has_server: bool) -> None:
    figures, servers, row = execution.figures, [], execution.row
    if row is not None:
        if "postgres" not in row:
            servers.append({"server": "not read: no reading recorded" if "pid" in row else
                            "not read: a row written before the checkpoint reader", "missing": True})
        elif not isinstance(row["postgres"], list):
            servers.append({"server": "not read: postgres is no server list", "missing": True})
        else:
            for entry in row["postgres"]:
                if not isinstance(entry, dict):
                    servers.append({"server": "not read: invalid postgres entry", "missing": True})
                    continue
                label = f"service {entry.get('var')} {entry.get('instance_id') or entry.get('server') or ''}".strip()
                before, after = entry.get("before"), entry.get("after")
                why = entry.get("unread")
                if isinstance(before, dict) and isinstance(after, dict) and entry.get("instance_id") != before.get("instance_id"):
                    why = "entry and reading instance_id disagree"
                if why or not isinstance(before, dict) or not isinstance(after, dict):
                    servers.append({"server": label, "missing": True, "why": f"not read: {why or 'no before and after reading'}",
                                    "before": before or {}, "after": after or {}})
                    continue
                servers.append({"server": label, "key": f"service:{entry.get('instance_id')}",
                                "before": before, "after": after, "source": entry.get("source"), "missing": False})
    servers.extend(own_servers(execution))
    if not servers:
        if row is None and has_server:
            servers.append({"server": "not read: the job runs no wrapper", "missing": True})
        else:
            servers.append({"server": "observed, no server", "none": True, "missing": False})
    unknown_servers = sorted({op["server"] for op in execution.operations if op["server"].startswith("not read")})
    servers.extend({"server": key, "key": key, "missing": True, "why": key, "attribution": True}
                   for key in unknown_servers)
    execution.servers = servers
    for server in servers:
        server["requested"] = (server.get("why", server["server"]) if server.get("missing") else
                               request_sum([op for op in execution.operations if same_server(op["server"], server.get("key"))]))
        if server.get("missing"):
            server["deltas"] = {key: server.get("why", server["server"]) for key in ("done", "requested", "write", "sync")}
        elif not server.get("none"):
            server["wal"] = wal_window(server["before"], server["after"])
            server["deltas"] = deltas(server["before"], server["after"])
            server["binary_window"] = binary_window(execution) if not server.get("own") else []
    figures["servers"] = "; ".join(server_label(server) for server in servers)
    figures["counter read windows"] = ("; ".join(f"{server_label(server)}: {counter_times(server)}"
                                                for server in servers if not (server.get("none") or server.get("attribution")))
                                      or "observed, no server")
    figures.update(counter_totals(servers))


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
    gap = reading_pair_gap(before, after)
    if gap:
        return gap
    if last < first:
        return "not read: the WAL position went back"
    return last - first


def service_wal(job: Job) -> list[tuple[str, int | str]]:
    """Cover named services on both sides, including servers that appeared or disappeared."""
    if job.artifact is None:
        return [("", "not read: the run holds no go test events of this job")]
    records = [job.service.get(phase) for phase in SERVICE_PHASES]
    for phase, record in zip(SERVICE_PHASES, records, strict=True):
        if record is None or isinstance(record, str):
            return [("", record if isinstance(record, str) else f"not read: the artifact holds no {SERVICE_DIR}/{phase}.json")]
    names = list(dict.fromkeys(name for record in records for name in
                              list(record.get("names") or []) + [name for line in record["lines"] for name in line["vars"]]))
    maps = [{name: [line for line in record["lines"] if name in line["vars"]] for name in names} for record in records]
    out, seen = [], set()
    for name in names:
        first, last = (mapping[name] for mapping in maps)
        pair = (id(first[0]) if len(first) == 1 else name, id(last[0]) if len(last) == 1 else name)
        if pair in seen:
            continue
        seen.add(pair)
        label = f"service {name} {first[0].get('instance_id', '') if len(first) == 1 else ''}".strip()
        reason = None
        for phase, record, lines in zip(SERVICE_PHASES, records, (first, last), strict=True):
            if record.get("unread") or len(lines) != 1:
                reason = f"not read: {record.get('unread') or str(len(lines)) + ' readings for ' + name} {phase} the tests"
                break
            if lines[0].get("unread"):
                reason = f"not read: {lines[0]['unread']} {phase} the tests"
                break
        if not reason and set(first[0]["vars"]) != set(last[0]["vars"]):
            reason = "not read: server variable groups changed between readings"
        out.append((label, reason or wal_window(first[0], last[0])))
    return out or [("", "not read: the readings name no server")]


def merged_intervals(intervals: list[tuple[float, float]]) -> list[tuple[float, float]]:
    out = []
    for a, b in sorted(intervals):
        if out and a <= out[-1][1]:
            out[-1] = (out[-1][0], max(out[-1][1], b))
        else:
            out.append((a, b))
    return out


def intersects(a: float, b: float, windows: list[tuple[float, float]]) -> bool:
    return any((a < y and b > x) or (a == b and x <= a <= y) for x, y in windows)


def request_bounds(operations: list[dict], windows: list[tuple[float, float]]) -> int | RequestBound | str:
    """Finite logical-request L–U, once per physical operation across the merged union: an operation
    wholly inside adds its requests, one that straddles an edge adds what straddled gives."""
    total: int | RequestBound = 0
    seen = set()
    windows = merged_intervals(windows)
    for op in operations:
        if op["id"] in seen or not intersects(op["start"], op["end"], windows):
            continue
        seen.add(op["id"])
        if isinstance(op["requests"], str):
            return op["requests"]
        inside = any(a <= op["start"] and op["end"] <= b for a, b in windows)
        total += op["requests"] if inside else straddled(op["requests"])
    return total


def requests_in(operations: list[dict], windows: list[tuple[float, float]]) -> str:
    requests = request_bounds(operations, windows)
    return f"{requests} (exact)" if type(requests) is int else str(requests)


def binary_window(execution: Execution) -> list[tuple[float, float]]:
    row = execution.row
    if row and number(row.get("start")) and number(row.get("wall_s")) and row["wall_s"] >= 0:
        return [(row["start"], row["start"] + row["wall_s"])]
    return []


def other_requests(execution: Execution, key: str, windows: list[tuple[float, float]], others: list[Execution],
                   excluded: set[Execution] | None = None, users: Users | None = None) -> str:
    if not windows:
        return "not read: no binary window"
    operations, zeros = [], []
    excluded = {execution} if excluded is None else excluded
    for other in others:
        if other in excluded:
            continue
        # A missing span file is unknown work unless a complete, head-matched R1 population
        # establishes this peer as a non-user, or an entry of NO_SERVER_FILE reads it as 0 at the
        # run's pin (no_server_binary). Its wrapper observation is still required.
        window = binary_window(other)
        if not window or any(intersects(a, b, windows) for a, b in window):
            full_context = users is not None and bool(users.full_populations)
            if full_context and (not other.row or "postgres" not in other.row):
                return f"not read: {other.label} has no wrapper server observation"
            if not other.span_file and not (users is not None and users.known_nonuser(other)):
                if full_context or not other.row or other.row.get("postgres") != []:
                    entry = no_server_binary(other)
                    if entry is None:
                        return f"not read: {other.label} has no request evidence"
                    zeros.append(f", with {other.label} at 0 (exact: {NO_SERVER_FILE} {entry}, no server)")
        hull = other.operation_hull
        if hull is None or not any(hull[0] <= b and a <= hull[1] for a, b in windows):
            continue
        for operation in other.operations:
            if same_server(operation["server"], key) or operation["server"].startswith("not read"):
                operations.append(operation)
    requests = requests_in(operations, windows)
    return requests if requests.startswith("not read") else requests + "".join(zeros)


def overlap_count(key: str, windows: list[tuple[float, float]], peers: list[Execution],
                  excluded: set[Execution]) -> int | str:
    """Count each other binary once on this server; unknown identity/window is not zero."""
    count = 0
    for peer in peers:
        if peer in excluded:
            continue
        matching = any(same_server(server.get("key"), key) for server in peer.servers)
        ambiguous = any(server.get("missing") and not server.get("attribution") and not server_instance(server.get("key"))
                        for server in peer.servers)
        window = binary_window(peer)
        if not window:
            if matching or ambiguous:
                return f"not read: {peer.label} has no established overlap window"
        elif any(intersects(a, b, windows) for a, b in window):
            if matching:
                count += 1
            elif ambiguous:
                return f"not read: {peer.label} has no established overlap server"
    return count


def first_gap_or_max(values: list) -> int | float | str:
    """Preserve the first concrete refusal, otherwise the largest numeric observation."""
    return next((value for value in values if isinstance(value, str)),
                max((value for value in values if number(value)), default=0))


def overlaps(run: Run, users: Users | None = None) -> None:
    """Request bounds and overlaps are separate, each computed on the established server."""
    by_job: dict[int, list[Execution]] = defaultdict(list)
    for execution in run.executions:
        if execution.ran_binary:
            by_job[execution.job.id].append(execution)
    for execution in run.executions:
        windows = binary_window(execution)
        counts, bounds = [], []
        for server in execution.servers:
            if server.get("none"):
                continue
            if server.get("attribution"):
                # Its statements already make the binary's own request figure a gap; it names no
                # server whose binaries could overlap.
                server["others"] = server["other_requests"] = server["why"]
                continue
            key = server.get("key")
            if not key or key.startswith("not read") or not windows:
                server["others"] = "not read: no established server and binary window"
                server["other_requests"] = server["others"]
            else:
                server["others"] = overlap_count(key, windows, by_job[execution.job.id], {execution})
                server["other_requests"] = other_requests(execution, key, windows, by_job[execution.job.id], users=users)
            counts.append(server["others"])
            bounds.append(f"{server_label(server)}: {server['other_requests']}")
        execution.figures["other binaries on the server"] = first_gap_or_max(counts)
        execution.figures["other binaries' checkpoint requests"] = "; ".join(bounds) or "0 (exact: no server)"


# ------------------------------------------------------------------------------ a job's evidence


def phase_kind(execution: Execution, repo: Repo) -> str | None:
    """The same completed, actually-run executions define R2's rows and their evidence."""
    if execution.case is not None or execution.end is None or not execution.ran_binary:
        return None
    if (execution.package == repo.import_path(API_PACKAGE_DIR) and execution.job.suite == RACE_API_SUITE
            and re.search(r"\((?:leg 3|share [1-9]\d*)\)$", execution.job.name)):
        return "parallel"
    if execution.package == repo.import_path(LEGIONFACTS_DIR):
        return "plans"
    if execution.package == repo.import_path(STORE_PACKAGE_DIR):
        return "migrated"
    return None


def phase_tests(execution: Execution, which: str, seeds: list[str]) -> set[str]:
    tops = {name for name in execution.tests if "/" not in name}
    if which == "parallel":
        return {name for name in tops if execution.tests[name]["paused"]}
    if which == "plans":
        return tops & set(seeds)
    return {name for name in execution.migrated_tests if name}


def phase_accounting(execution: Execution, tests: set[str], which: str, peers: list[Execution],
                     users: Users | None = None) -> tuple:
    """Shared phase figures, windows and per-server peer bounds for evidence and reporting."""
    work = SpanWork(execution)
    windows = phase_windows(execution, tests, which, work)
    figures = phase_figures(execution, tests, which, windows, work)
    window_gap = figures["elapsed s"] if isinstance(figures["elapsed s"], str) else None
    server_rows, bounds, counts = [], [], []
    for server in execution.servers:
        if server.get("none") or server.get("attribution"):
            continue
        key = server.get("key")
        if window_gap:
            bound = count = window_gap
        elif key and not key.startswith("not read"):
            bound = other_requests(execution, key, windows, peers, users=users) if windows else "0 (exact: no phase work)"
            count = overlap_count(key, windows, peers, {execution}) if windows else 0
        else:
            bound = count = "not read: no established phase server"
        counts.append(count)
        bounds.append(f"{server_label(server)}: {bound}")
        server_rows.append((server, bound, count))
    figures["other binaries' checkpoint requests"] = next(
        (bound for _, bound, _ in server_rows if "not read" in bound),
        "; ".join(bounds) or "0 (exact: no server)")
    figures["other binaries on the server"] = first_gap_or_max(counts)
    return figures, windows, server_rows, work


def job_evidence(run: Run, job: Job, users: Users, repo: Repo) -> list[str]:
    """Each piece of evidence the job's own steps and executions call for that the run lacks, the one
    reading of a job's expected evidence: report and check list it for every job (Model.evidence),
    and measure_cuts refuses a cut whose measured job has any. It is what loading and joining the
    job's artifact found (Run.lacks: a truncated event file, a binary with no end, a row no execution
    encloses, an execution that ran a binary and has no row in a wrapped job); for a job that ran, the
    bun report and the packages of a pi-legion job, the control cases of a skip counter, and each file
    and package execution each of its workflow steps that ran names (step_lacks), or its whole
    artifact where the run holds none and those steps may run a package of users.txt; for each
    execution that ran its binary, the span file of a deps-rule package, each copy's span file a
    child line names and each own server's two readings (own_servers); and each test of
    plans_test.go's seed that ran with no seed span. Another job's lacks are never this job's."""
    repo = job.plan.repo
    lacks = list(run.lacks.get(job.id, ()))
    executions = [ex for ex in run.executions if ex.job is job]
    peers = [execution for execution in executions if execution.ran_binary]
    if run.bazel is not None:
        lacks.extend(run.bazel.job_gaps(job, users))
    if job.ran:
        ran_steps = [step for step in job.plan.steps() if step_ran(job.steps, step)]
        if job.suite == PI_LEGION_SUITE and any("bun_test_run" in str(step.get("run") or "") or
                                                "pi-legion" in str(step.get("name") or "") for step in ran_steps):
            lacks.extend(pi_legion_lacks(run, job, repo))
        if run.bazel is None:
            if any(SKIP_HARNESS in str(step.get("run") or "") for step in ran_steps):
                lacks.extend(skip_counter_lacks(run, job, repo))
            lacks.extend(step_lacks(run, job, users, repo, ran_steps, executions))
    for execution in executions:
        if execution.end is None or not execution.ran_binary:
            continue
        where = f"{job.name}: {('case ' + execution.case + ' ') if execution.case else ''}"
        if users.wants_spans(execution.package) and not execution.span_file:
            lacks.append(f"{where}{users.dir_of[execution.package]} ({execution.label}): an execution of "
                         f"a deps-rule package with no span file")
        if execution.package in users.dir_of:
            lacks.extend(f"{where}{execution.package} ({execution.label}): {gap}" for gap in figure_gaps(execution.figures))
            which = phase_kind(execution, repo)
            if which:
                tests = phase_tests(execution, which, repo.plans_seeds())
                sub, _, _, _ = phase_accounting(execution, tests, which, peers, users)
                lacks.extend(f"{where}{execution.package} ({execution.label}) {which} phase: {gap}" for gap in figure_gaps(sub))
        for name in execution.missing_files:
            lacks.append(f"{where}{execution.package} ({execution.label}): a child line names a copy "
                         f"of the test binary whose span file {name} is missing")
        for server in own_servers(execution):
            if server.get("missing"):
                lacks.append(f"{where}{execution.package} ({execution.label}): {server['why'][10:]}")
    legionfacts = users.path_of.get(LEGIONFACTS_DIR) or repo.import_path(LEGIONFACTS_DIR)
    for execution in executions:
        if execution.package != legionfacts or execution.end is None:
            continue
        seeded = {top_test(span.get("test") or "") for span in execution.spans if span.get("kind") == "seed"}
        for test in repo.plans_seeds():
            if execution.tests.get(test, {}).get("ran") and test not in seeded:
                lacks.append(f"{job.name}: {test} of plans_test.go ran with no seed span")
    return lacks


def may_run_listed(users: Users, expected: Expected) -> bool:
    """Whether a step's expected file may hold a package of users.txt: the step names its packages
    nowhere the reader reads (xargs or a variable feeds them), names a pattern over a listed
    package's directory, or names a listed package."""
    if expected.packages is None:
        return True
    dirs = set(users.dirs)
    for package in expected.packages:
        if package.endswith("..."):
            root = posixpath.normpath(posixpath.join(expected.module_dir or ".", package[:-3] or "."))
            if any(directory == root or directory.startswith(root + "/") for directory in dirs):
                return True
        elif posixpath.normpath(posixpath.join(expected.module_dir or ".", package)) in dirs:
            return True
    return False


def step_lacks(run: Run, job: Job, users: Users, repo: Repo, ran_steps: list[dict],
               executions: list[Execution]) -> list[str]:
    """Each file and package execution a workflow step of the job that ran names (step_expectations)
    that the job's artifact lacks; where the run holds no artifact of the job, one lack, a missing
    reading, when any of those files may hold a package of users.txt (may_run_listed), which no other
    job's run of the package stands in for."""
    expected = [entry for step in ran_steps for entry in step_expectations(repo, job.plan, step)]
    if job.artifact is None:
        missed = [entry for entry in expected if may_run_listed(users, entry)]
        if not missed:
            return []
        steps = "; ".join(dict.fromkeys(f"step \"{entry.step}\" runs {entry.what}" for entry in missed))
        return [f"{job.name}: the job ran and the run holds no go test events of it ({job.events_status}), where "
                f"{steps}: a missing reading, which no other job's run of a package stands in for"]
    finished = [ex for ex in executions if ex.case is None and ex.end is not None]
    lacks = []
    for entry in expected:
        if entry.prefix:
            files = [path.name for path in job.artifact.glob(entry.file + "*.jsonl")]
        else:
            files = [entry.file] if (job.artifact / entry.file).is_file() else []
        if not files:
            lacks.append(f"{job.name}: step \"{entry.step}\" runs {entry.what} and the artifact "
                         f"holds no {entry.file}{'*.jsonl' if entry.prefix else ''}")
            continue
        held = [ex for ex in finished if ex.file in files]
        if entry.packages is None:
            continue
        for package in entry.packages:
            if package.endswith("/...") or package in (".", "./..."):
                if not held:
                    lacks.append(f"{job.name}: step \"{entry.step}\" runs {entry.what} and "
                                 f"{', '.join(files)} holds no package execution")
                continue
            path_ = repo.import_path(posixpath.normpath(posixpath.join(entry.module_dir or ".", package)))
            if not any(ex.package == path_ for ex in held):
                lacks.append(f"{job.name}: step \"{entry.step}\" runs {entry.what} and "
                             f"{', '.join(files)} holds no execution of {package}")
    return lacks


def pi_legion_lacks(run: Run, job: Job, repo: Repo) -> list[str]:
    """A pi-legion job that ran with no bun report, with no execution of each package of the
    gate's mode="test" row, or, for each row of RIG_BATCHES its report shows ran, a batch with no
    execution of one of them."""
    if job.bun is None:
        return [f"{job.name}: the pi-legion job ran and the run holds no bun test report of it"]
    lacks = []
    packages = pi_legion_packages(repo)
    executions = [ex for ex in run.executions if ex.job is job and ex.end is not None]
    for package in packages:
        if not any(ex.package == package for ex in executions):
            lacks.append(f"{job.name}: the pi-legion job ran and its artifact holds no execution of {package}")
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
                    lacks.append(f"{job.name}: the {batch} batch of the rig row \"{row['test'][:60]}...\" "
                                 f"has no execution of {package}")
    return lacks


def skip_counter_lacks(run: Run, job: Job, repo: Repo) -> list[str]:
    """A skip counter job with no log, or whose log's case line, for a case whose lines show the
    counter ran the real go test, names a package the case's controls hold no execution of."""
    if job.log is None:
        return [f"{job.name}: the job runs {SKIP_HARNESS} and the run holds no log of it"]
    lacks = []
    held_cases = run.cases.get(job.id, {})
    dirs = run.case_dirs.get(job.id, set())
    envoy = "packages/envoy"
    for name, go, packages, ran_go in parse_case_lines(job.log):
        if go != "real" or not ran_go:
            continue
        if name not in dirs:
            lacks.append(f"{job.name}: case {name} ran the real go and controls/{SKIP_HARNESS}/{name}/ "
                         f"is not in the artifact")
            continue
        executions = [ex for ex in held_cases.get(name, []) if ex.end is not None]
        for package in packages:
            path_ = repo.import_path(posixpath.normpath(posixpath.join(envoy, package)))
            if not any(ex.package == path_ for ex in executions):
                lacks.append(f"{job.name}: case {name} {package}: the case ran the real go on it and its "
                             f"controls hold no execution of it")
    return lacks


def prepare_figures(run: Run, users: Users) -> None:
    by_job: dict[int, list[Execution]] = defaultdict(list)
    for execution in run.executions:
        by_job[execution.job.id].append(execution)
    for job in run.jobs:
        job.templates, job.corpora = template_databases(run.spans.get(job.id, []))
        compute_job_lifetimes(by_job.get(job.id, []))
    for execution in run.executions:
        compute_figures(execution, users, execution.job.plan.has_server())
    overlaps(run, users)


def figure_gaps(figures: dict, required: tuple[str, ...] | None = None) -> list[str]:
    """Each required figure that is not read. num_done is the one counter a server version may lack:
    Counters.NumDone is nil before PostgreSQL 18 by contract (pg_stat_bgwriter and PostgreSQL 17's
    pg_stat_checkpointer have none), and deltas gives that reason only for a same-epoch pair whose
    other counters are validated, so it stays labelled but refuses no credit."""
    if required is None:
        required = SPAN_COLUMNS + SERVER_COLUMNS + ("elapsed s", "database wall s", "other binaries on the server",
                                                   "other binaries' checkpoint requests", "counter read windows")
    return [f"figure {column}: {figures.get(column, 'not read: no figure recorded')}" for column in required
            if column not in figures or figures[column] is None or
            (isinstance(figures[column], str) and "not read" in figures[column]
             and not (column == "server num_done delta" and figures[column] == NO_NUM_DONE))]


class Model:
    """Everything the document says, computed from one collected run (and the work times of a
    second attempt of it)."""

    def __init__(self, run: Run, users: Users, repo: Repo, second: SecondAttempt | None = None):
        self.run, self.users, self.repo, self.second = run, users, repo, second
        self.problems: list[str] = []
        prepare_figures(run, users)
        self.user_executions = [ex for ex in run.executions if ex.package in users.dir_of and ex.end is not None]
        # The rows read from a Bazel test.xml (unset_reads), read before evidence, whose job_gaps reads the
        # jobs whose missing go test events these rows cover.
        self.xml_reads, refused = unset_reads(run, users)
        self.problems.extend(refused)
        self.evidence()
        self.bar()

    def database_job(self, job: Job) -> bool:
        """Whether a job can hold a database cost: its workflow gives it a server, or it ran a
        package of users.txt."""
        return job.plan.has_server() or any(ex.job is job for ex in self.user_executions)

    def bar(self) -> None:
        """Each job's time (the slower of its work times, Job.work, here and in the second attempt,
        of runs that are measurements, Job.measurable; a job with neither is in no chain), each job's
        chain and each suite's work path of those times, the suites over the bar with their jobs over
        it, each job of either attempt that was not skipped and whose run is no measurement
        (unmeasured), each job of this run that ran a measurement whose steps have no times, a lack,
        and, with a second attempt, each job over the bar with database work whose run here, or whose
        run there, gives no time, so that its line cannot be read."""
        self.this_runs = {job.id: job.work if job.measurable and job.ran else None for job in self.run.jobs}
        self.second_runs = {job.id: self.second.runtime(job.name) if self.second else None for job in self.run.jobs}
        for job in self.run.jobs:
            if job.measurable and job.ran and job.work is None:
                self.problems.append(f"{job.name}: {job.no_work}, so the job is in no chain")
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
                    self.problems.append(f"{job.name}: the job is over the bar and {self.no_time_here(job)}: "
                                         f"cannot read its line")
                if self.second_runs[job.id] is None:
                    self.problems.append(f"{job.name}: the job is over the bar and {self.second.no_time(job.name)}: "
                                         f"cannot read its line")

    def no_time_here(self, job: Job) -> str:
        """Why this run gives the job no time: its run is no measurement, or its steps have no times."""
        if not job.measurable:
            return f"its run here has {job.result}, which is no measurement"
        return f"here {job.no_work}"

    def evidence(self) -> None:
        """Each job's lacks (job_evidence); the cache restores (restore_rows) of each job the document
        measures, whose go test events it reads (its artifact), each required method evidence: read
        from its log, and one not read is a lack, whether or not collect asked for the log (a run
        without collected.json, or a log never collected, hides no restore); then those of each other
        job whose log the run holds or collect asked for, listed as its log shows them and required of
        no measurement; each read job's workload (workload), each value it cannot read a lack; and the
        scripts and rig rows the reader's tables do not name."""
        run, users, repo = self.run, self.users, self.repo
        self.plans_seeds = repo.plans_seeds()
        for job in run.jobs:
            self.problems.extend(job_evidence(run, job, users, repo))
        self.restores: list[tuple[Job, dict]] = []
        for job in run.jobs:
            required = job.artifact is not None
            if not required and job.log is None and job.log_status is None:
                continue
            for row in restore_rows(repo, job):
                self.restores.append((job, dict(row, required="yes" if required else "no")))
                if required and row["outcome"].startswith("not read"):
                    self.problems.append(f"{job.name}: {restore_gap(row)}")
        event = run.meta.get("event")
        self.workloads = [(job, entry) for job in run.jobs if job.artifact is not None
                          for entry in workload(repo, job, event) or []]
        self.problems.extend(f"{job.name}: its workload {variable}: {value}"
                             for job, (variable, _, value) in self.workloads if value.startswith("not read"))
        if run.bazel is None:
            self.problems.extend(unlisted_scripts(repo))
        else:
            self.problems.extend(run.bazel.gaps)
        self.problems.extend(rig_problems(repo))


def parse_case_lines(log: Path) -> list[tuple[str, str, list[str], bool]]:
    """Each case line of a skip counter log: its name, real or stand-in, its packages, and
    whether the lines up to the next case line show the counter ran go test. The log is read a
    line at a time in text mode (UTF-8 with replacement decoding), so only the cases
    stay in memory, never the log's text. A log that cannot be read to its end holds none."""
    cases: list[list] = []
    try:
        with log.open(encoding="utf-8", errors="replace") as lines:
            for raw in lines:
                if raw.endswith("\n"):
                    raw = raw[:-1]
                line = LOG_STAMP.sub("", raw.replace("\x1b", "")).rstrip("\r")
                found = CASE_LINE.search(line)
                if found:
                    cases.append([found.group(1), found.group(2), (found.group(3) or "").split(), False])
                elif cases and "go_test_exit=" in line:
                    cases[-1][3] = True
    except OSError:
        return []
    return [tuple(case) for case in cases]


def rig_rows_ran(bun: Path) -> set[str]:
    ran = set()
    for path in [bun] if bun.is_file() else sorted(bun.rglob("*.xml")):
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
    """A figure as the document spells it: a count whole, a bound as its labelled range, any other
    number to two decimals."""
    if isinstance(value, (str, RequestBound)):
        return str(value)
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
        if column in SERVER_COLUMNS:
            continue
        values = [ex.figures.get(column) for ex in executions]
        if column in ("servers", "counter read windows", "other binaries' checkpoint requests"):
            out[column] = "; ".join(dict.fromkeys(str(value) for value in values))
            continue
        missing = [value for value in values if isinstance(value, str) or value is None]
        if missing:
            out[column] = missing[0] if missing[0] is not None else "not read"
        elif column == "other binaries on the server":
            out[column] = max(values) if values else 0
        else:
            out[column] = sum(values)
    out.update(counter_totals([server for ex in executions for server in ex.servers]))
    return out


def short_leg(job: Job) -> str:
    return job.name.split(" / ", 1)[1] if " / " in job.name else job.name


def is_detail(title: str) -> bool:
    """Whether a table is one of the per-binary or per-test listings that `report --detail` writes
    to the detail file: a Dispatch document holds at most 65,536 markdown elements, and these
    listings hold most of a run's cells."""
    return title in DETAIL_TABLES or title.startswith("Tests on ")


DETAIL_TABLES = ("Each binary", "Each binary's servers", "Each database statement",
                 "Phase 3: the dispatch/store tests that migrated their own database")
COSTS_TITLE = "Database costs on "
COST_COLUMNS = ["package", "cost", "part", "seconds", "wall share s", "S6 outcome", "disposition"]
JOB_COLUMNS = ["job", "this run s", "second run s", "time s", "database wall share s", "without database work s",
               "kind", "line s"]
# The columns of each job's cache restores (restore_rows) in the cuts' table, after the cut, side and
# run; the method's table puts after the step whether the restore is required (Model.evidence).
RESTORE_COLUMNS = ["job", "step", "key", "restore keys", "fail on miss", "outcome"]
RUN_RESTORE_COLUMNS = RESTORE_COLUMNS[:2] + ["required"] + RESTORE_COLUMNS[2:]
TRIAL_COLUMNS = ["cut", "job", "before run 1 s", "before run 2 s", "after run 1 s", "after run 2 s", "before s",
                 "after s", "after less before s"]
# The row of a whole-suite trial's table that sums its jobs.
TRIAL_SUM = "every affected job"


def r2(value: float) -> float:
    """A figure as the document shows it, to two decimals: S6 reckons with what a reader sees."""
    return float(f"{value:.2f}")


def judge_job(model: Model, job: Job, dispositions: dict, measured_after: dict[str, float]) -> dict:
    """S6 over one job over the bar: its row of the jobs over the bar (its runs, time, database
    wall share, kind and line), its costs largest first, each with its outcome and disposition,
    and the note under them."""
    time_ = r2(model.chains[job.id])
    this = r2(model.this_runs[job.id]) if model.this_runs[job.id] is not None else None
    other = r2(model.second_runs[job.id]) if model.second_runs[job.id] is not None else None
    no_this = f"not read: {model.no_time_here(job)}"
    no_second = ("not read: no second attempt given" if model.second is None
                 else f"not read: {model.second.no_time(job.name)}")
    no_line = no_this if this is None else no_second
    no_events = "not read: the run holds no go test events of this job"
    unread: dict[str, str] = {}
    if job.artifact is None:
        unread[no_events] = ""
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
    measured = measured_after.get(job.name)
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
    rows += [[directory, why, "", "", "", no_events if directory == no_events else "not read", "TBD"]
             for directory, why in sorted(unread.items())]
    row = [job.name, shown(this) if this is not None else no_this, shown(other) if other is not None else no_second,
           shown(time_), shown(db) if without is not None else kind, shown(without) if without is not None else kind, kind,
           ("" if kind != OTHER_KIND else shown(line) if line is not None else no_line)]
    if this is not None and other is not None:
        runs = f"its runs took {this:.2f} s here and {other:.2f} s in the second attempt"
    else:
        here = (f"its run took {this:.2f} s here" if this is not None
                else f"{model.no_time_here(job)},")
        there = (f"its run took {other:.2f} s in the second attempt" if other is not None
                 else "no second attempt is given" if model.second is None else model.second.no_time(job.name))
        runs = f"{here} and {there}"
    runs += f", so its time is {time_:.2f} s"
    out = []
    if kind == DATABASE_KIND:
        basis = (f"its after time at the last measured cut, {measured:.2f} s" if measured is not None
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
        self.phase_server_rows: list[list[str]] = []
        self.phase_outside_rows: list[list[str]] = []
        self.phase_cache = self.phase_rows()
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
        # Frozen native reports retain their labels; current artifacts can hold diagnostics alone.
        facts = [
            ["run", str(run.run_id)],
            ["attempt", str(run.attempt)],
            ["event", str(meta.get("event")) if meta.get("event") else "not read: no run.json"],
            ["head SHA", ", ".join(heads) if heads else "not read"],
            ["jobs in the attempt", str(run.total_jobs)],
            ["jobs with retained Go-run artifacts" if run.repo.bazel else "jobs whose go test events were read",
             str(len(read))],
            ["jobs that ran without retained Go-run artifacts" if run.repo.bazel else "jobs that ran with no events read",
             str(sum(1 for job in run.jobs if job.ran and job.artifact is None))],
            ["the wrapper's checkpoint readings", str(run.recorder["readings"])],
            ["the wrapper's seconds reading them", f"{run.recorder['read_s']:.2f}"],
            ["span lines", str(run.recorder["span_lines"])],
            ["evidence status", "incomplete diagnostic record" if self.model.problems else "complete observed record"],
        ]
        second = self.model.second
        if second is None:
            facts += [["second attempt", "not given"], ["jobs in the second attempt", "not given"]]
        else:
            facts += [["second attempt", f"run {second.run_id}, attempt {second.attempt}"],
                      ["jobs in the second attempt", str(second.total_jobs)]]
        head = getattr(self.args, "users_head", None)
        # The SHA-256 is read from the file's bytes; the head is the operator's statement alone
        # (--users-head): the file names no head, and the reader verifies none.
        facts += [["users SHA-256", self.users.digest],
                  ["users made at", f"stated, not verified: --users-head {head}" if head
                   else "not read: no --users-head given, and the file names no head"]]
        self.section("Method and sources", [
            "This document is written by `.github/scripts/database_cost.py report`, and "
            "`database_cost.py check` holds it to the same artifacts. Its header says how each figure is read.",
            "",
        ])
        self.add(Table("The run", ["fact", "value"], 1, facts))
        if self.users.full_populations:
            self.add(Table("Full database-user populations",
                           ["stated source head", "SHA-256", "packages", "jobs with matching head metadata",
                            "inventory module scope", "provenance"], 1,
                           [[head, population.digest, str(len(population.dirs)),
                             str(sum(job.head_sha == head for job in run.jobs)),
                             ", ".join(sorted(self.users.inventory_scope)) or "unavailable",
                             "operator-provided as complete; generation and source head not verified"]
                            for head, population in sorted(self.users.full_populations.items())]))
        checkouts = []
        for job in run.jobs:
            if job.log is None:
                continue
            checkout, parent = read_checkout(job.log)
            checkouts.append([job.name, checkout or "not read: the log shows no checkout",
                              parent or "not read: the checkout is no merge commit"])
        self.add(Table("The commit each job checked out", ["job", "commit", "first parent"], 1, checkouts),
                 ["A job whose log the run does not hold is not listed: collect reads only the logs of the changes job, "
                  "the skip counter's, each job's whose cache restore step may have run and each job's its --log "
                  "names.", ""])
        jobs, bun_reports = [], []
        for job in run.jobs:
            if not job.ran:
                continue
            jobs.append([job.name, job.suite, job.events_status if job.artifact is None else "downloaded",
                         "yes" if job.bun else "no", "yes" if job.log else "no"])
            if job.suite == PI_LEGION_SUITE and job.bun is not None:
                source = job.bun.relative_to(run.into).as_posix()
                kind = "legacy report directory" if job.bun.is_dir() else "validated source-bound Bazel XML"
                bun_reports.append(f"{job.name}: Bun report from `{source}` ({kind}).")
        self.add(Table("The jobs read", ["job", "suite", "go test events", "bun report", "log"], 1, jobs),
                 bun_reports + [""] if bun_reports else None)
        self.add(Table("The workload each job's workflow gives it", ["job", "variable", "counts", "value"], 2,
                       [[job.name, variable, counts, value] for job, (variable, counts, value) in self.model.workloads]),
                 ["Each variable of each job read that its workflow, its job or a step of it that ran sets, valued for "
                  "the run's event (The run): an empty value leaves the count the Go source holds. The cuts list the "
                  "same for the jobs each of their runs measures.", ""])
        self.add(Table("Cache restores of the run's jobs", RUN_RESTORE_COLUMNS, 2,
                       [[job.name] + [row[column] for column in RUN_RESTORE_COLUMNS[1:]] for job, row in self.model.restores]),
                 ["Each cache restore of each job the document measures (it reads the job's go test events), which "
                  "is required, and of each other job whose log the run holds or collect asked for, read from its "
                  "step's group of the log as the "
                  f"pinned actions print it ({', '.join(CACHE_ACTIONS + (SETUP_GO,))}): an exact hit names the step's "
                  "key, a hit on a fallback key an entry of one of its restore keys, and a miss is read only where the "
                  "log prints one. Only a step the jobs page shows skipped, or a step of a local action whose record "
                  "the runner wrote in the log (`##[start-action …]`, then `##[end-action …;outcome=skipped;…]` with "
                  "no group between) has it skipped, reads `did not run`; a step the page shows started, "
                  "whatever its conclusion, reads what the log shows, and an outcome the log does not show, a step the "
                  "page does not show and a local action whose steps the reader cannot read all read `not read`, a "
                  "lack where the restore is required. Each measured job whose workflow job has no restore step is "
                  "listed too.", ""])
        if run.bazel is not None:
            self.add(Table("Expected Bazel workload",
                           ["job", "unit", "leg", "target", "package", "configuration", "run", "shard", "attempt",
                            "execution provenance"], 9, run.bazel.table()))
        self.lines += [
            "Logical checkpoint requests come from each ordered statement outcome, independent of the helper's "
            "later error. Failed attempts are zero only at an exact source-bound build and ereport start site in "
            "`database_cost_pg_sites.json`. Its source binding is separate from the three runtime refusal observations.",
            "",
            "Beside those zeros, `database_cost_no_server.json`, reviewed with it, gives five source-bound readings, "
            "each only at a pin its entry names and where every hash it binds holds at that pin. A binary with no "
            "request evidence reads 0 requests when its entry shows three things at the run's pin: its test binary "
            "links no testdbcost; its test files hold no connection call (no Connect, sql.Open, pgx or pool call, and "
            "no call into a linked package beyond constants and types), with two allowances whose entry binds each "
            "named function by hash at the pin — a parse-only pgx function from the closed list pgx.ParseConfig, "
            "pgxpool.ParseConfig and pgconn.ParseConfig, and a call into a function of a linked package whose "
            "transitive reach, read and listed, holds no connection call, no statement and no pool or connection "
            "constructor; and neither a package-level variable initializer nor an init function of any package it "
            "links, with their transitive work, opens a connection or sends a statement (initialization whose reach "
            "is unresolved keeps the entry a gap). Every entry must bind all test files, linked repository source "
            "and reached function bodies; prose alone gives nothing. Other binaries' requests name that entry "
            "beside its 0. A drop span reads as work on "
            "no server, with no request and no failed outcome, when its entry shows two things: the span is tied to a "
            "named fake, by its own `writes` diagnostic naming a fake Execer type at a pin whose recorder writes it, "
            "or by a real (not a synctest bubble's virtual) time inside a named test's run window in the binary's go "
            "test events while no other test of the binary ran; and the type is declared in a _test.go file and makes "
            "no network call. Its statements name the entry as their server. A span that names no server, in a row "
            "of two or more service entries, where it would read `not read: ambiguous server`, is on the service "
            "entry a named environment variable gives (\"server by variable\"), when its entry shows three things at "
            "the run's pin: the helper that recorded the span takes its server from that variable alone, which the "
            "entry shows by binding by hash its body, the function that reads the variable, the constant that names "
            "it and each function on the path from that read to the span's connection, none of which reads any other "
            "environment variable; a search of every .go file of the repository at the pin, which the reader runs, "
            "finds no in-process setter of the variable in a package the binary links, its hits being exactly those "
            "the entry rules out; and exactly one of the row's service entries, on an established instance, lists the "
            "variable. A span that names its server or lies in an own-server window keeps that server. An entry whose "
            "bound hash differs at the run's pin gives nothing, and every case it does not name stays a gap.",
            "",
            "The selector reading validates `postgres_selector` before any one-service shortcut for keys named "
            "by a selector entry (even without its pin binding) or emitted in a package whose pinned code has a "
            "resolved selector-name read. Go string escapes, aliases and concatenations are read lexically, "
            "including initializers and closures; no call graph or independence-by-absence proof is inferred. "
            "An unreadable pin fails closed. A separate compiled-context classifier follows source forms taking "
            "the timed work's URL, connection, pool, store, receiver or callback from callers. Such spans and "
            "unresolved forms remain ambiguous on one-service and multi-service rows unless an exact legacy "
            "proof or a separate caller-scoped reading resolves them. Other spans retain `row_service` and the "
            "`variable_servers` fallback. Hashing a generic emitter grants no positive selector attribution. "
            "Proven-dependent keys need a "
            "valid runtime record and an exact hash-bound chooser/connection/source/setter entry, with whole-pin "
            "key/caller containment and source-bound origin proofs. Missing, malformed, unsupported, "
            "contradicted or unmatched records remain ambiguous even on one-service rows. Unset/empty/named-empty "
            "choose the default, named-nonempty chooses its variable, and a parse failure never falls back. The "
            "variable must match one established service in this execution. Explicit own-server evidence keeps "
            "precedence, and only source facts, never execution choices, are cached.",
            "",
            "The separate `caller_variable_servers` reading binds the qualified constant through its actual import, "
            "the complete connection and cleanup path, recorder and database-name construction, and every "
            "competing compiled root-test/wrapper path. Every flow account cites bound declarations; hashes "
            "alone prove no connection flow. Selector-reading paths, injected connections, cached foreign pools, "
            "unknown callbacks, indistinguishable competitors and relevant setters (computed setters and "
            "function values included) refuse independence. Each occurrence must match its own package, "
            "non-empty execution-row id, PID, kind, key and complete source-proven database identity. "
            "Per-test mode also matches the full test. Closed-wrapper mode proves every compiled caller "
            "without selecting a root test name; an empty test requires a proved ownerless operation. "
            "Create and cleanup drop match independently, and only this occurrence's execution row supplies "
            "the variable's uniquely established service. Conflicting matches remain ambiguous. Explicit server "
            "identity and established own-server windows keep precedence; legacy entries are unchanged. "
            "Only source facts are cached; the caller table admits no entry.",
            "",
            "Its fourth reading: a Go target of a listed package that a job runs with no test database and no "
            "wrapper, in a job that keeps no go test events, reads its package's row of that job from the Bazel "
            "result's test.xml, when an `unset_jobs` entry naming the job and the target shows three things at the "
            "run's pin: the job's workflow sets none of the variables of the pinned wrapper's PG_VARS, the binary's "
            "database helpers skip without them, and the binary starts no PostgreSQL of its own. The entry binds by "
            "hash the job's workflow file and each test file and helper body a reading cites. The reader checks the "
            "first itself too, from the job's plan at the run's pin: a job whose workflow env, job or step names one "
            "of those variables, or that has a Postgres service, refuses the entry, a lack that names it. Tests "
            "passed, failed and skipped are the test.xml's top-level cases by outcome, subtests its cases whose name "
            "holds a `/`, and elapsed s the BEP result's own attempt duration, or the span of the test.xml's suites "
            "only where the result gives none; every other figure is 0, a binary that reached no server. A cache hit, "
            "and a test.xml that is missing, does not parse, or whose failed cases disagree with the result's status, "
            "read `not read`. Each other target of the package in that job reads `not read`, naming why no entry holds "
            "there: none names the job and target, the plan refuses it, it names no pin of the run, or the hash of a "
            "path it binds differs.",
            "",
            "Its fifth reading, \"build owner\": a create span that names no server, of a build that a rename turns "
            "into a final name, is on the server of the test that owns that final name, when a `build_owners` entry "
            "shows three things at the run's pin: the helper that made the build renames it to that final name, with "
            "its bodies bound by hash; in the same binary, a test-owned span of that final name after the build's "
            "create establishes its server; and no other server holds a database of that final name within the "
            "binary's run window. Otherwise the create stays a gap. For a serverless renamed-build create, the "
            "single-service fallback applies only when complete own-server coverage and timing prove that no own "
            "server could host the create throughout its possible operation interval.",
            "",
            *self.xml_jobs_text(),
            "Other binaries' requests are L–U over each server's union window: wholly inside contributes to both "
            "bounds, edge-straddling only to U, once per statement. Equal bounds are exact. PostgreSQL records no "
            "internal request instant. Unknown relevant work is a gap, never zero.",
            "",
            "Counter deltas are whole-server observations over the actual read_start/read_end envelope, distinct "
            "from binary runtime and read duration. Overlapping counter windows are not summed. The phase tables "
            "separate in-phase work, outside work, union parts and raw untrimmed server counter envelopes.",
            "",
        ]
        self.lines += [
            "Sources: the go test events of each job; the row `.github/scripts/go-cpu-exec.py` writes for each test "
            "binary, with the Postgres checkpoint counters it read before and after the binary; the span lines "
            "`packages/envoy/testdbcost` writes for each create, drop, migration, seed, template preparation, "
            "rename and take of a ready clone a test helper makes, and for each migration a store or pgmigrate "
            "applies; and the readings a "
            "test takes of a server it starts itself. A reading is of a test binary's execution: the go test run "
            "of a package's binary with every copy of itself it starts.",
            "",
            "A binary's row is paired with an execution of its package whose window encloses the row's. Where "
            "several do, as when a job runs two binaries of one package at once, only those each of whose top-level "
            "tests that ran the row's -test.run admits are kept, the pattern read as Go's testing package reads it, "
            "and not read where Go's regexp and Python's re could read it differently; of several left, the row's is "
            "the one that encloses it most tightly, with the least time before the row's start and after its end, "
            "and of those within 1 ms of that the latest to start. "
            "Rows left one execution are paired first, then the rest from the tightest fit, so the order of the rows "
            "decides no pairing. Two rows in one execution, and an execution that ran a binary and has no row, are "
            "lacks.",
            "",
            "A clone is a create of a database one test uses, from a template or from an empty one; a template is "
            "one made once and copied, with its preparation. A seed is a fixture a shared helper writes, timed by a "
            "span in that helper, and, in a test that migrated its own database, the time from that database's create "
            "to its first migration. A row that a test, or a helper of its own package, writes is that test's own "
            "time, so the seed column of a package such as packages/daemon/internal/admit holds only its shared "
            "fixtures. A migration is every migration a test binary applies, whoever calls it; one that a Dispatch "
            "or daemon process started by a test runs is that process's, and is in the test's time only.",
            "",
            "The migrate span of migrateWithThisTree (packages/envoy/internal/dispatch/store/storetest) times its "
            "store's open and close as well as the migrations, so the migration seconds of its callers hold both. "
            "A store open that fails ends that span as failed, and the span reads as that migration's failure: "
            "it opens no lifetime and requests no checkpoint. In templateLadder.build "
            "(packages/envoy/internal/dispatch/store), the statement that turns JIT off on the new database "
            "and the statement that closes it to connections run inside its create span's window and are not recorded "
            "as statements of their own. Neither requests a checkpoint, so no count changes, and only that span's "
            "statement list is shorter. When makeTemplate (packages/envoy/internal/cipher/store/storetest) "
            "fails to build its template, its create span ends after the reads that report the failure, "
            "so the time of a failed build includes them.",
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
            "The workload of each job read is its workflow's, valued for the run's event (the workload table above): "
            "LEGION_KEPT_PROPERTY_RUNS sets daemon-go-race's kept-property seeds and LEGION_RUN_FUZZ_ITERS "
            "daemon-go's fuzz iterations, and an unset or empty value leaves the Go source's own count.",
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

    def xml_jobs_text(self) -> list[str]:
        """The method's paragraph that names each job whose rows come from a Bazel test.xml (unset_reads),
        with its packages read so and whether its missing go test events stay a lack; none where no job's do."""
        jobs = sorted({read.job for read in self.model.xml_reads if read.read}, key=lambda job: job.name)
        parts = []
        for job in jobs:
            directories = ", ".join(sorted({self.users.dir_of[read.package] for read in self.model.xml_reads
                                            if read.job is job and read.read}))
            why = ("its missing go test events are no lack, since every Go target of a listed package it ran is read "
                   "from its test.xml" if job.id in self.run.test_xml_jobs else
                   "its missing go test events stay a lack, since a Go target of a listed package it ran is not read "
                   "from its test.xml")
            parts.append(f"`{job.name}` ({directories}): {why}")
        return ["The jobs whose rows come from a Bazel test.xml, with no go test events: " + "; ".join(parts) + ".", ""] if parts else []

    def package_rows(self) -> tuple[list[list[str]], dict[tuple[str, str], list[Execution | XmlRead]]]:
        groups: dict[tuple[str, str], list[Execution | XmlRead]] = defaultdict(list)
        for ex in self.model.user_executions:
            if ex.case is not None:
                continue
            groups[(self.users.dir_of[ex.package], ex.job.suite)].append(ex)
        # A listed package's row of a job with no go test events, read from its Bazel test.xml (unset_reads).
        for read in self.model.xml_reads:
            groups[(self.users.dir_of[read.package], read.job.suite)].append(read)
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
            "The first rows are the API parallel phase rows, then the legionfacts seed and dispatch/store migration "
            "tests R2 names, counted in no package total; then one row for each package "
            "of users.txt and each ci.yaml job that ran its binary, its legs summed; then the total of the package "
            "rows, which sums checkpoints requested and not the servers' deltas, since binaries that overlap share "
            "them.",
            "",
        ])
        phases = self.phase_cache
        rows, groups = self.package_rows()
        total_execs = [ex for executions in groups.values() for ex in executions]
        total = summed(total_execs) if total_execs else {
            column: "not read: no measured package population" if self.run.bazel is not None else 0 for column in COLUMNS}
        total_row = ["total", "", ""] + [shown(total[column], column) for column in COLUMNS]
        for index, column in enumerate(COLUMNS):
            if column in SERVER_COLUMNS or column in ("servers", "other binaries on the server", "other binaries' checkpoint requests", "counter read windows"):
                total_row[3 + index] = "not summed"
        self.add(Table("Database cost by package and job", ["package", "job", "legs"] + list(COLUMNS), 2,
                       phases + rows + [total_row]))

    def phase_rows(self) -> list[list[str]]:
        model = self.model
        groups: dict[str, list[Execution]] = defaultdict(list)
        for execution in model.run.executions:
            which = phase_kind(execution, self.repo)
            if which:
                groups[which].append(execution)
        rows = []
        api_execs = groups["parallel"]
        self.api_reached_rows: list[list[str]] = []
        if self.run.bazel is None:
            rows.append(self.phase_row("phase 1: the API's parallel phase", api_execs, "parallel"))
        else:
            rows.extend(self.api_share_rows())
        facts_execs = groups["plans"]
        rows.append(self.phase_row("phase 2: the legionfacts seed", facts_execs, "plans"))
        store_execs = groups["migrated"]
        rows.append(self.phase_row("phase 3: the dispatch/store migration tests", store_execs, "migrated"))
        required = [(LEGIONFACTS_DIR, facts_execs, "legionfacts seed phase"),
                    (STORE_PACKAGE_DIR, store_execs, "dispatch/store migration-test phase")]
        if self.run.bazel is None:
            required.insert(0, (API_PACKAGE_DIR, api_execs, "API race leg 3 parallel phase"))
        for directory, executions, label in required:
            if directory in self.users.dirs and not executions:
                model.problems.append(f"{label}: not read: no applicable execution recorded")
        return rows

    def api_share_rows(self) -> list[list[str]]:
        """Each share execution separately, with the saved workload's missing targets kept as gaps."""
        prefix = f"//{API_PACKAGE_DIR}:"
        shares = {job: match.group(1) for job in self.run.jobs
                  if job.suite == RACE_API_SUITE and not job.skipped
                  and (match := re.search(r"\((share [1-9]\d*)\)$", job.name))}
        package = self.repo.import_path(API_PACKAGE_DIR)
        executions = [ex for ex in self.run.executions if ex.job in shares and ex.case is None
                      and ex.package == package]
        targets = {ex: (ex.bazel or {}).get("target") for ex in executions}
        targets = {ex: target if isinstance(target, str) and target.startswith(prefix)
                   and target[len(prefix):] and not any(char.isspace() for char in target) else None
                   for ex, target in targets.items()}
        counts = Counter((ex.job, target) for ex, target in targets.items())
        entries = []
        for ex, target in targets.items():
            name = target[len(prefix):] if target else "not read: Bazel target"
            suffix = f"; {ex.label}" if not target or counts[ex.job, target] > 1 else ""
            label = f"phase 1: the API's parallel phase, {name} ({shares[ex.job]}{suffix})"
            reason = None
            if not target:
                reason = "not read: no readable Bazel target identity"
            elif ex.end is None:
                reason = "not read: no completed execution recorded"
            elif not ex.ran_binary:
                reason = f"not read: execution {ex.no_binary}"
            entries.append((target or "", label, ex.job, ex, reason))
        legs = [leg for leg in self.run.bazel.legs if leg.job in shares and leg.call["command"] == "test"]
        for leg in legs:
            reached = [target for target in leg.targets or [] if target.startswith(prefix)]
            for target in reached:
                held = [ex for ex in executions if ex.job is leg.job and targets[ex] == target
                        and ex.bazel.get("unit") == leg.unit and ex.bazel.get("leg") == leg.leg]
                reason = "not read: no completed, binary-running execution recorded"
                self.api_reached_rows.append([target, leg.job.name, leg.unit, str(leg.leg),
                                              "; ".join(ex.label for ex in held) or reason])
                if not held:
                    label = f"phase 1: the API's parallel phase, {target[len(prefix):]} ({shares[leg.job]})"
                    entries.append((target, label, leg.job, None, reason))
            if leg.targets is None:
                reason = "not read: no saved target selection"
                label = f"phase 1: the API's parallel phase, not read: reached API targets ({shares[leg.job]})"
                self.api_reached_rows.append([reason, leg.job.name, leg.unit, str(leg.leg), reason])
                entries.append(("", label, leg.job, None, reason))
        for job, share in shares.items():
            if job.ran and not any(leg.job is job for leg in legs):
                reason = "not read: no saved Bazel leg workload"
                label = f"phase 1: the API's parallel phase, not read: reached API targets ({share})"
                self.api_reached_rows.append([reason, job.name, "", "", reason])
                entries.append(("", label, job, None, reason))
        rows = []
        for _, label, job, ex, reason in sorted(entries, key=lambda entry: (entry[0], entry[2].name,
                                                                          entry[3].start if entry[3] else -1)):
            if reason:
                rows.append([label, job.suite, short_leg(job)] + [reason] * len(COLUMNS))
                self.model.problems.append(f"{label} / {job.name}: {reason}")
            else:
                rows.append(self.phase_row(label, [ex], "parallel"))
        self.api_reached_rows.sort(key=lambda row: (row[0], row[1], row[2], row[3]))
        return rows


    def phase_row(self, label: str, executions: list[Execution], which: str) -> list[str]:
        if not executions:
            return [label, "not read: no job read ran it", ""] + ["not read: no job read ran it"] * len(COLUMNS)
        figures: dict = {column: 0 for column in COLUMNS}
        domains: dict[int, list[tuple[float, float]]] = defaultdict(list)
        database_domains: dict[int, list[tuple[float, float]]] = defaultdict(list)
        missing = None
        for ex in executions:
            tests = phase_tests(ex, which, self.model.plans_seeds)
            if isinstance(ex.figures.get("clone s"), str):
                missing = ex.figures["clone s"]
            peers = [other for other in self.model.run.executions if other.job is ex.job and other.ran_binary]
            sub, windows, server_rows, work = phase_accounting(ex, tests, which, peers, self.users)
            window_gap = sub["elapsed s"] if isinstance(sub["elapsed s"], str) else None
            if window_gap:
                missing = window_gap
            domains[ex.job.id].extend(windows)
            database_domains[ex.job.id].extend(sub["_wall_intervals"])
            outside = subtract_intervals(binary_window(ex), windows)
            outside_figures = phase_figures(ex, {name for name in ex.tests if "/" not in name} | {""}, "outside", outside, work)
            if window_gap:
                for column in SPAN_COLUMNS + ("database wall s",):
                    outside_figures[column] = window_gap
            self.phase_outside_rows.append([label, ex.job.name, ex.label, windows_text(outside)] +
                                           [shown(outside_figures[column], column)
                                            for column in SPAN_COLUMNS + ("database wall s",)])
            for server, bound, count in server_rows:
                own = [op for op in ex.operations if same_server(op["server"], server.get("key"))]
                self.phase_server_rows.append([label, ex.job.name, ex.label, server_label(server),
                                               window_gap or windows_text(windows),
                                               window_gap or requests_in(own, windows),
                                               window_gap or requests_in(own, outside), bound, shown(count, "other binaries on the server"),
                                               counter_times(server)])
            for column in COLUMNS:
                value = sub[column]
                if column in SERVER_COLUMNS:
                    value = f"{ex.label}: {value}"
                if column in SERVER_COLUMNS or column in ("servers", "counter read windows", "other binaries' checkpoint requests"):
                    figures[column] = value if figures[column] == 0 else f"{figures[column]}; {value}"
                else:
                    add_figure(figures, column, value)
            self.model.problems.extend(f"{label} / {ex.job.name} / {ex.label}: {gap}" for gap in figure_gaps(sub))
        # A phase can contain several executions in one job. Attribute the union once, not a
        # sum of each execution's bounds (which would count another operation repeatedly).
        own_requests: int | RequestBound = 0
        own_gap = None
        grouped_others = []
        grouped_counts = []
        for job_id, parts in domains.items():
            selected = [ex for ex in executions if ex.job.id == job_id]
            peers = [ex for ex in self.model.run.executions if ex.job.id == job_id and ex.ran_binary]
            bounds = request_bounds([op for ex in selected for op in ex.operations], parts)
            if isinstance(bounds, str):
                own_gap = bounds
            else:
                own_requests += bounds
            keys = sorted({server["key"] for ex in selected for server in ex.servers
                           if server.get("key") and not server["key"].startswith("not read")})
            for key in keys:
                context = selected[0]
                bound = other_requests(context, key, parts, peers, set(selected), users=self.users) if parts else "0 (exact: no phase work)"
                grouped_counts.append(overlap_count(key, parts, peers, set(selected)) if parts else 0)
                grouped_others.append(f"{context.job.name} {key}: {bound}")
        if not missing:
            figures["checkpoints requested"] = own_gap or own_requests
        if grouped_others:
            prior = figures["other binaries' checkpoint requests"]
            if isinstance(prior, str) and "not read" in prior:
                grouped_others.append(prior)
            figures["other binaries' checkpoint requests"] = "; ".join(grouped_others)
        if grouped_counts:
            prior_count = figures["other binaries on the server"]
            figures["other binaries on the server"] = (prior_count if isinstance(prior_count, str)
                                                       else first_gap_or_max(grouped_counts))
        if missing:
            # Phase 3's tests are those the spans show migrating their own database, so without the
            # spans not even its tests are known.
            columns = COLUMNS if which == "migrated" else SPAN_COLUMNS + ("database wall s",)
            for column in columns:
                if column != "servers":
                    figures[column] = missing
        if not isinstance(figures["elapsed s"], str):
            figures["elapsed s"] = sum(union_length(parts) for parts in domains.values())
        if which != "parallel" and not isinstance(figures["database wall s"], str):
            figures["database wall s"] = min(figures["database wall s"], sum(union_length(parts) for parts in database_domains.values()))
        suites = sorted({ex.job.suite for ex in executions})
        legs = ", ".join(sorted({short_leg(ex.job) for ex in executions}))
        aggregate_columns = SPAN_COLUMNS + ("elapsed s", "database wall s", "other binaries on the server",
                                           "other binaries' checkpoint requests")
        self.model.problems.extend(f"{label}: {gap}" for gap in figure_gaps(figures, aggregate_columns))
        return [label, ", ".join(suites), legs] + [shown(figures[column], column) for column in COLUMNS]

    def phase_details(self) -> None:
        model = self.model
        self.section("The phase rows in detail")
        if self.run.bazel is not None:
            self.add(Table("The API targets the run reached",
                           ["target", "job", "unit", "leg", "execution"], 4, self.api_reached_rows),
                     ["These per-job facts sit beside the phase windows and servers they explain. They are the API "
                      "targets each share's saved workload names, not targets inferred from completed executions. "
                      "A target not reached has no phase row; a reached target without a completed, binary-running "
                      "execution and a share execution without a readable Bazel target remain named gaps. Each "
                      "execution has its own phase row, with no sum across separate runners.", ""])
        self.add(Table("Each phase's windows and servers",
                       ["phase", "job", "binary", "server", "phase window parts", "own requests inside",
                        "own requests outside", "other binaries' requests", "overlapping binaries", "counter read windows"],
                       4, self.phase_server_rows))
        self.add(Table("Work outside each phase",
                       ["phase", "job", "binary", "outside window parts"] + list(SPAN_COLUMNS) + ["database wall s"],
                       3, self.phase_outside_rows))
        legionfacts = self.users.path_of.get(LEGIONFACTS_DIR) or self.repo.import_path(LEGIONFACTS_DIR)
        rows = []
        for ex in model.run.executions:
            if ex.package != legionfacts or ex.end is None or ex.case is not None:
                continue
            selfs = self_seconds(ex.spans)
            for test in model.plans_seeds:
                entry = ex.tests.get(test)
                if not entry or not entry["ran"]:
                    rows.append([ex.job.name, test, "did not run", "", ""])
                    continue
                seeds = [span for span in ex.spans if span.get("kind") == "seed" and top_test(span.get("test") or "") == test]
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
                                shown(server.get("others", ex.figures.get("other binaries on the server")), "other binaries on the server"),
                                server.get("other_requests", "0 (exact: no server)" if server.get("none") else "not read: no request window"),
                                windows_text(binary_window(ex)), counter_times(server)])
        self.add(Table("Each binary", ["job", "package", "binary"] + list(COLUMNS), 3, rows))
        self.add(Table("Each binary's servers", ["job", "package", "binary", "server", "source", "num_done delta",
                                                 "num_requested delta", "write ms", "sync ms", "checkpoints requested",
                                                 WAL_COLUMN, "other binaries on it", "other binaries' checkpoint requests",
                                                 "binary window", "counter read windows"], 4, servers))
        operations = []
        for ex in self.model.user_executions:
            for op in ex.operations:
                span = op["span"]
                operations.append([ex.job.name, self.users.dir_of[ex.package], ex.label, span.get("_file", ""),
                                   str(span.get("pid")), str(span.get("_line", span["_index"])), str(op["index"]),
                                   op["kind"], op["server"], windows_text([(op["start"], op["end"])]),
                                   "unknown" if op["success"] is None else "success" if op["success"] else "failure",
                                   shown(op["requests"], "checkpoints requested"), op.get("site", "")])
        self.add(Table("Each database statement",
                       ["job", "package", "binary", "file", "pid", "line", "statement", "kind", "server",
                        "statement window", "outcome", "requests", "source-established refusal site"], 7, operations))
        if self.run.bazel is not None:
            self.add(Table("Bazel binary identities",
                           ["job", "binary", "unit", "leg", "target", "configuration", "run", "shard", "attempt",
                            "invocation"], 9,
                           [[ex.job.name, ex.row["id"]] + [str(ex.bazel[field]) for field in
                             ("unit", "leg", "target", "configuration", "run", "shard", "attempt", "invocation")]
                            for ex in self.model.user_executions if ex.bazel and ex.row]))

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
            "A suite is a ci.yaml job; its work path is its longest chain of job times through needs:, with "
            "changes left out, each job's time its work, from its first step's start to its last step's end, the "
            "slower of its runs in this attempt and in the second attempt "
            "where one is given. A suite over 480 s is over the bar, and so is each of its jobs whose own chain is.",
            "",
            "Each job over the bar that holds database work is one of two kinds. Database work decides it when its "
            "time less its whole database wall share, carried costs included, is at most 480 s: its other costs are "
            "taken largest first while the time that decides (its time, or its after time at the last measured cut), "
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
        measured_after = measured_cut_times(self.cut_results())
        judged = {job.id: judge_job(model, job, dispositions, measured_after)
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
            "Each side's time is the slower of its recorded runs. These figures are diagnostic and decide no merge. "
            "An ordinary cut may have one run per side; a design trial still needs two distinct attempts per side. "
            "Record an ordinary cut with no timing run in prose as unmeasured, without --cut/--before/--after flags "
            "or invented timing cells. Its main tip, when measured, is the first parent of the merge commit each "
            "of its runs checked out: every run, before and after, merged its head into that commit of main.", "",
            "A cut that --wal-trial names is a WAL trial. For each run of each side, the first table of WAL trials lists "
            "the cut job's own service log over its tests where its resolved workflow and job give it a Postgres "
            "service. When both resolve and give it no Postgres service, the server cell names `not applicable` and "
            "the workflow file and job, leaving the service WAL value blank, never 0. An unresolved workflow or job "
            "does not establish inapplicability, so missing service readings still fail `check`. Jobs with their own "
            "Postgres service still need valid service readings. The second table lists each binary of the cut's "
            "package in that job with each of its servers' log during its window and the number of the job's other "
            "binaries on that server. Every binary window still needs its server's WAL readings, including for a job "
            "with no own Postgres service. Each figure is the whole server's log, and none is summed with another "
            "window or with the job's figure. Historical missing readings remain incomplete diagnostics.", "",
            "A cut measures a job only where it is a measurement, the run lacks none of the evidence its steps and "
            "executions call for, and each of its executions of the package ran its binary (not cached, no `[no "
            "test files]`, a build that did not fail): report and check refuse any other. Its evidence counts only "
            "where kept's comparison of each before attempt with each after attempt finds no lost test, new skip or "
            "failure or changed result; otherwise the cut is not a measurement, and check names each difference.", "",
            "A cut that --trial names is declared a whole-suite trial, one that changes every test database (the "
            "plan's WAL_LOG and tmpfs trials); the reader takes the declaration as given and does not read which "
            "packages the change reaches. Every job of its runs that ran a package of users.txt is affected, each "
            "measured as the cut's job is over every such package and read on both runs of each side by its work "
            "time, from its first step's start to its last step's end, the slower run a side's. Neither a positive "
            "saving nor a new crossing of 480 s decides acceptance. A side with one run, or a run with no measured "
            "run, or no go test events, of an affected job, refuses.", "",
            "The attempts of the cuts give each run's event and head and, for a whole re-run, the jobs it ran that no "
            "cut reads there and their runner-minutes, by the same work time; the measured jobs give each job's "
            "workload for that run's event and the tests and subtests of the packages it measures that reached a "
            "result; and the cache restores give each measured job's restore outcomes, as the method's table reads "
            "them. check fails on any of them that is not read.", ""])
        rows, totals, windows, trials, attempts, jobs, restores = [], [], [], [], [], [], []
        for cut in self.cut_results():
            times = [shown(value) for value in cut["before"]] + [""] * (2 - len(cut["before"]))
            times += [shown(value) for value in cut["after"]] + [""] * (2 - len(cut["after"]))
            rows.append([cut["name"], cut["package"], cut["job"], cut["tip"]] + times +
                        [shown(cut["before_s"]), shown(cut["after_s"]), shown(cut["job_before_s"]),
                         shown(cut["job_after_s"]), shown(cut["after_s"] - cut["before_s"]), cut["evidence"]])
            for side in ("before", "after"):
                for record in cut["wal"][side]:
                    head = [cut["name"], side, record["run"]]
                    totals.extend(head + [server, shown(value, SERVICE_WAL_COLUMN)] for server, value in record["totals"])
                    if record["service_not_applicable"]:
                        totals.append(head + [record["service_not_applicable"], ""])
                    windows.extend(head + window["cells"] for window in record["windows"])
            trials.extend(cut["trial"])
            attempts.extend(cut["method"]["attempts"])
            jobs.extend(cut["method"]["jobs"])
            restores.extend(cut["method"]["restores"])
        self.add(Table("Cuts", ["cut", "package", "job", "main tip", "before run 1 s", "before run 2 s", "after run 1 s",
                                "after run 2 s", "before s", "after s", "job before s", "job after s", "after less before s", "evidence"],
                       1, rows))
        self.add(Table("Whole-suite trials", TRIAL_COLUMNS, 2, trials))
        self.add(Table("WAL trial job totals", ["cut", "side", "run", "server", SERVICE_WAL_COLUMN], 4, totals))
        self.add(Table("WAL trial binary windows", ["cut", "side", "run", "binary", "server", WAL_COLUMN,
                                                    "other binaries on the server"], 5, windows))
        self.add(Table("The attempts of the cuts", ["cut", "side", "run", "event", "head SHA",
                                                    "re-run jobs no cut reads", "their runner minutes"], 3, attempts))
        self.add(Table("The measured jobs of the cuts", ["cut", "side", "run", "job", "workload", "tests", "subtests"], 4,
                       jobs))
        self.add(Table("Cache restores of the cuts' measured jobs", ["cut", "side", "run"] + RESTORE_COLUMNS, 5, restores))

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


def subtract_intervals(windows: list[tuple[float, float]], removed: list[tuple[float, float]]) -> list[tuple[float, float]]:
    out = []
    removed = merged_intervals(removed)
    for a, b in merged_intervals(windows):
        for x, y in removed:
            if y <= a:
                continue
            if x >= b:
                break
            if a < x:
                out.append((a, x))
            a = max(a, y)
            if a >= b:
                break
        if a < b:
            out.append((a, b))
    return out


def phase_windows(ex: Execution, tests: set[str], which: str, work: SpanWork | None = None) -> list[tuple[float, float]]:
    if which == "parallel":
        phase, _ = parallel_phase(ex)
        return [(ex.first_cont, ex.first_cont + phase)] if ex.first_cont is not None and phase > 0 else []
    creator = (work or SpanWork(ex)).owners
    spans = [span for span in ex.spans
             if (top_test(span.get("test") or "") or creator.get((span.get("attrs") or {}).get("db"), "")) in tests
             and span.get("kind") not in ("open", "child", "server_reading")
             and (which != "plans" or span.get("kind") == "seed")]
    windows = [(span["start"], span_end(span)) for span in spans]
    if which == "migrated":
        windows.extend((entry["start"], entry["end"]) for test in tests
                       if (entry := ex.tests.get(test)) and number(entry.get("start")) and number(entry.get("end")))
    return merged_intervals(windows)


def phase_figures(ex: Execution, tests: set[str], which: str,
                  windows: list[tuple[float, float]] | None = None, work: SpanWork | None = None) -> dict:
    """Phase-only work; complete binary counter observations remain labelled as envelopes."""
    out: dict = {column: 0 for column in COLUMNS}
    work = work or SpanWork(ex)
    windows = phase_windows(ex, tests, which, work) if windows is None else windows
    for test in tests:
        result = ex.tests.get(test, {}).get("result")
        if result in ("pass", "fail", "skip"):
            out[{"pass": "tests passed", "fail": "tests failed", "skip": "tests skipped"}[result]] += 1
    out["subtests"] = sum("/" in name and top_test(name) in tests and bool(entry["result"])
                          for name, entry in ex.tests.items())
    creator, exclusive = work.owners, work.exclusive
    by_test: dict[str, list[tuple[float, float]]] = defaultdict(list)
    for span in ex.spans:
        attrs, kind = span.get("attrs") or {}, span.get("kind")
        if kind in ("open", "child", "server_reading"):
            continue
        test = top_test(span.get("test") or "") or creator.get(attrs.get("db"), "")
        if test not in tests or (which == "plans" and kind != "seed"):
            continue
        if not intersects(span["start"], span_end(span), windows):
            continue
        own = [(max(a, x), min(b, y)) for a, b in windows for x, y in exclusive.get(span["_index"], [])
               if a < y and b > x]
        seconds = union_length(own)
        column = {"take": "clone s", "prepare": "template s", "rename": "template s", "seed": "seed s",
                  "migrate": "scratch boot s" if span.get("key") == SCRATCH_BOOT_KEY else "migration s"}.get(kind)
        if kind == "create":
            column = "template s" if attrs.get("database") == "template" else "background clone s" if made_ahead(span) else "clone s"
            count_column = ("templates made" if attrs.get("database") == "template" else "background clones" if made_ahead(span)
                            else "clones from empty" if attrs.get("from") == "empty" else "clones from template")
            ops = [op for op in work.by_span[span["_index"]] if intersects(op["start"], op["end"], windows)]
            add_figure(out, count_column, created_count(ops))
        elif kind == "drop":
            column = "background drop s" if attrs.get("background") else "drop s"
            ops = [op for op in work.by_span[span["_index"]] if intersects(op["start"], op["end"], windows)]
            add_figure(out, "background drops" if attrs.get("background") else "drops on a test's path", drop_count(ops))
        if column:
            out[column] += seconds
            if not made_ahead(span) and not (kind == "drop" and attrs.get("background")):
                by_test[test].extend(own)
    if which != "plans":
        for database, held in work.held.items():
            test = creator.get(database, "")
            start = work.first_migration.get(database)
            if test in tests and start is not None and held < start:
                parts = [(max(a, held), min(b, start)) for a, b in windows if a < start and b > held]
                out["seed s"] += union_length(parts)
                by_test[test].extend(parts)
    out["tests that migrated their own database"] = len(tests & ex.migrated_tests.keys())
    selected = [op for op in ex.operations if intersects(op["start"], op["end"], windows)]
    out["checkpoints requested"] = request_sum(selected)
    if any(not any(a <= op["start"] and op["end"] <= b for a, b in windows) and op["requests"] != 0 for op in selected):
        out["checkpoints requested"] = requests_in(selected, windows)
    elapsed = union_length(windows)
    out["elapsed s"] = elapsed
    if which == "parallel":
        _, parallel_elapsed = parallel_phase(ex)
        db = sum(min(union_length(parts), ex.tests.get(test, {}).get("elapsed") or 0.0) for test, parts in by_test.items())
        out["database wall s"] = min(elapsed, db * min(1.0, elapsed / parallel_elapsed)) if parallel_elapsed > 0 else 0.0
    else:
        wall = union_length([part for parts in by_test.values() for part in parts])
        cap = sum(min(union_length(parts), value) if number(value := ex.tests.get(test, {}).get("elapsed"))
                  else union_length(parts) for test, parts in by_test.items())
        out["database wall s"] = min(wall, cap)
    out["_wall_intervals"] = [part for parts in by_test.values() for part in parts]
    reason = None
    if which == "parallel" and (not tests or not windows or any(not number(ex.tests.get(test, {}).get("end")) for test in tests)):
        reason = "not read: no complete API parallel cont/terminal window"
    if which == "migrated" and any(not number(ex.tests.get(test, {}).get("start")) or
                                  not number(ex.tests.get(test, {}).get("end")) for test in tests):
        reason = "not read: migration test has no complete run/terminal interval"
    if which in ("parallel", "migrated", "plans") and any(not number(ex.tests.get(test, {}).get("elapsed")) for test in tests):
        reason = "not read: a phase test has no finite elapsed time"
    if reason:
        out["elapsed s"] = out["database wall s"] = reason
        for column in SPAN_COLUMNS:
            out[column] = reason
    out["servers"] = ex.figures.get("servers", "")
    out["counter read windows"] = ex.figures.get("counter read windows", "not read: no counter windows")
    for column in SERVER_COLUMNS:
        value = ex.figures.get(column, "not read: no server counters")
        out[column] = value if isinstance(value, str) else f"{shown(value, column)} (whole recorded server counter envelope)"
    return out


def read_checkout(log: Path) -> tuple[str | None, str | None]:
    """The last checked-out commit (the 40-hex line after `git log -1 --format=%H`) and the first
    merge's target parent (`Merge <sha> into <parent>`) in a job log. The log is read a line at a
    time in text mode (UTF-8 with replacement decoding), so only the two hashes stay in
    memory, never the log's text. A log that cannot be read to its end gives `(None, None)`."""
    commit = parent = None
    expect_commit = False
    try:
        with log.open(encoding="utf-8", errors="replace") as lines:
            for raw in lines:
                if raw.endswith("\n"):
                    raw = raw[:-1]
                line = LOG_STAMP.sub("", raw.replace("\x1b", ""))
                if expect_commit:
                    candidate = line.strip()
                    if re.fullmatch(r"[0-9a-f]{40}", candidate):
                        commit = candidate
                expect_commit = "git log -1 --format=%H" in line
                if parent is None:
                    merge = re.search(r"Merge ([0-9a-f]{40}) into ([0-9a-f]{40})", line)
                    if merge:
                        parent = merge.group(2)
    except OSError:
        return None, None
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


def invocation_heads(args: argparse.Namespace) -> set[str] | None:
    """The head_sha of every run the invocation reads (--into, --second, and each run of each --before
    and --after), from its run.json and its jobs pages, or None where one names none or cannot be read
    here: Repo.run_heads, which lets pin_source read a plain tree at --repo for one pin alone."""
    try:
        directories = [Path(args.into)] + ([Path(args.second)] if getattr(args, "second", None) else []) + [
            directory for path in (getattr(args, "before", None) or []) + (getattr(args, "after", None) or [])
            for directory in run_dirs(path)]
        heads: set[str] = set()
        for directory in directories:
            meta = read_json(directory / "run.json") if (directory / "run.json").is_file() else {}
            pages = [read_json(page) for page in sorted(directory.glob("jobs-page-*.json"))]
            found = {head for head in [meta.get("head_sha") if isinstance(meta, dict) else None] + [
                job.get("head_sha") for page in pages if isinstance(page, dict) for job in page.get("jobs") or []
                if isinstance(job, dict)] if isinstance(head, str)}
            if not found:
                return None
            heads |= found
    except Failure:
        return None
    return heads


def main_tip(what: str, runs: list[Path]) -> str:
    """The commit of main every run merged its head into: the first parent of the merge commit each
    run checked out, which read_checkout reads from each job-*.log the run holds that shows a merge
    checkout (the changes job's, whose log collect always reads, and any other that shows one). A log
    collected for another reason that shows none (a cache restore's, a merge group's skip counter's)
    names no tip. A Failure naming `what` when no log of a run shows a merge checkout, the logs of one
    run name two tips, or the runs name more than one."""
    tips: dict[Path, str] = {}
    for directory in runs:
        parents = {}
        for log in sorted(directory.glob("job-*.log")):
            _, parent = read_checkout(log)
            if parent is not None:
                parents[log.name] = parent
        if not parents:
            raise Failure(f"{what}: {directory} holds no job log (job-<id>.log) that shows a merge checkout, a "
                          f"`Merge <head> into <base>` line: the main tip its run merged its head into cannot be read")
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
    and the gap that keeps it out of the trial's record, None where it has none. Its sole caller,
    measure_cuts, already prepared the run's figures and overlaps."""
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


def measured_job(run: Run, job: Job, packages: set[str], users: Users, repo: Repo, by_package: bool,
                 xml_reads: list[XmlRead] | None = None) -> dict:
    """What a cut reads of one job in one run while the run is loaded: its result, its lacks
    (job_evidence), each of its executions of the packages it measures (the cut's package; for a
    whole-suite trial, each package of users.txt too) outside the control cases, with its package,
    its file, its elapsed and why it ran no binary, its work time (Job.work), its head, the
    occurrences of its tests of those packages, keyed by job and test as kept's are (the test named
    after its package's directory where by_package), and its method facts: the number of its tests
    and of its subtests that reached a result, its workload and its cache restores. Valid source-bound
    XML readings contribute their actual cases, identities and elapsed time, never invented go events."""
    if xml_reads is None:
        xml_reads, _ = unset_reads(run, users)
    xml = [read for read in xml_reads if read.read and read.job is job and read.package in packages]
    executions = [ex for ex in run.executions if ex.job is job and ex.package in packages and ex.case is None]
    tests: dict[tuple[str, str], Counter] = defaultdict(Counter)
    for ex in executions:
        prefix = f"{users.dir_of.get(ex.package, ex.package)}: " if by_package else ""
        for test, entry in ex.tests.items():
            tests[job.name, prefix + test].update(entry["occurrences"])
    for read in xml:
        prefix = f"{users.dir_of.get(read.package, read.package)}: " if by_package else ""
        for test, outcome in read.cases.items():
            tests[job.name, prefix + test][outcome] += 1
    finished = {top: (sum(entry["occurrences"][result] for ex in executions for test, entry in ex.tests.items()
                          if ("/" not in test) == top for result in ("pass", "fail", "skip"))
                      + sum(("/" not in test) == top for read in xml for test in read.cases))
                for top in (True, False)}
    return {"job": job, "lacks": job_evidence(run, job, users, repo),
            "executions": ([(ex.package, ex.file, ex.elapsed, ex.no_binary) for ex in executions]
                           + [(read.package, read.file, read.figures["elapsed s"], None) for read in xml]),
            "xml_complete": job.id in run.test_xml_jobs,
            "work": job.work, "head": job.head_sha, "tests": tests,
            "population": (finished[True], finished[False]),
            "workload": workload(repo, job, run.meta.get("event")), "restores": restore_rows(repo, job)}


def trial_jobs(run: Run, users: Users, xml_reads: list[XmlRead] | None = None) -> tuple[set[int], set[int]]:
    """The jobs of a run a whole-suite trial reads. --trial declares that the trial changes every test
    database, a declaration the reader does not prove, so it affects each package of users.txt, and
    each job that ran one (an execution of it outside the control cases) is affected: the first set.
    The second also keeps jobs whose canonical saved selection/BEP or native commands may run a
    listed package, and unresolved or potentially candidate-relevant evidence. A missing artifact
    alone establishes no population. Nonpopulation candidate evidence can refuse a trial without
    making that job a measured listed-package job; report/check still keep its global lacks."""
    affected = {ex.job.id for ex in run.executions if ex.package in users.dir_of and ex.case is None}
    if xml_reads is None:
        xml_reads, _ = unset_reads(run, users)
    affected.update(read.job.id for read in xml_reads if read.read and read.package in users.dir_of)
    expected = ({job.id for job in run.jobs if not job.skipped and run.bazel.trial_candidate(job, users) != "none"}
                if run.bazel is not None else
                {job.id for job in run.jobs if job.ran
                 for step in job.plan.steps() if step_ran(job.steps, step)
                 for entry in step_expectations(run.repo, job.plan, step) if may_run_listed(users, entry)}
                | {job.id for job in run.jobs if job.ran and job.artifact is None})
    return affected, affected | expected


def job_service_settings(plan: JobPlan) -> tuple[bool, str | None, bool]:
    """Concrete service/database-setting signature of a pinned JobPlan, or (False, None, False)
    when unresolved. Compares workflow/job services, Postgres/DB env vars, and steps touching
    job.services or Postgres service helpers, without adding a recording field."""
    if not plan.resolved:
        return False, None, False
    workflow = plan.repo.workflow(plan.workflow or "")
    db_vars = plan.repo.db_vars

    def service_env(mapping):
        if not isinstance(mapping, dict):
            return {}
        return {k: v for k, v in mapping.items()
                if isinstance(k, str) and (k in db_vars or "postgres" in k.lower()
                                           or k.startswith("PG_") or "POSTGRES" in k)}

    service_steps = []
    for index, step in enumerate(plan.steps()):
        dumped = json.dumps(step, sort_keys=True, default=str)
        if ("job.services." in dumped or "postgres-service-settings" in dumped
                or "pg-connection-ceiling" in dumped or "pg-service-readings" in dumped
                or any(var in dumped for var in db_vars)):
            service_steps.append((index, step))
    signature = {
        "workflow": plan.workflow,
        "job_id": plan.job_id,
        "services": plan.job.get("services"),
        "workflow_env": service_env(workflow.get("env")),
        "job_env": service_env(plan.job.get("env")),
        "service_steps": service_steps,
    }
    return True, json.dumps(signature, sort_keys=True, default=str), plan.has_server()


def service_changed_jobs(records: dict[str, list[dict]]) -> tuple[set[str], list[str]]:
    """Jobs whose pinned JobPlan service/database settings differ between before and after
    runs, plus any job whose workflow/job plan was unresolved on a run where it ran."""
    changed: set[str] = set()
    unresolved: list[str] = []
    names = sorted({other for side in ("before", "after") for record in records[side]
                    for other in record["service_settings"]})
    for other_name in names:
        by_side: dict[str, set[str]] = {"before": set(), "after": set()}
        has_any_server = False
        for side in ("before", "after"):
            for record in records[side]:
                entry = record["service_settings"].get(other_name)
                if entry is None:
                    continue
                resolved, signature, has_server = entry
                has_any_server = has_any_server or has_server
                if not resolved:
                    if record["ran"].get(other_name):
                        unresolved.append(f"{side} side's run {record['run_id']} attempt {record['attempt']}: "
                                          f"job {other_name}: unresolved workflow/service settings")
                elif signature is not None:
                    by_side[side].add(signature)
        if by_side["before"] and by_side["after"] and by_side["before"] != by_side["after"]:
            changed.add(other_name)
        elif has_any_server and bool(by_side["before"]) != bool(by_side["after"]):
            changed.add(other_name)
    return changed, unresolved


def candidate_evidence_failure(where: str, measured: dict) -> str | None:
    """Refusal reason for any required, non-measured candidate, including unproved relevance."""
    job = measured["job"]
    if measured["lacks"]:
        return (f"{where}: job {job.name} (id {job.id}) lacks required candidate evidence: "
                f"{'; '.join(measured['lacks'])}")
    if not job.measurable:
        return (f"{where}: job {job.name} (id {job.id}) has {job.result}. "
                "A required candidate job must have status 'completed' and conclusion 'success'.")
    if not job.plan.resolved or not isinstance(measured["head"], str) or not SHA.fullmatch(measured["head"]):
        return f"{where}: job {job.name} (id {job.id}): not read: required candidate source identity"
    if measured["work"] is None:
        return f"{where}: job {job.name} (id {job.id}): {job.no_work}, so required candidate timing is missing"
    entries = measured["workload"]
    if entries is None:
        return f"{where}: job {job.name} (id {job.id}): its workload: not read: its workflow job is not resolved"
    unread_workload = [f"{variable}: {value}" for variable, _, value in entries if value.startswith("not read")]
    if unread_workload:
        return f"{where}: job {job.name} (id {job.id}): its workload: {'; '.join(unread_workload)}"
    unread_restores = [restore_gap(row) for row in measured["restores"] if row["outcome"].startswith("not read")]
    if unread_restores:
        return f"{where}: job {job.name} (id {job.id}): {'; '.join(unread_restores)}"
    return None


def attempt_jobs(run: Run) -> dict:
    """What the runner-minutes of an attempt's unread jobs are reckoned from (unread_work): its
    attempt number, and each job's name, id, whether it ran, its own attempt number, its work time and
    why it has none (Job.no_work)."""
    return {"attempt": run.attempt,
            "jobs": [(job.name, job.id, job.ran, job.run_attempt, job.work, job.no_work) for job in run.jobs]}


def unread_work(facts: dict, read: set[str]) -> tuple[str, str]:
    """For an attempt that is a whole re-run (its number above 1), the jobs it ran in that attempt
    that no cut reads there (read: the names of the jobs the cuts measure, and of the jobs they need
    for anything else, the changes job whose log gives main_tip each run's merge commit), and the
    runner-minutes of their work (Job.work); a job's log that the attempt holds, collected for its
    cache restores or its checkout, makes it no read job. `not a re-run` for a first attempt, and
    `not read: <why>` where the jobs page gives one of them no work time, each such job named with why
    (Job.no_work)."""
    try:
        attempt = int(facts["attempt"])
    except (TypeError, ValueError):
        return "not read: the attempt's number is not known", ""
    if attempt <= 1:
        return "not a re-run", ""
    unread = [(name, work, why) for name, _, ran, own, work, why in facts["jobs"]
              if ran and name not in read and own in (None, attempt)]
    missing = [f"{name}: {why}" for name, work, why in unread if work is None]
    if missing:
        return str(len(unread)), f"not read: {'; '.join(missing)}"
    return str(len(unread)), f"{sum(work for _, work, _ in unread) / 60:.2f}"


def trial_figures(name: str, jobs: list[str], records: dict) -> list[list[str]]:
    """Diagnostic per-job times and total; no saving or crossing confers permission."""
    rows, total = [], 0.0
    for job_name in jobs:
        times = {side: [record["jobs"][job_name]["work"] for record in records[side]] for side in ("before", "after")}
        before, after = max(times["before"]), max(times["after"])
        change = after - before
        total += change
        rows.append([name, job_name] + [shown(value) for value in times["before"] + times["after"]] +
                    [shown(before), shown(after), shown(change)])
    rows.append([name, TRIAL_SUM, "", "", "", "", "", "", shown(total)])
    return rows


def measure_cuts(args: argparse.Namespace, repo: Repo, users: Users) -> list[dict]:
    """Each --cut measured from its runs, as the header's paragraph of cuts says.
    Each canonical attempt directory uses one Run, however --before or --after spells its path.
    That Run loads the selected jobs' artifacts and stays cached until its last selected use.
    A whole-suite trial selects every job because events and workflow expectations identify its required jobs.
    A cut measures a job only where it is a measurement, job_evidence finds it lacks nothing and each of its
    executions of the package ran its binary; its evidence counts only where kept's comparison of each
    before attempt with each after attempt finds no difference."""
    cuts = args.cut or []
    befores, afters = args.before or [], args.after or []
    if not (len(cuts) == len(befores) == len(afters)):
        raise Failure("each --cut takes one --before and one --after, in order")
    names = {name for name, _, _ in cuts}
    wal_trials = set(getattr(args, "wal_trial", None) or [])
    suite_trials = set(getattr(args, "trial", None) or [])
    for flag, named in (("--wal-trial", wal_trials), ("--trial", suite_trials)):
        strays = sorted(named - names)
        if strays:
            raise Failure(f"{flag} names no --cut: {', '.join(strays)}")
    sides_of = [{"before": run_dirs(before), "after": run_dirs(after)} for before, after in zip(befores, afters, strict=True)]
    selected: dict[Path, set[str] | None] = {}
    uses: Counter = Counter()
    for (name, _, job_name), runs in zip(cuts, sides_of, strict=True):
        for directory in runs["before"] + runs["after"]:
            key = directory.resolve()
            if name in suite_trials:
                selected[key] = None
            elif selected.get(key, set()) is not None:
                selected.setdefault(key, set()).add(job_name)
            uses[key] += 1
    loaded: dict[Path, tuple[Run, list[XmlRead], list[str]]] = {}
    # The jobs the cuts read in each attempt, and what its unread jobs' minutes are reckoned from.
    read: dict[Path, set[str]] = defaultdict(set)
    facts: dict[Path, dict] = {}
    out = []
    for (name, package_dir, job_name), runs in zip(cuts, sides_of, strict=True):
        package = users.path_of.get(package_dir.strip("/")) or repo.import_path(package_dir.strip("/"))
        trial = name in suite_trials
        packages = {package} | (set(users.dir_of) if trial else set())
        tip = main_tip(f"cut {name}", runs["before"] + runs["after"])
        records: dict[str, list[dict]] = {"before": [], "after": []}
        wal: dict[str, list[dict]] = {"before": [], "after": []}
        for side in ("before", "after"):
            for directory in runs[side]:
                key = directory.resolve()
                held = loaded.get(key)
                if held is None:
                    run = Run(str(directory), repo, None, selected[key])
                    prepare_figures(run, users)
                    xml_reads, xml_lacks = unset_reads(run, users)
                    loaded[key] = run, xml_reads, xml_lacks
                    facts[key] = attempt_jobs(run)
                else:
                    run, xml_reads, xml_lacks = held
                uses[key] -= 1
                if not uses[key]:
                    del loaded[key]
                job = next((job for job in run.jobs if job.name == job_name), None)
                if job is None:
                    raise Failure(f"{directory} holds no job named {job_name}")
                affected, candidates = trial_jobs(run, users, xml_reads) if trial else (set(), set())
                # Keep all ran jobs available until both sides' source settings have been compared.
                # Only the actual listed population (including admitted XML results) is timed below.
                jobs = [other for other in run.jobs if other is job or (trial and other.ran)]
                measured_jobs = {other.name: measured_job(run, other, packages, users, repo, trial, xml_reads)
                                 for other in jobs}
                for other, measured in measured_jobs.items():
                    measured["lacks"].extend(why for why in xml_lacks if why.startswith(other + ":"))
                records[side].append({"directory": directory, "key": key, "run_id": run.run_id, "attempt": run.attempt,
                                      "event": run.meta.get("event"),
                                      "affected": {other.name for other in run.jobs if other.id in affected},
                                      "candidates": {other.name for other in run.jobs if other.id in candidates},
                                      "jobs": measured_jobs,
                                      "ran": {other.name: other.ran for other in run.jobs} if trial else {},
                                      "service_settings": ({other.name: job_service_settings(other.plan)
                                                            for other in run.jobs} if trial else {})})
                if name in wal_trials:
                    wal[side].append(wal_trial_run(run, job, package))
        cut_jobs = [job_name]
        service_changed: set[str] = set()
        if trial:
            cut_jobs += sorted({other for side in records for record in records[side] for other in record["affected"]}
                               - {job_name})
            service_changed, unresolved_plans = service_changed_jobs(records)
            if unresolved_plans:
                raise Failure(f"cut {name}: {'; '.join(unresolved_plans)}")
        cut_set = set(cut_jobs)
        required_candidates = (sorted(({other for side in records for record in records[side]
                                        for other in record["candidates"]} | service_changed) - cut_set)
                               if trial else [])
        for side in ("before", "after"):
            if trial and len(records[side]) != 2:
                raise Failure(f"cut {name}: a whole-suite trial reads two runs of each side, each affected job's time "
                              f"the slower of its two, and its {side} side holds {len(records[side])}")
            for record in records[side]:
                # Candidate timing/source/workload is read too, but is not added to the timing sum.
                read[record["key"]].update(cut_jobs + required_candidates + [CHANGES_JOB])
                where = f"cut {name}: its {side} side's run {record['run_id']} attempt {record['attempt']}"
                for other_name in required_candidates:
                    measured = record["jobs"].get(other_name)
                    if measured is None or not record["ran"].get(other_name):
                        raise Failure(f"{where}: holds no run of required candidate job {other_name}, "
                                      "which the supplied source/selection or another attempt requires")
                    reason = candidate_evidence_failure(where, measured)
                    if reason:
                        raise Failure(reason)
                for other in cut_jobs:
                    measured = record["jobs"].get(other)
                    if measured is None:
                        raise Failure(f"{where}: holds no run of job {other} that ran a package of users.txt, which the "
                                      f"trial affects: a whole-suite trial reads each affected job on each run of both sides")
                    job = measured["job"]
                    if not job.measurable:
                        raise Failure(f"{where}: job {job.name} (id {job.id}) has {job.result}. "
                                      "A measured job must have status 'completed' and conclusion 'success'.")
                    if job.artifact is None and not measured["xml_complete"]:
                        raise Failure(f"{where}: job {job.name} (id {job.id}) ran and the run holds no go test events "
                                      f"of it ({job.events_status}): a missing reading of a job the cut measures, which "
                                      f"no other run stands in for")
                    if measured["lacks"]:
                        raise Failure(f"{where}: job {job.name} (id {job.id}) lacks evidence its steps and executions "
                                      f"call for, so it gives no time: {'; '.join(measured['lacks'])}")
                    for executed, file, _, why in measured["executions"]:
                        if why:
                            raise Failure(f"{where}: job {job.name} (id {job.id}): its execution of "
                                          f"{users.dir_of.get(executed, executed)} in {file} {why}, so it ran no binary "
                                          f"and gives no time")
                    own = [elapsed for executed, _, elapsed, _ in measured["executions"] if executed == package]
                    if other == job_name and (not own or any(elapsed is None for elapsed in own)):
                        raise Failure(f"{record['directory']}: job {job_name} holds no whole execution of {package_dir}")
                    if measured["work"] is None:
                        raise Failure(f"{where}: job {job.name} (id {job.id}): {job.no_work}, so the cut has no "
                                      f"time of the job")
        times = {side: [sum(elapsed for executed, _, elapsed, _ in record["jobs"][job_name]["executions"]
                            if executed == package) for record in records[side]] for side in ("before", "after")}
        job_times = {side: [record["jobs"][job_name]["work"] for record in records[side]] for side in ("before", "after")}
        samples: dict[str, list[dict]] = {}
        for side in ("before", "after"):
            samples[side] = []
            for record in records[side]:
                tests: dict[tuple[str, str], Counter] = defaultdict(Counter)
                for other in cut_jobs:
                    for test, counts in record["jobs"][other]["tests"].items():
                        tests[test].update(counts)
                samples[side].append({"directory": record["directory"], "id": (record["run_id"], record["attempt"]),
                                      "heads": {other: record["jobs"][other]["head"] for other in cut_jobs},
                                      "tests": tests})
        kept_names([samples["before"], samples["after"]])
        differences = [(str(before["directory"]), str(after["directory"]), line)
                       for before in samples["before"] for after in samples["after"]
                       for line in kept_differences(before["tests"], after["tests"])]
        before_s, after_s = max(times["before"]), max(times["after"])
        trial_rows = trial_figures(name, cut_jobs, records) if trial else []
        evidence = "not a measurement: its tests differ between its runs" if differences else "diagnostic"
        method: dict[str, list] = {"attempts": [], "jobs": [], "restores": []}
        gaps = []
        for side in ("before", "after"):
            for record in records[side]:
                label = f"run {record['run_id']} attempt {record['attempt']}"
                method["attempts"].append((side, label, record))
                where = f"cut {name}: its {side} side's {label}: job"
                for other in cut_jobs:
                    measured = record["jobs"][other]
                    entries = measured["workload"]
                    shown_workload = ("not read: its workflow job is not resolved" if entries is None else
                                      "; ".join(f"{variable}: {value}" for variable, _, value in entries) or "none")
                    if entries is None:
                        gaps.append(f"{where} {other}: its workload: {shown_workload}")
                    gaps.extend(f"{where} {other}: its workload {variable}: {value}" for variable, _, value in entries or []
                                if value.startswith("not read"))
                    method["jobs"].append([name, side, label, other, shown_workload] +
                                          [str(count) for count in measured["population"]])
                    for row in measured["restores"]:
                        method["restores"].append([name, side, label, other] + [row[column] for column in RESTORE_COLUMNS[1:]])
                        if row["outcome"].startswith("not read"):
                            gaps.append(f"{where} {other}: {restore_gap(row)}")
        out.append({"name": name, "package": package_dir, "job": job_name, "tip": tip, "before": times["before"],
                    "after": times["after"], "before_s": before_s, "after_s": after_s,
                    "job_before_s": max(job_times["before"]), "job_after_s": max(job_times["after"]),
                    "evidence": evidence, "wal_trial": name in wal_trials, "wal": wal, "trial": trial_rows,
                    "attempts": {side: [(record["directory"], record["run_id"], record["attempt"],
                                         record["jobs"][job_name]["head"]) for record in records[side]]
                                 for side in ("before", "after")},
                    "differences": differences, "method": method, "gaps": gaps})
    for cut in out:
        rows = []
        for side, label, record in cut["method"]["attempts"]:
            jobs_cell, minutes = unread_work(facts[record["key"]], read[record["key"]])
            event = str(record["event"]) if record["event"] else "not read: no run.json gives the run's event"
            for what, value in (("event", event), ("re-run jobs no cut reads", jobs_cell),
                                ("runner-minutes of its re-run's unread jobs", minutes)):
                if value.startswith("not read"):
                    cut["gaps"].append(f"cut {cut['name']}: its {side} side's {label}: the {what}: {value}")
            head = record["jobs"][cut["job"]]["head"]
            rows.append([cut["name"], side, label, event, head or "not read", jobs_cell, minutes])
        cut["method"]["attempts"] = rows
        if not cut["differences"] and unfinished_cut(cut):
            cut["evidence"] = "incomplete diagnostic record"
    return out


def unfinished_cut(cut: dict) -> list[str]:
    """Integrity gaps in recorded cut evidence. Ordinary diagnostic cuts need no second attempt;
    design trials (--trial or --wal-trial) still need two distinct attempts per side at one head.
    Every supplied attempt needs its source identity, method facts, test occurrences and required
    WAL readings, regardless of how many attempts the cut supplies."""
    problems = []
    for side in ("before", "after"):
        where = f"cut {cut['name']}: its {side} side"
        runs = cut["attempts"][side]
        if (cut["trial"] or cut["wal_trial"]) and len(runs) != 2:
            problems.append(f"{where} holds {len(runs)} run ({', '.join(str(run[0]) for run in runs)}), and a "
                            f"finished cut holds two attempts of one head")
            continue
        identities = [(run, attempt) for _, run, attempt, _ in runs]
        if any(run is None or attempt is None for run, attempt in identities) or len(set(identities)) != len(runs):
            details = ", ".join(f"{directory} is run {run} attempt {attempt}" for directory, run, attempt, _ in runs)
            reason = "no two distinct attempts" if len(runs) == 2 else "no recorded run and attempt"
            problems.append(f"{where} holds {reason}: {details}")
        if not runs or any(not head for _, _, _, head in runs) or len({head for _, _, _, head in runs}) != 1:
            details = ", ".join(f"{directory} {head}" for directory, _, _, head in runs)
            problems.append(f"{where}'s runs name no one head: {details}")
    problems.extend(f"cut {cut['name']}: its tests differ, before {before} against after {after}: {line}"
                    for before, after, line in cut["differences"])
    problems.extend(cut["gaps"])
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


def measured_cut_times(cuts: list[dict]) -> dict[str, float]:
    """The last complete two-attempt observation for R2 work selection, not a diagnostic-cut gate."""
    out = {}
    for cut in cuts:
        if all(len(cut["attempts"][side]) == 2 for side in ("before", "after")) and not unfinished_cut(cut):
            out[cut["job"]] = r2(cut["job_after_s"])
    return out


# ----------------------------------------------------------------------------------- commands


def build_document(args: argparse.Namespace) -> tuple[Document, Model]:
    repo = Repo(args.repo)
    repo.run_heads = invocation_heads(args)
    run = Run(args.into, repo, None)
    repo = run.repo
    users = Users(args.users, repo)
    for head, path in getattr(args, "full_users", None) or []:
        if not SHA.fullmatch(head):
            raise Failure(f"--full-users {head!r}: source head is no commit: forty lowercase hexadecimal digits")
        if head in users.full_populations:
            raise Failure(f"--full-users gives more than one complete population for {head}")
        population = Users(path, repo, "--full-users")
        omitted = sorted(set(users.dirs) - set(population.dirs))
        if omitted:
            raise Failure(f"--full-users {head} omits reporting-cohort users: {', '.join(omitted)}")
        users.full_populations[head] = population
    model = Model(run, users, repo, SecondAttempt(args.second, repo) if args.second else None)
    document = Document(model, args)
    document.build()
    return document, model


def report_command(args: argparse.Namespace) -> int:
    document, model = build_document(args)
    if model.run.run_id is not None and str(model.run.run_id) != str(args.run):
        raise Failure(f"--run {args.run} is not the run {args.into} holds ({model.run.run_id})")

    def write_lines(write, *groups: list[str] | tuple[str, ...]) -> None:
        # Defer newlines until text follows, discarding any trailing newlines.
        pending_newlines = 0
        for lines in groups:
            for line in lines:
                text = line.rstrip("\n")
                if text:
                    for _ in range(pending_newlines):
                        write("\n")
                    write(text)
                    pending_newlines = 0
                pending_newlines += len(line) - len(text) + 1
        write("\n")

    if args.detail:
        title = f"# Detail tables of the database cost of run {model.run.run_id}, attempt {model.run.attempt}"
        with Path(args.detail).open("w", encoding="utf-8") as detail:
            write_lines(detail.write, (title, ""), document.detail_lines)
    write_lines(sys.stdout.write, document.lines)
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
    if "Full database-user populations" in found and not model.users.full_populations:
        failures.append("table \"Full database-user populations\": check was given no --full-users inputs")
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
    ran |= {model.users.dir_of[read.package] for read in model.xml_reads if read.read}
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
    repo = repo.pinned(meta.get("head_sha"))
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
    if repo.bazel:
        source = repo.bazel_source()
        record["bazel-reached"] = download(args.run, "bazel-reached", into / "bazel-reached")
        # Names use the same unit and concrete runner model as report. A job whose calls the source
        # refuses keeps that refusal here and the other jobs' legs are still collected: report
        # reads the same refusal as that job's lack.
        names, refused = set(), {}
        for raw in jobs:
            if raw.get("conclusion") == "skipped":
                continue
            job = Job(raw, JobPlan(repo, str(raw.get("name"))))
            try:
                calls = source.calls(job)
            except ValueError as error:
                refused[str(raw.get("id"))] = str(error)
                continue
            names.update(f"bazel-bep-{job.suite}-{call['unit']}-{call['leg']}" for call in calls)
        record["bazel-refused"] = refused
        record["bazel"] = {name: download(args.run, name, into / name) for name in sorted(names)}
    if not any(str(raw.get("name")) == CHANGES_JOB for raw in jobs):
        record["changes"] = f"none: the attempt has no job named {CHANGES_JOB}"
    logs = set(args.log or [])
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
        job_steps = [step for step in raw.get("steps") or [] if isinstance(step, dict)]
        if (name == CHANGES_JOB or name in logs or plan.suite in logs or ran_restores(repo, plan, job_steps)
                or any(SKIP_HARNESS in str(step.get("run") or "") for step in plan.steps())):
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


def commit(text: str) -> str:
    if not SHA.fullmatch(text):
        raise argparse.ArgumentTypeError(f"{text!r} is no commit: forty lowercase hexadecimal digits")
    return text


def parse(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(prog="database_cost.py", description="Read what the Go tests' databases cost in one CI run.")
    sub = parser.add_subparsers(dest="command", required=True)
    collect = sub.add_parser("collect")
    collect.add_argument("--run", type=positive, required=True)
    collect.add_argument("--attempt", type=positive, required=True)
    collect.add_argument("--into", required=True)
    collect.add_argument("--repo", default=".")
    # A job whose log collect reads besides those it reads anyway (the changes job, a skip counter,
    # and each job whose cache restore step ran, ran_restores), by its jobs API name or its suite.
    collect.add_argument("--log", action="append", metavar="JOB")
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
        # The commit the --users file was made at, as the one who made it states it (Document.method).
        measured.add_argument("--users-head", type=commit, metavar="SHA")
        measured.add_argument("--full-users", nargs=2, action="append", metavar=("SOURCE_HEAD_SHA", "FILE"),
                              help="operator-provided complete database-users.sh --rule population at this source head; repeat per head")
        # Each cut and its runs, the i-th --cut taking the i-th --before and --after (measure_cuts).
        measured.add_argument("--cut", nargs=3, action="append", metavar=("NAME", "PACKAGE", "JOB"))
        measured.add_argument("--before", action="append")
        measured.add_argument("--after", action="append")
        # The cuts whose record is a WAL trial (measure_cuts, wal_trial_run), each named as its --cut is.
        measured.add_argument("--wal-trial", action="append", metavar="NAME")
        # The cuts declared whole-suite trials, each named as its --cut is: a trial that changes every
        # test database (the plan's WAL_LOG and tmpfs), whose affected jobs are every job that ran a
        # package of users.txt, as declared and not proved (measure_cuts, trial_jobs, trial_figures).
        measured.add_argument("--trial", action="append", metavar="NAME")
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
