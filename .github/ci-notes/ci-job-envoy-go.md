# Notes for the envoy-go legs' steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`, the five native unit legs that
`.github/workflows/ci.yaml#envoy-go-legs` calls.
The `# why:` lines that point here name the sections below that hold the derivations of those steps.
A value's own arithmetic stays beside the value.

## Why the native legs remain

`envoy-go-legs` retains five native unit legs until their tests are ported to Bazel.
Every admitted call runs all five; the display name stays `envoy-go`, so existing check readers still find `envoy-go / envoy-go (leg N)`.
A dispatch names the caller by its id, `envoy-go-legs`.

Bazel targets whose every test these legs or the retained race-docs legs already run carry `native-envoy-go`.
No route selects those targets.
A target that also runs tests skipped by the native command, or runs a different build such as race or `-l`, is not excluded; overlapping tests can run twice until the port finishes.
The change removing a native caller removes the matching targets' tag at the same time.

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
Every other Envoy test the workflow's other jobs ran is a Bazel target, which a test leg of ci.yaml
runs wherever a change reaches it.

On a pull request, `.github/workflows/ci-job-envoy-go.yaml` also skips
`TestACalloutStormAfterAServerRestartAdmitsEveryConnection`; the native leg runs it on other events.
`packages/envoy/internal/cipher/natscallout/BUILD.bazel` runs its race build in the separate
`natscallout_storm_race_test`, while `natscallout_test` skips it. That target carries no `slow`
tag (`.github/ci/test-times.json` has no row for it, and `slow` needs a row above 600 s), so a
test leg of ci.yaml runs it on a pull request whose change reaches it, as on every merge group
and daily run. On a pull request, then, the race build of that target runs the storm that the
native leg skips.

The native command's anchored `--skip` leaves the following rows out of the unit legs:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  a `go_test_part` runs both, the first with `--check`;

- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which run as the targets
  `cipher_backend_count_test` and its api twin
  ([What the backend count counts](#what-the-backend-count-counts));

- the rows whose bound is on time, which run as targets of their own (each package's
  `go_test_part` of its alone rows);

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

## Why legs 5 and 6 install Bun and the workspace

`cmd/dispatch` runs in legs 5 and 6 (`.github/go-legs.yaml`), a group of its tests each.
Leg 5's `TestMergeBotStagingRuntime` proves the merge bot with the real server, worker, checker and CLI, and its cases `group` and `tell` read the result through the real `dispatch` command: `dispatch merge-bot-staging` and `dispatch read` against the server the case started.
The harness (`packages/envoy/cmd/dispatch/merge_bot_runtime_harness_test.go`, `cli`) runs `packages/envoy-client/bin/dispatch.ts` under the `bun` it finds on `PATH`, so the command, its imports and the Bun that runs it are part of what the two cases prove.
Leg 6's group runs the package's other tests that start the dispatch command, or a script, under Bun: among them `deploys_e2e_test.go`, `served_addresses_e2e_test.go`, the two-build CLI cases and the standalone version readers.
So both legs install the pinned Bun through `.github/actions/setup-bun` and the workspace's packages with `bun install --frozen-lockfile --ignore-scripts`, the install every other Go job that runs a TypeScript program takes.
The other legs run no Bun and skip both steps; a change that moves `cmd/dispatch`, or a group of it, to another leg moves their `if:` with it.

The two steps' limits follow `.github/ci-notes/dispatch-browser.md`'s rule, a step's measured maximum and 15 per cent, rounded up to whole minutes and at least 2.
Setup-bun's maximum is 218 s, the download during the GitHub release CDN outage of 2026-11-08 that file records: 218 x 1.15 = 251 s, 5 minutes.
`bun install`'s is the 52 s that file's census of the shard job records: 52 x 1.15 = 60 s, 2 minutes by the floor.

## Why leg 5 has a longer timeout

Leg 5 runs `TestMergeBotStagingRuntime` alone, group 1 of `.github/go-legs/packages/envoy/cmd/dispatch.yaml`.
The test is not parallel (the whole-process proof runs serially under the four-CPU test budget, its comment says), and its cases run one after another.
Whole, in the old leg 3, the package reached the unit legs' 20-minute `-timeout` inside this test's `land` case, and every later case and the package's parallel tests then failed or never finished (run 49515991473, job 152444419686).
In ten build Jobs at slice 3's heads (INFRA-7964), the test alone took 1,405 to 1,676 s.
Its `-timeout` follows the same rule as the Bun steps above: 1,676 x 1.15 = 1,927 s, 33 minutes.
The unit step's limit is that `-timeout` and the 10 minutes every leg gives go_legs.py's listing and the builds, 43, and the job's is 63, by the sum beside the job's `timeout-minutes`.
The other legs keep the 20-minute `-timeout`, the 30-minute step and the 52-minute job, so a hung test there still prints its dump as soon as before.
The matrix's `include` sets leg 5's three values, and each of the three places reads its leg's value or the default.

## What the backend count counts

Each named test runs once on each store the registry holds, as its subtest of that store (`aws`,
`gcp`, `memory`), and each store's rows run that store's own code: the store forms against the GCP
fake, the in-process AWS store and a memory secrets file (`onEachStore`), and the use chain against
a broker whose settings name each store, each row that runs the command reading the injection line
that names its store's kind (`source.withSettings`), all in `./cmd/cipher/`; and
`GET /v1/settings` answering each store's own fields beside the Google exchange audience, in
`./internal/cipher/api/`.
The two targets run only those tests, and each runs its count after its tests pass, as its `check`
(bazel/go/defs.bzl): packages/envoy/scripts/backend-count-check.sh converts the target's own log
and runs `packages/envoy/scripts/backend-count.sh --report` over it, which counts the passes of
each test on every store the registry's files name, so a test whose half on one store was skipped
or removed, or that lives in neither package, reads 0 there and fails the target, as the
verification's check c8 requires.

## What the database skip counter tests

The unit legs use the skip counter for the module's database-backed packages.
The Bazel target `//packages/envoy/scripts:database_skips_test` runs its harness,
`packages/envoy/scripts/database-skips.test.sh`, in a test leg of ci.yaml.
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

## What the natslive targets run

internal/testnats runs its server in the test process, so its untagged tests, which a unit leg of envoy-go-legs runs, start no container.
The natslive targets run each package's tagged tests, `internal/testnats`'s among them, including the two-image matrix that proves a rendered authorization on nats:2.15.1 (testnats.Image) and on testnats.HubImage (nats-server 2.15.3, the clustered hub's), which an in-process server cannot reproduce.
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
no holder of another project's role; and the relay socket's rows, most of the time,
run two edge listeners and the real broker with 30 s tokens, and carry frames and
receipts, refuse other sessions' subjects, and close the socket at a token's expiry,
a revoke, a Reset, a person's removal, a changed answer and an unreachable broker.
Each package runs only the tests its tag adds: `-tags natslive ./pkg` would re-run
the package's untagged tests, which already run elsewhere - natsgrant in a unit leg,
internal/bus and cmd/listener in their race targets, and internal/cipher/natscallout and
internal/testnats in both -
so each package's natslive target is a `go_tagged_test` (bazel/go/defs.bzl), whose wrapper runs
`//tools/bazelci/cmd/tagged-tests` over the package's test files when the test runs and hands the
inner test the names it reads off the source
(`tools/bazelci/cmd/tagged-tests/tagged.go#TaggedFilter`), and no test name is spelled here.
A package with no test of the bare tag, or a file whose constraint names the tag in any other
shape, fails the target, so it never runs a filter that matches every test.
