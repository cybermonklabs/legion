# Claude Envoy architecture

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch;
`codex/` and `src/codex/` are the Codex CLI plugin, `@sjawhar/codex-envoy`, built from this source.
`AGENTS.md` says how to work in it, and `README.md`, "Architecture", says how each part behaves.

## Components

- `src/envoy-channel-server.ts`: the MCP stdio server, the session's Envoy ingress, which serves the `envoy_*` tools.

- `hooks/mod.ts`: the mod, which writes into a terminal session; `hooks/mod-writer.ts` decides whether a message becomes a prompt or a row.
  Inert `session.context` writes always append and never join the message writer's unread or prompt paths.

- `src/session-context.ts`: journals stable context ids in native transcript rows and fsyncs them before the daemon can acknowledge them.
  `hooks/session-hook.ts` restores records that prompt recovery or compaction removed from the active parent chain.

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

- Every ordinary message into a terminal session goes through the mod's `session.message`.
  Idle-release explanations and recreated-workspace disclosures instead use `session.context`.
  Those context writes call `$.session.append` without `$.prompt.submit`, unread tracking, pointer prompts or the active bridge inbox.
  Their native user-meta rows carry `sessionId`, `uuid`, `parentUuid` and text containing the stable context id.
  The transcript, rather than plugin-data or `$.store`, survives pod replacement.
  The claim-lifetime consumer starts after registration without holding `claims/ready` and acknowledges only after the journal's readback and fsync.

- Every registry write goes through the session's one `serialized` chain, and nothing in it waits without a bound, since shutdown's deregistration queues behind it.

## Component notes

- `.dispatch/architecture/claude-envoy-bridge.md` at the repository root: the Claude Code plugin.
