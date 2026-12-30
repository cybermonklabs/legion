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

## Write receipts and recovery

Protected retries preserve the method, route, caller, idempotency key and exact body bytes.
An ordinary HTTP 429 can supply the reported status and code if the operation remains unconfirmed.
On `dispatch result`, a complete broker limiter or verifier refusal can pace another send within the same deadline.
The client starts no result retry in the final 14 seconds of the 60-second deadline.

`dispatch result` confirms a 201 only when the echoed key, result identity and submitted facts match and the recording repository and check-run ID match the grant.
An invalid 201 or a terminal answer-loss marker gives exit 1, `write_outcome_unknown` and the observed status when available.
A valid submitted commit permits a `read_back` command. An invalid commit requires finding the full commit the job tested before reading its results.
`ci-report` counts only confirmed result IDs and reports read-back for an unconfirmed or interrupted child.
Run the read with a credential authorized for the project before starting another write.

Raw `dispatch api` issue creation and document edits each send one application request.
The server receipt binds the request nonce and bytes, resolved resource, status and final response bytes.
An edit that reports lost operation indexes gives document read-back. An edit whose loss verdict is unknown also needs read-back.
The three edit routes continue to return the same response JSON, including a genuine no-op.

Deploy the broker's result-run projection first, then the `agent-secrets` wrapper that binds `DISPATCH_RESULTS_RUN` to the presented placeholder, then the client that checks this binding.
Deploy the Dispatch raw write receipt producer before the client that requires those receipts.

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
