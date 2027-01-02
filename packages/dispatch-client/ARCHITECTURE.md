# Dispatch client architecture

`@legion/dispatch-client` is the package for the Dispatch HTTP client and the `dispatch` command.
Its `BUILD.bazel` bundles the dispatch CLI from `envoy-client`'s sources; the source modules have not moved here yet.
A later map moves the `dispatch-*.ts` modules, `bin/dispatch.ts` and `scripts/build-dispatch-cli.sh` from `envoy-client` into this package.

The Dispatch plugins bundle it: `pi-dispatch` for Oh My Pi, `claude-code-dispatch` for Claude Code and `codex-dispatch` for Codex.
The Dispatch merge bot's Bazel targets and scripts that run the command use the bundle at `//packages/dispatch-client:dispatch_cli_bundle`.

## Parts (after the source move)

- The `dispatch` command: derived from the Dispatch tool specs in `@legion/contracts`, entry point at `bin/dispatch.ts`, build script at `scripts/build-dispatch-cli.sh`.
  Until the move, these live in `packages/envoy-client`.

- The Dispatch HTTP client: `dispatch-http.ts` and the request credential pipeline.
  Until the move, `src/dispatch-http.ts` is in `packages/envoy-client`.

- Dispatch settings: the config file section, URL resolution and credential binding that each session reads at start, to be split from envoy-client's settings by maps 15--17.

## Invariants

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change; multiword names come from `MULTI_WORD_COMMANDS` in `envoy-client/src/dispatch-command.ts` until the move.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles.
The `BUILD.bazel` here pulls `//packages/envoy-client:dispatch_cli` and `//packages/envoy-client:srcs`, then runs `envoy-client/scripts/build-dispatch-cli.sh` to produce the bundle.
The one Bazel label for the `dispatch` command is `//packages/dispatch-client:dispatch_cli_bundle`, so the Dispatch merge bot's targets and the tests under `scripts/` that run the command use the same build.

## Where to start

Until the source move, read these in `packages/envoy-client`:

- `src/dispatch-command.ts`: how the `dispatch` command is derived.

- `src/dispatch-http.ts`: the HTTP client to the Dispatch service.

- `src/dispatch-config.ts`: how a session resolves its Dispatch URL and credentials.

## Component notes

- `.dispatch/architecture/dispatch-client.md` at the repository root: the Dispatch client.
