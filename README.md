# Legion

## Quick start

- **Dispatch on your machine.** [Running Dispatch](https://cybermonklabs.github.io/legion/dispatch/running-dispatch/#running-it-on-your-machine)
  starts the server against a Postgres in Docker, with a sign-in that needs no GitHub App.
- **The Secrets Broker on your machine.**
  [Run the broker locally](https://cybermonklabs.github.io/legion/broker/guides/run-locally/): one script,
  `packages/envoy/scripts/dev-broker.sh`, starts a broker with example rules and fake secrets. The
  [quickstart](https://cybermonklabs.github.io/legion/broker/quickstart/) then uses a secret from an agent
  session.
- **Envoy on your machine.** [Running Envoy on one machine](https://cybermonklabs.github.io/legion/dispatch/envoy/#running-envoy-on-one-machine)
  starts NATS and the listener with one Compose file, for agent sessions on that machine to
  message each other. [Running the listener](https://cybermonklabs.github.io/legion/dispatch/envoy/#running-the-listener)
  lists its settings and health checks.
- **Legion.** [Running Legion](https://cybermonklabs.github.io/legion/legion/running-legion/) is the
  operator's guide: the cluster, the GitHub Apps, `legion.yaml` and the model route.
  The `legion` CLI ships on each `legion-v*` [release](https://github.com/cybermonklabs/legion/releases) as
  `legion-<os>-<arch>.tar.gz` for Linux and macOS, and the worker image carries the same binary at
  `/opt/legion/bin/legion`.

## Development

You need Bun at the version `.bun-version` pins, Go at the minimum version `go.work` names, and
Bazel at the version `.bazelversion` pins (via Bazelisk) when running Bazel targets or Gazelle.
The default `GOTOOLCHAIN=auto` downloads that toolchain when the installed Go is older;
`GOTOOLCHAIN=local` refuses instead. `go.work` binds the Go modules, among them `packages/daemon`,
`packages/envoy`, `packages/envoy/infra`, `dispatch/internal` and `tools/` (whose quality report publishes no release),
so each resolves the same version of every module it shares with another. Its `replace` holds
`github.com/gorilla/websocket` for all of them at the version the pinned ygo fork needs. The
TypeScript packages and the documentation site are Bun workspaces of the root `package.json`.

For Go changes, install [Bazelisk v1.31.0](https://github.com/bazelbuild/bazelisk/releases/tag/v1.31.0),
the version CI uses: download the binary for your OS and architecture, make it executable on
Unix, and put it on `PATH` as `bazel` ([official installation instructions](https://github.com/bazelbuild/bazelisk/blob/v1.31.0/README.md#installation)).
From this checkout, it reads `.bazelversion` and downloads the pinned Bazel before running it.

```sh
bun install                                                  # every workspace
bunx biome check . --skip=plugin                             # lint, format and assist diagnostics from all five Biome parts
bunx biome check --diagnostic-level=warn --max-diagnostics=none <package>/  # warnings and errors for one package
(cd packages/<package> && bun run typecheck && bun run test) # the root has no tsconfig.json and no test script
(cd packages/<package> && bun test <file> -t '<test name>')  # one test
bun run test:e2e-lib                                         # end-to-end library tests
bun test scripts/<file or directory>                         # scripts/ is a workspace of its own, with scripts/package.json
bun run --cwd packages/contracts gen:api && bun x --no-install tsgo --noEmit -p scripts/dispatch  # likewise each scripts/ directory with a tsconfig.json
go -C packages/daemon test $(packages/envoy/scripts/nats-server-stamp.sh) ./...  # the Legion daemon; its leanlink package needs `lean` and `lake` on PATH
go -C packages/envoy test $(packages/envoy/scripts/nats-server-stamp.sh) -tags testhooks -timeout 20m ./...  # Envoy, Dispatch's server and the Secrets Broker; without the tag, it leaves out the tests constrained by it (packages/envoy/README.md)
go -C packages/daemon test $(packages/envoy/scripts/nats-server-stamp.sh) ./internal/api -run '^TestName$'  # one test
go -C packages/daemon vet -tags e2e ./...                    # the live proofs' drivers, which build only with this tag
gofmt -l packages/daemon packages/envoy
bazel test //packages/envoy/checks/subject-order:all          # check the order of Dispatch's subjects (depguard), and that production code imports no test support (revive)
(cd packages/daemon && go build ./cmd/legion && go build ./cmd/legiond)  # then ./legion <command> --help
bazel test //packages/daemon/internal/api:api_test           # one Go, Bun, or harness target through Bazel (CI runs `--config=ci` plus any tag/race config)
bazel run //:gazelle                                         # refresh Go BUILD.bazel files after adding or changing Go files or imports
bazel/test-inventory.sh                                      # check every tracked test file belongs to a Bazel test target
go -C tools run ./quality/cmd/quality report --base "$(git merge-base origin/main HEAD)" --head HEAD  # each linter's new and fixed findings on a change (needs Docker and Bun; its tsc row copies each side's tree, untracked files and installed node_modules included, the head's beside it, which for --head HEAD is beside the checkout, whose parent must be writable, and the base's beside its worktree in the report's temporary directory, so both places need room for a copy; the row removes each copy when it ends, but an interrupted run, or a row the report stops waiting for, leaves the head's copy behind, a .quality-tsc-twin-* directory, which `rm -rf ../.quality-tsc-twin-*` run in the checkout removes, and an interrupted run also leaves that temporary directory, a quality-run-* directory under $TMPDIR, else /tmp, with the base worktree and the base's copy in it, which `rm -rf "${TMPDIR:-/tmp}"/quality-run-*` and then `git worktree prune` in the checkout remove)
bun run dispatch:local                                       # Dispatch, seeded and signed in
```

To capture the OpenAPI document served by a Dispatch executable, see
[`served-openapi.sh`](packages/envoy/scripts/README.md#served-openapish).

For heavy runs, use the deployment's runner: `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"`.
Set `commit` to the full pushed commit ID and `label` to the Bazel test label.
Run `"$LEGION_REMOTE_TEST" --help` for other modes.
If the path is unset or is not executable, ask the deployment operator for the runner.
On a pull request, `ci` runs the vets of the changed Go modules, the small tests of each changed Bazel package, and the tests of other packages that `.github/scripts/ci-required.py` selects.
On a push to main, the `Main cache` workflow runs the small tests it selects for the merged changes, and every size for the runner-bound shards; the deployment runs [the full suite](docs/deployment.md#the-full-run-of-main) separately.
Follow the project's deployment instructions if they specify a different place for heavy runs.

In a Legion issue pod, give `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` the value
of `$LEGION_TEST_PG_DSN`, the pod's own server.
`stage1-skeleton.sh` creates and drops its own database on the server `LEGION_E2E_PG_DSN`
names. It does not migrate or write tables in the supplied database.
Under the pod's gVisor the tests of `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper`
in `packages/envoy` fail, and `internal/dispatch/pmdoc`'s timing tests read `+Inf times`: cite CI's
run at the head for them. The pod has no Docker; outside Bazel `tests3.Start` fails by name, since
`go test` sets neither `TESTS3_ENDPOINT` nor `TESTS3_WEED`.

Envoy's Go tests start NATS in Docker, and the tests that need a Postgres read its address from the
environment (`LEGION_TEST_PG_DSN` for the daemon's).
Use PostgreSQL 18 with pgvector and `pg_textsearch` preloaded.
A `go test` outside Bazel has no service, and uses a running nats-server with JetStream instead when
`LEGION_TEST_NATS_URL` (its client URL) and `LEGION_TEST_NATS_MONITOR_URL` (its monitoring endpoint)
are both set. Test binaries in one network namespace (every role of an issue pod shares the pod's)
that name it by the same URL take it one test at a time, under any `-p`; on darwin, those that share
`/tmp`. Give any other binary a server of its own.
Where the host has `nats-server` 2.15.3 or later installed,
start it as `nats-server -a 127.0.0.1 -js -p <port> -m <monitor port> -sd "$TMPDIR/nats" &`,
and otherwise after `GOWORK=off go -C packages/envoy build $(packages/envoy/scripts/nats-server-stamp.sh) -o "$TMPDIR/nats-server" github.com/nats-io/nats-server/v2`
(the nats-server `packages/envoy/go.mod` links: the nats-server fork's release, 2.15.4 with its interest-retention fixes),
as `"$TMPDIR/nats-server" -a 127.0.0.1 -js -p <port> -m <monitor port> -sd "$TMPDIR/nats" &`,
on ports no other role of the pod holds.
That server must be 2.15.3 or later, and the daemon's `testnats` refuses an older one, naming the version its `/varz` reports:
an older server's stream delete can start a cleanup of the account's directories after it answers,
and a create that comes before that cleanup has run can lose its stream's directory to it.
Both commands above end in `&` and start the server in the background:
start the tests only once `curl -fsS http://127.0.0.1:<monitor port>/varz` succeeds, since `testnats` reads that version once and a read that fails fails the test.
The tests of a published release also need the image helper and that release's nats-server: outside Bazel, build the helper (`go -C packages/envoy build -o <path> ./internal/testnats/cmd/natsimage`), name that absolute path in `LEGION_TEST_NATS_IMAGE_HELPER`, and set `TESTNATS_SERVER_<release>` (dots as underscores) to that release's nats-server by absolute path.
The suites that run the real Oh My Pi or Claude Code skip unless `LEGION_TEST_OMP` or
`LEGION_TEST_CLAUDE` names the pinned binary, and the Bun ones print no line saying so; the Oh My Pi
suites of `packages/pi-envoy` and `packages/pi-legion` that need NATS read `LEGION_TEST_NATS_URL`
too. On GitHub Actions they fail instead; a CI test leg whose tests read Oh My Pi gets the pin there
from Bazel's declared repository of it (`//bazel/tools:omp`), and the tests that run Claude Code or
Codex declare them as tools (`bazel/tools/defs.bzl`).

After a merge of `main` that touched `bun.lock`, take one side whole
(`git checkout origin/main -- bun.lock`), then run `bun install`. Commit what it writes only when
the difference holds just the lines the change explains, `lockfileVersion` has not moved, and no
entry names a registry other than npm's: a configured mirror writes its own address into every
entry.
