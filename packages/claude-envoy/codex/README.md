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
A new thread in a registered pod, also by `/new`, goes on with the pod's session: its record, its role and its follows.
It gets what still waits for the older thread.
Outside a pod, a message that came over from the session that you left, by `/new` or `/resume`, can wait for a minute at most: the plugin first reads whether that session had shown it.
A notice of the plugin about the session that you left waits there until you go back to it, but goes to the new session where this Codex holds a role.
Codex asks again for each new version of the plugin. When Codex installs a newer version, it deletes
the old version's directory, and a session started from the old version puts it back within a second
or two, so the hooks of a turn that is running go on. A terminal session starts its next turn on the
newer version: approve the new hooks in that session, or restart it. After you remove the plugin or
install an older version, restart each running session: it keeps its Envoy and `dispatch` tools, but
Codex runs none of its hooks again.

The plugin's `UserPromptSubmit` hook is new. After the update that brings it, a person approves it in
Codex once. Until then nothing changes: after a `/resume` to a thread that Codex still holds, the
session that the person left keeps the Envoy registration and gets the messages. The notice that no
messages come, and the one that they come again, show only at a tool call until then.

The plugin's `PreToolUse` hook is new too, and needs the same approval.
While the `dispatch` tool has a Dispatch server and a credential that it can read, or trade at the secrets broker, it turns down Codex's own question tools (`request_user_input`, `request_user_input_async` and `send_message_to_user_async`) before they run, and tells the model to ask with `dispatch ask`.
So the model asks the person in Dispatch and not in the Codex terminal, and asks in its reply only when `dispatch ask` cannot post the question.
Where the `dispatch` tool says that Dispatch is off, Codex keeps the three tools.
It also keeps them where the `dispatch` tool cannot read its credential or trade it at the secrets broker, and where a credential file or sign-in directory is set as a relative path, which only the server can resolve.
The hook turns the tools down only while a plugin server of the same Codex process has recorded that it received the same `HOME`, and the same values of the variables in the plugin's `env_vars` list, as the hook.
So Codex keeps the tools where the hook's login shell sets or changes one of those variables.
It keeps them also where no plugin server of that Codex process has recorded this: before the server starts, and in a registered pod for a Codex other than the one in `CODEX_ENVOY_POD_REGISTRATION_PID`, whose server does not register.
For `PATH`, `USER`, `TMPDIR`, `TEMP`, `TMP`, `LANG` and `LC_ALL` the hook uses the values that the server recorded, so a `!command` token finds the same programs as in the `dispatch` tool, whatever `PATH` the login shell sets.
Until a person approves the hook, and while Codex runs with its hooks off, the tools still work beside Dispatch.

```bash
codex plugin marketplace add cybermonklabs/legion
codex plugin add codex-envoy@legion-plugins
```

The package's `bin/dispatch` is the `dispatch` command for a terminal, and its npm `bin`.
The plugin's `dispatch` tool ends a command after 13 min 35 s, room for a write Dispatch is still running to settle, and refuses `dispatch proxy` and `dispatch login`, so those run there, such as the device login of a machine with no identity of its own:

```bash
"${CODEX_HOME:-$HOME/.codex}"/plugins/cache/legion-plugins/codex-envoy/<version>/bin/dispatch login --device --person <address>
npx --package @sjawhar/codex-envoy dispatch login --device --person <address>
```

When the release list names `codex-envoy` for `envoy`, the package also exposes `bin/envoy` as
an npm command. The launcher uses the optional platform package or the verified release archive.
[Legion CLI packages](https://github.com/cybermonklabs/legion/tree/main/packages/legion-cli)

The SessionStart answers hook leaves messages marked `targeted: true` out of its reference list
until this session has taken them, including on resume before their frames arrive.
The server records a take in the session's own host-record file, `codex-host-records/<session>.jsonl` under `PLUGIN_DATA`; outside a registered pod the session's id is the thread's.
It does so once the message's complete row is in one of the session's rollouts and is synced to disk, and Envoy gets `done` only after that record is saved.
For 72 hours after the session took a message on a release without host records, a Retry of it does not show, and the plugin answers that attempt with the reason.
The inbox's `taken/` rename is only a reservation. Neither the PostToolUse hook's output nor a successful return of `codex queue` is a take: that return means stored, not consumed.
Automatic connection and registration retries and their recovery go to the log.
If Envoy withheld GitHub messages that it cannot replay, a warning waits in that thread's inbox.
The next prompt or tool hook shows it without a call to `codex queue`.
An unread GitHub warning survives a session switch or server restart.
The prompt hook takes only status items.
A warning about record storage goes away if storage recovers before the hook shows it.
The hook shows the end of a storage outage only if the thread saw its start.
A status item longer than the hook context is cut in the middle.
During a turn, the row is the hook context that Codex writes. The same text quoted by a person or printed by a tool takes nothing.
A card has a mark of its own, and its row takes the card with that mark. A card pasted at the terminal takes nothing.
A person's words have no mark, so before each `codex queue` run of them the server records the message with a digest of the exact input.
A row takes the newest run of the same input that began at most 40 seconds before the time in the row's version-7 client id.
An entry of Codex's queue is known in the same way, so the same words that somebody else queues in those seconds can be taken for the message.
Words typed at the terminal have a version-4 client id and take nothing, except in two cases.
Codex writes the client id in a second row. If it stops between the two, the first row takes the oldest run of the same input that Codex did not refuse, and the same words typed at the terminal count as the message.
An entry in Codex's queue whose client id tells no time is known by its words alone, whoever wrote them, but only for a message that names no person.
A person's message takes no such entry, since somebody can have typed the same words.
Every rollout of the thread counts, with the rows that going back or `/compact` took out of the conversation. A fork also counts what its source showed up to the fork.
While a rollout behind the thread is missing or unreadable, or the rollouts have lost a row that the records name, the session registers nothing and takes no messages.
Outside a pod, a fork waits so for a minute at most, and a source that it read before gets a minute of its own. It then goes on without that source, and a message in it can show a second time.
After a crash, Codex can be unable to say whether the agent had read a message. The message then comes again, and its last line says that it may be a repeat. An agent can act on such a message twice.
A row that is put right in the file counts again at the next read, without a restart.
A rollout that is archived or deleted while the session runs is still read, because the server keeps its file open. An archived one still counts at its new place.
A deleted one of the running thread no longer proves a take: new messages still reach Codex, but one that it shows gets no `done`.
In a registered pod the record names each thread that ran the session, and the rollouts of all of them count, archived ones too.
Codex answers nothing about the queue of an archived thread, so that queue counts as empty: a message that waits there shows in the running thread, and once more if a person takes the old thread out of the archive.
An older thread whose rollout is deleted stops nothing: what the record says is handled stays handled, and a message that only that rollout showed can show again.
An older thread's rollout that is there and cannot be read, or has lost a row that the records name, stops all messages as the running thread's does.
One that is damaged from its first row, or whose first row names a history that nothing can go on from, does not: the session goes on without what lies behind it, and the log names the rollout.
The plugin reads no rollout that Codex has compressed. With Codex's `local_thread_store_compression` on (it is off by default), a session that needs such an older rollout takes no messages, and the log names the file.
Only the root agent's hooks take items from the inbox.
PostToolUse takes each waiting item.
UserPromptSubmit takes status lines, including shell output and notices about message delivery.
A hook is the root's where Codex names no `agent_id` and the thread ID in the `transcript_path` rollout file name is the `session_id`.
A spawned sub-agent, the inline `/review` delegate and a hosted worker (from Codex source analysis; no run has tested one), which Codex runs with the root's `session_id` but their own rollouts, take nothing; so does a call with no transcript path. Their messages wait for the root's next tool call or the turn-end sweep.
Aside enters the conversation; BTW counts after its side answer posts, and a command refusal
counts after its final reply posts.
In a terminal session, a `!` line runs as a shell command in the session's working directory.
The next prompt or tool call in the same thread can read the output.
The launcher runs shell commands in a managed Legion session. Older workers receive the line as text.
An earlier release kept takes as empty files in `turns/<encoded-session>.taken/` and queue runs in the inbox's `sent/`; the hook still reads those marker files.
The first start with host records imports the messages that the rollouts show, the old queue runs, and each marked take whose attempt the old `turns/<encoded-session>.json` names.
A managed Legion worker writes a marker only when no host-record file exists for the thread. This version still writes a `sent/` entry for each queue run: the live view names a queued input's message by it, and each opening of the records imports the runs that they lack.
Every reader and writer falls back to `CLAUDE_PLUGIN_DATA` when `PLUGIN_DATA` is unset or blank.
The server also derives the installed plugin's data directory when both values are unset or blank.
The hook reads no handled attempt or old inbox rename as proof.
Unset or unreadable state excludes targeted items and logs why; lists from servers without the
flag and unrelated items are unchanged.
The shared stale-session sweep removes marker files only after 30 days of total session-state inactivity, not by marker age; cached/cut records count as activity and are not removed.
It never removes a host-record file, so a recorded take lasts as long as that file.
A damaged host-record file stops the session's messages, and the agent is told so after a minute.
Repair the file, or remove it and restart the session, which makes it again from the conversation.
A removal loses each answer that Dispatch did not get yet, and the note of each handled message that left no line in the conversation: a copy of that message shows again.
After that cleanup, a fresh response at an old cut can exclude a message whose take was only a marker, without changing unrelated items.

It is built from the same source as the Claude Code plugin, `@sjawhar/claude-envoy`, whose README
describes both hosts: https://github.com/cybermonklabs/legion/tree/main/packages/claude-envoy
