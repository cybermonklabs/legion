# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`.
The `# why:` lines that point here name the sections below that hold the derivations of those steps.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
A value's own arithmetic stays beside the value.
The legs themselves, and the rows that run alone, are .github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs.

## What the unit step counts and skips

Each leg runs its reached targets of the `envoy-go/legs` unit through `.github/actions/bazel-test`
(which sets `-test.v=test2json` under `--config=ci` and uploads each target's `test.log` in
`bazel-bep-envoy-go-legs-*`). Once every leg passed, the job `envoy-go-database-skips` downloads
their `test.log` files, converts each reached table package's log with `go tool test2json`, and
feeds the combined events to `packages/envoy/scripts/database-skips.sh --report`, which holds the
database broker suites (`./internal/cipher/...`, `./cmd/cipherd/`, and `./internal/holdrecord/`)
to run with `BROKER_TEST_DATABASE_URL` set and to skip nothing, failing on any
skip there except the airlock's model comparisons named in `EXPECTED_SKIPS` (each needs a built
Lean model of the airlock, and the formal-models job runs them). The auth service's `natscallout`
is included in `envoy-go/legs` as well as in `envoy-go-race`, since its hold rows open the
broker's Postgres and skip without it: this step counts their skips. A report that shows no run of
a reached table package prints `database_skips=UNKNOWN` and fails too, a run that reached none of
them prints `database_skips=NONE`, and a failed test of any package fails its leg.

Each package's `go_test` target skips the tests that another unit runs as a `go_test_part` target,
and `.github/scripts/go_name_lists.py` (rules 1 and 4) holds every `-test.run` and `-test.skip`
pair in step:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  envoy-go-build runs both as a `go_test_part`, the first with `--check`;
- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which envoy-go-skips runs as
  targets of its skips unit, in one build and environment, and whose `test.log` its count step reads
  ([What the backend count counts](#what-the-backend-count-counts));
- the rows whose bound is on time, which envoy-go-alone runs on a runner nothing else loads.

## Why the unit leg samples its Postgres connections

“Unit test envoy Go package” runs each leg's targets in one `bazel test`, with several test binaries using the same Postgres service at once.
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
`./internal/cipher/api/`. The two targets run only those tests, and the step counts the
passes of each on every store the registry's files name, so a test whose half on one store was
skipped or removed, or that lives in neither package, reads 0 there and fails, as the
verification's check c8 requires.

## What the database skip counter tests

The unit legs and envoy-go-race-api use the same skip counter for the module's database-backed packages.
The skip counter job runs `packages/envoy/scripts/database-skips.test.sh` as the Bazel target `//packages/envoy/scripts:database_skips_test` of its skips unit.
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

## Why the race-impossible step and job have these timeouts

`docs_norace_test`'s allowance adds 103 s of measured other work, 88.6 s for settlement past ygo's queue and 35.9 s for upload past the decode cap.
The sum is about 228 s, not a measured whole-binary duration.
`api_pg_stat_test` measured up to 223 s.
Eight minutes is twice the roughly 228 s allowance, rounded up, and `--test_timeout=480` enforces that test allowance.

One measurement of the norace-target step took 322 s with its longest binary at 128 s, leaving about 194 s, about 3.2 minutes, for compilation; the step allows about 4 minutes for it.
Beside the Bazel step, the job holds about 2 minutes for setup, the second Postgres's 3-minute bound, 3 minutes for the CPU record and the round-trip probe's 7 (5+2).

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
internal/testnats in both -
so the -run comes from .github/scripts/go-tagged-tests.sh, which reads the names off the
source at run time, and no test name is spelled here.
Each assignment is a line of its own: under bash -e it carries the script's exit status, so an
empty or refused list fails the step instead of running -run "", which matches every test.

## Why the check-states tests run in a job of their own

A check of an issue's Verification document can carry a `ci_check`: the name of the CI job whose
check run at a pull request's head is the check's proof, read under that name at every head.
A leg's name is no such name: `bazel/bazel-select.sh` splits the `envoy-go/legs` unit's reached
targets across its five legs in contiguous runs, so the leg that runs a target, `envoy-go (leg 4)`
or `envoy-go (leg 5)`, depends on which other targets the change reaches.

So `envoy-go-check-states`, named `envoy-go (check states)`, runs on one runner the unit
`envoy-go/check-states`: the tests such checks name, each a `go_test_part` (`bazel/go/defs.bzl`)
of its package's target with an anchored `-test.run` of their names, under the legs' build, flags
and Postgres:

- `//packages/envoy/internal/dispatch/model:model_check_states_test`: the bytes the check-state
  event's payload writes against the contracts' fixture, each of its lists written as a list, and
  the CI case tag (`TestCheckStateChangedEventPayloadGolden`,
  `TestCheckStateChangedEventPayloadWritesEachListAsAList`, `TestTheCICaseTagIsContractsList`);
- `//packages/envoy/cicase:cicase_check_states_test`: each CI case is ended, not ended or unknown
  (`TestEachCaseIsEndedOrNotEndedAndAnyOtherIsUnknown`);
- `//packages/envoy/internal/dispatch/mergewindow:mergewindow_check_states_test`: a forward merge
  compares trees (`TestForwardMergeOnly`).

No test leaves its leg: a part skips nothing of its package's target, so `model_test`,
`cicase_test` and `mergewindow_test` still run each of them in `envoy-go/legs`, which subtracts
the three parts so that each target is in one unit alone.
The graph and existing lane terms still select the outer `envoy-go` caller in `.github/workflows/ci.yaml`.
Whenever that caller runs, this fixed-name job runs without another test of its unit's presence in `bazel_units`.
A later component can inherit a check's `ci_check` while its own diff reaches none of this unit's proof targets.
The named check run must still prove that check at the current head.
A skipped job or an earlier head's pass is no proof at the current head.
Its proof step uses `whole-unit: 'true'` to run all three declared targets, regardless of the reached subset.
The job's setup is the legs' less what none of these tests reads: no test image, no Quint and no connections sampler.
