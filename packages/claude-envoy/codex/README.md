# Envoy for the Codex CLI

`@sjawhar/codex-envoy` is Legion's Envoy and Dispatch plugin for the Codex CLI.
A Codex session that loads it registers with Envoy under its own session id and shows on Dispatch's
Agents page with a live view of its conversation.
Messages sent to it from the Agents page (Aside, BTW and Steer) and messages on Dispatch issues
routed to it arrive in its conversation, and its `dispatch` tool runs the `dispatch` command as
the session.
It ships the Dispatch skills.

That holds for a session in a `codex` process of its own, such as the terminal on Codex 0.154.0
or `codex exec`.
Codex's shared app server runs several sessions in one process (`codex agents`, a plain `codex`
that joins a running one, and on Codex 0.170.0 every terminal session), and there the plugin
registers no session with Envoy: such a session gets no Envoy messages and does not show on the
Agents page, though its `dispatch` tool and its Dispatch hooks still work.

A Dispatch acceptance reserves the Send but does not prove a native write.
The plugin confirms a native `UserMessage`, or a native `hooks.additional_context` row for an inbox message.
Neither `codex queue` success nor the plugin's hook-taking file is a write receipt.
A known durable queue handoff is kept separately and is not enqueued a second time after restart.
A resumed slash command retries a missing refusal reply without running the command.
Dispatch keeps a reply that already committed.

Codex 0.154.0 has an unresolved native boundary.
Its CLI creates a new client message id on every queue invocation.
Its queue deletes an item after `start_turn_if_idle` reports `Started`, before rollout persistence is guaranteed.
A process can therefore stop after native queue commit but before the plugin records that handoff.
Repeating the CLI in that window can duplicate the durable item.
The plugin cannot prove exact-once recovery for that window from queue absence and transcript absence.
No native write receipt is inferred from either absence.
This limitation is separate from the covered accept-before-handoff and missing slash-refusal windows.

```bash
codex plugin marketplace add cybermonklabs/legion
codex plugin add codex-envoy@legion-plugins
```

The package's `bin/dispatch` is the `dispatch` command for a terminal, and its npm `bin`. The
plugin's `dispatch` tool ends a command after 120 s, so a command that waits for a person runs
there, such as the device login of a machine with no identity of its own:

```bash
"${CODEX_HOME:-$HOME/.codex}"/plugins/cache/legion-plugins/codex-envoy/<version>/bin/dispatch login --device --person <address>
npx --package @sjawhar/codex-envoy dispatch login --device --person <address>
```

It is built from the same source as the Claude Code plugin, `@sjawhar/claude-envoy`, whose README
describes both hosts: https://github.com/cybermonklabs/legion/tree/main/packages/claude-envoy
