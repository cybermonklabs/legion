# Envoy for the Codex CLI

`@sjawhar/codex-envoy` is Legion's Envoy and Dispatch plugin for the Codex CLI.
Start Codex with `dispatch codex` on Linux to use the plugin's Dispatch and Envoy tools.
A thread with a transcript registers when its trusted session-start hook runs and shows on Dispatch's Agents page with a live view.
Messages routed to it through Dispatch arrive in its conversation.
It ships the Dispatch skills.

The tool runs only the explicitly allowed Dispatch subcommands, as the thread Codex names in `_meta.threadId`.
Envoy tools also require `_meta.threadId`.
Unknown commands, `codex`, `proxy`, `login`, `api --method` and `result --project` are refused before a child starts.
Its target and credential come from the server's own configuration, never a checkout's `.envoy/envoy.json`, `.env` or `bunfig.toml`.
Relative credential-file and sign-in-directory settings resolve against the server's directory, not the checkout's.
Where the machine's identity is a device login, an allowed command's routine refresh of that existing sign-in rewrites its one shared file, `AGENT_SECRETS_DEVICE_LOGIN_FILE` or `~/.config/legion/device-login.json`, keeping the same sign-in.
Ordinary commands can still start these fixed helpers, with no argv, working directory or environment chosen by a tool argument:

- `tmux display-message -p -t "$TMUX_PANE" …` for the pane from the server's environment.
- `jj git remote list` and `git remote get-url origin` for repository metadata in the server-chosen directory.
- A `!` token command from the account's own envoy.json, under `/bin/sh` in that file's directory.
  A checkout's `!` token is refused.

Run `codex login` first if you are signed out of Codex.
Use `dispatch codex resume <thread-id>` or `dispatch codex fork <thread-id>` to reopen a thread.
You can also use `/resume` and `/fork` inside the terminal.
The launcher starts a private app server and removes Codex's native question tools and `send_message_to_user_async`.
The agent asks a person with `dispatch ask`.
Plain `codex`, `codex resume` and `codex exec` keep their native tools and have no Dispatch access.
If managed configuration sets a protected tool option, the model catalogue or the SQLite directory, the affected thread loses Dispatch access for its lifetime.

Trust the plugin's hooks when Codex asks so its threads can register and receive messages.
The Dispatch tool works before hook trust in an admitted thread.
Codex asks again for each new plugin version.
An already running plugin server retains its tools when Codex replaces its installed files, and the new hooks run after you restart and trust them.

```bash
codex plugin marketplace add cybermonklabs/legion
codex plugin add codex-envoy@legion-plugins
```

The package's `bin/dispatch` is the `dispatch` command for a terminal, and its npm `bin`.
Run `dispatch codex`, `dispatch proxy` and `dispatch login` from a terminal.
The plugin's `dispatch` tool allows up to 13 min 20 s for a command, including time for a Dispatch write to settle.
Use `dispatch login --device` to sign in a machine that has no identity of its own.

```bash
"${CODEX_HOME:-$HOME/.codex}"/plugins/cache/legion-plugins/codex-envoy/<version>/bin/dispatch login --device --person <address>
npx --package @sjawhar/codex-envoy dispatch login --device --person <address>
```

The SessionStart answers hook leaves messages marked `targeted: true` out of its reference list
until this session has taken them, including on resume before their frames arrive.
During a turn, the PostToolUse hook takes a staged message only in an admitted thread and records the take after its output flushes to Codex.
The relay holds other messages until the thread is loaded, idle and admitted, then submits them over its connection to the session's app server.
It takes untaken submissions back before a cold resume or fork.
If the thread is refused, the relay holds its messages and removes staged messages from the hook's inbox.
The app server's private SQLite directory keeps its pending messages out of a plain Codex resume.
The plugin records a queue take from the transcript using the submission's version-7 UUID, so two messages with the same words retain distinct receipts.
The inbox's `taken/` rename is only a reservation.
Before each queue, the server gives the line a version-7 client id of its own and keeps the fitted text, with the message's take and its original recipient, under that id in the thread's inbox, `codex-inbox/<encoded-thread>/sent/<client id>.json`.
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
