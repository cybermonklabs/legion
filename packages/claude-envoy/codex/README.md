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
The plugin confirms a native user-input row, or a native `hooks.additional_context` row for an inbox message, bearing the Send's stable Dispatch message marker.
Equal untagged text, `codex queue` success, a durable admission claim and the hook-taking file are not write receipts.
Startup and heartbeat recovery retry a missing positive receipt even when the Envoy frame was already settled.
A resumed slash command retries a missing refusal reply without running the command.
Dispatch keeps a reply that already committed.

On Codex CLI 0.154.0, the plugin's synchronous `UserPromptSubmit` hook runs before native input persistence and model sampling.
It atomically claims the Dispatch message id in `codex-admission/<session id>.sqlite`, recording the actual native host's PID and process start identity, not the hook process.
A live claim or an existing marked native row blocks another admission.
Only a dead claimant and no marked native row permit readmission.
The `PostToolUse` inbox take uses the same claim.
A resumed plugin therefore queues each accepted-but-unwritten Send again, even if the old native queue might still hold it.
Two native queue entries cannot both pass admission.
When the `PostToolUse` hook cannot decide a claim, it puts the message back in the waiting lines, in order, and the server queues it later.
The prompt hook stops only a prompt that bears a Send's marker; a prompt with no marker continues, even when the hook fails or a fork has no transcript.
A resumed terminal (`codex resume`, with a thread id, `--last` or the picker) runs no `SessionStart` hook until the person's next prompt, so the plugin names the session by the transcript that host holds open and starts the session's Envoy side at once.
A Send accepted before the stop is therefore queued, written and confirmed with no prompt from the person.
If a resumed-session lookup throws, the server keeps polling instead of registering that result; cancellation discards any late lookup.

The plugin requires evidence that this host will execute its admission hook.
A declaration in `hooks.json` alone is insufficient.
A host that already ran the hook for this session carries that execution record, bound to the host, session and local hook/configuration/trust files; a change invalidates it until the native hook runs again.
A host that has run no prompt yet, such as a resumed terminal, is asked instead: `codex app-server`'s `hooks/list` says which hooks Codex resolves for the session's directory, with each hook's enablement and trust state, and the host's own `-c`, `--enable` and `--disable` arguments are replayed into that call.
Only the installed synchronous admission hook, enabled and trusted or managed, permits a queue.
An absent, disabled, untrusted, modified or asynchronous hook leaves the Send unconfirmed, warns on stderr, and queues nothing.
A host that runs with `--dangerously-bypass-hook-trust` in its own arguments runs its enabled hooks without their recorded trust, so an untrusted hook there still permits a queue; the same words inside a prompt's text are no argument of the host and change nothing.
A `--profile` is replayed as its features, which is all of a profile that reaches hook loading; a profile Codex finds no file for layers nothing.
Before replaying those features, the plugin asks `config/read` for the native loader's configuration layers for this directory, with the host's own overrides.
Only an active project, session or higher-priority managed layer overrides a profile feature; an untrusted project's file, an excluded ancestor and a layer with `disabledReason` cannot do so.
A profile file that cannot be read or parsed, unreadable arguments, an unknown native layer type, and an app server that cannot answer all leave the capability unknown, which queues nothing.
Trust the plugin's hooks in `/hooks`, which records each hook's trusted hash, so a resumed session recovers without a prompt.
An unreadable claim, rollout or process identity is not proof of loss and does not permit readmission.

The focused native proof uses the published Codex 0.154.0 binary, an isolated installed plugin, a local model fixture, and a wrapper that can hold the shipped hook's control output after its durable claim.
With admission enabled, two queued copies produce one native user row, one model request and one blocked admission.
The negative control removes only `UserPromptSubmit` from the installed plugin.
Two queued copies must then produce two native user rows.
Another case kills the host after its claim but before the row, then resumes it idle with `resume --last` and no prompt.
Recovery must produce one native user row, one model request and one positive receipt.
The controls also start live hosts with missing, disabled, untrusted or profile-disabled admission hooks.
Those hosts run no admission hook, repeat no queue entry and confirm no receipt.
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
