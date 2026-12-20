# Dispatch HTTP server

The `envoy-dispatch` Go binary serves the Dispatch dashboard and API.
People sign in through a configured Cognito pool, directly with Google, or through Identity-Aware Proxy.
Dispatch identifies people by lowercase email and makes the dashboard's GitHub reads as the GitHub App.
Dispatch keeps application state in Postgres.
The [`subcommands` table](subcommands.go) defines the subcommands and lists them when Dispatch refuses an unknown argument.
See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

## Required configuration

Each feature declares its settings in `cmd/dispatch/settings_<feature>.go`; [`settings.go`](settings.go) orders their rows into one table.
`envoy-dispatch settings` prints that table.
The site generates the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) from this output.

See [Credentials and scopes](../../../../docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md) for how Dispatch authenticates and authorizes callers.
For Google Cloud deployments, see [`envoy-infra:gcp:Dispatch`](../../infra/README.md#gcpdispatch).

## Server guides

Add a new guide as a page in `docs/site/src/content/docs/dispatch/server/` and link it below.
In a change that adds a setting, a route, a mounted path or a migration, `dispatch-readme-guard` refuses a README edit, so link the new page in a change of its own.

- [Credentials and scopes](../../../../docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md)

- [API errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

- [Backfills](../../../../docs/site/src/content/docs/dispatch/server/backfills.md)

- [Dispatch store and migrations](../../internal/dispatch/store/README.md)

- [Shared migration runner](../../internal/pgmigrate/doc.go) (`go doc ./internal/pgmigrate` from `packages/envoy`)

## The CI backfill

`envoy-dispatch ci-backfill` reads from GitHub the CI of each head whose CI record holds no row or is not whole, and publishes each object it reads on the CI lane, where the CI intake applies it.
It reads the head and the former heads of each open pull request, and the head of each pull request merged in the last 30 days.
It lists those heads once, when it starts, and skips a head that has become whole by the time it reaches it (`ci-backfill: head whole before read`).
It writes no table of the record, and keeps nothing between runs.
The server never runs it: run it as a Kubernetes Job from [`ci-backfill-job.yaml`](ci-backfill-job.yaml), whose `backoffLimit: 0` and `restartPolicy: Never` keep Kubernetes from starting it again.

Run it:

- once, at the deploy of the release that brings the CI record's repair step;

- again in full after an outage of the CI lane, a rollback of the webhook listener, a rollback of the listener's CI copies, or a roll forward after Dispatch's pin moved back past the release that brings the CI-lane intake;

- with `--statuses-only` after a recorded lane gap, as the gap's alert says: it then reads only the status list of each open pull request's current head whose record holds no row or is not whole.

Run one backfill at a time, and start none within 60 minutes of the previous run's last call, which its last line names (`last call`).

### The window

`--hours HH-HH` limits the run to those UTC hours of each day, from the first up to the second: `00-06` sends from 00:00 to 05:59, and `22-04` wraps past midnight.
Outside the window the run sends no request, and it goes on when the window next opens.
Without `--hours` it sends in every hour.
Choose the hours in which the installations' own steady use is lowest, so the reading below, and with it the share left to the backfill, is small.

### The readings and the allowance

`--steady-hour <owner>=<core_used>` is required once for each installation whose heads the run reads.
Its value is the largest `core_used` of the installation's last rate reading before each reset, among those whose reset falls between the window's start and 60 minutes after its end, on any of the last 7 days.
Read those readings in Cloud Logging, over the last 7 days, with this query:

```
jsonPayload.msg="github_rate_reading" AND jsonPayload.program="dispatch" AND jsonPayload.owner="<owner>" AND jsonPayload.before_reset=true
```

Take the largest `jsonPayload.core_used` among the lines whose `jsonPayload.core_reset` falls between the window's start and 60 minutes after its end, on any day; without `--hours`, the largest of all of them.

At its start the command reads each installation's limit, the `X-RateLimit-Limit` of `GET /rate_limit`, and computes the installation's allowance: 40 % of the limit less the reading.
It refuses an installation whose allowance is zero or less, naming the reading and the limit, and reads the others.
It keeps its own calls of each installation within the allowance in any 60 minutes, at most one a second.
It waits for the reset while GitHub's remaining count is at or under 60 % of the limit.
It stops an installation whose answer carries no `X-RateLimit-Limit` or `X-RateLimit-Remaining`, with `ci-backfill: <owner>: GitHub's answer carried no X-RateLimit-<name>`.
Every request it sends carries `User-Agent: envoy-dispatch-ci-backfill`, and Dispatch's rate counter counts its calls under the caller kind `ci_backfill`.

### The last line

Once the CI intake has applied every answer the run published, the command reads each head again and prints its last line:

```
ci-backfill: started <RFC 3339>, last call <RFC 3339>, <n> heads read, <s> heads whole before read, <m> objects published, <c> GitHub calls, <w> heads still not whole, <r> heads whose only gaps are suites running now, <k> heads GitHub holds no CI for, <u> status contexts the list did not reach, <p> heads whose status list stopped at 10 pages; window <window>; <owner>: reading <core_used>, limit <limit>, allowance <allowance>
```

`<c>` leaves out `GET /rate_limit`, which GitHub does not count.
A head whose only gaps are suites running now counts in `<r>` and not in `<w>`: CI that started after the run read the head is still running.
The status list is read until every context the record holds at the head has been seen, or to its end where it holds none, and at most 10 pages: `<u>` counts the held contexts it did not reach, and `<p>` the heads whose list it stopped at 10 pages.
An installation that was refused or stopped is marked so after its allowance, with the number of its heads the run did not read, and the command then exits 1.

## Sections that moved

Each heading from here to "Build and run" is a section this README held, at the level and in the order it had here, so an old link to that section still lands here; its link points at the section's new home.

## [Webhook redelivery](../../../../docs/site/src/content/docs/dispatch/server/webhook-redelivery.md)

## [Closing stale pull requests](../../../../docs/site/src/content/docs/dispatch/server/closing-stale-pull-requests.md)

## [Merge window](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md)

### [The `merge-window` check run](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md#the-merge-window-check-run)

### [The one removal of a queue's tail](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md#the-one-removal-of-a-queues-tail)

### [The decision journal](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md#the-decision-journal)

## [Merge-group cancel](../../../../docs/site/src/content/docs/dispatch/server/merge-group-cancel.md)

## [CI reconcile](../../../../docs/site/src/content/docs/dispatch/server/ci-reconcile.md)

## [Moving uploaded files to the bucket](../../../../docs/site/src/content/docs/dispatch/server/moving-uploaded-files.md)

## [Identity](../../../../docs/site/src/content/docs/dispatch/server/identity.md)

## [Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md)

## [A large test database](../../../../docs/site/src/content/docs/dispatch/server/large-test-database.md)

### [Expert press corpus](../../../../docs/site/src/content/docs/dispatch/server/large-test-database.md#expert-press-corpus)

## [Running locally](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md)

### [Profiling](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md#profiling)

## [The live socket behind a proxy](../../../../docs/site/src/content/docs/dispatch/server/live-socket-behind-a-proxy.md)

## [Checking a deploy](../../../../docs/site/src/content/docs/dispatch/server/checking-a-deploy.md)

## [Running more than one process](../../../../docs/site/src/content/docs/dispatch/server/processes.md#running-more-than-one-process)

### [Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once)

## [Background loops](../../../../docs/site/src/content/docs/dispatch/server/background-loops.md)

### [The Legion state intake](../../internal/dispatch/legion/intake.go)

The intake is `legion.Intake`.

## [Database migrations](../../internal/pgmigrate/doc.go)

The runner's rules are `pgmigrate`'s documentation, and each migration's note is in its own header under [`store/migrations`](../../internal/dispatch/store/migrations).

### [Giving a project to another owner](../../../../docs/site/src/content/docs/dispatch/server/project-ownership.md)

### [The records of a project's issues, for a reader outside Dispatch](../../../../docs/site/src/content/docs/dispatch/server/project-ownership.md#the-records-of-a-projects-issues-for-a-reader-outside-dispatch)

### Pre-deploy census

Dispatch has no pre-deploy migration census; [Migration guardrails](../../internal/dispatch/store/README.md#migration-guardrails) says what checks a migration.

### [Migration guardrails](../../internal/dispatch/store/README.md#migration-guardrails)

### [The node and tuple store census](../../../../docs/site/src/content/docs/dispatch/server/store-census.md)

### [Backfilling the node and tuple store](../../../../docs/site/src/content/docs/dispatch/server/backfills.md#backfilling-the-node-and-tuple-store)

### [Adding a lens kind](../../../../docs/site/src/content/docs/dispatch/server/adding-a-lens-kind.md)

### [Converting a pre-mortem](../../../../docs/site/src/content/docs/dispatch/server/converting-a-pre-mortem.md)

### [The type migrations of the block schema](../../internal/dispatch/store/migrations/20261109051232_graph_supertags.up.sql)

Each later type migration's header names its own change.

### [The view over the store](../../internal/dispatch/store/migrations/20261109215947_graph_edges_tuples.up.sql)

## [Stored-order check](../../../../docs/site/src/content/docs/dispatch/server/stored-order-check.md)

## [Reference graph](../../../../docs/site/src/content/docs/dispatch/server/reference-graph.md)

## [Search](../../../../docs/site/src/content/docs/dispatch/server/search.md)

## [Answering a question](../../../../docs/site/src/content/docs/dispatch/server/answering-a-question.md)

## [Rewrite and Define](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md)

### [Define completion and recovery](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md#define-completion-and-recovery)

### [One pacer per deployment](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md#one-pacer-per-deployment)

### [The stand-in model](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md#the-stand-in-model)

### [The test models](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md#the-test-models)

## [Identifier warnings](../../../../docs/site/src/content/docs/dispatch/server/identifier-warnings.md)

## [Keyed writes](../../../../docs/site/src/content/docs/dispatch/server/keyed-writes.md)

## [Access log](../../../../docs/site/src/content/docs/dispatch/server/access-log.md)

## [Handler error lines](../../../../docs/site/src/content/docs/dispatch/server/access-log.md#handler-error-lines)

## [Reads at a past time](../../../../docs/site/src/content/docs/dispatch/server/reads-at-a-past-time.md)

## [Dispatch topics](../../../../docs/site/src/content/docs/dispatch/server/topics.md)

## [Document edit operations](../../../../docs/site/src/content/docs/dispatch/server/document-edit-operations.md)

## [Element weights](../../../../docs/site/src/content/docs/dispatch/server/element-weights.md)

## [Input errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

Every code is declared in [`apicode/codes.go`](../../internal/dispatch/api/apicode/codes.go), and a code that needs more than its name has a doc comment there.

## [Document errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

Every code is declared in [`apicode/codes.go`](../../internal/dispatch/api/apicode/codes.go), and a code that needs more than its name has a doc comment there.

### [A block of a document whose block index is owed](../../internal/dispatch/api/apicode/codes.go)

The doc comment of `BlockIndexOwed` holds these answers.

## [Comment errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

Every code is declared in [`apicode/codes.go`](../../internal/dispatch/api/apicode/codes.go), and a code that needs more than its name has a doc comment there.

## Build and run

```sh
cd packages/envoy
go build -o envoy-dispatch ./cmd/dispatch
./envoy-dispatch settings
```

The image builds the server the same way, with `-X main.buildCommit=<commit>` among its `-ldflags` ([`docker/Dockerfile`](../../docker/Dockerfile)), and Bazel builds it as `//packages/envoy/cmd/dispatch:dispatch`.
`envoy-dispatch settings` prints each setting and when it is required; `DATABASE_URL` is the one setting required without condition: the server and every subcommand that opens the database need it.
With no argument the binary serves.

```sh
bun run dispatch:local
```

Run at the repository root, it builds the web app and this server from the tree, starts Postgres with `packages/envoy/scripts/dev-postgres.sh` unless `DATABASE_URL` is set (it must name a database on this machine, and any other is refused), empties and seeds that database, and prints the URL that opens the dashboard signed in ([Running locally](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md)).
To run the server on a database that keeps what you put in it, follow [Running it on your machine](https://cybermonklabs.github.io/legion/dispatch/running-dispatch/#running-it-on-your-machine), which runs `go -C packages/envoy run ./cmd/dispatch` with the settings a local server needs.

## Tests

```sh
cd packages/envoy
export DISPATCH_TEST_DATABASE_URL='postgres://postgres:dispatch@127.0.0.1:55432/dispatch?sslmode=disable'
go test -timeout 20m ./internal/dispatch/api
go test -timeout 20m $(go list ./internal/dispatch/... ./cmd/dispatch/... | grep -v '/internal/dispatch/api$')
go vet ./...
```

Run `internal/dispatch/api` separately with a 20-minute deadline, as the [Go testing guide](../../../../docs/testing/gos-package-deadline.md) recommends.

`./scripts/dev-postgres.sh` prints the database URL to set ([Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md)).
To run one API test, use `go test -run '^TestName$' ./internal/dispatch/api` with the test's name.
`TestTheHistoricalApprovalReadKeepsItsAnswer` checks approval membership, versions and turn across cuts, including a later legacy writer that removes secondary membership.
`TestTheHistoricalApprovalReadReadsOnlyMatchingAsks` measures shared blocks and event rows per call while unrelated approval histories grow.

The pg_textsearch boot tests in `pg_textsearch_boot_test.go` use databases made from `template0`, so an inherited extension cannot hide a missing migration.
Set `DISPATCH_TEST_DATABASE_URL` to a PostgreSQL 18 server with pgvector and preloaded pg_textsearch, using a superuser test login.
Outside CI, the creation proof skips for a non-superuser because pg_textsearch is untrusted.
On GitHub Actions (`GITHUB_ACTIONS=true`), it fails instead because CI must provide a superuser test login.
Set `DISPATCH_TEST_NO_TEXTSEARCH_DATABASE_URL` to a separate PostgreSQL 18 server with pgvector but no pg_textsearch extension files.
Set `DISPATCH_TEST_TEXTSEARCH_NOT_PRELOADED_DATABASE_URL` to a separate server with pgvector and pg_textsearch files, but without its library preloaded.
Both failure fixtures need superuser test logins.
Run these named checks from `packages/envoy`:

```sh
go test -count=1 -v -run '^(TestABootCreatesPgTextsearchInADatabaseMadeFromTemplate0|TestABootOnAServerThatCannotLoadPgTextsearchSaysWhatItNeeds)$' ./cmd/dispatch
```

The commands above do not run the opt-in memory, multiprocess and two-build suites.
Use those suites for claims about real servers running together on one database.
Each needs `DISPATCH_TEST_DATABASE_URL`.

```sh
go test -tags memory -count=1 -timeout 60m ./cmd/dispatch        # resident memory of real servers
go test -tags multiprocess -count=1 -timeout 30m ./cmd/dispatch  # two servers, one database
bash scripts/build-dispatch-build.sh --previous-release --out "$TMPDIR/dispatch-previous"
bash scripts/build-dispatch-build.sh --commit edb69e0d7588ec037847182e74a04a343a0664c9 --out "$TMPDIR/dispatch-first-rollout"
bash scripts/build-dispatch-build.sh --commit 4cf2bd80d2bb68ead8850588867fa1cc707a0461 --out "$TMPDIR/dispatch-rank-first"
DISPATCH_PREVIOUS_BUILD="$TMPDIR/dispatch-previous" DISPATCH_FIRST_ROLLOUT_BUILD="$TMPDIR/dispatch-first-rollout" \
  DISPATCH_RANK_FIRST_BUILD="$TMPDIR/dispatch-rank-first" \
  go test -tags twobuild -count=1 -timeout 30m ./cmd/dispatch   # this build beside earlier ones
```

[Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) says what the two-build test runs and why it needs the first-rollout build.

The forward-repair rows also accept image directories through optional `DISPATCH_SERVED_BUILD`, `DISPATCH_FAILED_BUILD`, `DISPATCH_REPAIR_BUILD` and `DISPATCH_BROKER_BUILD` (R/F/N/B).
Unset overrides keep R on `DISPATCH_PREVIOUS_BUILD` and build F/N/B from this checkout.
The source fallback stamps F with this checkout's actual commit and leaves N unstamped, so their `server_processes.commit` values differ even though both run this source.
R's build is resolved first: with neither `DISPATCH_SERVED_BUILD` nor `DISPATCH_PREVIOUS_BUILD` set, the transition skips before reading Git metadata.
Each Dispatch input with a `DIGEST` must report its `COMMIT` through `/healthz` once healthy.
To extract an immutable image without running it, use crane (with jq) or Docker:

```sh
bash scripts/extract-envoy-image.sh --image '<registry>/<image>@sha256:<64-hex-digest>' --out "$TMPDIR/dispatch-served"
```

Repeat for F/N/B with their image digests and output directories.
Roles with the same digest may share one extracted directory.
Then run:

```sh
DISPATCH_SERVED_BUILD="$TMPDIR/dispatch-served" DISPATCH_FAILED_BUILD="$TMPDIR/dispatch-failed" \
DISPATCH_REPAIR_BUILD="$TMPDIR/dispatch-repair" DISPATCH_BROKER_BUILD="$TMPDIR/dispatch-broker" \
DISPATCH_FORWARD_REPAIR_EVIDENCE="$TMPDIR/forward-repair.json" \
  go test -tags twobuild -count=1 -timeout 30m -run '^TestForwardRepair' ./cmd/dispatch
```

Setting `DISPATCH_FORWARD_REPAIR_EVIDENCE` requires a nonempty SHA256 `DIGEST` for every input before any process starts; source-build CI leaves it unset.
Before validating the checkout or builds, the transition removes an existing regular evidence output and checks that its parent directory is usable.
An empty path, an unusable parent or a nonregular output fails the test.
A successful transition atomically writes JSON with all four input commits and digests, the actual checkout commit, migrations, surviving data, auth refusals and cumulative publication counts.
Optional `DISPATCH_HARNESS_COMMIT` is only an expectation: it must equal this checkout's `git rev-parse HEAD`.

One `basebuild` test runs in CI: `//packages/envoy/cmd/dispatch:dispatch_basebuild_test` runs `TestNoReadReachesTheDecisionsDocument` (`document_gone_test.go`) against the build of commit `62110c253b58ea2c852b60b85a7cd371f4951eac` (`BASE_COMMIT` of `packages/envoy/scripts/dispatch-build-pins.txt`), which it prepares with `dispatch-build-prepare.sh` and links at `$TMPDIR/base-dispatch`, where `baseRelease` reads it.
No other `basebuild` test runs in CI.

`TestTwoBuildsPassMessagesBothWays` observes complete `delivery-events` binding decisions in each restarted process's own output rather than treating a quiet interval as an attempt.
For the restarted current build, it checks ownership after the first decision and again after the same intake hold's recorded expiry advances by a whole hold length (`intakeHoldTTL` in the [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)) and a fresh decision follows.
A forbidden bind or changed consumer binding ends the wait for the original ownership assertion to reject.
After each hand-over, the test drains the durable through its consumer and stream acknowledgement floors.
It requires no eligible partial pull-request rows after the previous build boots and after either drain: the fake lists no App installations and leaves its deploy pull requests unlabelled, so reconcile's counted producer has no partial row to fetch, without disabling reconcile.
The handling snapshot follows the restarted previous build's terminal decision and the second drain.
These boundaries cover the observed attempts and published messages, not every future poll of a process left running.
A previous build before holds (before `legion-envoy-v30.21.0`) polls the delivery durables' settings while it stands by, logging each pass under the durable's consumer lease; the test compares the bus settings after two such polls of each durable.
A previous build that holds the intake's hold polls nothing, and the test compares the settings after each restart only.

### Restoring legacy approvals

`TestTheRestoreCarriesOrSupersedesTheApprovalOfBothDocuments` runs under `basebuild`.
Its fixed comparison baseline is `db3dc1a40c24cf7cae401d611683e515de2ca8ad`.
Its required legacy fixture producer is the distinct commit `e0bf5265e3e2287d5370c810804873390272ed94`.
There is no producer fallback.
Build each historical binary from its own public source archive and stamp it with its full commit.
Use Bash from `packages/envoy`, with `TMPDIR` outside the checkout:

```bash
(
  set -e
  set -o pipefail
  export BASELINE_SHA=db3dc1a40c24cf7cae401d611683e515de2ca8ad
  export RESTORE_PRODUCER_SHA=e0bf5265e3e2287d5370c810804873390272ed94
  HEAD_SHA=$(git rev-parse HEAD)
  export HEAD_SHA
  export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?run-owned test Postgres server}"
  export EVIDENCE_DIR="${TMPDIR:?}/restore-evidence"
  source=$(mktemp -d "$TMPDIR/restore-source.XXXXXX")
  trap 'rm -rf -- "$source"' EXIT
  for role in baseline restore-producer; do
    if [ "$role" = baseline ]; then
      sha=$BASELINE_SHA; binary=base-dispatch
    else
      sha=$RESTORE_PRODUCER_SHA; binary=restore-producer-dispatch
    fi
    mkdir "$source/$role"
    git -C ../.. archive --format=tar "$sha" > "$source/$role.tar"
    tar -xf "$source/$role.tar" -C "$source/$role"
    (cd "$source/$role/packages/envoy" && GOWORK="$source/$role/go.work" GOTOOLCHAIN=auto \
      go build -tags testhooks -ldflags "-X main.buildCommit=$sha" -o "$TMPDIR/$binary" ./cmd/dispatch)
  done
  name=TestTheRestoreCarriesOrSupersedesTheApprovalOfBothDocuments
  mkdir -p "$EVIDENCE_DIR"
  log="$EVIDENCE_DIR/native.log"
  go test -tags basebuild -timeout 30m ./cmd/dispatch -run "^${name}$" -count=1 -v 2>&1 | tee "$log" &&
    grep -q "^--- PASS: ${name} " "$log" &&
    ! grep -q -- '--- SKIP' "$log"
)
```

Build failures stop the subshell without closing the interactive parent shell.
The subshell removes only its own temporary source directory, including both archives, on success or failure.
It retains the binaries, log and evidence.
All three pass conditions must hold:

- `go test` exits 0, with `pipefail` preserving failures through `tee`, including a failed teardown.

- The log contains the exact test's own `--- PASS:` line.

- The log contains no `--- SKIP` line.

The test creates every legacy fixture independently through the producer's real HTTP routes on a fresh `storetest.Empty` database.
It checks the producer's health and build announcement against `RESTORE_PRODUCER_SHA`.
It waits for SIGTERM, process exit and zero live registrations before any head migration or restore.
Missing inputs, incorrect identities and unreadable binary stamps fail with `could not run:` and never skip.

Unlike ordinary named-build comparisons, this restore test permits recorded source changes and `HEAD_SHA=BASELINE_SHA` for baseline-red.
It requires the actual checkout's HEAD to equal `HEAD_SHA` and refuses `ENVOY_TEST_GO_OVERLAY`.
It records the exact patch from `git -c core.quotePath=true diff --binary --full-index --no-ext-diff --no-textconv "$HEAD_SHA" --`.
It keeps even an empty patch, with its SHA-256, and records each untracked source path and content digest.
Source snapshots before and after the build and run must agree, including after a failure.
Other named-build comparisons still require distinct commits and strict clean source.

The tested head retains `headBuildStamp` (`1150115011501150115011501150115011501150`), separate from its source commit.
The restore commands and head server use that same recorded binary.
The existing per-test evidence directory retains `manifest.json`, source patches and raw health answers on every outcome.
The manifest includes raw producer announcement evidence and the actual binary stamps read from Go build information.
Baseline and producer entries include their committed source-archive digests.
The `tested_head` entry instead identifies the actual source commit, recorded changes and tested binary.
Without `EVIDENCE_DIR`, the verbose Go log retains the manifest and tracked patch bytes.
Without a persistent patch file, `source_patch_file` is explicitly empty.
The log prints the full tracked patch before building, and prints it again only when the bytes change.

### Standalone version readers

`TestStandaloneVersionReadersRefuseStoredFiles` is a native, per-change Go test under `basebuild`.
It needs a clean committed checkout, the root Bun dependencies, Go, Bun, Python 3, Bash, Git, curl and jq.
Set `DISPATCH_TEST_DATABASE_URL`, or `LEGION_TEST_PG_DSN` as its fallback, to a disposable test Postgres server with the migration prerequisites in [Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md).
A missing database or runtime fails the test; it never skips.

```sh
cd packages/envoy
go test -tags basebuild -timeout 45m ./cmd/dispatch -run '^TestStandaloneVersionReadersRefuseStoredFiles$' -count=1 -v
```

The test builds this checkout's Dispatch with `cmdtest.BuildStamped`, using its actual commit, and builds `./loadtest` with `cmdtest.BuildCommand`.
It starts the real server with `startDispatchProcessWith` on a run-owned `storetest.Open` database.
The four projects are `SFJ` (`json-file`), `SFZ` (`json-empty`), `SFB` (`bytes`) and `SFE` (`empty-markdown`).
One recorded SQL setup gives the first three specs their historical byte-backed version 1 rows.
The real upload route writes `data.json`, and the create and edit routes write the genuinely empty Markdown version 1 and all four Markdown version 2s.
Before a reader runs, the test checks each version's content headers and exact stored bytes or Markdown.
Database-clock boundaries and version events visible on the global and per-issue feeds define the replay and count windows; no fixed sleep defines them.

Each of the five arms, `head`, `census`, `replay`, `export` and `count`, runs these same 23 named cases:

| Reader | Original case names | Cases that lose their refusal in that reader's control |
| --- | --- | --- |
| `census` | `json-file`, `json-empty`, `bytes`, `empty-markdown`, `version-2`, `guard` | `json-file`, `json-empty`, `bytes`, `guard` (4) |
| `replay` | `json-file`, `json-empty`, `bytes`, `empty-markdown`, `version-2` | `json-file`, `json-empty`, `bytes` (3) |
| `export` | `json-file`, `json-empty`, `bytes`, `data-json`, `empty-markdown`, `version-2`, `near-copy`, `near-copy-empty` | `json-file`, `json-empty`, `bytes`, `data-json`, `near-copy` (5) |
| `count` | `json-file`, `json-empty`, `bytes`, `empty-markdown` | `json-file`, `json-empty`, `bytes` (3) |

`version-2` checks all four projects, rather than a representative one.
The readers are the production document census with `--fetch-only` and `--check-no-stored-text`, compiled `loadgen replay-fetch`, the export library's `markdown` and `near-copy-replay.sh`, and a copy of coordination `count.py` beside its `window.json`.
This document census is unrelated to the removed pre-deploy migration census or the [graph-store census](../../../../docs/site/src/content/docs/dispatch/server/store-census.md).
Every reader gets a private HOME and temporary directory, this server's URL and a run-generated bearer file, with none of the caller's Dispatch configuration or other credentials.

Each control removes only its reader's original attachment branch in an isolated source copy.
The replay control builds that copy through a Go overlay; no control edits the checkout or the server's sources.
A control must both fail the original assertion and show its reader-specific wrong output: accepted JSON text or empty text, a contaminated census guard, a leaked near-copy version, or the reader's own decoder failure.
The count PDF fault is `UnicodeDecodeError` inside `json.load(r)`, not a required `JSONDecodeError`.
An unexpected pass, an import or build failure, a missing case and an unrelated nonzero exit each fail the test.
Every other original case must still pass in each control arm.

The existing `EVIDENCE_DIR` convention keeps a directory of the test's own with per-case mappings, source and binary digests, isolated fault sources, raw HTTP answers, process arguments, statuses, output and reader-created files.
Without it, the verbose Go log keeps those evidence bytes as base64.
The generated bearer and credential headers are removed from retained evidence; private HOME, temporary directories and the bearer file are never retained.
Reader commands wait for their exact children, and the Dispatch harness kills and waits for its exact server child before storetest closes and drops the database, including after a failure.
