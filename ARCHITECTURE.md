# Legion architecture

Legion runs coding agents on issues tracked in Dispatch and brings each one back as a pull request.
This file holds what the code cannot show for the repository as a whole: the design principles, the parts and why the work is split between them, what crosses between them, and how they are built and run.
Each package under `packages/` has an `ARCHITECTURE.md` of its own, which answers the same questions inside that package.
`AGENTS.md` says how to work in the code, and `README.md` describes each part for the people who use it.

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
The daemon decides: admission, the workflow, the issue record, process supervision and credentials.
Envoy carries events and messages between sessions and holds no workflow policy.
Dispatch records the issues, the specs, the asks and each decision a person makes.

Each package below belongs to one part or is shared by several; its line names the package's own `ARCHITECTURE.md`.

- `packages/daemon/ARCHITECTURE.md`: the Go daemon and the `legion` CLI.
  Each issue tree has a root architect and each child issue its own, and the daemon starts the phase workers.
  They run in tmux panes or in Agent Sandbox pods: one pod per issue, and the project's controller has its own.
  Pure cores (`internal/core`) hold the rules they decide; they import only `internal/core`, read no clock or database and start no goroutine.
  One runner (`internal/corerun`) applies each event of a core once and commits its state and effects in one transaction; it holds no core's rules.
  The workflow core reaches the engine through its adapter's own `Engine` interface (`internal/corerun/workflowcore`), and the engine takes its door to the core as a constructor argument, so the engine imports no adapter.
  The composed step (`internal/core/daemon`) holds the one obligation table every core opens, closes and withdraws through, and times every obligation's points and notices.
  Those points run as `core_point` outbox rows on a lane of their own, on the core's clock, so no start or notice delays them.

- `packages/envoy/ARCHITECTURE.md`: the Go module of the Envoy listener, the Dispatch server and the secrets broker, three servers released in one image, with the Pulumi components that deploy them in its separate `infra/` module and its pinned AWS provider build.

- `packages/dispatch/ARCHITECTURE.md`: Dispatch's web app, in React, which the Dispatch server serves.

- `packages/proof-editor/ARCHITECTURE.md`: Dispatch's document editor, on Milkdown and ProseMirror, partly copied from a fork and kept apart from legion's own modules.

- `packages/contracts/ARCHITECTURE.md`: the shapes the TypeScript and the Go code share, each with one source, and the Go generated from them; that file names the copies written by hand.

- `packages/envoy-client/ARCHITECTURE.md`: the one layer through which every agent host reaches the Envoy listener and Dispatch, with the `dispatch` command.

- `packages/cipher-client/ARCHITECTURE.md`: the TypeScript client of the secrets broker's token exchange.

- `packages/pi-envoy/ARCHITECTURE.md`: the Oh My Pi plugin every session loads, with the Envoy tools and the `dispatch` command.

- `packages/pi-legion/ARCHITECTURE.md`: the Oh My Pi plugin a Legion pane loads beside pi-envoy, with the `legion` tool and the task agents workers run.

- `packages/daemon/stockgit/ARCHITECTURE.md`: the public Go module by which Legion's `workspace-init --virtual` reads the git cache and sends it the pod's GitHub token.

- `packages/pi-shared/ARCHITECTURE.md`: the private package both Oh My Pi plugins bundle, with the interface between them.

- `packages/claude-envoy/ARCHITECTURE.md`: the Claude Code plugin, and the Codex CLI plugin built from the same source.

- `packages/test-fixtures/ARCHITECTURE.md`: the private helpers that the Bun tests of the other packages share.

- Skills, in `skills/`: the skills Legion's agents load, one directory each.
  `scripts/pi-plugin-prepack.sh` puts each skill in exactly one Oh My Pi plugin, `@sjawhar/pi-envoy` or `@sjawhar/pi-legion`; a Legion pane installs both plugins, and any other session has only the skills of `@sjawhar/pi-envoy`.
  A skill links into another as `skill://<name>/<path>`, never by a relative path: each plugin's skills install on their own, so a relative link out of one dangles.
  An agent that a Legion prompt names ships in `packages/pi-legion/agents/`, unless Oh My Pi bundles it.
  A skill it names ships in `skills/`, in Oh My Pi or in a community package that `packages/pi-shared/src/role-skills.json` names and pi-legion bundles.
  `skills/AGENTS.md` says how to write a skill and the forms in which a prompt names a skill or a task agent.

## How the components connect

- Issues live in Dispatch, never in GitHub issues.

- Every TypeScript package but `packages/test-fixtures` and `packages/design` imports the shapes it shares with another component from `@legion/contracts`.

- An agent session reaches the Envoy listener and Dispatch through `@legion/envoy-client`, which pi-envoy, pi-legion, pi-shared and claude-envoy build on.
  It trades the machine's identity, or the sign-in of a person on the machine, for a broker token through `@legion/cipher-client`.

- The daemon calls Dispatch's HTTP API and the listener's `/v1` API, and takes Dispatch and GitHub events from Envoy's stream.

- `packages/daemon` and `packages/envoy` are two Go modules.
  The daemon imports only packages of the Envoy module that are outside `packages/envoy/internal/`, since Go's internal rule bars it from those.

- `packages/test-fixtures` depends on no workspace package, and each of the nine other TypeScript packages but `packages/design` depends on it for its tests alone.

## How it is built and run

- The TypeScript packages are one Bun workspace.
  The root `go.work` binds the Go modules (`packages/daemon`, `packages/envoy`, `packages/envoy/infra` and `tools`), so Go and Bazel resolve one version of each dependency across them.
  CI runs the tests through Bazel; `README.md`, "Development", has the commands.

- Deploys come only from `main`: a merge releases what it changed, and no long-lived deployment branch exists.
  `.github/workflows/release.yaml` releases the `legion` binary, which embeds the role prompts, the Oh My Pi and Claude Code plugins on npm, and the worker image with the pair of Oh My Pi plugins that `legion` links.
  `.github/workflows/release-envoy-listener.yaml` releases the Envoy image, which holds the listener, the Dispatch server with the web app's build, the broker and `agent-secrets`.
  `.github/workflows/release-envoy-infra.yaml` releases the Pulumi plugin of `packages/envoy/infra`.
  Builds hold no publication credentials.
  Before npm, version-image or GitHub release publication, an isolated SSH step reserves the release tag at the run's exact source commit with the release Environment's deploy key.
  Reservation and publication require the exact release tag; an annotated tag is reused only when its own peeled commit matches, and neither operation moves or deletes a tag.
  Build artifacts are downloaded outside the checkout's executable paths before any step receives the deploy key.
  The key reaches no build, npm, image or GitHub release command, and the GitHub release helper verifies the exact remote tag again before publication.
  The credential guard checks the static authored workflow shape, not state left by earlier trusted steps or actions.
  A keyed step runs only the checkout-anchored helper invocation, under literal `bash` or an unauthored shell on a supported Ubuntu runner, without a job container.
  Step, job and workflow shell precedence applies before that check; authored environment overlays permit only the guard's closed set of release data names and the canonical step-local deploy-key binding.
  Whole, serialized, wildcard and computed secret-context accesses are refused independently of the job's declared credentials; named reusable-workflow forwarding remains explicit.
  The build tripwire runs the whole helper's `no-credential` path under Bash 3.2 or newer before modern Bash initialization.
  It refuses credential-bearing Git configuration, unexpected SSH entries, failed reads and any set Git, SSH, deploy-key or OIDC credential variable without printing their values.
  The AWS provider's native verify job instead ends in one fixed-purpose wrapper that owns preparation, verification and both complete credential checks in the same process environment.
  On disposable Darwin runners it removes only the stock system `osxkeychain` helper binding and disables and boots out only the current UID's `gui` SSH agent service.
  Before unsetting the inherited socket variable, it requires `ssh-add -l` with the original binding to exit 2 and the service not to be loaded; a stale filesystem socket name alone is not a live endpoint.
  Linux performs no OS preparation mutations.
  The final checks make no repairs and retain the verifier's failure when the credential checks pass.
  A native marker-provider fixture proves the prepared-runner path with actual HOME, Git and OS tools; it proves neither untouched-runner cleanliness nor provider schema correctness.

- Each project runs one daemon: on a shared box, with its tmux server (`docs/deployment.md`), or on Kubernetes, with one Agent Sandbox pod per issue (`docs/kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md`).
  A host runs one Envoy listener for its sessions (`packages/envoy/docs/architecture.md`); a pod reaches the listener at the deployment's `envoy_url`.
  The Dispatch server's processes share one Postgres database, and NATS JetStream hubs carry Envoy's streams.

## Component notes

`.dispatch/architecture/` holds one note for each component, which Dispatch imports as the project's architecture model.
`packages/envoy/cmd/architecture-check` judges the notes as Dispatch's importer does.
Each package's `ARCHITECTURE.md` links the notes of its components.
The root notes are:

- `.dispatch/architecture/legion.md`: the root of the model.

- `.dispatch/architecture/skills.md`: the skill catalogs and their distribution.

- `.dispatch/architecture/release-engineering.md`: the cross-package CI and release automation.

When a component's code layout or dependencies change, update the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note in the same pull request.
Write `depends_on` on one line, giving each edge its kind, as in `{a: build, b: runtime}` or `{}`.
An edge is `build` where the note's code imports or may import the target's code.
An edge is `runtime` where the component reaches the target only as it runs: events, HTTP calls, a deploy, a wire contract.
An edge of both kinds is `build`.
`AGENTS.md`, "Architecture", says when an `ARCHITECTURE.md` changes.
