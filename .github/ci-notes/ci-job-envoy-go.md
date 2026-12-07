# Notes for the envoy-go targets

Derivations of the targets the envoy-go job ran, which run in the shard jobs now: the pattern sets
of `.github/ci/configurations.json` from envoy-go.
A value's own arithmetic stays beside the value.

[Source context for “What envoy-go-race-impossible runs in its plain run” copied from ci.md](ci.md#what-envoy-go-race-impossible-runs-in-its-plain-run)
[Source context for “What envoy-go-race-impossible runs in its plain run” copied from ci.md](#what-envoy-go-race-impossible-runs-in-its-plain-run-1)

## What the unit targets skip

Each package's `go_test` target skips the tests that another pattern set runs as a `go_test_part`
target, and `.github/scripts/go_name_lists.py` (rules 1 and 4) holds every `-test.run` and
`-test.skip` pair in step:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  the pattern sets from envoy-go-build run both as a `go_test_part`, the first with `--check`;
- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which run as
  `cipher_backend_count_test` and `api_backend_count_test` in the pattern set from envoy-go/skips:
  each a `go_test_report` (`bazel/go/defs.bzl`) that runs its package's own test binary with those
  tests' `-test.run` and holds the run to `packages/envoy/scripts/backend-count.sh --report`, so a
  test that does not pass on every store fails the target, as the job's step "Count the store-form
  rows on each backend" failed the job;
- the rows whose bound is on time, which the pattern set from envoy-go/alone holds.

## envoy-go/alone

### What envoy-go-race-impossible runs in its plain run

The rows of that run that a load on the runner can fail (the xid window tests, the xid
rig, the API's issue-list bound and the auth service's restart storm) run alone in
`envoy-go-alone`.

### Why envoy-go-alone pulls no test image

The `envoy-go/alone` pattern set in `.github/ci/configurations.json` runs no row that starts a
container. Its `arm64-timeout-600` configuration sets no `TESTCONTAINERS_RYUK_DISABLED` and no
build tag, so the NATS rig's `natslive` container half is not compiled. The starters of the two
rigs an untagged build can link, internal/testpg's `URL` and internal/tests3's `Start`, have no
caller in these rows' packages. No target adds the old job's image pull: at main it cost 7 to 8 s
per run (jobs 140853846659 and 140850239615 of runs 46104362970 and 46103162044).

## envoy-go/legs

### What the natslive step runs

internal/testnats runs its server in the test process, so its untagged tests, which the pattern set from envoy-go/legs runs, start no container.

## envoy-go/natslive

### What the natslive step runs

The configuration arm64-natslive-envoy (`--config=natslive`) runs `internal/testnats`'s tagged tests, including the two-image matrix that proves a rendered authorization on nats:2.15.1 (testnats.Image) and on testnats.HubImage (nats-server 2.15.3, the clustered hub's), which an in-process server cannot reproduce.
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

## envoy-go/race-impossible

### What envoy-go-race-impossible runs in its plain run

The pattern set from envoy-go/race-impossible (the configuration arm64-pg-stat of
.github/ci/configurations.json) runs the tests the race detector makes impossible that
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
walk found, and the API's target in the pattern set (`api_norace_test`) counts each walk's statements in a
build of the package's tests with coverage counters (spec_form_terms_counted_test.go), on the
service's Postgres, and runs the 1 MB bound. On the same Postgres it runs the API's three tests
of the fill of the fields priority_members stores (`//go:build !race`): the priorities read keeps
its answer while the fill runs, and answers as the walk over a row of an issue gone before it, on
the corpus of production's counts its binary builds (priority_read_fields_fill_test.go), and the
cost of an append beside the fill, which skips unless DISPATCH_APPEND_COST is 1
(priority_members_append_cost_test.go). The API's second target in the pattern set
(`api_pg_stat_test`) runs the four on the Postgres the job's step "Start a Postgres that preloads
pg_stat_statements" starts (DISPATCH_PG_STAT_DATABASE_URL, which the target's env names as its
server's variable, storetest's DatabaseURLFromEnv): the bound's test reads each statement's
database time from pg_stat_statements, which a server loads only at its start, and the service
starts on the one command line every Postgres service is held to, which preloads nothing. The
four assert no time: the
bound's test holds the answers of the reads it times, their shape under each plan (the statements,
the round trips and the event probes) and each form's buffers on the generic plan against the plan
for its values, and prints their times, which c-both-forms' step, outside CI, holds to the bound,
and the other three hold answers, walks and buffer ratios on clones of the corpus the first of them
builds once per test binary (storetest.OpenFrom), so they run in its go test, on the same server. On
a four-CPU build pod (c4d-highmem-8, INFRA-5791), the bound's test
(TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan) took 93.7 s for the corpus's build and its
840 reads, TestThePrioritiesReadKeepsItsPlansWithAProjectNamed 3.2 s,
TestThePrioritiesReadWalksIssuesOnceOnTheCorpus 42.2 s and
TestThePrioritiesReadAnswersAsTheMergeBaseAnswers 12.3 s, 151.4 s for the package's run. The
documents package's target runs under Go's cleanup detector (`GODEBUG=checkfinalizers=1`), as
`envoy-go-race-docs`'s run of the rest of it does, since it is the one package that registers a
cleanup.

The 1 MB bound stays here: its heap ratio reads only its own process's allocations, and its CPU
ratio measured 1.1 times the work against its bound of 3 with all four test binaries running at
once.
The test binary runs it, a serial test, before any parallel test of its package starts.

The configuration arm64-pg-stat's four targets (`bus_norace_test`, `api_norace_test`,
`api_pg_stat_test` and `docs_norace_test`) need not share one `bazel test`: bazel-shards splits
the arm64 labels over the arm64 shard entries, and each entry runs its share of them in one
`bazel test` of its arm64-pg-stat group. That `bazel test` runs the targets it is given at the
same time, as Bazel does when no `exclusive` tag holds one apart.
That is safe because none of their tests holds a bound on the wall clock, and the rows that a load
on the runner can fail stay in envoy-go-alone, as above. Each moved row is still a serial test in
its own test process, so no other test runs in that process while the row reads its heap or its
thread's CPU time. Each target keeps its own `test.log` and `test.xml`.
It keeps its own `-test.run`, GODEBUG and database URL, and runs under the configuration's
8-minute `--test_timeout`.
The test timeout is derived in
[the targets' timing note](ci-job-envoy-go.md#why-the-race-impossible-targets-have-an-eight-minute-test-timeout).
`bazel test` names each target that failed and fails its group if any did, and the shard job
fails with that group.
Where the four share an entry, the pg-stat target's 223 s runs beside the others in that group
rather than after them.

### Why the race-impossible targets have an eight-minute test timeout

`docs_norace_test`'s allowance adds 103 s of measured other work, 88.6 s for settlement past ygo's queue and 35.9 s for upload past the decode cap.
The sum is about 228 s, not a measured whole-binary duration.
`api_pg_stat_test` measured up to 223 s.
Eight minutes is twice the roughly 228 s allowance, rounded up, and the configuration arm64-pg-stat's `--test_timeout=480` enforces that test allowance.

## envoy-go/skips

### What the database skip counter tests

`//packages/envoy/scripts:database_skips_test`, in the pattern set from envoy-go/skips, runs
`packages/envoy/scripts/database-skips.test.sh`, the harness of the skip counter for the module's
database-backed packages.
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
