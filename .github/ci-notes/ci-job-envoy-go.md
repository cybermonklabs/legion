# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`.
The `# why:` lines that point here name the sections below that hold the derivations of those steps.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
A value's own arithmetic stays beside the value.
The legs themselves, and the rows that run alone, are .github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs.

## What the unit step counts and skips

Each of the five static native legs runs the packages `.github/go-legs.yaml` gives it.
`.github/scripts/go_legs.py` checks the current package listing and gives an unlisted package to leg 5 with a warning.
The native command pipes those packages to `packages/envoy/scripts/database-skips.sh --timeout 20m --skip ... --count-table`.
The skip counter runs `go test -json -count=1`, keeps its events, and holds the database broker suites
(`./internal/cipher/...`, `./cmd/cipherd/`, and `./internal/holdrecord/`) to run with `BROKER_TEST_DATABASE_URL` set and to skip nothing,
except the airlock's model comparisons named in `EXPECTED_SKIPS`.
A missing run of a table package is `database_skips=UNKNOWN` and fails.
A leg holding no table package reports `database_skips=NONE`, while a failed test of any package fails the leg.
The other units of this workflow keep their Bazel execution.

The native command's anchored `--skip` leaves the following rows to the existing modelled units:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  envoy-go-build runs both as a `go_test_part`, the first with `--check`;

- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which envoy-go-skips runs as
  targets of its skips unit, in one build and environment, and whose `test.log` its count step reads
  ([What the backend count counts](#what-the-backend-count-counts));

- the rows whose bound is on time, which envoy-go-alone runs on a runner nothing else loads.

## How the native package assignments are validated

Both native callers request only the `packages/envoy` entry of `.github/go-legs.yaml`.
`.github/scripts/go_legs.py` reads that entry and validates its package placement against `go list ./...` before printing a leg's arguments.
The package and test listings use `go_build_tags.go_environment()`, which drops the caller's Go toolchain, platform and flag settings and disables the user's `go env -w` file with `GOENV=off`.
The helper resolves the module's toolchain once with `go env GOROOT` before the offline package listing, then runs the listings with that binary and `GOTOOLCHAIN=local`.
Every package has one place: one whole-package leg, all test groups of one job, or `elsewhere` with the job that runs it.
The Envoy race and API entries remain part of that placement validation even though their jobs execute through Bazel.

The `twice` mapping is the exception to one place: each named package has a reason and runs once in each of exactly two jobs.
It cannot also be in `elsewhere`, and each job either runs the whole package once or splits it into distinct groups.
An undeclared duplicate, a malformed placement, a named package absent from the listing, or an invalid `twice` placement is an error.
The helper also rejects a native job's empty legs and any mismatch between its manifest leg numbers and the launched matrix.
On an error it prints no test arguments, so the caller's `pipefail` and `xargs -r` prevent a partial or empty test run from passing.

The entry must name a job under `unlisted` whose last leg runs whole packages.
A package in the current listing but in no placement runs in that job's last leg, after its listed packages, with a warning in every leg.
For Envoy this is leg 5 of `envoy-go`; a new package therefore still runs before its assignment is added.
Add, remove, rename or move its assignment in the same change as the package so its chosen leg and timing remain explicit.
The document-service test groups have their own [native validation rules](ci-job-envoy-go-race-docs.md#how-the-native-test-groups-are-validated).

## Why leg 2 fetches a baseline and builds cipherd

`.github/go-legs.yaml` puts `internal/cipher/requests` in leg 2.
Its unit step runs `TestTheNewQueriesAnswerWhatTodaysAnswer`,
`TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase`,
`TestReuseReadsWithinTheWholeCallAllowance` and `TestThePendingListReadsFewerThanFiftyBlocks`.
The first two read the selected baseline's query definitions through `baselineReadQueries` and
`testbaseline.Commit`; the last two run the head broker's actual `migrate` command through
`applyHotReadIndex`.
Both inputs are required, and the query and block-count assertions are unconditional.

After the `go-envoy-test` restore, leg 2 alone selects and fetches its baseline with
`.github/scripts/edited-migrations-base.sh`, as envoy-go-build's migration-base step does.
The selector fetches the commit and its files into the shallow checkout, so the tests can resolve
`BASELINE_SHA` and read the baseline's SQL with `git show`.
The selector's event rules are in [The commit a change is measured against](ci.md#the-commit-a-change-is-measured-against)
and [The commit main pointed at before the push the bypass check read](ci.md#the-commit-main-pointed-at-before-the-push-the-bypass-check-read).

The next step builds `./cmd/cipherd` once from the checked-out head into
`$RUNNER_TEMP/hot-reads-cipherd`.
Both steps stay synchronous and pass their values through `GITHUB_OUTPUT` to the unit step's
`BASELINE_SHA` and `HOT_READS_BROKER_BIN`, rather than changing later steps through `GITHUB_ENV`.
The broker path is absolute; the tests reuse that executable on their own databases.
The other legs run neither preparation step.

The build uses the restored `go-envoy-test` cache and the default native target with
`-buildvcs=false`: the tests only run `migrate`, so the executable needs no serving release stamp.
The `envoy-test` fill in `.github/workflows/ci-caches.yaml` compiles the broker's dependencies
through its untagged test builds; the command's non-test main and executable can still need
compilation and linking.

## Why leg 2 starts a second Postgres service

`internal/cipher/requests`' `TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase` compares the shared blocks each changed read and its merge-base counterpart read, on one warmed connection of their own.
Leg 2 starts the `hot-reads-postgres` service for that test alone, and the unit step names it in `HOT_READS_COMPARISON_DATABASE_URL` (host port 5433); the test opens its store there with `storetest.OpenOn`.

No other test may use it.
On the shared `postgres` service the other tests of the leg's packages run beside the measurement, and their work can make repeated runs of one statement on one connection read different blocks, so the comparison would read their load rather than the statement.
No other test reads the variable, and no step but its read-back and that one test reaches the service: the connection sampler, the round-trip probe and the CPU record are given `postgres` alone.

It is the shared service's image, the digest of `.github/ci-images.yaml`'s pgvector-textsearch row, with the same `env`, `command:` line and `options`, so it runs the same PostgreSQL major, extensions and settings as the server every other test runs on, and a run installs no package for it.
The comparison counts only on that major: the test reads `server_version_num` on both servers and fails before it builds its fixture when their majors differ, so a server of another major fails the test rather than being measured.

A service whose image is an empty string does not start.
The matrix's `include` gives leg 2 alone `comparison.postgres`, and the service's image, its read-back step's `if:` and the variable's value are all keyed on that one flag, so legs 1, 3, 4 and 5 start no second container, run no read-back for it and get an empty variable.
The include names leg 2's existing combination, so it adds no job, and `strategy.job-total`, which the unit step hands `.github/scripts/go_legs.py`, stays 5.
The flag is a matrix object rather than `matrix.leg == 2` because `.github/scripts/check-ci-images.sh` reads a conditional service image only in the form `${{ matrix.<name>.<flag> && '<image>' || '' }}` ([the tree-mode image check](ci.md#what-the-ci-images-job-copies-and-why-the-order-is-the-point)).

## Why the unit leg samples its Postgres connections

“Unit test envoy Go package” runs each leg's packages in one native `go test`, with several test binaries using the same Postgres service at once.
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
`./internal/cipher/api/`.
The two targets run only those tests, and the step counts the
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

`docs_norace_test`'s allowance adds 103 s of measured other work, 88.6 s for settlement past ygo's queue, 35.9 s for upload past the decode cap, and 28.7 s for the two room-heap tests (`TestAnEditedRoomHoldsOneCopyOfItsDocument` 26.97 s and `TestABlocksReadInstallsAndReusesTheResidentEntry` 1.76 s).
The two room-heap times are per-test times from one build Job with a 4-CPU quota and `GODEBUG=checkfinalizers=1`, not times on a CI runner.
The sum is about 256 s, not a measured whole-binary duration.
`api_pg_stat_test` measured up to 223 s.
`--test_timeout=480`, eight minutes, enforces that test allowance and is about 1.87 times the 256 s sum.

One measurement of the norace-target step, before the two room-heap tests joined `docs_norace_test`, took 322 s with its longest binary at 128 s, leaving about 194 s, about 3.2 minutes, for compilation; the step allows about 4 minutes for it.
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
