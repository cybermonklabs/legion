# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`.
The `# why:` lines that point here name the sections below that hold the derivations of those steps.
A value's own arithmetic stays beside the value.

## What the unit step counts and skips

Each of the seven static native legs runs the packages `.github/go-legs.yaml` gives it, or one group of a package's tests.
`.github/scripts/go_legs.py` checks the current package listing and gives an unlisted package to leg 7 with a warning.
The native command pipes those packages to `packages/envoy/scripts/database-skips.sh --timeout 20m --skip ... --count-table`, leg 5 with its own `--timeout` ([below](#why-leg-5-has-a-longer-timeout)).
For a leg that runs a group, go_legs.py prints the group's anchored `-run=^(<name>|...)$` before the package, and the skip counter passes it to `go test` as its `-run`.
The skip counter runs `go test -json -count=1`, keeps its events, and holds the database broker suites
(`./internal/cipher/...`, `./cmd/cipherd/`, and `./internal/holdrecord/`) to run with `BROKER_TEST_DATABASE_URL` set and to skip nothing,
except the airlock's model comparisons named in `EXPECTED_SKIPS`.
A missing run of a table package is `database_skips=UNKNOWN` and fails.
A leg holding no table package reports `database_skips=NONE`, while a failed test of any package fails the leg.
The other units of this workflow keep their Bazel execution.

The native command's anchored `--skip` leaves the following rows out of the unit legs:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  envoy-go-build runs both as a `go_test_part`, the first with `--check`;

- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which envoy-go-skips runs as
  targets of its skips unit, in one build and environment, and whose `test.log` its count step reads
  ([What the backend count counts](#what-the-backend-count-counts));

- the rows whose bound is on time, which envoy-go-alone runs on a runner nothing else loads;

- the two released-client tests of `cmd/cipherd`.
  `TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer` runs an actual released scalar introspection client against this checkout's broker.
  `TestThePreviousScalarProducerResponse` runs that client against the same release's own broker and captures its answers.
  Each skips unless `BROKER_TEST_RELEASED_CLIENT` names a built release, so here each would be a skip the count fails on.
  No CI job runs them: they run against each release that production serves on a build Job, by the commands of [build-released-scalar-client.sh](../../packages/envoy/scripts/README.md#build-released-scalar-clientsh).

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
For Envoy this is leg 7 of `envoy-go`; a new package therefore still runs before its assignment is added.
Add, remove, rename or move its assignment in the same change as the package so its chosen leg and timing remain explicit.
The document-service test groups have their own [native validation rules](ci-job-envoy-go-race-docs.md#how-the-native-test-groups-are-validated).

## Why the unit leg samples its Postgres connections

“Unit test envoy Go package” runs each leg's packages in one native `go test`, with several test binaries using the same Postgres service at once.
Some binaries also run tests in parallel, with a database and connection pools for each test.
“Sample the service's connections while the unit tests run” counts the Postgres service's client connections every 2 s.
“Report the service's peak connections” prints the peak against `max_connections`, so a rise in concurrent connections can show up before Postgres refuses a connection with error `53300`.
Postgres's own background processes are not counted, and each sample counts one connection of the sampler's own.
The loop runs in the background past its own step, until the runner ends the job.

## Why leg 5 installs Bun and the workspace

`cmd/dispatch` runs in legs 5 and 6 (`.github/go-legs.yaml`), a group of its tests each.
Leg 5's `TestMergeBotStagingRuntime` proves the merge bot with the real server, worker, checker and CLI, and its cases `group` and `tell` read the result through the real `dispatch` command: `dispatch merge-bot-staging` and `dispatch read` against the server the case started.
The harness (`packages/envoy/cmd/dispatch/merge_bot_runtime_harness_test.go`, `cli`) runs `packages/envoy-client/bin/dispatch.ts` under the `bun` it finds on `PATH`, so the command, its imports and the Bun that runs it are part of what the two cases prove.
So leg 5 installs the pinned Bun through `.github/actions/setup-bun` and the workspace's packages with `bun install --frozen-lockfile --ignore-scripts`, the install every other Go job that runs a TypeScript program takes.
The package's other tests that start the dispatch command, or a script, under Bun (`deploys_e2e_test.go`, `served_addresses_e2e_test.go`, the two-build CLI cases and the standalone version readers) build only under the `e2e`, `twobuild` or `basebuild` tag, which no unit leg passes, so leg 6 runs none of them.
The other legs run no Bun and skip both steps; a change that moves the proof to another leg, or adds an untagged test that runs Bun to group 2, moves their `if:` with it.

The two steps' limits follow `.github/ci-notes/dispatch-browser.md`'s rule, a step's measured maximum and 15 per cent, rounded up to whole minutes and at least 2.
Setup-bun's maximum is 218 s, the download during the GitHub release CDN outage of 2026-11-08 that file records: 218 x 1.15 = 251 s, 5 minutes.
`bun install`'s is the 52 s that file's census of the shard job records: 52 x 1.15 = 60 s, 2 minutes by the floor.

## Why leg 5 has a longer timeout

Leg 5 runs `TestMergeBotStagingRuntime` alone, group 1 of `.github/go-legs/packages/envoy/cmd/dispatch.yaml`.
The test is not parallel (the whole-process proof runs serially under the four-CPU test budget, its comment says), and its cases run one after another.
Whole, in the old leg 3, the package took 808 to 938 s of the unit legs' 20-minute `-timeout` in the 50 leg 3 jobs of 2026-12-15 that ran this test, one on main and 49 on pull-request heads that held it (runs 49549057444 to 49585616112), and the test alone 651.8 to 716.5 s.
On a slow runner the package reached that `-timeout` inside this test: three cases failed as collateral as the deadline neared, and the case then running and the two after it never finished (run 49582773724, job 152680636316).
That runner's Postgres round trips under load had a 90th percentile of 3.7 ms, against 0.3 to 1.4 ms in the 50 jobs (`pg/roundtrips-postgres.tsv` of each job's `go-test-events-<job id>` artifact).
Its cases `group`, `staging`, `red` and `tree` took 983.1 s until then, 2.68 times the 366.4 s of their medians over the 50 jobs; at that rate the test's longest, 716.5 s, is 1,922 s.
That time is modelled, since the runner ended the test before its last cases ran.
Its `-timeout` follows the same rule as the Bun steps above: 1,922 x 1.15 = 2,210 s, 37 minutes.
The unit step's limit is that `-timeout` and the 10 minutes every leg gives go_legs.py's listing and the builds, 47, and the job's is 67, by the sum beside the job's `timeout-minutes`.
The other legs keep the 20-minute `-timeout`, the 30-minute step and the 52-minute job, so a hung test there still prints its dump as soon as before.
By the same rule each of the other changed legs needs far less than 20 minutes.
Leg 3's longest package, `cmd/dispatch-seed`, took 303 s on the slow runner: 348 s, 6 minutes.
Leg 6's tests, `cmd/dispatch` without this test, took 155 to 227 s whole in the leg 3 jobs of 2026-12-15 whose heads lacked it: 261 s, 5 minutes.
Leg 7's longest package took 85 to 375 s in the old leg 5 of runs 49556314839, 49559487974, 49560278571 and 49582773724, `internal/dispatch/mergebot` the longest: 431 s, 8 minutes.
The matrix's `include` sets leg 5's three values, and the four places that read them (the job's `timeout-minutes` and `JOB_TIMEOUT_MINUTES`, the unit step's `timeout-minutes` and its `--timeout`) take the leg's value or the default.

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
so the configured plan gives the unit a `--test_filter` that `bazel-shards plan` reads off the
source when it plans (`tools/bazelci/configurations/tagged.go#TaggedFilter`), and no test name
is spelled here.
A package of the unit with no test of the bare tag, or a file whose constraint names the tag in
any other shape, fails planning, so the step never runs a filter that matches every test.
