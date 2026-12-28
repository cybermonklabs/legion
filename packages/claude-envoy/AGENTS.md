# Claude Envoy

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch;
`codex/` and `src/codex/` are the Codex CLI plugin, `@sjawhar/codex-envoy`, built from this source.
`README.md` has the architecture, the bundle and release, the commands and the smokes.
`ARCHITECTURE.md` holds the plugin's design: its parts, the invariants each message, registry write and record keeps, the decisions with their reasons, and how it is built and released.

## Rules

- Nothing commits `dist/` or `legion/`; the release builds them.

- A change that makes `scripts/build.ts` or `scripts/verify-build.sh` read a new file adds it to the `claude_envoy` entry of `.github/release-version-args.json` when that entry's `paths` do not already cover it.

- Subscribe the session's relay subject before any registration under its id, and read the id from the shared `SessionIdentity` at each use:
  a `/clear` moves the session to a new id.

- Hand the relay the nats.js `Msg` itself, never a copy: its `data`, `headers` and `reply` are prototype getters that an object spread drops.

- The Legion hook entries go in each role's `legion/roles/<role>/legion/hooks/hooks.json` (`LEGION_HOOKS` and `writeLegionHooks` in `scripts/build.ts`), never `hooks/hooks.json`:
  a plain install has no `legion` server, so each would fail on every turn.
