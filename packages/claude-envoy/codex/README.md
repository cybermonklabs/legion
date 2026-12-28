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
A resumed terminal session registers before its next prompt.
In a registered pod only the app server of the Codex whose process ID the launcher puts in `CODEX_ENVOY_POD_REGISTRATION_PID` registers with Envoy and takes messages from the NATS hub, even when the app server runs inside the Codex terminal process.
It uses `AGENT_SESSION_OMP_ID` to sign in through Cipher, as do the Codex hooks and the `dispatch` tool, including in a second Codex process.
One loaded thread receives the pod's messages at a time; its Codex id still selects its transcript, inbox and delivery into Codex.
Codex asks again for each new version of the plugin. When Codex installs a new version, it deletes
the old version's directory; a session started from the old version keeps its Envoy and `dispatch`
tools, but Codex runs none of its hooks again, so restart that session.

A Dispatch acceptance reserves the Send but does not prove a native write.
The plugin confirms a native user-input row, or a native `hooks.additional_context` row for an inbox message, bearing the Send's stable Dispatch message marker.
Equal untagged text, `codex queue` success, a durable admission claim and the hook-taking file are not write receipts.
Startup and heartbeat recovery retry a missing positive receipt even when the Envoy frame was already settled.
A resumed slash command retries a missing refusal reply without running the command.
Dispatch keeps a reply that already committed.
An unresolved accept or recovery, including a committed acceptance whose answer was lost, becomes neither a fallback card nor a native turn.
The shared acceptance boundary rejects that delivery so the listener can send it again, without holding later Sends in the session's ordered queue.
Recovery first asks Dispatch for this session's existing acceptance.
An accept of that attempt still in flight in this process leaves recovery unresolved.
Otherwise, `RECOVER_NO_ACCEPTANCE` causes the ordinary accept, also for an attempt a Stop withdrew.
Dispatch serializes it with any earlier accept on the message's lock.
The accepts are idempotent for this session.
Its answer supplies the stored turn, or keeps the frame's fallback card on a final refusal, unless a Stop withdrew the attempt.
A withdrawn attempt reaches neither host nor card.
A final refusal retires the reservation, and a recovery pass creates no card.

On Codex CLI 0.154.0, the plugin's synchronous `UserPromptSubmit` hook runs before native input persistence and model sampling.
It atomically claims the Dispatch message id in `codex-admission/<session id>.sqlite`, recording the actual native host's PID and process start identity, not the hook process.
The hook needs SQLite's default `synchronous` setting to be FULL: on Linux Bun links its own SQLite, which the Bun this repository pins (`.bun-version`) builds with FULL, and on macOS it links Apple's system SQLite, which no pin here fixes.
Where a connection opens otherwise, the hook stops each marked prompt and records no run of its own, so the server queues a Send only where Codex's `hooks/list` resolves the hook, and that Send's prompt then stops; the `PostToolUse` inbox take sets FULL on its own connection, so a Send it takes during a turn still reaches the session.
A live claim or an existing marked native row blocks another admission.
Only a dead claimant and no marked native row permit readmission.
The `PostToolUse` inbox take uses the same claim, which also names the hook process and the inbox line it takes.
Once its output has flushed, the hook writes a completion record on that claim, as the last thing it does before it exits.
Codex throws away the output of a hook it kills at its 10 s timeout, so such a claim holds only while that hook runs or once it wrote its completion record.
A hook killed before that record leaves a claim that blocks nothing, also when it had already moved its line to `taken/`.
A resumed plugin therefore queues each accepted-but-unwritten Send again, even if the old native queue might still hold it.
Two native queue entries cannot both pass admission.
When the `PostToolUse` hook cannot decide a claim, it puts the message back in the waiting lines, in order, and the server queues it later.
A message a killed hook left in its admission check (`checking/`) goes back to the waiting lines 15 s after the hook took it up, unless a marked native row already holds it.
The server answers the write of a Send the hook took only once its completion record or a marked native row is there.
A Send whose hook died with neither goes back to the waiting lines from `taken/`, where the next hook or the server takes it.
A server that stops before either refuses the write, so the listener sends the Send again.
Either way the claim admits one copy.
The prompt hook stops only a prompt that bears a Send's marker; a prompt with no marker continues, even when the hook fails or a fork has no transcript.
A resumed terminal (`codex resume`, with a thread id, `--last` or the picker) runs no `SessionStart` hook until the person's next prompt, so the plugin names the session by the transcript that host holds open and starts the session's Envoy side at once.
A Send accepted before the stop is therefore queued, written and confirmed with no prompt from the person.
If a resumed-session lookup throws, the server keeps polling instead of registering that result; cancellation discards any late lookup.

The plugin requires evidence that this host will execute its admission hook.
A declaration in `hooks.json` alone is insufficient.
A host that already ran the hook for this session carries that execution record, bound to the host, session and local hook/configuration/trust files; a change invalidates it until the native hook runs again.
A host that has run no prompt yet, such as a resumed terminal, is asked instead: `codex app-server`'s `hooks/list` says which hooks Codex resolves for the session's directory, with each hook's enablement and trust state, and the host's own `-c`, `--enable` and `--disable` arguments are replayed into that call.
Only the installed synchronous admission hook, enabled and trusted or managed, permits a queue.
An absent, disabled, untrusted, modified or asynchronous hook refuses a Send before acceptance: nothing enters the native queue or inbox.
The live view immediately shows an error reply saying that the Send did not reach the agent, why, and how to enable and trust the hook in `/hooks`.
An accepted but unwritten reservation from an earlier plugin gets the same explicit refusal.
A Send the host already wrote is the exception: when the plugin recorded its write or the transcript holds its marked row, a frame of it is not refused, and recovery posts its write receipt.
A host that runs with `--dangerously-bypass-hook-trust` in its own arguments runs its enabled hooks without their recorded trust, so an untrusted hook there still permits a queue; the same words inside a prompt's text are no argument of the host and change nothing.
A `--profile` is replayed as its features, which is all of a profile that reaches hook loading; a profile Codex finds no file for layers nothing.
Before replaying those features, the plugin asks `config/read` for the native loader's configuration layers for this directory, with the host's own overrides.
Only an active project, session or higher-priority managed layer overrides a profile feature; an untrusted project's file, an excluded ancestor and a layer with `disabledReason` cannot do so.
A profile file that cannot be read or parsed, unreadable arguments, an unknown native layer type, and an app server that cannot answer all leave the capability unknown, which queues nothing.
A false readiness lookup is cached for the native host's PID, process start and configuration fingerprint, not repeated for each Send or heartbeat; a failed one is asked again at the next check.
Changes to the hook, its bundle, configuration or trust files invalidate that verdict; an actual native hook execution can also prove capability.
After updating the plugin, enable and trust its new `UserPromptSubmit` hook in `/hooks`, then resend any refused Send.
This is required even if the plugin's older hooks were already trusted.
An unreadable claim, rollout or process identity is not proof of loss and does not permit readmission.
A claim store the server cannot read, as one held past a read's 5 s wait, refuses, queues and hands over nothing.
A frame whose admission check cannot read it fails, and the listener sends it again; a recovery pass that cannot read it tries again at the next pass.
A line a hook took while the store cannot be read keeps its write waiting until the store reads, or until the server stops, which rejects the write and leaves its frame for the listener to send again.
A malformed complete rollout line is skipped, as Codex's own rollout loader skips it.

The focused native proof uses the published Codex 0.154.0 binary, an isolated installed plugin, a local model fixture, and a wrapper that can hold the shipped hook's control output after its durable claim.
With admission enabled, two queued copies produce one native user row, one model request and one blocked admission.
The negative control removes only `UserPromptSubmit` from the installed plugin.
Two queued copies must then produce two native user rows.
Another case kills the host after its claim but before the row, then resumes it idle with `resume --last` and no prompt.
Recovery must produce one native user row, one model request and one positive receipt.
The controls also start live hosts with missing, disabled, untrusted or profile-disabled admission hooks.
Those hosts run no admission hook, accept no fresh Send, queue nothing, and return the explicit refusal while still alive.
The same controls settle reservations left by an older plugin without a queue or a native-write receipt.
The profile controls include an untrusted project's `hooks=true` colliding with a profile's `hooks=false`, and the two positive precedence cases: a trusted project and a host argument each overriding the profile.
It also checks a host whose untrusted hook runs because it bypasses hook trust (one hook execution and one native row).
Build outside the repository, then run:

```bash
bun packages/claude-envoy/scripts/build.ts --codex-out "$TMPDIR/codex-admission-plugin"
LEGION_TEST_CODEX=/absolute/path/to/codex \
  LEGION_TEST_CODEX_PLUGIN="$TMPDIR/codex-admission-plugin" \
  bun packages/claude-envoy/tests/codex-native-admission.ts
```

Use a new or empty build output directory.
The proof prints counts and its isolated evidence directory; it contacts no model service.

For the served Chromium proof, the real-stack recovery driver runs the missing, disabled and untrusted cases on its own stack and single browser:

```bash
LEGION_TEST_CODEX=/absolute/path/to/codex \
  bun scripts/e2e/envoy-session-recovery.ts codex-admission
```

It builds the current checkout's plugin under `TMPDIR`, installs it through the published host's marketplace, and sends from the real live-view composer.
It asserts the actionable failure while the native PID lives, no accept request or acceptance, no native user row, no inbox/queue handoff, an unchanged native queue revision and no model request for the Send.
The driver's `codex-recovery` selection drives the recovery above in processes that run the plugin's router, user-turn state and reply path without a native host, against the served Dispatch:
a slash refusal a killed process never posted, and an accepted Send resumed with the hook untrusted.
`scripts/e2e/docs/envoy-session-recovery.md`, the native Send stop, death and recovery proof, documents all inputs, selectors, evidence records and cleanup.

To supply a native fixture to a separately served stack and external browser, use the same native driver with the real local listener/Dispatch configuration:

```bash
LEGION_TEST_CODEX=/absolute/path/to/codex \
  LEGION_TEST_CODEX_PLUGIN="$TMPDIR/codex-admission-plugin" \
  LEGION_TEST_ENVOY_CONFIG=/absolute/path/to/local-envoy.json \
  bun packages/claude-envoy/tests/codex-native-admission.ts --served untrusted
```

`--served` requires exactly one of `missing`, `disabled` or `untrusted`.
The fixtures use the same native capability setup as the standalone controls: remove only `UserPromptSubmit`, pass the host `--disable hooks`, or continue at its review without trusting its hooks.
Keep the command's stdin open.
The earlier `served-codex-started` record captures the native PID/start identity and evidence path immediately after launch, including if setup later fails.
The `served-codex-ready` JSON record gives `capability`, `version`, native `sessionId`, `pid` and process `start`, `transcriptPath`, `codexHome`, `stateDirectory`, `installed`, `decisions`, `modelRequests` and `evidence`.
The installed plugin's actual MCP server reads the supplied configuration, registers with the local listener and receives Sends through its production relay and `DispatchClient`; the isolated driver's fake client is not used in this mode.
The configuration must enable Envoy and Dispatch and supply their local URLs and credentials, including the stack's local NATS connection or listener relay settings.
A stack started with `scripts/e2e/envoy-session-delivery.sh --serve` supplies this at `<stack evidence>/sessions/pi/home/.config/legion/envoy.json`.
Its `serve.json` records the initial session IDs and the banner gives Dispatch's URL.
The browser must send `X-Dispatch-User: live-delivery`.
Wait for the fixture's session to appear on the served Agents page, open `/agents/<sessionId>/live`, choose Steer and send a unique plain Send.
Capture the failure text, failed delivery, zero accept requests, zero native user rows, unchanged native queue revision and no inbox handoff while the recorded native PID/start identity still lives.
The queue is the published host's `codexHome/queue_1.sqlite` (`queued_items` and `queued_thread_revisions`); inbox/host-handoff evidence is under `stateDirectory/codex-inbox/<sessionId>` and `stateDirectory/turns/<sessionId>.json`.
Close stdin with EOF only after capturing the browser and HTTP evidence; the fixture checks that its host is still live, then stops it and closes its terminal/model.
Await fixture exit before stopping the separately owned stack with SIGTERM and closing the external browser.
The stack drops only its own database.

To run a control, supply a plugin built from a source archive outside the checkout through `LEGION_TEST_CODEX_PLUGIN`, and select the native capability with `--served`.
The caller builds that plugin and owns its served stack, browser, message and HTTP assertions, and any Waiting screenshot while that native host lives.
The tooling builds no other revision; a fake client or native counts alone do not prove the UI.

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
Only the root's PostToolUse takes from the inbox: one where Codex names no `agent_id` and the thread ID in the `transcript_path` rollout file name is the `session_id`.
A spawned sub-agent, the inline `/review` delegate and a hosted worker (from Codex source analysis; no run has tested one), which Codex runs with the root's `session_id` but their own rollouts, take nothing; so does a call with no transcript path. Their messages wait for the root's next tool call or the turn-end sweep.
The inbox's `taken/` rename is only a reservation.
Idle deliveries and the turn-end sweep use `codex queue`; its successful return means stored,
not consumed.
A status line (an Envoy inbound outage, or its end) never goes to `codex queue`: it waits in its thread's own inbox for the hook's next tool call, so it starts no turn. One longer than a hook context is cut in its middle.
Before each run, the server keeps the fitted queue argument, with the message's take and its original recipient, in the thread's inbox under `codex-inbox/<encoded-thread>/sent/`.
It records a take only when a transcript user row holds that argument and a version-7 client id that `codex queue` made during that run.
A row of the same words typed at the terminal, or written before the run, takes nothing.
Where two queued messages hold the same words, each row takes the message of the run that made its client id.
A person's Send and a card are taken alike.
Each later read of the transcript, after a server restart too, records the same takes, and a take keeps its original recipient across `/new`; reading the inbox at startup alone records no take.
Cards carry a separate take id, not the id that describes a person's own user turn.
Aside enters the conversation; BTW counts after its side answer posts, and a command refusal
counts after its final reply posts.
A restart's recovery of a command's reply, and a relay that closes before the command ran,
post the recovered answer and record the take its live final reply would,
so a recovered refusal counts once it posts.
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
