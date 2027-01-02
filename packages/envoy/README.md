# envoy

The module `github.com/sjawhar/envoy` in `packages/envoy` holds the transport, the Dispatch server and the secrets broker.
The module `github.com/sjawhar/envoy/infra` in `packages/envoy/infra` holds the Pulumi components that deploy them.
`ARCHITECTURE.md` holds the components, their dependency rules and their architecture notes, and `AGENTS.md` holds the local checks and the traps of a change here.

## The programs that ship

| Program | Built from | Shipped in |
| --- | --- | --- |
| `envoy-listener` | [`cmd/listener`](cmd/listener/README.md#run-model) | the Envoy image, and the `legion-envoy-<arch>` archives of each `legion-envoy-v` release |
| `envoy-role-service` | `cmd/role-service` | the Envoy image |
| `envoy-probe` | `cmd/envoy-probe` | the Envoy image |
| `envoy-admin` | `cmd/envoy-admin` ([session mail](deploy/session-mail.md)) | the Envoy image |
| `envoy-follow` | `cmd/envoy-follow` ([for a program's developer](../../docs/site/src/content/docs/dispatch/follow-from-a-program.md)) | the Envoy image, and the `envoy-follow` archives of each `legion-envoy-v` release |
| `envoy-dispatch` | `cmd/dispatch` | the Envoy image |
| `envoy-broker` | `cmd/cipherd` | the Envoy image |
| `agent-secrets` | `cmd/cipher` | the Envoy image, and the `agent-secrets` archives of each `legion-envoy-v` release |
| `agent-secrets-helper` | `cmd/cipher-helper` | the Linux `agent-secrets` archives of each `legion-envoy-v` release |
| `event-jobs` | `cmd/event-jobs` | the Envoy image and the proof collector's image |
| `envoy-audit-reader` | `cmd/audit-reader` ([its guide](cmd/audit-reader/README.md)) | the Envoy image |
| `envoy-catchup` | `cmd/catchup` | the Envoy image |
| `envoy-fanout` | `cmd/fanout` ([its guide](cmd/fanout/README.md)) | the Envoy image |
| `envoy-merge-bot-fault-proxy` | `cmd/merge-bot-fault-proxy` (the fault proxy of the merge bot's rehearsal; its package comment has its flags, switches and log) | the Envoy image |
| `envoy-merge-window` | `cmd/merge-window` | the merge window's image |
| `envoy-infra` and `pulumi-resource-envoy-infra` | `infra/cmd/envoy-infra` and `infra/cmd/pulumi-resource-envoy-infra` | the archives of each `envoy-infra-v` release, from `.github/workflows/release-envoy-infra.yaml` |

`.github/workflows/release.yaml` builds the Envoy image and release archives. `.github/workflows/release-envoy-listener.yaml` publishes and attests them.
Development, test and operator tools also live in these modules, but are not deployment programs.
Bazel uses `cmd/spec-check` and `cmd/architecture-check` to check the repository's spec files and architecture notes.

## Development

Run the Go commands from `packages/envoy`:

```bash
go build ./cmd/dispatch ./cmd/listener
go test $(scripts/nats-server-stamp.sh) -tags testhooks -timeout 20m ./...
go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^TestName$' ./internal/bus/
gofmt -l .
go vet -tags testhooks ./...
go vet ./...
bazel test //packages/envoy/checks/subject-order:all
```

The tests that run the query files of `docs/queries`, those of `linequery` among them, use the DuckDB command-line program that `bazel/tools/pins.yaml` pins in its `duckdb` row (`duckdb-aarch64` on arm64).
Set `DUCKDB` to that program's absolute path, or `go test ./...` fails there: such a test never skips.
Take the program from the row's `primary` tarball and check its sha256 against the row's `digest`; under Bazel, `//bazel/tools:duckdb` declares the same file and the test's env sets `DUCKDB`.

The API tests live in `internal/dispatch/api/tests/<subject>`, with one test program per subject.
Use the package and timeout described in `AGENTS.md` when running an API test directly.

Run the module's tests with `-tags testhooks`:
a run without the tag leaves out the tests in files constrained by `testhooks`, and still prints `ok`.
The untagged `go vet ./...` checks the build that production runs.

Bazel runs `go vet`'s passes beside each compile of a package in this module (`//bazel/go:nogo`).
The package's result includes its declared files even if the build leaves them out.
`//packages/envoy:go_vet_linux` fails on `go vet`'s findings with no tag, as production is built, and under the Linux tag sets, and `//packages/envoy:go_vet_linux_tag_sets` checks those sets against the source build constraints.

`./...` here does not build `infra/`, a Go module of its own that imports packages of this
one (`internal/bus` and `internal/contracts` among them): after a change to one of them,
vet `infra/` too.

The Postgres-backed tests read `DISPATCH_TEST_DATABASE_URL` (Dispatch) and `BROKER_TEST_DATABASE_URL` (the secrets broker).
Without them most of those tests skip, and `go test` still prints `ok`.
`scripts/dev-postgres.sh` starts a pgvector Postgres that allows 10 prepared transactions (`-c max_prepared_transactions=10`), which the event horizon's tests need, and prints its URL; it refuses to reuse a `dispatch-pg` whose server allows fewer, with the commands that move its databases to a new container (`docs/site/src/content/docs/dispatch/server/local-postgres.md` at the repository root).
`scripts/database-skips.sh` (`scripts/README.md`) reads one package's `go test -json` report and fails on any skip its table does not expect.

`TestListShortRuleModel` in `internal/catchup/mailrules` searches every order of a few small cases of the list rules.
`ENVOY_LIST_RULE_MODEL=full go test -tags testhooks -timeout 0 -run '^TestListShortRuleModel$/^<row>$' ./internal/catchup/mailrules` searches a wider case; the longest ones take hours and tens of gigabytes.
`ENVOY_LIST_RULE_STATES` raises its limit of 6,000,000 states.
`ENVOY_LIST_RULE_MIRROR=check` also compares each state with its mirror image, in which the two programs have changed places, and `off` counts both.

Build tags select suites that `go test ./...` does not build, including `natslive`, `smoke`, `multiprocess`, and Dispatch's `twobuild` and `memory` suites.
A direct `-tags natslive` run of the listener's tests sets `TESTNATS_SERVER_2_15_4` to that server's absolute path; without it, each test that starts the server fails at once.
For a direct `go test $(scripts/nats-server-stamp.sh) -tags natslive ./internal/bus/legacycap` run, set `TESTNATS_SERVER_2_10_29` to its absolute path.
A direct run of a test that starts a container through testcontainers-go, such as `go test $(scripts/nats-server-stamp.sh) -tags natslive ./internal/cipher/natscallout`, sets `TESTCONTAINERS_RYUK_DISABLED=true`, as every Bazel target that starts such a container does: without it the test fails before it reaches Docker (`internal/testbridge`, `RequireReaperOff`).
On a pull request, GitHub's `ci` job runs the small tests of each changed Bazel package, and the tests of other packages that `.github/scripts/ci-required.py` selects.
On each of the merge bot's staging pushes it runs the affected `small` tests.
The deployment runs the full suite, with the tests that need Docker, on `main` and on a schedule of its own: `docs/deployment.md`, "The full run of `main`".

`consumernames_found_none_walk_test` walks every short order of one call of the fresh names and one other process.
[The walk of the fresh names](docs/restart-walks.md) says how it works and lists what it leaves out.

`bazel build //packages/envoy:smoke_image //packages/envoy:smoke_image_notices` builds the listener image and checks its notices without Docker.
`bazel test //packages/envoy/internal/smoke:smoke_test` runs the packaged listener and infrastructure tool against a declared JetStream service on loopback without Docker.
An amd64 Linux host checks the intake receiver's image archives for amd64 and arm64. The amd64 test also starts the packaged receiver and checks help, readiness and a signed delivery.

`internal/dispatch/pmdoc` tests compare with the browser editor through bun scripts in `pmdoc/gen`: they need `bun` and a `bun install` at the repository root.
Without `bun` they skip, except where `CI` is set, where they fail.

Model replays run with the pinned Quint CLI and Rust evaluator.
Bazel replay targets put the CLI on `PATH`, set `QUINT_HOME`, and declare the pin rows as `QUINT_ROW` and `QUINT_EVALUATOR_ROW`.

Run a model replay through its Bazel target so it uses those declared tools and pins. For example, from the repository root:

```sh
bazel test //packages/envoy/internal/mergestate:formal_model_stall_notice_envoy_go_tests
```

Each test that calls `storetest.Restore` or `storetest.RequireClients`, such as the `TestEachReadOfABlockTextAnswersItsVersion` of five packages under `internal/dispatch`, runs a `pg_dump` and a `pg_restore` that can read the server's version, and fails without them; `storetest.RequireClients` says where it looks for them.

Set `LEGION_TEST_MODEL_TRACE_CACHE` to an absolute directory owned by one test run to share Quint traces across replay packages and fault trees.

## Local end-to-end

`scripts/e2e-local.sh` runs the listener end to end against a NATS server of this checkout's own build, with no container runtime.
`scripts/README.md`, "e2e-local.sh", says what it checks and the evidence it leaves in `out/e2e/`.
CI runs it as `//packages/envoy/scripts:e2e_local`, a Bazel target the build graph selects.

## The hub's nats-server build

nats-server v2.15.4 answers "not found" for a block it cannot read, so a write that expects an empty subject can be stored over a live one ([nats-io/nats-server#9072](https://github.com/nats-io/nats-server/issues/9072)).
`natsversion`'s hub rule names the builds that carry the fix in two forms: a minimum NATS release, which every later release by semver passes, a prerelease counting as before its release; and the builds patched for the hub, each named as its server's INFO names it, `version` with `git_commit` (a patched build's version need not differ from a release's).
It also holds the releases refused whatever the minimum, for a release whose fault cases show harm, and the hold, which names services (`catch-up`, `fan-out`, `role-service`).
A listed patched build checks no service by itself: the rule's general value (`General`) has the list check every service, and a hold the services it names, ahead of the minimum; a service neither names is not checked until the minimum is set, and a checked service passes only the listed builds until then.
Once the minimum is set every service passes the minimum's releases and the listed patched builds.
A hold or a general value rests on at least one listed patched build, and a hold names catch-up and fan-out together (`HubRule.Invalid`); a unit test holds the compiled rule to that.
The rule is unset until the first hold, general value or minimum, and while it does not check a service, that service's check passes every hub and reads nothing.

A binary built with the tag `hubruletest` takes its hub rule from `ENVOY_TEST_HUB_RULE`, a `HubRule` as JSON such as `{"General":true,"Patched":[{"Version":"2.15.4","GitCommit":"abc1234"}]}`, logs that it did, and stops at its start on a value it cannot read or a rule no release may carry; a build without the tag has no such code, for a test that runs a service's built binary.

## Contract source of truth

The authoritative event contract lives in `packages/contracts/`.
Run `bun run gen:go` in that package before validating or releasing `packages/envoy`.

Each `legion-envoy-v` release publishes the changelog entries its own tag first shipped:
this package's fragment files (`.changes/unreleased/`) are rendered into that GitHub release's notes.
