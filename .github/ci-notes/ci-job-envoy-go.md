# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`.
The `# why:` lines that point here name the sections below that hold the derivations of those steps.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
A value's own arithmetic stays beside the value.
The legs themselves, and the rows that run alone, are .github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs.

## What the unit step counts and skips

“Unit test envoy Go package” runs the leg's share of the `envoy-go/legs` unit's reached targets through `.github/actions/bazel-test`.
When `changes` did not succeed, the job instead launches all five shares and the action runs the unit whole.
With successful `changes`, an absent unit skips the job and a selected unit keeps its reached-target matrix.
The `ci` configuration of `.bazelrc` sets `GO_TEST_WRAP_TESTV=1`, so each Go target's `test.log` holds the events of every test it ran.
“Count database skips of this leg” first requires the leg's `targets.txt`.
A missing manifest is an `::error::` that names its complete path and fails the leg.
An existing empty manifest reports `database_skips=NONE` after table metadata succeeds.
The step reads table membership from `packages/envoy/scripts/database-skips.sh --table-packages`.
This metadata uses the counter's default Go package expansion and `DEFAULT_EXCEPT` filtering, without running tests or requiring a database URL.
A metadata failure fails the step. It cannot become `database_skips=NONE`, even for an existing empty manifest.
The current table covers `./internal/cipher/...`, `./cmd/cipherd/`, and `./internal/holdrecord/`.
These packages run with `BROKER_TEST_DATABASE_URL` set and skip nothing except the airlock's model comparisons named in `EXPECTED_SKIPS`.
The workflow contains no separate table of package prefixes.
Each such target must have left its `test.log`, and a missing one is an `::error::` that fails the leg.
For each table package among them, `packages/envoy/scripts/database-skips-targets.py` reads each target's `test.log` with `database-skips.sh --report`, under that target's own `-test.run` and `-test.skip`.
So a package whose targets fall in different legs is counted target by target, and an `EXPECTED_SKIPS` line holds only the target whose pattern takes its test.
A target that shows no test run, or a report that lacks a test an `EXPECTED_SKIPS` line names, is `database_skips=UNKNOWN` and fails.
An existing manifest holding no table target also reports `database_skips=NONE`.
A failed test of any target fails the leg's unit step.

The unit's patterns leave the following rows to other units, each a target of its own, while the package's own target skips them (`-test.skip`):

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  envoy-go-build runs both as a `go_test_part`, the first with `--check`;
- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which envoy-go-skips runs as
  targets of its skips unit, in one build and environment, and whose `test.log` its count step reads
  ([What the backend count counts](#what-the-backend-count-counts));
- the rows whose bound is on time, which envoy-go-alone runs on a runner nothing else loads.

## How the native package assignments are validated

No job of `ci.yaml` runs `.github/scripts/go_legs.py` or reads `.github/go-legs.yaml` now: `envoy-go`'s unit legs and `envoy-go-race-docs` run the reached targets of their Bazel units.
The rules below are those the helper holds a module's entry to when it runs.
`.github/scripts/go_legs.py` reads the entry and validates its package placement against `go list ./...` before printing a leg's arguments.
Every package has one place: one whole-package leg, all test groups of one job, or `elsewhere` with the job that runs it.
The Envoy race and API entries are part of that placement validation.
`bazel/coverage-list.py` invokes the lister when inventorying a native Go-leg command.
`.github/scripts/ci-bazel-jobs.test.sh` reads the retained placements when checking such native declarations.
`.github/scripts/go_legs_groups.py` still writes native group files.
`.github/scripts/go-legs.test.sh` copies the helper into fixture repositories and exercises those fixtures, not the real retained Envoy assignments.
The retained assignments and measurements describe the original native partition, not the Bazel legs' current placement.

The `twice` mapping is the exception to one place: each named package has a reason and runs once in each of exactly two jobs.
It cannot also be in `elsewhere`, and each job either runs the whole package once or splits it into distinct groups.
An undeclared duplicate, a malformed placement, a named package absent from the listing, or an invalid `twice` placement is an error.
The helper also rejects a native job's empty legs and any mismatch between its manifest leg numbers and the launched matrix.
On an error it prints no test arguments, so a caller's `pipefail` and `xargs -r` prevent a partial or empty test run from passing.

The entry must name a job under `unlisted` whose last leg runs whole packages.
A package in the current listing but in no placement runs in that job's last leg, after its listed packages, with a warning in every leg.
Under Bazel, a new package's targets fall under a unit's patterns with no edit of a list: `envoy-go/legs` takes `//packages/envoy/...` less the trees and targets other units run.
The document-service test groups have their own [native validation rules](ci-job-envoy-go-race-docs.md#how-the-native-test-groups-are-validated).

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
