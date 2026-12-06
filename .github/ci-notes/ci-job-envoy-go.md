# Notes for the envoy-go job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “Why the go-envoy-test fill starts each test binary” copied from ci-caches.md](ci-caches.md#why-the-go-envoy-test-fill-starts-each-test-binary)
[Source context for “Why envoy's Go tests run in legs” copied from ci.md](ci.md#why-envoys-go-tests-run-in-legs)

Derivations of `.github/workflows/ci-job-envoy-go.yaml`.
The `# why:` lines that point here name the sections below that hold the derivations of those steps.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md` or `docs/testing.md`.
A value's own arithmetic stays beside the value.
The legs themselves are [ci.md](ci.md#why-envoys-go-tests-run-in-legs), and the rows that run alone are [below](#why-envoys-go-tests-run-in-legs).

## What the unit step counts and skips

Each leg's packages run in one `go test -json` through `database-skips.sh --count-table`, which
also answers c8's ask that the database broker suites run with `BROKER_TEST_DATABASE_URL` set and
that none skips: `go test` reports a skip as a pass, so the script counts the skips of the broker's
packages among the leg's, `./internal/cipher/...`, its command, `./cmd/cipherd/`, and the writer
hold's client, `./internal/holdrecord/`, and fails on any there but the airlock's model
comparisons, which the script's `EXPECTED_SKIPS` names (each needs a built Lean model of the
airlock, and the airlock-lean job runs them). The auth service's natscallout runs in a leg here
too, beside its race run in envoy-go-race, since its hold rows open the broker's Postgres and skip
without it: this run counts their skips (`.github/go-legs.yaml#twice`). A report that shows no run
of one of those packages prints `database_skips=UNKNOWN` and fails too, a leg that holds none of
them prints `database_skips=NONE`, and a failed test of any package of the leg fails it. The skips
of the rest of the module are not counted; `hold_envoy_legs` holds every package of the broker's
table to a leg here, so each is counted in one.

The step's `-skip` takes out the tests other steps run, each list in
`.github/scripts/ci_job_reads.py`, which the step's text and those steps' texts are both built
from:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file,
  which would make it a read of this job; envoy-go-build runs both, the first with the check;
- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which envoy-go-skips' count
  step runs in the same build and environment (`BACKEND_COUNT_TESTS`, and
  [What the backend count counts](#what-the-backend-count-counts));
- the rows whose bound is on time, which envoy-go-alone runs on a runner nothing else loads
  (`UNIT_ALONE_TESTS`).

## Why the unit leg samples its Postgres connections

“Unit test envoy Go package” runs each leg's packages in one `go test`, with several test binaries using the same Postgres service at once.
Some binaries also run tests in parallel, with a database and connection pools for each test.
“Sample the service's connections while the unit tests run” counts the Postgres service's client connections every 2 s.
“Report the service's peak connections” prints the peak against `max_connections`, so a rise in concurrent connections can show up before Postgres refuses a connection with error `53300`.
Postgres's own background processes are not counted, and each sample counts one connection of the sampler's own.
The loop runs in the background past its own step, until the runner ends the job.

## What the backend count counts

Each named test runs once on each store the registry holds, as its subtest of that store (`aws`,
`gcp`, `memory`), and each store's rows run that store's own code: the store forms against the GCP
fake, the in-process AWS store and a memory secrets file (`onEachStore`), and the use chain against
a broker whose settings name each store, each row that runs the command reading the injection line
that names its store's kind (`source.withSettings`), all in `./cmd/cipher/`; and
`GET /v1/settings` answering each store's own fields beside the Google exchange audience, in
`./internal/cipher/api/`. The step runs only those tests in only those two packages and counts the
passes of each on every store the registry's files name, so a test whose half on one store was
skipped or removed, or that lives in neither package, reads 0 there and fails, as the
verification's check c8 requires.

## What the database skip counter tests

The unit legs and envoy-go-race-api use the same skip counter for the module's database-backed packages.
“Test the database skip counter” runs `packages/envoy/scripts/database-skips.test.sh`.
The harness plants a skipped test in ./internal/cipher/api/, ./cmd/cipherd/, ./internal/holdrecord/ and
./internal/dispatch/api/ through a Go overlay and
holds the counter to count it; holds it to database_skips=UNKNOWN with a variable unset
and on a report that shows no run (no test of its packages ran, or one package's did not);
holds it to failing on a failed test; holds its --timeout to ending a test binary; holds a
copy of it with one line of its expected-skip table deleted, in a temporary checkout of
this commit, to counting that test's skip; and holds its --count-table to counting the
table's packages among those it runs, to counting no skip of the others and failing on
their failures, and to database_skips=NONE for a run that holds no package of the table.
Each control stands beside a run the counter passes, and each run is narrowed with -run to
the tests it is about.

## What the natslive step runs

internal/testnats runs its server in the test process, so its untagged tests, which a unit leg of envoy-go-legs runs, start no container.
“Test the container-backed NATS matrix (natslive)” runs `internal/testnats`'s tagged tests, including the two-image matrix that proves a rendered authorization on nats:2.15.1 (testnats.Image) and on testnats.HubImage (nats-server 2.15.3, the clustered hub's), which an in-process server cannot reproduce.
internal/bus has tests of its own there.
One is the consumer cap: the module links nats-server v2.15.1, the VM hub's, in process, which
caps a stream that sets no cap at a default of its own and takes a change of MaxConsumers
on a stream that already exists, so the raise of an uncapped ENVOY_NOTIFICATIONS to the
consumer cap this binary compiles and the keeper's restore of a cap an operator lowered
or unset are proved in process.
What is left for a real image is the pair of 2.10 cases -
the stream with no cap the binary must leave alone, and the refusal of the raise of a
lower cap, naming the field, the cap and the first server taking the change, each on the copy of nats:2.10 (testnats.LegacyImage) - and the
hub's own reconcile on the nats:2.15.3-alpine image the clustered hub runs.
The others are a session consumer's own messages behind other sessions' traffic on testnats.HubImage,
the listener's refusal of nats:2.10 (natsversion), and that refusal's control: on 2.10,
stepped past, the consumer loses its old-form message.
internal/cipher/natscallout has one too: that testnats.HubImage (2.15.3) lets a user with an empty publish allow list
publish anywhere, the fail-open its guard refuses, so the guard is shown able to fail
on the server production runs.
natsgrant and cmd/listener have the edge listener's: the
server refuses the edge's user a Dispatch event, and the edge listener starts, relays a
send and is reached by a role message through a shared listener under its rendered grant,
with no violation, and ends its start, naming its inbox prefix, under a grant without it;
natsgrant's rows of the `$JS.API.` reaches run on nats-server 2.15.1 (testnats.VMHubImage),
which has them, and on 2.15.3, which refuses them; a role message of the edge reaches
no holder of another project's role; and the relay socket's rows, most of the step's
time, run two edge listeners and the real broker with 30 s tokens, and carry frames and
receipts, refuse other sessions' subjects, and close the socket at a token's expiry,
a revoke, a Reset, a person's removal, a changed answer and an unreachable broker.
Each package runs only the tests its tag adds: `-tags natslive ./pkg` would re-run
the package's untagged tests, which already run elsewhere - natsgrant in a unit leg,
internal/bus and cmd/listener in envoy-go-race, and internal/cipher/natscallout and
internal/testnats in both (ci_job_reads.py's ENVOY_RACE_AND_PLAIN names the second) -
so the -run comes from .github/scripts/go-tagged-tests.sh, which reads the names off the
source at run time, and no test name is spelled here.
Each assignment is a line of its own: under bash -e it carries the script's exit status, so an
empty or refused list fails the step instead of running -run "", which matches every test.

## Why the go-envoy-test fill starts each test binary
Measured on one tree, each fill followed by an envoy-go that restored what it saved (scratch
runs 45722872667 before and 45722872215 after; the unit step under `go test -debug-actiongraph`):
after the `-c` fill the unit step compiled 157 of its 162 test mains again, and after this fill
none (jobs 139586633736 and 139586508026). The compiles are small, 4.9 s of compiler time in all,
so the unit step's wall time moved within its noise (1,224 s, then 1,211 s). Its 162 links run
either way, 78 to 80 s of linker time, since Go caches no test binary. From an empty cache this
fill's test binaries took 212 s and 199 s (x64, arm64; jobs 139585272567 and 139585272758, the
whole jobs 4.5 and 4.2 min), against 274 s and 214 s for the `-c` fill (jobs 139585274552 and
139585275017). On main's entry this fill's jobs took 2.9 and 2.7 min, an 8 s save included (jobs
139585272770 and 139585272357).

## Why the go-envoy-test fill builds agent-secrets

cmd/cipher's tests build agent-secrets through cmdtest.BuildCommand, which runs `go build
-buildvcs=false -o <binary> <flags> .` in the package's directory with the test's environment
(packages/envoy/internal/cmdtest/cmdtest.go, runBuild).
TestTheAgentSecretsBinaryBuildsWithoutThePrompt builds it for windows/amd64, freebsd/amd64 and
linux/386. TestABuildWithoutAStoreLinksNoneOfItsSDK builds it for linux with `CGO_ENABLED=0` and
the runner's own GOARCH, untagged and then once with each store's tag, `cipher_no_<id>`. No test
binary holds those objects. The first three are other targets. With `CGO_ENABLED=0`, net and
os/user build other files, so every package above them has other keys than in the cgo build of the
test binaries. A store's tag leaves that store's file out of the registry,
internal/cipher/secretstore/backends, so the registry compiles again, and so does the command,
whose action ID hashes its build info, which records the tags
(cmd/go/internal/work/exec.go of go1.27.3: `modinfo`). So the fill makes each of those builds,
in the same form. It reads each store's id off the `//go:build !cipher_no_<id>` line that
TestEachRegistryFileIsBehindItsStoresTag holds every registry file but backends.go to start with,
so a store added later gets its build with no edit of the workflow. `-o /dev/null` writes no binary
(cmd/go/internal/work/build.go drops a null output) and compiles what a named output does, since
no compile's action ID holds the output's path. Only the arm64 leg builds them: every job of
ci-job-envoy-go.yaml that restores go-envoy-test runs on ubuntu-24.04-arm, and no reader of the
x86_64 entry builds agent-secrets (ci-caches.md#the-go-families-their-readers-and-their-runners).

Measured at main 3f98b94d7360, linux/amd64, in a 2-CPU pod, from an empty build cache: the
fill's untagged and three tagged linux builds took 74 s. After them, each of the test's four
builds, run as cmdtest runs it, compiled no package and linked once, where a tag the fill does not
build (`-tags=cipher_no_aws,cipher_no_gcp`) compiled two, the registry and main. In CI before the
fill made those builds, the test took 22.79 s of envoy-go leg 2, and its tagged subtests 1.87 s
(aws), 1.65 s (gcp) and 2.15 s (memory) (merge-group run 46515898707, job 142201218176): the
untagged build in the parent test compiled the closure, and each tagged build after it compiled
the registry and main again.

## envoy_go: Its natslive step runs cmd/listener's natslive tests

Its natslive step runs cmd/listener's natslive tests, so its test build reads the
fixtures cmd/listener's untagged tests read (api_test.go), which this job must then
run as well (check-ci-filters.sh's rule 15).

## envoy_go: internal/dispatch/text/whitespace_fixture_test.go holds unicode.IsSpace to this

internal/dispatch/text/whitespace_fixture_test.go holds unicode.IsSpace to this
list, which packages/contracts holds goBlankPattern to: an edit of the list
alone must start both jobs, or the side it disagrees with stays green.

## envoy_go: The three jobs whose tag steps lean on this job's untagged

The three jobs whose tag steps lean on this job's untagged run of ./cmd/dispatch
and ./cmd/cipherd: each runs only what its tag adds, so a change that starts one
must start this job too (check-ci-filters.sh's rule 15).

## envoy_go: No job of envoy-go installs Bun

No job of envoy-go installs Bun. pmdoc's Go tests read the browser editor's answers from
testdata/engine-answers.json, which envoy-go-build checks.

## What a dispatched run selects: one job off main, and the mode table
The `round-trips` choice sets how a selected envoy-go job [measures its Postgres round trips](#the-round-trips-of-each-envoy-go-jobs-postgres) and defaults to `default`.
It selects no job: off `main`, name `job=envoy-go` beside it.

## The harness pool
The envoy-go-race-impossible test step starts its four Go test commands, not shell harnesses,
through the pool and ends with the pool's wait in the same step, since every step those tests need
comes before it. That job uploads no harness-times record: each command's go test events file
already holds the start and the end of each test it ran (docs/testing.md#which-tests-a-ci-job-ran).

## What the envoy-go job runs

The slow half: the unit tests of every package of the envoy module, the container-backed NATS
matrix and the integration suite, all against this job's Postgres. Its format, generated-code,
build and pack steps are envoy-go-build's, and its shell-script tests envoy-go-checks'. The unit
step runs in legs by area, beside a job of the other steps
([ci.md](ci.md#why-envoys-go-tests-run-in-legs)).

## Why envoy-go leg 5 installs Quint

Leg 5 runs `modelreplay`, which checks that a Go counter agrees with traces from the pinned Quint and its Rust evaluator.
It also runs `modelreplay/fixturelock`, which checks that the fixture's Go lock agrees with traces from its Quint model.
The install step runs only in leg 5 and does not install Java.
If either package moves to another leg without the install step, its test fails when it cannot find Quint.

## Why envoy's Go tests run in legs
envoy-go-alone runs the rows whose assertion is a bound on how long something takes, on a runner
nothing else loads, since beside a leg's other packages such a row measures the load as much as the
product. Two kinds, each built from a list in `.github/scripts/ci_job_reads.py`, which the steps'
texts and the legs' `-skip` are both built from:

- the unit packages' rows whose bound, measured from the test's own clock, is under twice its
  slowest reading (`UNIT_ALONE_TESTS`, forty-five tests in twelve packages, by the rule of
  dispatch://INFRA-1075 that #2733 applied over its paired runs), one package and one test at a
  time (`-parallel 1`); the legs skip each by its name, which `hold_unit_alone_tests` holds to one
  package of the module. Each line of the step "Test the rows whose bound is on time, alone" is
  its package's own `-run`, built from that list, so a row added there and missing from the step
  fails the ci-filters job naming the step;
- the rows of the plain run the race build cannot make that a load on the runner can fail
  (`RACE_IMPOSSIBLE_ALONE_*`): every xid window test, which judges the statement-free gaps of a
  window against a bound; the xid rig's own tests, which read the thread clocks those gaps come
  from; the API's 200 ms bound on the issue list; and the auth service's restart storm, whose five
  hundred connections must all be admitted within the callout's deadline. The documents package's
  line runs under Go's cleanup detector and with `-v`, as its line in envoy-go-race-impossible
  does, and each line's `-run` is derived from the race lane's packages and their files'
  `//go:build !race` and `raceEnabled`, as that step's are.

It pulls no test image ([below](#why-envoy-go-alone-pulls-no-test-image)).

## What envoy-go-race-impossible runs in its plain run

The step "Test what the race build cannot run at all or at full size" of envoy-go-race-impossible
(.github/workflows/ci-job-envoy-go.yaml) runs the tests the race detector makes impossible that
hold no bound on the wall clock, which the race job of each of these packages therefore cannot
make, so envoy-go keeps a plain run of exactly them: internal/bus counts HoldsSeed's allocations,
which the race runtime's own allocations would be counted into; the API's priorities read's four
tests run over a corpus of production's counts (15,771 issues, 699,947 events), whose seed is heavy
work, and the bound's test prints read times, which the detector stretches; the API's read route
judges a document of 1 MB in bounded work
(TestTheReadRouteJudgesADocumentOfOneMebibyteInBoundedWork, spec_form_bound_plain_test.go), a ratio
of the judging thread's CPU time and of the process's heap allocation between a broken document and
a clean one, which the detector's shadow memory and instrumentation change; and the documents
package measures the heap a room keeps, which the detector's shadow memory and instrumentation
move, and holds two regressions at a size that cannot shrink: an upload past the decode cap of
1 << 20 items (TestAnUploadPastTheDecodeCapRebuildsTheDocument), which took 150.3 s and peaked at
1.6 GiB under the detector, and a settlement that stamps 150,000 blocks, more than ygo's default
pending queue of 100,000 (TestASettlementStampsMoreBlocksThanYgosDefaultQueue), which grew the
binary by about 2.7 GB under it. Neither of the two starts a goroutine of its own, and the parallel
tests of their code stay in the race build. Those are out of the race build altogether
(//go:build !race), and the two render-reuse storms run fewer seeds and fewer edits under it
(raceEnabled), so this is their full-size run. The API's two tests of the work of the walks of the
list of terms read raceEnabled too: the race build walks each of their sizes and holds what each
walk found, and the API's first line in the step counts each walk's statements in a build of the
package's tests with coverage counters (spec_form_terms_counted_test.go), on the service's
Postgres, and runs the 1 MB bound. The API's second line runs the four on the
Postgres the job's step "Start a Postgres that preloads pg_stat_statements" starts
(DISPATCH_TEST_DATABASE_URL): the bound's test reads each statement's database time from
pg_stat_statements, which a server loads only at its start, and the service starts on the one
command line every Postgres service is held to, which preloads nothing. The four assert no time: the
bound's test holds the answers of the reads it times, their shape under each plan (the statements,
the round trips and the event probes) and each form's buffers on the generic plan against the plan
for its values, and prints their times, which c-both-forms' step, outside CI, holds to the bound,
and the other three hold answers, walks and buffer ratios on clones of the corpus the first of them
builds once per test binary (storetest.OpenFrom), so they run in its go test, on the same server. On
a four-CPU build pod (c4d-highmem-8, INFRA-5791), the bound's test
(TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan) took 93.7 s for the corpus's build and its
840 reads, TestThePrioritiesReadKeepsItsPlansWithAProjectNamed 3.2 s,
TestThePrioritiesReadWalksIssuesOnceOnTheCorpus 42.2 s and
TestThePrioritiesReadAnswersAsTheMergeBaseAnswers 12.3 s, 151.4 s for the package's run. The documents
package's line runs under Go's cleanup detector (GODEBUG=checkfinalizers=1), as envoy-go-race-docs'
run of the rest of it does, since it is the one package that registers a cleanup (ci_job_reads.py's
CLEANUP_DETECTOR), and with -v, so its TestMain's count of services left alive prints. The rows of
that run that a load on the runner can fail (the xid window tests, the xid rig, the API's
issue-list bound and the auth service's restart storm) run alone in envoy-go-alone.
The 1 MB bound stays here: its heap ratio reads only its own process's allocations, its CPU ratio,
which load on the cores can move, read 1.1 times the work against its bound of 3 while the step's
four commands ran at once (job 145210735110), and go test runs it, a serial test, before any
parallel test of its package starts. The API's mention sender claim model is out of the race build
too, and runs in a job of its own, envoy-go-claim-model; the API's source
guards, and one_expression_guard_test.go beside them, carry that tag as well and are deliberately
not here: they read the module's source, the text-check job runs their tests by name,
and ci_job_reads.py's CLAIM_MODEL_TESTS and TEXT_CHECK_TESTS leave exactly those tests out of the
step rather than have each of them run twice. The -run lists are derived in
.github/scripts/ci_job_reads.py from the race lane's own packages and those files' //go:build !race
and raceEnabled, so a test added to either and missing from the step fails the ci-filters job naming
it.

The step starts its four Go test commands at the same time through .github/scripts/harness-pool.sh.
That is safe because none of their tests holds a bound on the wall clock, and the rows that a load
on the runner can fail stay in envoy-go-alone, as above. Each moved row is still a serial test in
its own test process, so no other test runs in that process while the row reads its heap or its
thread's CPU time. Each command keeps its own events file, `-run`, 10-minute `-timeout`, GODEBUG
and database URL. The pool's wait prints each command's log in its own group, names each command
that failed and fails the step if any did.

## Why envoy-go-race-impossible starts a second Postgres

The priorities read's four tests over its corpus of production's counts run on a Postgres that
preloads pg_stat_statements (PG_STAT_STATEMENTS_TESTS in .github/scripts/ci_job_reads.py): the
bound's test reads each statement's database time from it, and INFRA-5791's checks run the four
on such a server. A server loads that module only at its start, and the job's Postgres service
starts on the one command line .github/scripts/postgres-service-settings.sh --command prints,
which check-workflow-files.sh's rule 7 holds every Postgres service to and which preloads
nothing. So envoy-go-race-impossible's step "Start a Postgres that preloads pg_stat_statements"
(.github/workflows/ci-job-envoy-go.yaml) starts one more Postgres, from the service's own image,
which the runner already holds, on port 5433, with the settings those checks name, and holds it
to preloading the module before the step "Test what the race build cannot run at all or at full
size" runs the four on it. Its 3 minutes bound the seconds a server takes to start.

## The round trips of each envoy-go job's Postgres

"Time round trips to the idle service and start the round-trip probe" builds the probe and measures each Postgres service before the tests start.
It measures the published `localhost` port the tests use and the direct container address, so their difference can show the cost of the published port's proxy.
It then starts one sampler per service, with a round trip on each path every 200 ms, or every 1 s in the `natslive` job because 200 ms sampling slowed `natslive` beyond its spread.
"Report the round trips" runs even if a test failed, stops the samplers, and prints their summaries and the file row counts.
The job uploads the measurements in `pg/roundtrips-<service>.tsv` in its go-test-events artifact.
`pg/services.tsv` maps invocations that use another server to its service name; the other invocations use `postgres`.
The `race-impossible` job is the only one with a second Postgres, `pg-stat-statements`.
The reader, `.github/scripts/go_cpu_record.py roundtrips`, matches each CPU row to an invocation by the events file of its package whose time window holds the row's start, and where two windows of one package overlap, as the two `internal/dispatch/api` commands of envoy-go-race-impossible's pooled step do, by the file whose events ran at least one of the tests the row's `-test.run` names and no other top-level test; a row still ambiguous or unmatched makes the reader exit 1.
`pg/mode.txt` records the mode because the run API does not return dispatch inputs.

The `round-trips` choice defaults to `default`, the mode used on pull requests, merge groups and the daily run.
`plain`, `delay-0.5ms`, `delay-1ms` and `sample-alone` add a mixed SQL and wall-time control to the idle measurements, except in `alone`.
The delay modes add 0.5 ms or 1 ms of delay after the first idle measurement and repeat it with the delay in place.
They put the delay on the host end of each Postgres container's virtual Ethernet link: both the published port and the direct address reach the container over that link, so the tests and the probe take the same delay without any URL changes.
The `alone` job normally takes only the idle measurements so the sampler does not compete with tests that measure time on an otherwise idle runner.
`sample-alone` starts the sampler in that job too, so a dispatched comparison can measure what adding it costs.

## The CPU time of each envoy-go test binary

Each Go job of `.github/workflows/ci-job-envoy-go.yaml` records, for each test binary its go tests
run, the package, the wall seconds and the user and system CPU seconds, so that a job's time can be
split by package and compared across the runners of one label, whose CPUs differ.

The file's workflow-level `env:` sets GOFLAGS to
`-exec=${{ github.workspace }}/.github/scripts/go-cpu-exec.py`. go applies a GOFLAGS entry only to a
command that takes the flag: `go test` and `go run` take `-exec` and run each binary through the
wrapper, and `go vet`, `go list`, `go build` and `go env` ignore it (go-cpu.test.sh's W12 holds
this of go test, go run, go vet and go list). So that one line reaches every go test of the five
jobs, among them those the skip counter runs (`packages/envoy/scripts/database-skips.sh`), those
the store-form count runs (`packages/envoy/scripts/backend-count.sh`) and those the skip counter's
own test runs (`packages/envoy/scripts/database-skips.test.sh`), and no go test line changes: the
pins of `.github/ci-gates/envoy-go.py` and the hashes
`.github/scripts/audited_scripts.py` keeps of the audited scripts stay as they are. The wrapper runs
the binary unchanged, writes one JSON row for it into `$RUNNER_TEMP/go-test-events/cpu/`, then
exits as the binary did; its header says what it passes on and what a row holds.
`database-skips.test.sh` sets GOFLAGS itself at fourteen call sites, which run 23 times
(control 1's loop over four packages runs two of them four times each, and the loop over the two
variables, each unset and then empty, runs one four times), each replacing the job's, so it puts
the job's `-exec=` entry first in each of them, and points GO_CPU_DIR at the job's directory.

`.github/ci-gates/envoy-go.py` reads the wrapper, so a change to the wrapper alone selects envoy-go, and the value is taken for the steps envoy-go runs.
Two steps around each job's tests print what the rows add up to:

- "Record the runner's facts and start its CPU sample" (`.github/actions/go-cpu-start`), right after
  the cache restore, runs `go-cpu-runner.py start`. It prints one `go-cpu runner:` line (the CPU
  parts and their counts, the CPUs the job may use, the memory, the kernel, a fixed SHA-256 probe on
  one CPU and on all of them, the Go build cache's entries, GOFLAGS and the CPU model) and the raw
  lscpu and /proc/cpuinfo in a collapsed group, keeps the same under
  `$RUNNER_TEMP/go-test-events/cpu/runner/` with /proc/stat as the job's start, and leaves a sampler
  appending /proc/stat's cpu line there every 2 s. envoy-go-alone starts no sampler
  (`sampler: "false"`): its rows measure time on a runner nothing else loads, and the sampler would
  be one more process there.
- "Report the CPU time of each test binary" (`.github/actions/go-cpu-report`), two steps before the
  job's "Upload the go test events", runs `go-cpu-runner.py report`. It stops the sampler, keeps
  /proc/stat as the job's end, and prints the `go-cpu job:` line, the rows summed by class, and the
  `go-cpu usage:` line, the CPU the whole machine used between the two steps, with the build cache
  entries the job added and the CPU of the job's Postgres containers (the service, and
  pg-stat-statements in envoy-go-race-impossible). The upload then carries the rows and the
  runner's files in `cpu/` of the artifact `go-test-events-<job id>`, beside the `*.jsonl` events,
  so a reader of the events reads only `*.jsonl` and a reader of the record only `cpu/`.
  "Report the CPU time of each test binary" saves `cpu/runner/stat-end.txt` whether or not the start step ran, so `cpu/` holds a file in every job that reaches it, and the upload, which fails only on a directory with no file, would pass a job that kept no `*.jsonl`.
  The step between the report and the upload, "Check the job kept go test events" (`.github/actions/go-test-events-check`), fails such a job (docs/testing.md#which-tests-a-ci-job-ran).

The report only measures: it runs under `if: always()`, so a failed or cancelled job is measured
too, with `continue-on-error: true`, so it fails neither the job nor its ci-ok report, and with
`timeout-minutes: 2`. The start's `timeout-minutes: 1` bounds its probe, which hashes 256 MiB once
and once on each CPU, and its `continue-on-error: true` keeps a start that runs past that minute
from failing the job or its tests, since no test result may depend on the record. Each job's
`timeout-minutes` and `JOB_TIMEOUT_MINUTES` include those 3. 

With `-exec` go caches no test result, so a go test that `-count=1` did not already keep from the
cache runs its binary every time: the `go test -list .` that `database-skips.sh` runs under a
`-run`, to hold its expected-skip table to the package's tests, now runs the binary on each call.

## Why envoy-go-alone pulls no test image

envoy-go-alone runs no row that starts a container, so it has no "Pull test container images" step
and does not set `TESTCONTAINERS_RYUK_DISABLED` (no job of envoy-go installs Bun; see "No job of
envoy-go installs Bun" above). Its go test lines pass no `-tags`, so the NATS rig's container
half, built only under `natslive`, is not compiled, and the starters of the two rigs an untagged
build can link, internal/testpg's `URL` and internal/tests3's `Start`, have no caller in the rows'
packages. At main the pull took 7 to 8 s of each run (jobs 140853846659 and 140850239615, of runs
46104362970 and 46103162044). A row that comes to need a test image brings the step back.

