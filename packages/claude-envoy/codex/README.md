# Envoy for the Codex CLI

`@sjawhar/codex-envoy` is Legion's Envoy and Dispatch plugin for the Codex CLI.
A Codex session that loads it shows on Dispatch's Agents page with a live view of its conversation.
Messages sent to it from the Agents page (Aside, BTW and Steer) and messages on Dispatch issues
routed to it arrive in its conversation, and its `dispatch` tool runs the `dispatch` command as
the session.
It ships the Dispatch skills.

## Envoy tool approvals

`envoy_whoami` reads the current session's identity locally. The plugin marks it read-only.
`envoy_send` writes a message to another session. Codex decides whether to allow it.
If Codex says `MCP tool call requires approval, but approval policy is never`, the call stopped
before it reached Envoy. No message was sent. If the operator changed permissions during a
turn, check the effective permissions on the next turn before retrying. A fresh Full Access
turn normally needs no extra approval setting.

An operator can allow direct messages without a prompt for a single invocation of Codex.
For the `legion-plugins` marketplace, the option applies to `envoy_send` alone.

```bash
codex -c 'plugins.codex-envoy@legion-plugins.mcp_servers.envoy.tools.envoy_send.approval_mode="approve"'
```

To apply the same choice to **every session using a configuration**, including sandboxed
sessions, an operator can put the following entry in that configuration's `config.toml`.

```toml
[plugins."codex-envoy@legion-plugins".mcp_servers.envoy.tools.envoy_send]
approval_mode = "approve"
```

Either setting permits sends to any session the listener accepts. It does not grant topic
publishing or role changes. Leave it out where sends need review. To require a prompt for
identity checks under ordinary sandboxed operation, set `approval_mode = "prompt"` for
`tools.envoy_whoami` on this server.

## Dispatch tool

The tool runs only the explicitly allowed Dispatch subcommands and requires Codex to name the calling thread in `_meta.threadId`.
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

## Installation and session registration

Trust the plugin's hooks when Codex asks.
Outside a registered pod, Envoy and Dispatch use the thread's own id after its first prompt.
Each shared thread gets its own messages, leaves the Agents page when Codex unloads it, and reappears under the same id when resumed.
Outside a pod, sessions in their own process, such as `codex --no-daemon` or `codex exec`, also register.
In a registered pod only the app server of the Codex whose process ID the launcher puts in `CODEX_ENVOY_POD_REGISTRATION_PID` registers with Envoy and takes messages from the NATS hub, even when the app server runs inside the Codex terminal process.
It uses `AGENT_SESSION_OMP_ID` to sign in through Cipher, as do the Codex hooks and the `dispatch` tool, including in a second Codex process.
One loaded thread receives the pod's messages at a time; its Codex id still selects its transcript, inbox and delivery into Codex.
Codex asks again for each new version of the plugin. When Codex installs a newer version, it deletes
the old version's directory, and a session started from the old version puts it back within a second
or two, so the hooks of a turn that is running go on. A terminal session starts its next turn on the
newer version: approve the new hooks in that session, or restart it. After you remove the plugin or
install an older version, restart each running session: it keeps its Envoy and `dispatch` tools, but
Codex runs none of its hooks again.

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
Only the root's hooks take from the inbox, with no `agent_id` and a thread ID in the `transcript_path` rollout file name that matches `session_id`.
A spawned sub-agent, the inline `/review` delegate and a hosted worker (from Codex source analysis; no run has tested one), which Codex runs with the root's `session_id` but their own rollouts, take nothing; so does a call with no transcript path. Their messages wait for the root's next tool call or the turn-end sweep.
The inbox's `taken/` rename is only a reservation.
Idle deliveries and the turn-end sweep use Codex's `thread/queue/add`.
Ordinary sessions use the local app-server daemon or an app server of the plugin's own, and managed workers use their private Unix socket.
The queue's answer confirms storage. A transcript row carrying the exact client ID confirms consumption for an ordinary session.
The server keeps the fitted queue text's digest and the original recipient in `codex-inbox/<encoded-thread>/sent/<client id>.json`.
A managed Send keeps its native client ID through handoff and recovery. The managed lifecycle records its take from the protected parent input receipt or confirmed hook completion.
A status line for an Envoy outage or recovery waits for PostToolUse and starts no turn. A line longer than one hook context is cut in its middle.
When SessionStart context exceeds the hook's limit, Codex receives the start and the rest waits for the next prompt, tool call or turn-end sweep.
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
