# Envoy for the Codex CLI

`@sjawhar/codex-envoy` is Legion's Envoy and Dispatch plugin for the Codex CLI.
A Codex session that loads it registers with Envoy under its own session id and shows on Dispatch's
Agents page with a live view of its conversation.
Messages sent to it from the Agents page (Aside, BTW and Steer) and messages on Dispatch issues
routed to it arrive in its conversation, and its `dispatch` tool runs the `dispatch` command as
the session.
It ships the Dispatch skills.

The tool runs only the explicitly allowed Dispatch subcommands, as the thread Codex names in `_meta.threadId`.
Envoy tools on the shared app server also require `_meta.threadId`, not alternate turn metadata.
Unknown commands, `proxy`, `login`, `api --method` and `result --project` are refused before a child starts.
Its target and credential come from the server's own configuration, never a checkout's `.envoy/envoy.json`, `.env` or `bunfig.toml`.
Relative credential-file and sign-in-directory settings resolve against the server's directory, not the checkout's.
Where the machine's identity is a device login, an allowed command's routine refresh of that existing sign-in rewrites its one shared file, `AGENT_SECRETS_DEVICE_LOGIN_FILE` or `~/.config/legion/device-login.json`, keeping the same sign-in.
Ordinary commands can still start these fixed helpers, with no argv, working directory or environment chosen by a tool argument:

- `tmux display-message -p -t "$TMUX_PANE" …` for the pane from the server's environment.
- `jj git remote list` and `git remote get-url origin` for repository metadata in the server-chosen directory.
- A `!` token command from the account's own envoy.json, under `/bin/sh` in that file's directory.
  A checkout's `!` token is refused.

Trust the plugin's hooks when Codex asks. Envoy registers each thread after its first prompt,
including plain `codex` and `codex agents` threads on the shared app server. Each shared thread
gets its own messages, leaves the Agents page when Codex unloads it, and reappears under the same
id when resumed. Sessions in their own process, such as `codex --no-daemon` or `codex exec`, also
register.
Codex asks again for each new version of the plugin. When Codex installs a new version, it deletes
the old version's directory; a session started from the old version keeps its Envoy and `dispatch`
tools, but Codex runs none of its hooks again, so restart that session.

```bash
codex plugin marketplace add cybermonklabs/legion
codex plugin add codex-envoy@legion-plugins
```

The package's `bin/dispatch` is the `dispatch` command for a terminal, and its npm `bin`.
The plugin's `dispatch` tool ends a command after 13 min 20 s, room for a write Dispatch is still running to settle, and refuses `dispatch proxy` and `dispatch login`, so those run there, such as the device login of a machine with no identity of its own:

```bash
"${CODEX_HOME:-$HOME/.codex}"/plugins/cache/legion-plugins/codex-envoy/<version>/bin/dispatch login --device --person <address>
npx --package @sjawhar/codex-envoy dispatch login --device --person <address>
```

The SessionStart answers hook leaves messages marked `targeted: true` out of its reference list
until this session has taken them, including on resume before their frames arrive.
During a turn, PostToolUse records a take only after its hook output has flushed to Codex.
The inbox's `taken/` rename is only a reservation.
Idle deliveries and the turn-end sweep queue a line with Codex's `thread/queue/add`, through the local app-server daemon or an app server of the plugin's own; its answer means stored, not consumed.
Before each queue, the server gives the line a version-7 client id of its own and keeps the fitted text, with the message's take and its original recipient, under that id in the thread's inbox, `codex-inbox/<encoded-thread>/sent/<client id>.json`.
It records a take only when a transcript user row carries that very client id.
A row of the same words typed at the terminal, or queued by hand with `codex queue`, takes nothing.
A SessionStart context too long for one hook's context hands Codex its start, and the rest reaches the session at its next prompt or tool call.
A person's Send and a card are taken alike.
Each later read of the transcript, after a server restart too, records the same takes, and a take keeps its original recipient across `/new`; reading the inbox at startup alone records no take.
Cards carry a separate take id, not the id that describes a person's own user turn.
Aside enters the conversation; BTW counts after its side answer posts, and a command refusal
counts after its final reply posts.
A `!` line is plain input, not a shell command.
Takes are immutable files in `turns/<encoded-session>.taken/` under `PLUGIN_DATA`.
Every reader and writer falls back to `CLAUDE_PLUGIN_DATA` when `PLUGIN_DATA` is unset or blank.
The server also derives the installed plugin's data directory when both values are unset or blank.
The hook reads no handled attempt or old inbox rename as proof.
Unset or unreadable state excludes targeted items and logs why; lists from servers without the
flag and unrelated items are unchanged.
The shared stale-session sweep removes takes only after 30 days of total session-state inactivity, not by marker age; cached/cut records count as activity and are not removed.
After that full cleanup, a fresh response at an old cut can exclude a previously taken targeted message whose take was removed, without changing unrelated items.
A queued message's take is the exception: its record lives in the inbox's `sent/`, which the sweep keeps, so a resumed session's server records it again when it reads the transcript.

It is built from the same source as the Claude Code plugin, `@sjawhar/claude-envoy`, whose README
describes both hosts: https://github.com/cybermonklabs/legion/tree/main/packages/claude-envoy
