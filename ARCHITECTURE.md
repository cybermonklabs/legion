# Legion architecture

This file holds the design principles of the repository and the layout of its components.
Each package under `packages/` has an `ARCHITECTURE.md` of its own, which holds that package's layers, modules, interfaces and dependency rules.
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

Legion has three parts: the daemon, which runs agents on a project's issue tree; Envoy, the event bus the agents coordinate over; and Dispatch, the workspace where people and agents meet.
Each package below belongs to one of them or is shared by several, and its line names the package's own `ARCHITECTURE.md`; the skills follow the packages.

- `packages/daemon/ARCHITECTURE.md`: the Go daemon and `legion` CLI, with admission, the workflow, the issue record, architects, phase workers and the project's controller.
  Each tree has a root architect, and each child issue has its own architect.
  They run in tmux panes or Agent Sandbox pods: one pod per issue, and the controller has its own.

- `packages/envoy/ARCHITECTURE.md`: the Go module of the Envoy listener, the Dispatch server and the secrets broker, with the Pulumi components in its separate `infra/` module.

- `packages/dispatch/ARCHITECTURE.md`: Dispatch's web app, in React, which the Dispatch server serves.

- `packages/proof-editor/ARCHITECTURE.md`: Dispatch's document editor, on Milkdown and ProseMirror.

- `packages/contracts/ARCHITECTURE.md`: the shapes the TypeScript and the Go code share, and the Go generated from them.

- `packages/envoy-client/ARCHITECTURE.md`: the HTTP layer, the `dispatch` command and the message renderer that every agent host shares.

- `packages/cipher-client/ARCHITECTURE.md`: the TypeScript client of the secrets broker's token exchange.

- `packages/pi-envoy/ARCHITECTURE.md`: the Oh My Pi plugin every session loads, with the Envoy tools and the `dispatch` command.

- `packages/pi-legion/ARCHITECTURE.md`: the Oh My Pi plugin a Legion pane loads beside pi-envoy, with the `legion` tool and the task agents workers run.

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

- Every TypeScript package but `packages/test-fixtures` imports the shapes it shares with another component from `@legion/contracts`.

- An agent session reaches the Envoy listener and Dispatch through `@legion/envoy-client`, which pi-envoy, pi-legion, pi-shared and claude-envoy build on.
  It trades the machine's identity, or the sign-in of a person on the machine, for a broker token through `@legion/cipher-client`.

- The daemon calls Dispatch's HTTP API and the listener's `/v1` API, and takes Dispatch and GitHub events from Envoy's stream.

- `packages/daemon` and `packages/envoy` are two Go modules.
  The daemon imports only packages of the Envoy module that are outside `packages/envoy/internal/`, since Go's internal rule bars it from those.

- `packages/test-fixtures` depends on no workspace package, and each of the nine other TypeScript packages depends on it for its tests alone.

## Release engineering

Cross-package CI and release automation belongs to `.dispatch/architecture/release-engineering.md`.
The component note holds its path mapping; this section describes the current browser shard architecture.
Workflow derivations and budgets remain in `.github/ci-notes/dispatch-browser.md`.

### Browser shard execution and reports

`packages/dispatch/BUILD.bazel` declares eighteen public shard tests: six each for the `full`, `pull-request` and `references` lanes.
Each is a `with_tools_test` from `bazel/tools/defs.bzl`.
Its one tool wrapper, `bazel/tools/with-tools.sh`, resolves and activates the declared Bun, frozen Bun checkout install and PostgreSQL clients, then executes `e2e_shard_command` with the public target's arguments.
That executable uses the existing `bazel/sh/checkout.sh` runner to enter `packages/dispatch`, set a private Playwright transform cache, and run the identity reader followed by `.github/scripts/dispatch-browser-shard-suite.sh`.
The configured executor reads invocation flags from `.github/ci/configurations.json`; `.github/scripts/dispatch-browser-shard-by-name.sh` invokes the same public targets without affected-target selection.
Neither path supplies another tool wrapper.

Each shard execution owns a short private directory under `RUNNER_TEMP` and starts its own SeaweedFS process from the browser image.
It prepares the `dispatch-e2e-objects` collection, waits for the owned store to serve the lane's bucket, and bounds readiness at 180 seconds before starting four Playwright workers.
The references lane uses a separate bucket and a separate store execution after the pull-request lane.
After the suite, including a failed suite, the target checks that writes did not grow the store, stops the processes it owns, collects diagnostics and removes its private runtime when cleanup succeeds.
The Playwright harness retains PostgreSQL ownership: `e2e/global-setup.ts` and `e2e/harness-pool.ts` create the worker stacks, `e2e/harness-postgres.ts` starts each stack's isolated PostgreSQL from the image's `/usr/lib/postgresql/18/bin`, and global teardown stops the stacks.
Declaring PostgreSQL clients does not start a server or transfer that lifecycle to the workflow.

The targets declare source, fixture, configuration and tool runfiles as Bazel inputs.
The workflow separately projects the prepared runtime through `runtime-inputs browser <lane>` and the shared `runtime-inputs services` encoder in `tools/bazelci`.
`LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` key the browser image and container options, the supplied executables and their modes, built dashboard and contracts, generated API types and OpenAPI document, browser-side tools and libraries, PostgreSQL server bytes and connection limit.
The full lane also keys the historical dashboard and its `COMMIT` file.
`setup-bazel` supplies `LEGION_RUNNER_TOOLS` for the runner's tools and libraries.
The workflow writes the five per-run identity fields to `RUNNER_TEMP/run-identity.env`, which no test declares as an input.
The identity reader exports them only when a test executes, so they do not enter test action keys; reused timing evidence keeps the identity of the execution that produced it.

The shard writes blob reports, selected and executed row lists, row counts, sampler readings, store and worker diagnostics, and available traces into `TEST_UNDECLARED_OUTPUTS_DIR`.
Bazel's Build Event Protocol (BEP) identifies those outputs after execution or test-result reuse.
The configured action retains the invocation's testlogs beside its BEP, and `.github/scripts/dispatch-browser-shard-outputs.sh` restores only that target's report, diagnostic and trace directories for the existing uploads.
It percent-decodes a file URI's source path while keeping the BEP output name as the destination.
The restorer clears those upload directories between lanes, requires the shard's reports and storage receipts, and fails when Bazel has not materialized a required output.
It prefers retained first-invocation testlogs over live testlogs that a fresh comparison could replace.

All eighteen public targets retain `browser`, `daily-compare` and `external`.
`daily-compare` registers a target with the shared cached/fresh comparator; registration is not evidence that a scheduled pair executes or has passed.
Each target remains external until its own matching daily-main cached/fresh pair supports a later eligibility change.

## Component notes

`.dispatch/architecture/` holds one note for each component, which Dispatch imports as the project's architecture model.
`packages/envoy/cmd/architecture-check` judges the notes as Dispatch's importer does.
Each package's `ARCHITECTURE.md` links the notes of its components.
The root notes are:

- `.dispatch/architecture/legion.md`: the root of the model.

- `.dispatch/architecture/skills.md`: the skill catalogs and their distribution.

- `.dispatch/architecture/release-engineering.md`: the cross-package CI and release automation.

When a component's responsibilities or dependencies change, update its package's `ARCHITECTURE.md`.
When its code layout or dependencies change, update the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note.
Make each update in the same pull request as the change.
