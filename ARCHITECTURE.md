# Legion architecture

Legion runs coding agents on issues tracked in Dispatch and delivers the tasks' changes in one or more pull requests.
This file holds what the code cannot show for the repository as a whole: the design principles, the parts and why the work is split between them, what crosses between them, and how they are built and run.
Each package under `packages/` and `plugins/` has an `ARCHITECTURE.md` of its own, which answers the same questions inside that package.
`AGENTS.md` says how to work in the code.

## Design principles

Each line is a default and its reason.
Where two collide, decide the case and say why.
A measurement outranks any line here.

- Everything in Dispatch is a node in the graph, and a feature is a query over it; a feature that is hard to build over the model shows a defect in the model.

- One source of truth for each fact: a copy never overrules the system that writes the fact.

- The daemon is a state machine, not a gateway.

- Agents are engineers: they get the privileges their work needs.

- A new or changed requirement, or a weaker check, waits for a person's approval; no other fix needs one.

- Start with the standard answer, then make it agent-native.

- Fix a known mistake now; the status quo is no reason to keep it.

- Prefer events to polling, and instrument and log everything.

- Keep each bound you state: at the bound, refuse with the reason, and drop nothing in silence.

- Fix waste before you buy capacity, and do not design around a cap you have not hit.

- Testing means you boot the thing and run it; unit tests are scaffolding.

- Make invalid input impossible to represent.

- Change a contract so that the clients already deployed can still read it: no rollout updates both sides at once.

## Components

Legion has three parts, and each one writes its own kind of fact.
The daemon admits issues, reconciles ready tasks, runs workers, manages their processes and credentials, and drives the workflow of a plan that still lists steps.
Envoy carries events and messages between sessions and holds no workflow policy.
Dispatch records issues, specs, asks, people's decisions, selected plans, task custody, attempts, results, delivery and approvals.
For a plan that lists tasks, it decides task readiness, who holds each attempt, which reports count and which work must run again.
The daemon acts on those decisions.

Each package below belongs to one part or is shared by several; its line names the package's own `ARCHITECTURE.md`.
The agent host entries describe calls from the TypeScript plugins.

- `packages/daemon/ARCHITECTURE.md`: the Go daemon and the `legion` CLI.
  Each issue has its architect, and the daemon starts workers for ready tasks in the selected plan.
  They run in tmux panes or in Agent Sandbox pods: one pod per issue, and the project's controller has its own.
  Pure cores (`internal/core`) hold the rules they decide; they import only `internal/core`, read no clock or database and start no goroutine.
  One runner (`internal/corerun`) applies each event of a core once and commits its state and effects in one transaction; it holds no core's rules.
  Reconciliation reads the issue's current facts from Dispatch and starts work under confirmed task custody.
  Different issues reconcile independently.
  The daemon recovers its own launches from runtime records.

- [`packages/envoy/ARCHITECTURE.md`](packages/envoy/ARCHITECTURE.md) covers the Go module of the Envoy listener, the role service, the read service, fan-out, the Dispatch server and the secrets broker, six servers released in one image.

- [`packages/envoy/infra/ARCHITECTURE.md`](packages/envoy/infra/ARCHITECTURE.md) covers the separately released Pulumi components, the `envoy-infra` command and the pinned AWS provider build.

- `packages/dispatch/ARCHITECTURE.md`: Dispatch's web app, in React, which the Dispatch server serves.

- [`packages/design/ARCHITECTURE.md`](packages/design/ARCHITECTURE.md) covers the shared theme, React components and design checks used by the Dispatch web app.

- `packages/proof-editor/ARCHITECTURE.md`: Dispatch's document editor, on Milkdown and ProseMirror, partly copied from a fork and kept apart from legion's own modules.

- `packages/design/ARCHITECTURE.md`: the theme, controls and checks of Dispatch's web app.

- `packages/contracts/ARCHITECTURE.md`: the shapes the TypeScript and the Go code share, each with one source, and the Go generated from them; that file names the copies written by hand.

- `packages/envoy-client/ARCHITECTURE.md`: the one layer through which every agent host reaches the Envoy listener; the `dispatch` command source modules are here until a later map moves them to `dispatch-client`.

- `packages/dispatch-client/ARCHITECTURE.md`: the `dispatch` command bundle and HTTP client package, whose `BUILD.bazel` bundles from `envoy-client`'s sources until the source modules move here.

- `packages/cipher-client/ARCHITECTURE.md`: the TypeScript client of the secrets broker's token exchange.

- `packages/legion-cli/ARCHITECTURE.md`: the release of Legion's native Go commands, the launcher that the Envoy plugins carry, and how the worker image installs the commands.

- `packages/pi-envoy/ARCHITECTURE.md`: the Oh My Pi plugin every session loads, with the Envoy tools and the `dispatch` command.

- `plugins/pi-dispatch/ARCHITECTURE.md`: Dispatch for Oh My Pi, the `dispatch` command on `PATH` and the Dispatch skills; it is not on npm, no installer installs it, and no pod loads the copy the worker image carries.

- `packages/pi-legion/ARCHITECTURE.md`: the Oh My Pi plugin a Legion pane loads beside pi-envoy, with the `legion` tool and the task agents workers run.

- `packages/daemon/stockgit/ARCHITECTURE.md`: the public Go module by which Legion's `workspace-init --virtual` reads the git cache and sends it the pod's GitHub token.

- `packages/pi-shared/ARCHITECTURE.md`: the private package pi-envoy and pi-legion bundle, with the interface between them.

- `packages/claude-envoy/ARCHITECTURE.md`: the Claude Code plugin, and the Codex CLI plugin built from the same source.

- `packages/test-fixtures/ARCHITECTURE.md`: the private helpers that the Bun tests of the other packages share.

- `packages/atefake/ARCHITECTURE.md`: a local Agent Substrate Control service for actor runtime and session owner tests.

- Skills, in `skills/`: the skills Legion's agents load, one directory each.
  A skill's front matter names the plugins that ship it in `metadata.plugins` (`pi-envoy`, `pi-cipher`, `pi-dispatch`, `pi-legion`, `claude-envoy`, `claude-code-dispatch`, `claude-code-cipher`, `codex-envoy`, `codex-dispatch` or `codex-cipher`), and `scripts/plugin-skills.ts` reads it for each plugin's pack and build; the links in `packages/claude-envoy/skills/` hold the other skills.
  A skill can ship in more than one plugin, as the Dispatch skills ship in both `@sjawhar/pi-envoy` and `@sjawhar/pi-dispatch`; a Legion pane installs `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`, and any other session has the skills of `@sjawhar/pi-envoy`.
  A skill links into another as `skill://<name>/<path>`, never by a relative path: each plugin's skills install on their own, so a relative link out of one dangles.
  An agent that a Legion prompt names ships in `packages/pi-legion/agents/`, unless Oh My Pi bundles it.
  A skill it names ships in `skills/`, in Oh My Pi or in a community package that `packages/pi-shared/src/role-skills.json` names and pi-legion bundles.
  `skills/AGENTS.md` says how to write a skill and the forms in which a prompt names a skill or a task agent.

## How the components connect

- Issues live in Dispatch, never in GitHub issues.

- Every TypeScript package but `packages/test-fixtures` and `packages/design` imports the shapes it shares with another component from `@legion/contracts`.

- An agent session reaches the Envoy listener through `@legion/envoy-client`, which pi-envoy, pi-legion, pi-shared and claude-envoy build on.
  The `dispatch` command bundle is in `@legion/dispatch-client`, which pi-dispatch and claude-envoy build on; its source modules are in envoy-client until a later map moves them.
  It trades the machine's identity, or the sign-in of a person on the machine, for a broker token through `@legion/cipher-client`.

- The daemon calls Dispatch's HTTP API and the listener's `/v1` API, and takes Dispatch and GitHub events from Envoy's stream.
  Where `role_service` is set in its `legion.yaml`, it sends its messages to roles over NATS to the role service instead of the listener, and asks that service who holds a role.
  The Go command `legion gh wait-ci` reads a check settlement for one repository, pull request and full head SHA directly from the [Listener API](packages/envoy/docs/architecture.md#listener-api).

- `packages/daemon` and `packages/envoy` are two Go modules, and `dispatch/internal` is a third, to which Dispatch's packages move from `packages/envoy/internal/dispatch`.
  Its module path stands below Envoy's `internal`, so Go lets Envoy's packages and its own import them and no others.
  The daemon imports only packages of the Envoy module that are outside `packages/envoy/internal/`, since Go's internal rule bars it from those.

- `packages/test-fixtures` depends on no workspace package, and each of the ten other TypeScript packages but `packages/design` and `packages/dispatch-client` depends on it for its tests alone.

## How it is built and run

- The TypeScript packages are one Bun workspace.
  The root `go.work` binds the Go modules (`dispatch/internal`, `packages/atefake`, `packages/daemon`, `packages/daemon/stockgit`, `packages/envoy`, `packages/envoy/infra` and `tools`), so Go and Bazel resolve one version of each dependency across them.
  `packages/atefake` is a test-only module: no shipped program links it.
  The daemon's go.mod requires the Agent Substrate fork for the Control API stubs, so the fork's go.mod sets the least version of each library that it shares with a shipped program, as it does for viper, cast and logrus.
  CI runs the tests through Bazel; `README.md`, "Development", has the commands.

- Deploys come only from `main`: a merge releases what it changed, and no long-lived deployment branch exists.
  `.github/workflows/release.yaml` releases the `legion` binary, which embeds the role prompts, the Oh My Pi and Claude Code plugins on npm, and the worker image with the pair of Oh My Pi plugins that `legion` links.
  `.github/workflows/worker-image.yaml` publishes the Legion worker payload as a separate distribution image so another image can copy it onto its own base.
  `.github/workflows/release-envoy-listener.yaml` releases the Envoy image, which holds the listener, the role service `envoy-role-service`, the read service `envoy-catchup`, fan-out `envoy-fanout`, the Dispatch server with the web app's build, the broker and `agent-secrets`.
  `.github/workflows/release-envoy-infra.yaml` releases the Pulumi plugin of `packages/envoy/infra` and publishes the PostgreSQL fixture for Kubernetes load tests.
  Automatic runs of `release.yaml` go one after another in each of two groups, one for pushes whose squash commit message ends with the line `Release-Lane: urgent` and one for every other push, and no newer push stops one that has started.
  The `plan_and_reserve` job in `.github/workflows/release.yaml` holds `release-production` with `queue: max`, which the AWS provider's reservation shares, while it calls `.github/workflows/dispatch-grant-backfill.yaml`.
  The called workflow freezes the automatic version plans in a read-only job and reserves their exact source tags in a dependency-free job.
  Direct Dispatch grant backfills keep their own queue with one pending run.
  Builds run concurrently outside that lock.
  Each signer's `publish` job holds a queue of its own (`release-publish-worker`, `release-publish-listener`, `release-publish-infra`) and revalidates its exact tag and public-release coverage before each versioned write it makes.
  The worker image's commit and version tags, the Legion release and distribution image, the Listener's commit indexes and the PostgreSQL fixture are written once per commit or per version, outside the signers' queues; the worker and Listener jobs run their own exact-tag check first.
  The worker's `publish_worker` job holds `release-publish-legion`, so the Legion releases of both groups go one at a time.
  Before publishing the worker image, the protected `publish` job in `worker-image.yaml` requires successful publication of each reserved Pi Envoy, Pi Legion or Pi Dispatch release; if Claude Envoy has a reserved release, its package download must also succeed.
  A skipped plugin supplies its previous public version; a superseded or deferred plugin cannot be embedded in a Legion release or worker image.
  Bare tags, drafts and prereleases reserve names but never establish that changes shipped.
  Proven workflow drift defers an automatic family; other reservation refusals fail.
  The fixed-version AWS provider reserves before preparing its source and treats every refusal as fatal.
  No release job receives a deploy key.

- The `legion-cli-v<version>` release ships self-contained Go commands for Linux and macOS on amd64 and arm64.
  A credential-free build packs each platform's archive and npm package, and the ship check runs both copies on a native runner.
  The build lists the shipped commands in the release notes and passes that text to the publisher.
  The worker publisher attests the assets and creates the GitHub release with their `SHA256SUMS`.
  If `legion_cli.npm` lists the platform packages, the publisher uses npm trusted publishing before it creates that release.
  An empty `binaries` object in `.github/legion-cli.json` skips the release family and leaves the worker image and plugins on their own build paths.
  A listed command with `plugins: []` ships in the release with no plugin launcher.
  A command with `image: true` is on the worker image's `PATH`; with `image: false` the image holds it only in its platform package.
  The planner verifies the published `SHA256SUMS` attestation from `worker-image.yaml` on `main` before reusing the checksums.
  A release image takes the platform package from the same run when the family releases, or verifies its attestation from the same workflow on `main` when it reuses a public release.
  The image checks the package against `SHA256SUMS` before installing it.
  A manual test image builds the listed commands without a version stamp.
  Plugins listed for a command pin the new version or the previously published version when the family is skipped.
  Claude Envoy and Codex Envoy release independently, and each carries the commands that name it.
  A command with `floating: false` publishes those plugins under the npm dist-tag `held`, so updates that follow `latest` do not take them.
  Publication fails if `latest` names that held version.

- Each project runs one daemon: on a shared box, with its tmux server, or on Kubernetes, with one Agent Sandbox pod per issue.
  A host runs one Envoy listener for its sessions; a pod reaches the listener at the deployment's `envoy_url`.
  The Dispatch server's processes share one Postgres database, and NATS JetStream hubs carry Envoy's streams.

## Component notes

`.dispatch/architecture/` holds one note for each component, which Dispatch imports as the project's architecture model.
`packages/envoy/cmd/architecture-check` judges the notes as Dispatch's importer does.
Each package's `ARCHITECTURE.md` links the notes of its components.
The root notes are:

- `.dispatch/architecture/legion.md`: the root of the model.

- `.dispatch/architecture/skills.md`: the skill catalogs and their distribution.

- `.dispatch/architecture/release-engineering.md`: the cross-package CI and release automation.

- `.dispatch/architecture/session-scripts.md`: the scripts under `scripts/sessions` that read agent sessions and their archive, which no package holds.

When a component's code layout or dependencies change, update the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note in the same pull request.
Write each edge of `depends_on` on a line of its own, sorted by target, with its kind, or write `depends_on: {}` where there is none:

```yaml
depends_on:
  contracts: build
  daemon: runtime
```

An edge is `build` where the note's code imports or may import the target's code.
An edge is `runtime` where the component reaches the target only as it runs: events, HTTP calls, a deploy, a wire contract.
An edge of both kinds is `build`.
`AGENTS.md`, "Architecture", says when an `ARCHITECTURE.md` changes.
