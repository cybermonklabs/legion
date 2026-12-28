# Dispatch client architecture

`@legion/dispatch-client` holds the Dispatch HTTP client and the `dispatch` command.

The Dispatch plugins bundle it: `pi-dispatch` for Oh My Pi, `claude-code-dispatch` for Claude Code and `codex-dispatch` for Codex.
The Dispatch merge bot's Bazel targets and scripts that run the command use the bundle at `//packages/dispatch-client:dispatch_cli_bundle`.
`envoy-client` holds only Envoy code; no `dispatch-*.ts` module belongs there.

## Parts

- The `dispatch` command: derived from the Dispatch tool specs in `@legion/contracts`, entry point at `bin/dispatch.ts`, build script at `scripts/build-dispatch-cli.sh`.

- The Dispatch HTTP client: `src/dispatch-http.ts` and the request credential pipeline.

- Dispatch settings: the config file section, URL resolution and credential binding that each session reads at start, split from envoy-client's settings by maps 15--17.

## Invariants

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change, not an edit here; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles.
`scripts/build-dispatch-cli.sh` bundles the `dispatch` command for the Dispatch plugins and for Envoy's Dispatch builds (`packages/envoy/scripts/build-dispatch-build.sh`).
The one Bazel label for the `dispatch` command is `//packages/dispatch-client:dispatch_cli_bundle`, so the Dispatch merge bot's targets and the tests under `scripts/` that run the command use the same build.

## Where to start

- `src/dispatch-command.ts`: how the `dispatch` command is derived.

- `src/dispatch-http.ts`: the HTTP client to the Dispatch service.

- `src/dispatch-config.ts`: how a session resolves its Dispatch URL and credentials.
