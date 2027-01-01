# Claude Envoy

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch;
`codex/` and `src/codex/` are the Codex CLI plugin, `@sjawhar/codex-envoy`, built from this source.
`README.md` has the architecture, the bundle and release, the commands and the smokes.
`ARCHITECTURE.md` holds the plugin's design: its parts, the invariants each message, registry write and record keeps, the decisions with their reasons, and how it is built and released.

## Rules

- Nothing commits `dist/` or `legion/`; the release builds them.

- A change that makes `scripts/build.ts` or `scripts/verify-build.sh` read a new file adds it to the `claude_envoy` entry of `.github/release-version-args.json` when that entry's `paths` do not already cover it.

- See [ARCHITECTURE.md](ARCHITECTURE.md) for relay registration, message delivery and Legion hook placement.
