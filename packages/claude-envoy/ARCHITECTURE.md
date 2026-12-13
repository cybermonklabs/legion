# Claude Envoy architecture

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch;
`codex/` and `src/codex/` are the Codex CLI plugin, `@sjawhar/codex-envoy`, built from this source.
`AGENTS.md` says how to work in it, and `README.md`, "Architecture", says how each part behaves.

## Components

- `src/envoy-channel-server.ts`: the MCP stdio server, the session's Envoy ingress, which serves the `envoy_*` tools.

- `hooks/mod.ts`: the mod, which writes into a terminal session; `hooks/mod-writer.ts` decides whether a message becomes a prompt or a row.

- `bin/dispatch`: puts the `dispatch` command on the Bash tool's `PATH`.

- `src/legion-*.ts`: the Legion phase worker, which the server runs in a pane `legion claude-bridge` launched.

- `scripts/build.ts`: builds the bundles and each role's plugin row under `legion/roles/<role>/`.
  Each row uses pi-legion's canonical `agents/` definitions.

## Dependencies

- The package declares no runtime dependency: its executables ship as single-file Bun bundles that inline every dependency, the workspace packages `@legion/envoy-client`, `@legion/pi-shared`, `@legion/contracts` and `@legion/cipher-client` among them (`README.md`, "The bundle").

- The Legion modules the server runs, the daemon client, the claim boot, the `legion` tool's phase ops and the phase reminder among them, come from `@legion/pi-shared`, which pi-legion runs too (`packages/pi-shared/ARCHITECTURE.md`).

## Interfaces

- Render inbound messages only through `renderInbound` (`@legion/envoy-client/delivery`).

- Register the capabilities `sessionCapabilities` computes, never a constant, and read role records through `roleHeldBy` and `mayActOnRoleRecord` (`@legion/envoy-client/transport`), which pi-envoy shares.

- No Dispatch call goes through the MCP server, and no permission relay is carried: no reply path here authenticates its sender.

- Every message into a terminal session goes through the mod's `session.message`.

- Every registry write goes through the session's one `serialized` chain, and nothing in it waits without a bound, since shutdown's deregistration queues behind it.

- The claim boot returns ready or stopped separately from its early capability and deferred Envoy role claim.
  Ordinary phase hooks remain capability-based while ready waits.
  Only returned ready installs resume work and the lease-marked contact schedule, and server shutdown cancels startup, contact reporting and pending Legion requests.
  The channel server excludes the bridge's `/rename` seed while remembering real turns that arrive before registration answers.

- Legion handoff retries use the MCP request id and cancellation signal.
  Each attempt passes its signal through record reads, fresh grants and completion writes; local handoff work is excluded from daemon-wait accounting.

## Component notes

- `.dispatch/architecture/claude-envoy-bridge.md` at the repository root: the Claude Code plugin.
