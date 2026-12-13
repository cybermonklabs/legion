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

- Graph-audit checkers read native query facts through `bazel/bazel_patterns.py`, which owns live, record and replay behavior and validates each raw request and answer.
  `bazel/graph-records.sh` prepares per-check publications and source-HEAD gates; it is not the configured planner or the Go runner.
  `bazel/graph_records.bzl` validates the source records with the same parser before copying raw bytes through one watched `@graph_records` repository.
  Its repository-time validator uses the Bazel client's `python3`; `graph_audit_test` in `bazel/sh/defs.bzl` runs checkers over declared source and fact copies.
  The configured catalog owns each graph entry's checker identity and optional combined step bound, independently of its executor-job deadline.
  Shared `InvocationProjection` preserves workflow admission and setup without publishing records.
  The Go runner prepares each admitted graph invocation before starting its native Bazel producer and verifies source HEAD and tracked state afterward under one deadline.
  The existing follower owns native verdicts and failure recovery; a confirmed failure survives later gating, evidence loss or cancellation.
  Graph transport binds only that native invocation, and only graph targets inherit its source HEAD.
  Existing lint pull-request gates and held placement still apply.

- Shared CI archives read their row and digest from `.github/ci-tools.yaml` through `bazel/ci_tools.bzl`.
  `ci_tool` in `bazel/tools/repositories.bzl` selects the host's row without another downloader.
  Rootless archives retain their entries; existing archive callers strip their archive-named directory by default.
  `with_tools_test` supplies the declared runfiles and environment; its harness composition preserves the underlying runner's arguments.
  The release fold targets use declared changie, and the common Darwin-vet macro uses the complete SDK selected by `go.work`.
  Other host-Go callers keep their existing environment forwarding.

- `packages/test-fixtures` depends on no workspace package, and each of the nine other TypeScript packages depends on it for its tests alone.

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
