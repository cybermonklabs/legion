# Envoy client

Shared HTTP transport, tool contract, inbound delivery renderer, and consumer delivery for Envoy
hosts. pi-envoy and claude-envoy consume these modules rather than maintaining host-specific
envelope parsers.

This package has no release of its own, so it takes no changelog entries. `CHANGELOG.md` is history.

## Running the suite

`bun run test` runs two `bun test` commands, each with the row-deadline preload (which
`bunfig.toml` loads for every `bun test` here) and one
`--timeout`, the command's guard: 45000 ms for the first, and 120000 ms for the second, which runs
the two files whose rows take far longer than the rest once they set no guard of their own
(`broker-credential-signins.test.ts` and `dispatch-write-outcomes.test.ts`); the first runs every
other file.

Bun reads the guard from the command line alone.
So a bare `bun test <file>` here has the command-line guard of Bun's 5,000 ms default.
For the whole local suite, run `bun run test`.

In Bazel, `//packages/envoy-client:bun_test_dispatch_io` covers the raw Dispatch
API over HTTP and the subprocess cases of `dispatch-bin.test.ts`,
`dispatch-delivery-rank.test.ts` and `dispatch-next-issue.test.ts`.
`:bun_test_dispatch_config_cli` and `:bun_test_dispatch_config_shapes` each run one
config subprocess file under its own 60-second limit, so neither file's process starts
count against the other's deadline or against `:bun_test_dispatch_io`'s.
These three targets start the declared `dispatch_cli_bundle` (`test/dispatch-entry.ts`),
which Bazel builds once from `bin/dispatch.ts`, with the same Bun executable in each child.
One case of `dispatch-delivery-rank.test.ts` starts the source entry, as
`bun packages/envoy-client/bin/dispatch.ts` runs from a checkout. Apart from that case,
no child transpiles the client's sources again.
Other targets start `bin/dispatch.ts`: `:bun_test_dispatch_proxy`
(`dispatch-job-result.test.ts`), `:bun_test_dispatch_subcommands`
(`results-reading-one-line.test.ts`), the three `entry_` parts of
`:bun_test_dispatch_cli`, the targets of `dispatch-proxy-process.test.ts`, and
15 stack lanes: the three `:bun_test_ci_report*` targets,
the three `:bun_test_ci_results*` targets, `:bun_test_ci_result_refusal_log`, and the
eight lanes whose test runs the CLI through `test/dispatch-cli-live.ts`
(`comment_mention`, `design_gate_advice`, `followers`, `issue_blocker`,
`moved_approval_advice`, `result_role`, `retired_document_read` and
`typed_block_insert`). In `BUILD.bazel`, the `bin/dispatch.ts` entry of
`_RUNTIME_READS` names each test file and test helper in this package that starts
it under Bazel. Targets in other packages take the CLI through the public
`:dispatch_cli` filegroup.
`:bun_test_dispatch_subcommands` runs focused command cases such as artifact uploads
and historical reads.
`:bun_test_device_login` runs the device sign-in and cross-process credential refresh tests.
`:bun_test_dispatch_cli` and `:bun_test_dispatch_proxy_process` each run part of
one test file, `dispatch-cli.test.ts` and `dispatch-proxy-process.test.ts`.
The targets that `envoy_bun_test_parts` names after them in `BUILD.bazel` run the
file's other rows, so running a whole file takes them all.

## NATS connection

A `wss://` server uses TLS WebSocket with the runtime's trusted certificate authorities; its
default port is 443. WSS and TCP addresses cannot be mixed in one server list. WSS reconnects to
the configured addresses, not server-advertised addresses, so a private load balancer remains the
route after a hub restart.

This package's two stall files run from this directory
through a script each, `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:nats`
(`src/__tests__/nats-stall.test.ts`) and `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:session`
(`test/session-stall.ts`, whose name `bun test` does not discover). The newer-subject delivery row
(`src/__tests__/newer-subject-delivery.test.ts`) runs the same way, through
`LEGION_E2E_ENVOY_STACK=1 bun run test:newer-subject`. In Bazel, run
`//packages/envoy-client:bun_test_nats_stall`, `:bun_test_session_stall`, or
`:bun_test_newer_subject_delivery` without setting that variable. Each target sets it
and starts the toolchain it declares. `:bun_test_nats_auth` also starts a declared
NATS binary for the session authentication and reply grant tests.

The local client tests run in separate small Bazel targets: `:bun_test_connections` covers broker,
NATS and token-file tests, `:bun_test_settings` covers settings, and `:bun_test_transport` covers
listener calls. Each retains the same tests and the small target's 60 s limit.

Run `bazel test //packages/envoy-client:bun_test_delivery` for the delivery and
card-rendering tests, including the deeply nested payload cases.

## The listener's relay socket

A session whose settings say `ENVOY_INBOUND=listener` takes its inbound messages through the
listener's relay socket rather than NATS, so an agent on a machine outside the deployment's network
reaches Envoy over HTTPS alone.
The socket carries neither the connection probe nor the agent stream, so a host opens no live view over it, and the start notice says so.

## Dispatch

### The `dispatch` command

Agents reach Dispatch through one command, `dispatch <command> [flags]`, which each host plugin
bundles from `bin/dispatch.ts` into its `dist/dispatch.js` and puts on its agents' shell `PATH`
through a `bin/dispatch` shim.

### `dispatch proxy`

`dispatch proxy --socket <path> [--dry-run] -- <command> [<argument>...]` runs `<command>` with a
proxy to Dispatch on a unix socket (`src/dispatch-proxy.ts`). No Dispatch spec defines it.
`src/dispatch-proxy-command.ts` holds its parser, its help and its exit line, and
`dispatch proxy --help` prints the help.
