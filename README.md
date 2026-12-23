# Legion

Legion runs teams of coding agents on the issues you hand it, and brings each one back as a pull
request that is ready to merge. Root processes own issue trees: each root issue gets an architect
that writes its spec and splits the work, and the daemon runs over each change the steps its plan
names (in the default steps a planner, an implementer, a tester, a reviewer and the architect's own
acceptance), then a merger. The Legion daemon keeps the durable state, gives each agent
its credentials and routes the events between them. Issues, specs and every decision a person makes
live in Dispatch. Legion is for people who want agents to work tracked issues end to end while they
keep the decisions: what to build, whether the spec is right, the answers to the agents' questions,
which credentials the agents may use, and the rules the merge lands under.

Documentation: <https://cybermonklabs.github.io/legion/>

## The four parts

### Legion

The coordinator: a Go daemon and the `legion` CLI. The daemon works the Dispatch issues labelled
`legion`: you label an issue yourself, or ask the controller session the operator starts to label
it for you, and an agent that finds a problem outside its issue asks you before anything is filed.
Each admitted issue gets an architect, which writes the spec, splits the work and asks you what
only you can answer. Once you approve the spec, the daemon runs the phase workers of the steps the
architect's plan names, in the order it names them (planner, implementer, tester and reviewer in
the default steps), and then the merger. Each agent is an [Oh My Pi](https://github.com/cybermonklabs/oh-my-pi) session, or a
Claude Code one for a phase worker the deployment puts there, in a tmux pane on one host or, on
Kubernetes, in the one [Agent Sandbox](https://github.com/kubernetes-sigs/agent-sandbox) pod of
its issue, and the planner, the implementer, the tester and the reviewer each record a handoff on
the issue in Dispatch for the next role,
and a restarted agent, to read. The daemon writes the issue's status back to Dispatch as it moves
from Todo through the statuses of the steps it runs (In Progress, Testing, Needs Review and Retro
in the default steps) to Done. The architect accepts the change where its plan has that step, the
merger merges the pull request itself under the repository's own rules, the merge closes the
issue, and the role your project's `production_check` names (the tester by default) then checks
the change in production once it is deployed, recording that on the pull request.

[Legion's documentation](https://cybermonklabs.github.io/legion/legion/) ·
[a walkthrough video of one issue](https://cybermonklabs.github.io/legion/legion/walkthrough/)

[![An issue Legion finished: Done at the merge, the spec approved at version 3, the architect's acceptance and the READY message](docs/site/public/media/videos/legion-issue-journey.jpg)](https://cybermonklabs.github.io/legion/legion/walkthrough/)

### Dispatch

The record of work and decisions: a web app and an HTTP API over projects and issues. An issue holds
its status, its spec, its conversation and its files. The spec is a live document that people and
agents edit together, comment on and suggest changes to. An ask is a question put to a named
person, and it waits in that person's Inbox until they answer it. An approval request is an ask
whose answer approves a document at one version or requests changes. Agents work through the
`dispatch` command in their shell; people use the dashboard: the Inbox, each project's list and board, and the
Agents page, where they can message the agents that are running.

[Dispatch's documentation](https://cybermonklabs.github.io/legion/dispatch/) ·
[a video of answering an ask](https://cybermonklabs.github.io/legion/dispatch/inbox-and-asks/)

[![The Dispatch Inbox: a planner's question waiting on you, with its options, an answer box, and the Answer and Ask back buttons](docs/site/public/media/videos/answer-an-ask.jpg)](https://cybermonklabs.github.io/legion/dispatch/inbox-and-asks/)

### Envoy

The events between everything else, carried on NATS JetStream. Envoy's listener turns GitHub
webhooks into events, Dispatch publishes its own, and each event reaches the agent sessions
subscribed to its topic: one issue's events, one session's inbox, or a role, which the listener
hands to whichever session holds it. Delivery is at least once. Events stay in the stream for 72
hours, and the Legion daemon reads them through durable consumers, so an event that arrives while it
is down is read when it comes back. Agent harnesses connect through the clients in this repository:
`packages/pi-envoy` for Oh My Pi (with `packages/pi-legion`, the Legion plugin a Legion pane loads
beside it) and `packages/claude-envoy` for Claude Code, both built on `packages/envoy-client`.

[Envoy's documentation](https://cybermonklabs.github.io/legion/dispatch/envoy/)

### Secrets Broker

Credentials an agent asks for and a person approves. An agent runs
`agent-secrets NAME -- <command>`, and the secret's owner and tier tags grant the request at once,
refuse it, or send it to a person, who approves or denies it on the broker's own page, which their
Dispatch Inbox links to. The granted
value reaches only the session that asked, in the environment of the command it runs, so an agent
never holds a long-lived key. Each session signs its requests with a key of its own, and every
request, decision and use is recorded. Legion enrolls every worker pod it starts on Kubernetes when
its deployment names a broker.

[The Secrets Broker's documentation](https://cybermonklabs.github.io/legion/broker/) ·
[a walkthrough video of one request](https://cybermonklabs.github.io/legion/broker/walkthrough/) ·
[install `agent-secrets` and give a machine access](packages/envoy/cmd/cipher/README.md#install)

[![The secrets broker's approval page for one secret request: the secret, the enrollment the broker verified asked, the reason, how long the grant lasts, the approver, and Approve and Deny buttons](docs/site/public/media/broker/credential-request.png)](https://cybermonklabs.github.io/legion/broker/walkthrough/)

## Quick start

The documentation's getting-started pages cover each part:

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
  [Using Legion](https://cybermonklabs.github.io/legion/legion/using-legion/) covers handing it an issue.
  The `legion` CLI ships on each `legion-v*` [release](https://github.com/cybermonklabs/legion/releases) as
  `legion-<os>-<arch>.tar.gz` for Linux and macOS, and the worker image carries the same binary at
  `/opt/legion/bin/legion`.

To serve the documentation site from a checkout, with Bun, Go and Node.js 22.12 or newer installed:

```sh
bun install
bun run docs:dev
```

## Repository layout

| Path | What it holds |
| --- | --- |
| `packages/daemon/` | The Legion daemon and the `legion` CLI, in Go, with the role prompts the binary embeds, and the worker image's Dockerfile. |
| `packages/atefake/` | A local Agent Substrate test server and the `legion-atefake` command. |
| `packages/envoy/` | Go: the Envoy listener, Dispatch's server (`cmd/dispatch`), the Secrets Broker (`cmd/cipherd`) and its `agent-secrets` clients. |
| `packages/dispatch/` | Dispatch's web app, in React, which Dispatch's server serves. |
| `packages/proof-editor/` | Dispatch's document editor, copied from [proof-sdk](https://github.com/EveryInc/proof-sdk). |
| `packages/contracts/` | The event contracts and the Dispatch specs the `dispatch` command is built from, which the packages share, and the Go code generated from them. |
| `packages/envoy-client/` | The HTTP client, the `dispatch` command, the Envoy tool contract and the message renderer the three Envoy clients share. |
| `packages/pi-envoy/` | The Oh My Pi extension every session loads: the Envoy tools, the `dispatch` command on the shell's `PATH`, and the Dispatch and Envoy skills. |
| `packages/pi-legion/` | The Oh My Pi extension a Legion pane loads beside it: the Legion tool and daemon handshake, the agents Legion's workers run with, and the Legion skills. |
| `packages/pi-shared/` | The private package both Oh My Pi extensions bundle: the in-process interface between them and the modules both use. |
| `packages/claude-envoy/` | The Claude Code plugin: Envoy events in a Claude Code session, and the `dispatch` command. |
| `skills/` | The skills Legion's agents load: the architect, the controller, the phase workers, Dispatch, Envoy and the review rubrics. |
| `deploy/kubernetes/` | Example files for running Legion on Kubernetes: `legion.yaml`, the controller's file, and a model route. |
| `docs/site/` | The documentation site, in Astro Starlight. |
| `STRATEGY.md` | What Legion and Dispatch are for, their key metrics, tracks, commitments, and the boundaries that need the owner's decision; the design principles are the `## Design principles` section of `ARCHITECTURE.md`. |
| `docs/` | Beside the site: Kubernetes runbooks (`docs/kubernetes/`), testing rules (`docs/testing/`), plans and learnings. |
| `scripts/` | The live end-to-end proofs (`scripts/e2e/`) and repository tooling. |
| `patches/` | Dependency patches Bun applies at install. The `patchedDependencies` field in [`package.json`](package.json) lists them. |
| `.github/` | CI and release workflows, and the checks they run. |
| `.dispatch/architecture/` | Legion's architecture model, which Dispatch imports for the project. |

## Development

You need Bun at the version `.bun-version` pins, Go at the minimum version `go.work` names, and
Bazel at the version `.bazelversion` pins (via Bazelisk) when running Bazel targets or Gazelle.
The default `GOTOOLCHAIN=auto` downloads that toolchain when the installed Go is older;
`GOTOOLCHAIN=local` refuses instead. `go.work` binds the four Go modules, `packages/daemon`,
`packages/envoy`, `packages/envoy/infra` and `tools/` (whose quality report publishes no release),
so each resolves the same version of every module it shares with another. Its `replace` holds
`github.com/gorilla/websocket` for all four at the version the pinned ygo fork needs. The
TypeScript packages and the documentation site are Bun workspaces of the root `package.json`.

For Go changes, install [Bazelisk v1.31.0](https://github.com/bazelbuild/bazelisk/releases/tag/v1.31.0),
the version CI uses: download the binary for your OS and architecture, make it executable on
Unix, and put it on `PATH` as `bazel` ([official installation instructions](https://github.com/bazelbuild/bazelisk/blob/v1.31.0/README.md#installation)).
From this checkout, it reads `.bazelversion` and downloads the pinned Bazel before running it.

```sh
bun install                                                  # every workspace
.github/scripts/check-biome-tree.sh                          # what CI's test target //.github/scripts:check_biome_tree runs: `bunx biome check .`, failing on a file too large for Biome to read
bunx biome check --diagnostic-level=warn --max-diagnostics=none <package>/  # one package, every warning and error printed, as CI's Biome check prints them
(cd packages/<package> && bun run typecheck && bun run test) # the root has no tsconfig.json and no test script
(cd packages/<package> && bun test <file> -t '<test name>')  # one test
bun test scripts/<file or directory>                         # scripts/ is a workspace of its own, with scripts/package.json
bun run --cwd packages/contracts gen:api && bunx tsc --noEmit -p scripts/dispatch  # likewise each scripts/ directory with a tsconfig.json
go -C packages/daemon test ./...                             # the Legion daemon
go -C packages/envoy test ./...                              # Envoy, Dispatch's server and the Secrets Broker
go -C packages/daemon test ./internal/api -run '^TestName$'  # one test
go -C packages/daemon vet -tags e2e ./...                    # the live proofs' drivers, which build only with this tag
gofmt -l packages/daemon packages/envoy
go -C packages/envoy run ./cmd/dispatch-modules lint        # the Dispatch boundary lint: check, then golangci-lint (the pinned release, built on each run) with .golangci-boundaries.yml's module rules filled from the notes; CI adds --exact where .github/scripts/dispatch-modules-mode.sh chooses it, and also runs `prove` (.github/scripts/dispatch-boundary.sh)
(cd packages/daemon && go build ./cmd/legion)                # then ./legion <command> --help
bazel test //packages/daemon/internal/api:api_test           # one Go, Bun, or harness target through Bazel (CI runs `--config=ci` plus any tag/race config)
bazel run //:gazelle                                         # refresh Go BUILD.bazel files after adding or changing Go files or imports
bazel/test-inventory.sh                                      # check every tracked test file belongs to a Bazel test target
go -C tools run ./quality/cmd/quality report --base "$(git merge-base origin/main HEAD)" --head HEAD  # each linter's new and fixed findings on a change (needs Docker and Bun; its tsc row copies each side's tree, untracked files and installed node_modules included, the head's beside it, which for --head HEAD is beside the checkout, whose parent must be writable, and the base's beside its worktree in the report's temporary directory, so both places need room for a copy; the row removes each copy when it ends, but an interrupted run, or a row the report stops waiting for, leaves the head's copy behind, a .quality-tsc-twin-* directory, which `rm -rf ../.quality-tsc-twin-*` run in the checkout removes, and an interrupted run also leaves that temporary directory, a quality-run-* directory under $TMPDIR, else /tmp, with the base worktree and the base's copy in it, which `rm -rf "${TMPDIR:-/tmp}"/quality-run-*` and then `git worktree prune` in the checkout remove)
bun run dispatch:local                                       # Dispatch, seeded and signed in
```

### Exercise actor lifecycle calls locally

`legion-atefake` runs trusted test commands as local processes, not as isolated virtual machines.
Start the server on loopback, then create and run an actor from a second terminal:

```sh
go -C packages/atefake run ./cmd/legion-atefake serve --listen 127.0.0.1:8543 --state "$(mktemp -d)"
```

```sh
go -C packages/atefake run ./cmd/legion-atefake ctl create --actor demo
go -C packages/atefake run ./cmd/legion-atefake ctl resume --actor demo
go -C packages/atefake run ./cmd/legion-atefake ctl suspend --actor demo
go -C packages/atefake run ./cmd/legion-atefake ctl get --actor demo
```

Pass `serve --config FILE` to define template commands and worker slots. For example,
`{"templates":{"local":{"command":["sleep","60"]}},"workers":{"local":{"class":"test"}}}`
defines one command and one labeled worker. The command receives the paths `ATEFAKE_SHARE`,
`ATEFAKE_VOLUME` and `ATEFAKE_METADATA`. The last path stands in for the guest's SystemInfo mount,
with `actor-name`, `atespace`, `actor-uid` and `activation-uid` files.

On Linux the server uses a delegated cgroup v2 directory when available; set `cgroup_root` in the
configuration to require one. Without it, suspend stops the process group, so it cannot freeze
children that leave the group. A warm resume keeps memory while that local process is alive.
Once the process dies, the fake can start a new process with the same volume, but it cannot
restore a dead process's memory. Egress policies are recorded, not enforced.

`ctl drain --worker NAME` stops new placement on that worker without signaling its actors.
Use `ctl terminate --worker NAME` to simulate worker shutdown.
It sends `SIGTERM` to the worker's actors and stops any that remain assigned when the shutdown budget expires.
Use `serve --termination-budget` to shorten the budget in a test.

Tests in another Go workspace can import `github.com/sjawhar/legion/atefake`. Add the fork
replacement from `packages/atefake/go.mod` to the consuming module or workspace: Go does not
apply a dependency's replacements.

In a Legion issue pod, the issue's roles share one memory limit, and a whole run can fill it for
every role. `packages/daemon/internal/prompts/roles/pod.md` keeps in the pod the tests and files a role
added or changed, run by name, such as
`go -C packages/daemon test ./internal/api -run '^TestName$'`,
`(cd packages/<package> && bun test <file> -t '<test name>')` and `bun test scripts/<file>`. It
also lets a role compile what it touched there, as one package's `bun run typecheck` does, and
vet the packages it touched, such as
`go -C packages/daemon vet -tags e2e ./internal/<package>/`. It sends a whole module's test run,
vet and build, such as `go -C packages/daemon test ./...`, `go -C packages/envoy test ./...`,
`go -C packages/daemon vet -tags e2e ./...` and `go -C packages/daemon build ./...`, and a whole
Postgres-backed package, such as `bun run test` in `packages/dispatch` with `LEGION_TEST_PG_DSN`
set, to CI. It names no other whole-package
`(cd packages/<package> && bun run typecheck && bun run test)`, whose test run is a whole-package
suite, and no `.github/scripts/check-biome-tree.sh`, which checks the whole tree. It sends those
heavy runs to the deployment repository's `legion/remote-test/legion-remote-test.sh`, at a pushed
commit (its guide is beside it). These whole runs leave the
pod, and CI runs each of them in the merge group or train, before the change merges, and also on
a pull request whose change reaches it, where its timeout is short or moderate and it is not
tagged `external`; `pr-title` runs the whole-tree Biome check on each pull request that is not a draft. CI runs the harness lane of
`packages/dispatch`'s `test` script as `//packages/dispatch:bun_test_harness_cached`, which starts
its own Postgres (its `postgres_bun` service), so its cases that need a server run there and fail
without one, as the comment above that target in its `BUILD.bazel` says. A
role whose change touches those cases runs the affected files by name in `packages/dispatch`, such
as `bun test e2e/__tests__/psql-session.test.ts e2e/__tests__/harness-stacks.test.ts` with
`LEGION_TEST_PG_DSN` set. Where the project's deployment instructions
name another place for a heavy run, or send a compile out of the pod, which takes the typecheck
and the vet out too, those instructions win.

In a Legion issue pod, give `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` the value
of `$LEGION_TEST_PG_DSN`, the pod's own server.
`stage1-skeleton.sh` creates and drops its own database on the server `LEGION_E2E_PG_DSN`
names. It does not migrate or write tables in the supplied database.
Under the pod's gVisor the tests of `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper`
in `packages/envoy` fail, and `internal/dispatch/pmdoc`'s timing tests read `+Inf times`: cite CI's
run at the head for them. The pod has no Docker, and `DISPATCH_TEST_NO_CONTAINERS=1` skips the
container tests in Envoy's `internal/dispatch/files` package.

The Bun test scripts that run a package's files side by side name their worker count, four, one for
each CPU of CI's runners: `--parallel=4` in `packages/pi-legion`, in `packages/dispatch`'s
`test:web` and `test:harness`, and in the root's `test:e2e-lib`. A bare `--parallel` starts one
worker per CPU. On a 180-CPU machine whose user may run 4,096 tasks, that failed every file of
`test:web` (176 workers, each ended by SIGABRT) and 27 rows of pi-legion's (threads refused with
EAGAIN). The dispatch lanes and `test:e2e-lib` ran eight workers until INFRA-6469, and their Bazel
targets asked for eight CPUs (`cpu:8`), which a 4-CPU test leg admits only when it runs nothing
else: each waited up to 990 s for its leg to empty. With four workers each asks for four (`cpu:4`)
and starts beside the leg's other tests. On a 4-CPU pod (x86, 2026-12-20, uncached, the harness
lane without its database rows), four workers took 311 s and 370 s for
`//packages/dispatch:bun_test` against eight's 411 s and 467 s, 134 s to 169 s in three runs for
`//packages/dispatch:bun_test_harness_cached` against 138 s and 150 s, and 36 s to 55 s in three
runs for `//scripts/e2e/lib:bun_test` against 47 s and 52 s. In pi-legion most tasks are
the Oh My Pi processes its tests start, and Oh My Pi sizes each of its thread pools to the
machine's CPU count, so the harness that starts it (`packages/pi-shared/test/omp-harness.ts`,
`ompEnv`) sets each pool to four, the size CI's runners give it: one such omp held 269 threads
on a 64-CPU machine and holds 40 with the pools set.

pi-legion's `test:main` script, the first command of its `test` script, also names
`--timings=test-timings.json`, each test file's duration on CI's runner, so that its four workers
start the slowest files first. Without it Bun hands the
files out in its own order, and the step lasted as long as the worker that drew a long file last:
in five runs of 2026-11-27 that gave Bun no durations, the 224 s
`legion-stall-watchdog-omp.test.ts` started 142 s to 298 s into the step and ended it each time
(probe run 46049571159). A file the timings do not name still
runs; the order changes how long the step takes, never what runs. Refresh the file when a file's
duration changes by minutes, from CI's runner: `bun test --parallel=4 --timings=<copy> --update-timings`
writes each file's duration into the copy.
The `//packages/pi-legion:bun_test_plugin` and `//packages/pi-legion:bun_test` targets each add
`--update-timings` to their `test:main` run over their own test files; each still uses four
workers and the committed map as input, with no second suite invocation.
Find those labels in `ordinary/bep.json` across the run's `bazel-bep-*` artifacts (`bazel-bep-<job>-<leg>`).
Each matching artifact retains its target's map under `ordinary/testlogs/packages/pi-legion/<target>/test.outputs/test-timings.json`, which names that target's files.
Use the test result's `test.log` URI to locate its testlogs directory if the configuration changes its path; packing can move the labels between legs.
Treat that map as evidence: update only the committed entries that need a refresh, not unrelated
measurement noise.

Envoy's Go tests start NATS in Docker, and the tests that need a Postgres read its address from the
environment (`LEGION_TEST_PG_DSN` for the daemon's). That Postgres is CI's: the pgvector-textsearch row of
`.github/ci-images.yaml` (PostgreSQL 18.6 with pgvector and `pg_textsearch` 1.5.1 preloaded), started as [docs/testing/the-server-legion_test_pg_dsn-names.md](docs/testing/the-server-legion_test_pg_dsn-names.md#the-server-legion_test_pg_dsn-names)
shows; a plan test can fail on another major. Under `bazel test`, the daemon's NATS tests take the
nats-servers their target's `nats_jetstream` service (one server) or `nats_jetstream_pool` service
(eight, for tests that hold servers at once) runs, and the few that test a published release itself
run containers of it through the image helper. A `go test`
outside Bazel has no service, and uses a running nats-server with JetStream instead when
`LEGION_TEST_NATS_URL` (its client URL) and `LEGION_TEST_NATS_MONITOR_URL` (its monitoring
endpoint) are both set. Test binaries in one network namespace (every role of an issue pod shares
the pod's) that name it by the same URL take it one test at a time, under any `-p`; on darwin, those
that share `/tmp`. Give any other binary a server of its own.
Where the host has `nats-server` 2.15.3 or later installed,
start it as `nats-server -a 127.0.0.1 -js -p <port> -m <monitor port> -sd "$TMPDIR/nats" &`,
and otherwise after `go -C packages/envoy build -o "$TMPDIR/nats-server" github.com/nats-io/nats-server/v2` with `GOWORK=off`
(the nats-server `packages/envoy/go.mod` links: the nats-server fork's release, 2.15.4 with its interest-retention fixes),
as `"$TMPDIR/nats-server" -a 127.0.0.1 -js -p <port> -m <monitor port> -sd "$TMPDIR/nats" &`,
on ports no other role of the pod holds.
That server must be 2.15.3 or later, and the daemon's `testnats` refuses an older one, naming the version its `/varz` reports:
an older server's stream delete can start a cleanup of the account's directories after it answers,
and a create that comes before that cleanup has run can lose its stream's directory to it.
Both commands above end in `&` and start the server in the background:
start the tests only once `curl -fsS http://127.0.0.1:<monitor port>/varz` succeeds, since `testnats` reads that version once and a read that fails fails the test.
Only that read is not tried again: the later waits, for the server's client connections to end and for its JetStream API to answer, keep trying until their own time limit.
Any nats-server an Envoy of your own runs against must be 2.12 or later, since an older one answers a retry of a
publish its full stream refused as a duplicate it does not hold. The suites that run the real Oh My
Pi or Claude Code skip unless `LEGION_TEST_OMP` or `LEGION_TEST_CLAUDE` names the pinned binary, and
the Bun ones print no line saying so; the Oh My Pi suites of `packages/pi-envoy` and
`packages/pi-legion` that need NATS read `LEGION_TEST_NATS_URL` too. On GitHub Actions they fail
instead; a CI test leg whose tests read Oh My Pi gets the pin there from Bazel's declared
repository of it (`//bazel/tools:omp`), and the tests that run Claude Code or Codex declare them as
tools (`bazel/tools/defs.bzl`).

A change worth a changelog line adds a fragment to each package it changes that
`.github/changelog-packages` lists. Open the pull request first, since the fragment carries its
number, then run, in the package:

```sh
"$(git rev-parse --show-toplevel)/.github/scripts/fetch-ci-tool.sh" changie "${TMPDIR:-/tmp}/changie"
"${TMPDIR:-/tmp}/changie" new --kind <Added|Changed|Removed|Fixed> --body '<text>' --custom Issue=pr<number>
```

Two such runs for one package and kind in the same second write one file, and the first entry is
lost. The package's `.changie.yaml` header names the changie commands never to run there.

After a merge of `main` that touched `bun.lock`, take one side whole
(`git checkout origin/main -- bun.lock`), then run `bun install`. Commit what it writes only when
the difference holds just the lines the change explains, `lockfileVersion` has not moved, and no
entry names a registry other than npm's: a configured mirror writes its own address into every
entry.

A package's own commands are in its `README.md` where it has one, and the `AGENTS.md` at the root
and beside most packages holds the rules for working in that part; `skills/AGENTS.md` covers the
skills, and `CONTRIBUTING.md` the pull request process.
The `ARCHITECTURE.md` at the root holds the design principles, the parts and how they connect,
and how they are built and run; the one beside each package holds that package's architecture.
The documentation site's
[contributing page](https://cybermonklabs.github.io/legion/contributing/) covers writing its pages.

## License

Apache License 2.0; see [LICENSE](LICENSE). Code copied from other projects keeps its own license in
a `LICENSE` file beside it.

Every artifact this repository ships — each release, and the documentation site, which
`.github/workflows/docs-pages.yaml` builds and deploys on each push to `main` rather than on a
release — carries the licenses of the third-party
code in it, written at build time from what the build included, and the build fails when a
dependency's license cannot be determined:

| Artifact | Notices |
| --- | --- |
| `@sjawhar/pi-envoy`, `@sjawhar/pi-legion` (npm) | `dist/THIRD_PARTY_NOTICES` in the package |
| `packages/claude-envoy` (committed bundle) | `packages/claude-envoy/dist/THIRD_PARTY_NOTICES` |
| Dispatch web app | `THIRD_PARTY_NOTICES.txt` beside the bundle, served at `/THIRD_PARTY_NOTICES.txt` |
| Documentation site (GitHub Pages) | [`THIRD_PARTY_NOTICES.txt`](https://cybermonklabs.github.io/legion/THIRD_PARTY_NOTICES.txt) |
| `ghcr.io/cybermonklabs/legion/envoy`, `ghcr.io/cybermonklabs/legion-worker` images | `/usr/share/doc/legion/THIRD_PARTY_NOTICES` |
| `legion-<os>-<arch>.tar.gz` (`legion-v*` releases) | `legion-<os>-<arch>/THIRD_PARTY_NOTICES` |
| `legion-envoy-<arch>.tar.gz`, `agent-secrets-<arch>.tar.gz`, `agent-secrets-darwin-<arch>.tar.gz` (`legion-envoy-v*` releases) | `THIRD_PARTY_NOTICES`, `agent-secrets/THIRD_PARTY_NOTICES` |

`scripts/third-party-notices.ts` writes the JavaScript bundles' notices from the bundler's module
list, `scripts/go-third-party-notices.sh` the Go programs' with go-licenses, and each image assembles
its file with `scripts/assemble-third-party-notices.sh`. A package that ships no license file gets
its declared license's standard text from the SPDX License List; one whose terms the build cannot
find fails it.
