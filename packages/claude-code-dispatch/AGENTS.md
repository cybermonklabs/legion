# Claude Code Dispatch

`@sjawhar/claude-code-dispatch` is the Claude Code plugin for Dispatch.
It depends on `@sjawhar/claude-envoy` for Envoy messaging and the host-abi interface.

## What it ships

- `bin/dispatch`: the Dispatch command on PATH.
- SessionStart hooks: open-asks summary, dispatch-first skill, and answers.
- Stop hook: stale-ask check at turn end.
- UserPromptSubmit hook: session title recording.
- An MCP server that connects to the Envoy plugin's host-abi socket for person's turns.
- Dispatch skills: `dispatch-first`, `using-dispatch`, `dispatch-writing-specs`, `dispatch-decision-support`, `asking-well`, `spec-statement-review`, `plain-words`, `asd-ste100`.

## Rules

- Nothing commits `dist/`; the release builds it.
- The plugin refuses to start without `claude-envoy`.
