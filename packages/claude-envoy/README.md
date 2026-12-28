# claude-envoy

Claude Code plugin for Legion's Envoy subsystem. One MCP stdio server consumes Envoy NATS events
and puts them into the current Claude Code session's own conversation, and takes a person's
message from Dispatch's Agents page as that person's own turn.

Legion loads each built-in role's plugins under `legion/roles/<role>/`.
Every role and ordinary install with Dispatch gets the dispatch-first startup text.

## Architecture

- `bin/dispatch` is the `dispatch` command, which Claude Code puts on the Bash tool's `PATH` while
  the plugin is enabled; it runs the built bundle `dist/dispatch.js`. Agents reach Dispatch
  through it (see "Dispatch" below).
- `.omp-plugin/plugin.json` declares an empty `mcpServers`, so Oh My Pi starts no server from this
  plugin: the channel server needs Claude Code's session identity and exits without it, and an omp
  session already gets Envoy and Dispatch from `@sjawhar/pi-envoy`. omp reads that manifest
  before `.claude-plugin/plugin.json` and a manifest `mcpServers` replaces `.mcp.json` instead of
  merging with it; Claude Code reads only `.claude-plugin/plugin.json`, so it still launches the
  server. Omitting the key would not work — omp would fall through to `.mcp.json`. Skills are
  unaffected: both harnesses resolve them from `.claude-plugin/plugin.json`.
- `hooks/hooks.json` runs `dist/session-hook.js open-asks` on every `SessionStart` (startup,
  resume, clear, compact, fork). Each of its hooks that resolves Dispatch with commands run has a
  20 s `timeout` (Claude Code's field is in seconds): a `!` `dispatch.token` may run for up to 10 s
  in the hook's own process after Bun starts, so the hook outlasts it and says why rather than being
  killed silently. It writes `export DISPATCH_HOST=claude` and
  `export ENVOY_CONFIG_FILE='<path>'` (the session's envoy.json, below) to `CLAUDE_ENV_FILE` once
  each, which Claude Code sources into every later Bash command of the session, records the current
  session id for the channel server, and puts the session's open Dispatch asks into the model's
  context (`Dispatch authored-ask summary:`; `unavailable: <reason>` when Dispatch cannot be
  reached; nothing when Dispatch is not configured or a file sets `dispatch.enabled` to false,
  unless the session's missing file is what turns it off while `~/.config/opencode/envoy.json`,
  which is not read, is there: then `unavailable: <notice>`, the notice naming what to do with
  it, after the lost-`DISPATCH_URL` text when `DISPATCH_TOKEN_FILE` is set). Before that, whether
  Dispatch is on or off, a checkout's
  `.opencode/envoy.json`, which is not read, is one `envoy: <file> is not read: mkdir -p … && mv …`
  line, its paths each one shell word, while the checkout has no `.envoy/envoy.json`. The `dispatch` command reads the file
  `ENVOY_CONFIG_FILE` names whenever `DISPATCH_HOST` is set (`dispatch login` reads none, and
  `dispatch proxy` none without `DISPATCH_TOKEN_BROKER=1`). A subagent's Bash can lack what the
  hook writes there (Claude Code issue 46696); its `dispatch` command, finding no
  `DISPATCH_HOST`, then takes host `claude` from the `CLAUDE_CODE_CHILD_SESSION=1` Claude Code sets
  in every Bash, and reads `CLAUDE_CONFIG_DIR` itself. With Dispatch configured,
  `dist/session-hook.js dispatch-first` puts the `dispatch-first` skill into the context of every
  session on the same `SessionStart` events and of each subagent (`SubagentStart`), as a hook of
  its own so neither output crowds the other past Claude Code's 10,000-character hook limit. On a
  resume or fork Claude Code adds it only when the transcript does not already hold the same text,
  so a session keeps one copy, and one opened before the skill shipped gets it. On the same
  `SessionStart` events and at each `SubagentStart`, `dist/session-hook.js answers`, a third hook of
  its own, puts what people wrote to the session in the last 72 hours (answers to its asks, replies
  to its comments, comments on documents it wrote, messages to it) into the
  context, read from `GET /api/v1/agents/{session_id}/answers` for the hook input's `session_id`,
  which at `SubagentStart` is the parent's.
  The list stays under 8,000 characters.
  The hook prints within 800 ms of its start, Bun's start-up included, or 150 ms after its own code begins when the start-up alone
  took longer, carrying the last list read (`answers.json` in the session's Dispatch state
  directory) when Dispatch has not answered by then, or one line saying the list could not be read
  and why when no list read before has an item to show, and exits 50 ms after that, always with
  status 0 and with no output when there is nothing to show. Its `timeout` is 20 s, the same as the
  hooks beside it, in Claude Code and in Codex: the `timeout` counts Bun's start-up of the hook,
  which on a starved host takes seconds, and a hook cancelled before it exits loses its list. Where
  Bun starts it later than the hooks beside it, the session waits for it, up to 20 s. A Dispatch
  build older than the answers route answers its own `404 NOT_FOUND` "no route for …": the hook then
  adds no line (a list read before from it is still carried, its left-out line naming no command)
  and writes one line to stderr naming that Dispatch. A proxy's 404 page or a 200 that is no answers
  list is a failed read like any other. A `!` command
  in envoy.json runs in a process of its own that the hook starts detached, one per session at a
  time, and waits on until that same deadline: a slower command costs that hook the fresh list,
  never the bound, and still runs to its end (or its 10 s timeout, its output file removed either
  way) in that process, which reads the list with its token for the next hook; until then only a
  list read from the Dispatch URL envoy.json names now stands in, never one another Dispatch
  answered. A read whose credential is a trade of this machine's device login goes to that
  process too, from the answers, open-asks and stop-open-asks hooks and from Codex's session-start
  hook (`hooks/detached-reader.ts`): such a trade may refresh the login, which spends its refresh
  token and holds its lock until the answer is kept. The process is started through a one-line
  `bun -e` that starts it in a session of its own with no stdio and exits, so it is no process of
  the hook's tree, group or session, and it exits only once the lock is let go. Each hook waits on
  its result within its own read bound; tests/open-asks-hook.test.ts and
  tests/stop-open-asks-hook.test.ts end a hook while it waits, as each host ends one, and find the
  login whole: SIGKILL to its process group for Codex, from its source
  (`codex-rs/hooks/src/engine/command_runner.rs`, `ProcessTreeGuard`), and SIGTERM to every process
  whose parent chain leads to it for Claude Code, as its runs of 2.1.332, 2.1.336, 2.1.339,
  2.1.347, 2.1.351 and 2.1.352 did at a hook's timeout. On every `UserPromptSubmit`,
  `dist/session-title-hook.js` records the name a person
  gave the session (below, "Session title"); its `timeout` is 5 s, and it is a bundle of its own
  because Claude Code holds the prompt until it returns. At each turn's end (`Stop`),
  `dist/session-hook.js stop-open-asks` (20 s `timeout`) checks the session's open Dispatch asks
  and continues the turn once when any is due (below, "Turn-end stale-ask check"). Before each
  `AskUserQuestion` call (`PreToolUse`), `dist/session-hook.js no-native-ask` (20 s `timeout`)
  denies the call when Dispatch is on in the session, so the agent asks a person with
  `dispatch ask`; Legion's own launches also pass `--disallowed-tools AskUserQuestion`.
- The answers hook leaves an item with `targeted: true` out until this session has taken it.
  It filters the structured list after its read, including cached lists and detached refresh
  outcomes; it never edits rendered words.
  It adds no network call or wait for delivery and keeps the print deadline above.
  Items without the flag keep their words, order, window and cut.
  Claude terminal takes are the actual rows in `turns/<encoded-session>.json`, including rows
  written before this release; a prompt delivery that returns no row is not evidence by itself.
  Each confirmed terminal row also writes a marker, so the rows list's size bound loses no take.
  On restoration the server also copies retained legacy row ids into markers.
  The pane writes a take after the bridge reports that Claude Code took the step.
  The card of each Dispatch delivery, a comment that mentions the session included, counts after
  the mod confirms its row or taken prompt, or the pane confirms its step.
  A BTW counts only after its side answer is posted, not after a failed question's error reply.
  A command counts after its final reply is posted, never at a still-running notice.
  An item's explicit `ran`, `refused` or `not_sent` outcome also counts under either release;
  `not_known` needs a local take recorded after the final reply.
  These takes use immutable empty files at
  `turns/<encoded-session>.taken/<encoded-message>.taken`, with 0700 directories and 0600 files,
  under `CLAUDE_PLUGIN_DATA` (Codex uses `PLUGIN_DATA`, then `CLAUDE_PLUGIN_DATA` where
  `PLUGIN_DATA` is unset or blank), which every reader and writer resolves one way.
  Independent hook and server writers cannot overwrite each other's ids or the turns JSON.
  A marker is on disk when its writer's call returns, so nothing answered after a take precedes it.
  The hook looks up only the markers of listed targeted items without a final command outcome.
  A detached refresher from an earlier release kept no structured list: the hook carries its list
  only where this session's local cache re-renders that whole list exactly, its read line's
  failure included, and otherwise reads the cached list with no network call and a reason saying
  why.
  The hook reads legacy terminal rows on every invocation; handled attempts and Codex inbox
  renames prove no take.
  Missing files mean no takes; an unset directory or malformed or unreadable state is logged,
  and only targeted items without an explicit final command outcome are excluded.
  The stale-session sweep removes takes with the session's turns state only after 30 days
  untouched, using file write/read activity under its turns JSON, marker and queue-attribution
  directories, replay state, role and title records, and Dispatch's per-session state directory.
  That includes `answers.json` and `answers-refresh.json`; directory scans alone are not activity.
  Markers have no separate age limit: fresh and cached lists at an old cut can still need them.
  The sweep removes no Dispatch cache or cut record.
  After full session cleanup, an old-cut response excludes a previously taken targeted message
  whose take is now gone; the conversation retains it and unrelated list items stay unchanged.
- The session's messages come from a durable consumer the listener keeps for it on
  Envoy's notification stream and relays on `notifications.envoy.deliver.<session_id>`, which
  the server subscribes before it registers: the session's own subject, the stored copies of role
  messages to a role it holds, and every followed topic, in stream order. The
  server answers each frame `received` as it decodes and `done` once the session has it: in a
  Legion pane once the bridge reports that Claude Code took the delivery, and in a terminal
  session once the mod reports the write: a row stored in the turn running
  (`$.session.append`), or the prompt of a turn that an idle session starts (`$.prompt.submit`). A
  person's message that waits to enter the running turn (below, "How a message reaches the model")
  is answered `done` only with its row, or with the Stop that withdraws it. The server hands on later
  frames meanwhile, up to the number that Envoy leaves unanswered for one session: 16 at an edge
  listener (`relayEdgeInFlight`), else 1,024. Envoy sends a frame the mod reported no write for again, and the mod writes each Envoy event
  once, by its event id (`writeOnce` in `hooks/mod-writer.ts`), so the repeat is answered from the
  first write's record. Claude Code holds a waiting prompt in memory alone, so
  `turns/<encoded-session>.json` keeps its text until then: where the session ends first, the frame
  comes again when it resumes, and the message enters as the person's own words.
  A frame not taken yet when Claude Code stops, or published while the session was not running
  or disconnected, comes again and is delivered once, for up to 72 hours. A
  `notifications.team.<name>` topic is stored and delivered like any other followed topic. The
  resume point is kept in `replay-<session id>.json` with the ledger below.
  `sessionRelays` in `packages/envoy/cmd/listener/session_relay.go` implements the listener's side.
- Nothing is fetched back: a message published while the session was not running, restarting or
  disconnected (NATS restarting, the connection dropped) waits in that consumer and is delivered
  when the session returns, the same way as any other, with a line saying when it was published
  while the connection was down. It runs nothing: a Dispatch delivery delivered this way is that
  event and no more.
  The server pings NATS every 10 seconds and drops a connection that leaves two pings unanswered,
  so a connection that stops answering without closing is left within 30 seconds and redialed,
  and the listener restarts the relay at the consumer's ack floor.
  A connection nats.js closes for good is replaced too. nats.js gives up after a repeated
  authorization refusal under an nkey seed or no credential, and when the session's broker token
  cannot sign the hub's greeting (a hub that sends no nonce). The server dials a new connection
  as it dialed at start, warning of each redial on stderr, subscribes the relay subject on it and
  registers a new epoch, so the listener restarts the relay at the ack floor. Until then the
  session is told once that it receives nothing, naming why, and once that it receives again. A
  dial that fails for good (an authorization refusal under a seed) is dialed again at the next
  heartbeat, and a `/clear` made meanwhile completes on the new connection.
  What the consumer does not hold: anything older than 72 hours, anything from before the session
  followed the topic, and anything from before it first registered; a `/clear` starts afresh, as a
  new session does. What the session was delivered, and where it read to, are kept in
  `replay-<session id>.json` in the plugin's
  data directory, so a resume delivers nothing again (up
  to 20,000 messages in 72 hours); a crash between handing a message over and recording it
  can deliver it twice, never lose it. A message that fails three times is replaced by one notice
  naming it. In Codex, a message that arrives while the server still reads the session's
  transcript is no failure: it comes again until the read has ended.
  A registration the listener can give no consumer is refused by name, and the server
  says once, on stderr and as a notice to the session, that Envoy inbound is unavailable, and asks
  again at every heartbeat. When a registration is accepted after that, it says once on stderr that
  the session receives again, and tells the session once, as a notice, that Envoy inbound is
  restored and that what the stream stored meanwhile arrives now. A registration the listener
  answers with the bus-outage 503 (its message bus did not answer) is held for two minutes from
  the first such answer, also where its retry got no answer or a 5xx that names no reason; after
  that the server says once that the registration is not recorded for certain, since the retry
  may have landed, and, when one is accepted, that the listener recorded one. A retry the
  listener refuses with a reason, such as `consumer_limit`, is told at once as Envoy inbound
  unavailable. A refusal or a lost relay subject after that notice is told once more, as Envoy
  inbound unavailable, and the accepted registration after it says that Envoy inbound is
  restored. An edge listener's 503 `repositories_unknown` (it could not read the repositories of
  the session's projects) is told at once as Envoy GitHub topics withheld: the listener withholds
  the messages of the session's GitHub topics. If the listener already held the session's
  registration, it kept that registration and the session's consumer, so the session receives its
  other messages; if it held none, the session receives nothing until a registration is accepted.
  The notice and the stderr line say both. The accepted registration after it says that the
  listener follows those topics again. A refusal or a lost relay subject after that notice is told
  once more, as Envoy inbound unavailable. A session whose shutdown has begun registers nothing,
  and is told neither that Envoy inbound is unavailable nor that it is restored.
  The notices that Envoy inbound is unavailable or restored, and that a registration is not
  recorded for certain, are status lines: they ask nothing of the model, since the stream keeps
  the session's messages and the session registers again on its own, so none starts a turn. In a
  terminal session the mod appends each as a row, idle or not, and quotes none at a turn's end;
  the first request of the next turn reads it. The GitHub-topics notices start a turn as any
  notice does, since a withheld GitHub message may be lost.
- No receipt is published. A role message reaches this session as a forward the listener stored on
  the session's own subject, which its consumer relays and whose `done` answers for it; the
  listener waits only for the stream's acknowledgement that it stored the forward. A frame's reply
  subject is a publisher's acknowledgement inbox, and an empty receipt there fails the publish.
- The server registers the session as self-subscribed with what it can take now
  (`sessionCapabilities` in `src/envoy-channel-server.ts`), read again at every registration. A
  terminal session reaches the model only through its mod (`hooks/mod.ts`, `src/mod-session.ts`),
  so it advertises nothing until the mod connects and `aside`, `btw` and `steer` once it has; a
  Legion pane, whose deliveries go to the bridge's inbox (below), advertises `aside` and `steer`
  from the start and gains `btw` with the mod. It registers again as soon as the link hears from
  the mod - its hello, or its first poll, since a mod says hello once per Claude Code process -
  so Dispatch learns what the session takes without waiting for a heartbeat. With no capability
  the listener refuses every targeted delivery (`session … does not advertise aside`) and
  Dispatch shows the session as taking no messages, which is the right answer for a session
  nothing can reach. A plain `envoy_send` names no mode, so the listener stores it, and it
  answers `no_receiver` with no `recipient_state`: the sender reads that the session runs but
  takes no message into its conversation now, and never that it is `live`.
- A targeted Dispatch delivery the shared renderer rejects is never shown to the model: when it
  names a message, the server posts `Invalid Dispatch targeted delivery frame` to
  `POST /api/v1/messages/{id}/reply` so the attempt fails visibly; otherwise it is logged and dropped.
- A resumed server rebuilds the interests its session id already registered. `envoy_list` reports
  the union of live NATS subscriptions and registry interests with each topic's `source` (`live`,
  `registry`, `both`).
- `envoy_role_set` persists the held role in `${CLAUDE_PLUGIN_DATA}/roles/<session-id>.json`,
  which names the writing process's client instance beside the session id and the role.
  `claude --resume <session-id>` finds that file and soft-reclaims the role with the saved
  `previous_session_id`; a plain relaunch is a new session and inherits nothing. A record another
  process wrote is pressed only while this process holds no role, since two `claude` processes of
  one user share the state directory and a record is keyed by session id alone. The listener
  moves the role off that predecessor only when the predecessor has no live registration, when
  its live registration carries this process's own client instance id, or when either side
  carries no instance id. A predecessor another process still runs keeps the role, and the claim
  is refused naming it: this session goes on running and registered without the role, claims it
  again only on an explicit claim, and keeps the predecessor's role file, since that record
  belongs to the live holder. A claim of a role already held under this session's own id is
  decided on the standing claim: the listener grants it to the process that claim names, grants
  it once nobody renewed that claim inside its live window, and otherwise refuses it naming this
  very session, which keeps the role and the record here and asks again on the next heartbeat.
  Only a refusal naming a different session ends the role and removes the record. Every claim
  that lands, the tool's, a restore's, a heartbeat's or a Legion pane's, writes each warning the
  listener answers it with to stderr, naming the role and the session, such as that it handed over
  no message of the replaced session and why; `envoy_role_set` also returns them beside the
  interest row, as `warnings`. Every healthy
  registration heartbeat checks and reasserts the role if the listener lost it, and it confirms
  the role only when the lookup names this session *and* this process and reports no hand-back
  (`handed_back`); each heartbeat also renews the claims this process holds, whatever topics
  that registration carries, and renews no claim the listener has marked handed back. A client
  built before a release stated its process can hand this session's role lane back without
  freeing the claim, which the listener marks rather than frees, so the mark is read as a role
  this process does not hold and the next heartbeat claims it back, its grant a fresh record
  with no mark. This process hands no lane back itself. Shutdown (stdin end, SIGTERM, SIGINT, or the SIGHUP a
  closing pane sends the whole process group) drains NATS and deregisters the session, naming
  this process's client instance id, so the listener removes the registry entry only while it
  still carries that id or none, and every topic hand-back names it too, so a release frees only
  the role claims this process holds; a release the holder's own renewal beat under each of the
  route's three conditional deletes fails rather than reporting one it did not make.
- `/clear` mints a new Claude session id, but a stdio MCP server keeps the `CLAUDE_CODE_SESSION_ID`
  it was spawned with. The SessionStart hook writes the current id to
  `${CLAUDE_PLUGIN_DATA}/sessions/<claude-pid>/session-id` (keyed by the `claude` process both the
  hook and the server are children of, so concurrent sessions never share a file). The server
  polls that file every 250 ms and follows a changed id within that time, with the heartbeat as the
  fallback: it subscribes the new direct subject first, deregisters the old id under this
  process's client instance id, drops the old subject, registers the new one, and moves a held
  role by soft claim. The listener removes the old entry only while it still carries this
  instance's id, so a process that resumed that id keeps both its registration and its role.
  The listener merges registered topics into the entry and never removes one, so the old subject
  goes before the registration, and the server sends its registry writes one at a time, each
  registration reading the id and topics when it runs.
  Asks authored before `/clear` carry the old Dispatch actor id and drop out of the open-asks
  summary (the same shape as OMP on fork). `ENVOY_SESSION_ID` (QA override) disables the handoff.
- `envoy_inbox` is local recovery state: the most recent 50 event summaries, with no envelope
  body, ordered newest first.
- `bin/envoy-send.ts` sends direct messages through the Envoy listener's HTTP API, to the listener
  and with the bearer a command resolves: `envoySettings` over the envoy.json
  `envoyConfigPath("command")` chooses (the `ENVOY_CONFIG_FILE` the `open-asks` hook hands the
  session's Bash first), with `ENVOY_URL` and `ENVOY_TOKEN_FILE` or `ENVOY_TOKEN` over its `envoy`
  section. With Envoy off it sends nothing and exits 1, saying why. It sends through envoy-client's
  own send (`createEnvoyClient().send`), the transport every other client uses: one idempotency key
  on every attempt, so the listener stores the message at most once; an attempt with no answer, a
  408 or a 5xx sent again under that key; and the listener's URL named only as `urlForText` names
  it, never its user info. It sends the session its shell names (`ENVOY_SESSION_ID`, else
  `CLAUDE_CODE_SESSION_ID`) as `source_session`, so the listener's limit on each session's sending
  counts its messages. A send the listener stored without this machine's credential (a listener
  that asks for none takes one whose broker trade failed) prints its `Sent` line, exits 0, and
  writes one line to stderr naming why it went without the credential, and where the refusal is
  final (a revoked sign-in) that it is, with its remedy. A send that may have arrived (an attempt
  that got no answer, a 408 or a 5xx: the listener writes no 408, and a hop in front of it can
  answer one after it forwarded the send) is not a
  failure: it exits 75 (`EX_TEMPFAIL`), names the key, and prints the command that sends it again
  under that key, which the listener drops as a repeat if the first copy arrived: `cd <dir> &&
  [ENVOY_CONFIG_FILE=<file>] [ENVOY_URL=…] [ENVOY_TOKEN_FILE=…] [ENVOY_SESSION_ID=…] bun <the
  envoy-send.ts it ran> --idempotency-key <key> <target> <message>`, which carries what chose the
  listener so it goes there from any shell (`ENVOY_CONFIG_FILE` where an envoy.json was read, the
  others where set), each word quoted so bash and zsh read it alike. Where that command would
  hold a secret this process withholds (the message names one, say), a printed copy would send a
  different message under the same key, and where its `ENVOY_URL` is not a plain http(s) URL (one
  with user info of any length, say) the URL is never printed; either way only the key is printed,
  with how to resend the original. A resend under a key exits 75 on any failure, since the send
  before it may have arrived. A send whose idempotency key another sender's message already holds
  stored nothing: it prints `Claude Envoy send not delivered: …`, naming that message's event id,
  and exits 1; run again without the key, it goes under a new one. Any other refusal, one for the
  sender's rate among them, prints the listener's own sentence after `Claude Envoy send failed: `,
  exits 1 and is not sent again; so does a listener that refused the connection or whose name did
  not resolve.

## What a delivered line carries

Every line the server writes into the session is one Envoy envelope as the shared
`@legion/envoy-client/delivery` renderer renders it; raw envelope bytes are never exposed.
The rendering names the sender (`from`), the time (`at`) and the event's id (`id`), and, where the
envelope carries them, `urgency`, `expects_reply` — what the sender wants back, as a string:
`false` (nothing, so do not reply and do not acknowledge), `optional` or `required`, the old `none`
reaching the reader as `false` — `re` for a correlated inbound event, and
`reply_with`, the command that answers it.

Three envelope fields the server acts on and shows nowhere:

| Field | What the server does with it |
| --- | --- |
| `event_id` | Envoy event identity of this publish; the listener mints a new one for every send. The server writes one copy of a publish that arrives on two overlapping subscriptions. |
| `dedupe_key` | Identity a re-send shares with the first delivery; the server drops the re-send. |
| `topic` | The NATS subject the event arrived on: the session's own subject, a followed topic, or a role lane. |

## Envoy tools

The server exposes the shared Envoy messaging contract, every tool of `envoyToolSpecs`: the ten
`envoy_*` tools, `envoy_inbox` and `envoy_role_get` among them, and `slack_post`, a new message in a
Slack channel or a reply in one of its threads. It exposes no Dispatch tool: a `dispatch_*` call is
an unknown tool.
A tool that fails answers a tool result with `isError: true` whose text is the error, so the model
reads the listener's own sentence for a refused send or publish, a refusal for the sender's rate
among them. An unknown tool, and a call before the server has started, answer a JSON-RPC error.

## Dispatch

Agents reach Dispatch through the `dispatch` command in Bash: `dispatch --help` lists the
commands, `dispatch <command> --help` each one's flags, and the `using-dispatch` skill teaches them. The
command runs as the Claude Code session that called it: the `open-asks` hook names the host
(`DISPATCH_HOST=claude`), and the command reads the session id from `CLAUDE_CODE_SESSION_ID`,
which Claude Code sets fresh in every Bash command and moves to the new id on `/clear`, so a
`DISPATCH_SESSION_ID` inherited from a parent session is ignored. A write that makes the session
follow an ask prints `Following ask <id> on <issue>: …` once per ask, after its result, and a
comment that first makes it follow a comment thread says `You now follow this thread`, with the
`dispatch unfollow --comment <id>` that leaves it; a result
longer than 25,000 characters is written to a file the output names. It reads the envoy.json
below on every call. `dispatch login` acts as no session and reads no envoy.json, and
`dispatch proxy` reads it only under `DISPATCH_TOKEN_BROKER=1`.

Dispatch asks remain on native Dispatch.
An Envoy delivery is one-way ingress, not a remote
human approval surface.

## Turn-end stale-ask check

At the end of a main-conversation turn (`Stop`), both Claude Code (`hooks/hooks.json`,
`dist/session-hook.js stop-open-asks`, 20 s `timeout`) and Codex (`codex/hooks/hooks.json`,
`dist/session-hook.js stop-open-asks --host codex`, 20 s `timeout`) read the open Dispatch asks the
session authored (`GET /api/v1/asks/open?author_session=<session_id>`). When at least one open ask
is at or past the age threshold and outside its per-ask cooldown, the hook prints one
`{"decision":"block","reason":...}` JSON object, continuing the turn once with a reminder that
lists the session's open asks with their ages and tells the agent to rewrite, hand back, close, or
leave open each due ask (`@legion/envoy-client/stale-asks`).

- **Threshold and cooldown:** 24 hours by default. `ENVOY_STALE_ASK_HOURS` (in hours) overrides
  both the age threshold and the per-ask cooldown; `0` turns the check off before any config read,
  `!` token command, or HTTP request. Each session's Dispatch state directory is
  `<root>/sessions/<session_id>`, where `<root>` is `DISPATCH_STATE_DIR`, else
  `${XDG_STATE_HOME:-~/.local/state}/dispatch`. Its cooldown stamps live there in `stale-asks.json`,
  written atomically before the block is printed, so an ask left open is not named again until
  another full span has passed.
- **When the hook stays quiet:** it exits 0 with empty stdout and skips Dispatch resolution, `!`
  token commands, and HTTP whenever `stop_hook_active` is `true` (so a continued turn never loops),
  whenever `ENVOY_STALE_ASK_HOURS` is `0`, and whenever the session's state directory holds the
  `update-answered` marker that a Claude Code Legion pane writes after its `legion` tool's
  `ready_for_update` answers (`src/update-answered-marker.ts`, cleared at the next
  `UserPromptSubmit` before the claim gate). Dispatch outages and read timeouts (`3 s`) print one
  `envoy:` line to stderr and exit 0 with empty stdout; a pending secrets-broker credential trade
  with no device-login lock held is cut once output drains (`endOnceWritten`), so the hook never
  stalls past its 20 s timeout.
- **Codex wording:** Codex runs the same bundle with `--host codex`, so it reads Codex's
  `envoy.json` (ignoring `CLAUDE_CONFIG_DIR`) and includes the `dispatch` MCP tool guidance
  (`args: [...]`) rather than shell `dispatch` commands alone.

## Codex CLI

The Codex CLI plugin is a package of its own, `@sjawhar/codex-envoy`, built from
this package's source and released with it at the same version. One package cannot be both:
Codex's plugin validator refuses a manifest that names its hooks file, so Codex's hooks sit at
`hooks/hooks.json`, where Claude Code reads its own, and an npm install takes a package's root.
Codex reads the repository's `.agents/plugins/marketplace.json`, which names that package:

```bash
codex plugin marketplace add cybermonklabs/legion
codex plugin add codex-envoy@legion-plugins
```

The package's `bin/dispatch` is the `dispatch` command for a terminal of your own, and its npm `bin`.
Run there what the plugin's `dispatch` tool does not run: the tool ends a command after 13 min 20 s, room for a write Dispatch is still running to settle, and it refuses `dispatch proxy`, which starts a command of the caller's on the host, and `dispatch login`, which replaces the sign-in every session of the machine trades; the device login of a machine with no identity of its own, `dispatch login --device --person <address>`, also waits until that person approves its code.
Run it from the installed plugin, or from npm:

```bash
"${CODEX_HOME:-$HOME/.codex}"/plugins/cache/legion-plugins/codex-envoy/<version>/bin/dispatch login --device --person <address>
npx --package @sjawhar/codex-envoy dispatch login --device --person <address>
```

Where the deployment serves Dispatch sign-ins, the same command with `--scope person` (or
`--scope none`) signs a session or tool in to Dispatch alone instead: the person approves the code
on Dispatch's machine-login page, ticking the scopes it may hold, and the login enrolls no session
and reads no secret:

```bash
npx --package @sjawhar/codex-envoy dispatch login --device --person <address> --scope person
```

It runs `dist/dispatch.js` with `bun`, as the plugin's server does, and follows the link npm
makes for a package `bin` to find it.

`bun scripts/build.ts --codex-out <dir>` builds it from this tree into a directory outside the
repository: `codex/`'s manifests, hooks, README and `bin/dispatch`, this package's skills and a
fresh `dist/`.
A skill that sets `disable-model-invocation: true`, which Codex's validator refuses, is shipped
with Codex's own form of it, an `agents/openai.yaml` whose `policy.allow_implicit_invocation`
is `false`: the skill stays out of the model's context until a person names it as `$<skill>`.

Start `codex` as usual and trust the plugin's hooks when Codex asks (it asks again after an update
that changes them; an untrusted hook does not run). The session reads the same envoy.json as every
other session on the machine: the file `ENVOY_CONFIG_FILE` names, else
`${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json`. Under the Codex home (`CODEX_HOME`, else
`~/.codex`) the plugin reads the session's transcript, writes only to the state directory Codex
gives each plugin (`plugins/data/`), and adds to Codex's message queue with `thread/queue/add`;
it never touches Codex's configuration.

Envoy supports Codex sessions in the shared app server, including plain `codex` and
`codex agents`, and sessions in their own process, including `codex --no-daemon` and
`codex exec`. Each shared thread has its own registration, inbox and live conversation.
A fork (`/side`, `/btw`) or an ephemeral session (`codex exec --ephemeral`) keeps no transcript
and does not register.

- `codex/.codex-plugin/plugin.json` names the skills and one MCP server,
  `bun ./dist/envoy-channel.js --host codex`, run in the plugin's own directory (`"cwd": "./"`;
  Codex expands no `${PLUGIN_ROOT}` in a server's arguments). Codex hands a plugin's server only
  `HOME`, `PATH` and a few more, so `env_vars` names the ones the server reads.
- When Codex installs a plugin version (`codex plugin add`, or the marketplace sync of a plain
  start), it deletes every other version's directory in its plugin cache, also while plugin
  servers it started from one still run (`remove_old_plugin_versions` in Codex 0.179.0's
  `codex-rs/plugin-materialization/src/store.rs`). So a server Codex started there copies the
  installed version once into the plugin's state directory,
  `runtime/<version>-<digest>/` (`src/codex/codex-runtime.ts`), and works in that copy: the
  `dispatch` tool's command and the owner's standby run from it, and the children that take the
  server's directory start in it, such as the `codex app-server` of its own that the plugin puts
  a line in with (`thread/queue/add`) where no app-server daemon runs. Each server and standby
  that runs from a copy records itself in the copy's `users/` (its pid and its start) and touches
  the copy at start and every hour, which keeps it from a server that cannot see the process. The
  next server to start deletes a copy only when it was last touched three days ago or more and
  none of the processes it records still runs. A server that cannot make the copy runs where
  Codex installed it and says so on stderr.
  Codex runs a turn's hooks from the version the turn started on, and checks them against that
  version's files before each run (`codex-rs/hooks/src/engine/plugin_trust.rs`). So a server that
  runs from a copy looks once a second whether its version is still installed, and puts it back from
  the copy when Codex deleted it for a newer one (`putBackInstall`): a hook that runs in that second
  fails, and the next one runs. A failure to put it back is retried after 1 second, then after twice
  as long each time, up to a minute. New sessions start on the newer version, since Codex starts the
  greatest one installed, and Codex's next install deletes a version put back whose sessions have
  ended. The server puts nothing back when the plugin was removed or an older version was installed
  in place of its own: that session's hooks fail until it restarts. Each new version's hooks wait
  for a person's approval, and no path in `hooks/hooks.json` changes that: a session in an app
  server, as a terminal's is, starts its next turn on the newer version, and Codex refuses that
  turn's hooks until a person approves them in that session or it restarts.
- At the first prompt, the trusted `SessionStart` hook records the thread id. One plugin server
  in the process registers the threads and serves Envoy tool calls from their MCP servers.
  Outside a registered pod each shared thread shows on the Agents page with its directory name and short id.
  It leaves when Codex unloads it and registers again under the same id when resumed.
  A pod's watch registers one session for the pod, so `AGENT_SESSION_OMP_ID` names the one session the listener, the hub and Dispatch can authenticate through Cipher.
  The pod's launcher puts the process ID of the Codex it starts in `CODEX_ENVOY_POD_REGISTRATION_PID`, and only that Codex's app server can register the session; where `AGENT_SESSION_OMP_ID` is set and that variable names no Codex, none registers.
  Only one loaded thread at a time receives the session's messages.
  When that thread unloads, another loaded thread can take over.
  Envoy tools called by a loaded thread that does not hold the registration return `the calling Codex thread has no active session`; its `dispatch` tool remains available.
  The thread keeps its own Codex id for the transcript, inbox and delivery into Codex.
  SessionStart limits its shared-record gate acquisition to three seconds, before Codex's 20-second hook timeout.
  The hook says why the thread was not recorded and never publishes that timed-out record later.
  Other record-write failures keep their original diagnostic, even if the acquisition signal expires before the write fails.
  Codex unloads a thread after `thread_unload_delay_secs` of idle time with no connected client.
  The default is 60 seconds. A message can start a turn while the thread is still loaded.
  While threads are loaded, a standby process keeps delivering messages if Codex stops the
  owner's MCP process. The trusted startup hook also starts an owner if
  a first prompt arrives with no MCP process. The standby exits when the last thread unloads
  or Codex stops the app server.
  This also applies when an ephemeral first thread started the MCP process: unloading that
  thread leaves the other loaded threads able to receive messages.
  The owner keeps a separate standby process while threads are loaded, also when another thread's plugin server stands by.
  A thread's own plugin server stops with the app server, so only the separate standby deregisters the threads after a stop.
  When Codex stops the app server, the standby removes its saved registrations, including those an owner handed it, but only once it reads that the app server exited.
  A standby that cannot read whether the app server exited leaves those registrations and writes a warning.
  A separate standby that starts after its app server has exited also deletes that app server's recorded registrations, as it does after an exit it watched.
  Failed standby starts retry after one second, doubling the delay up to one minute.
  Publishing the standby's ownership entry resets this delay. Spawning a process alone does not.
  During shutdown, one successor attempt bypasses this delay after any current provision operation finishes.
  This exception applies only while a recorded thread still needs a successor.
  When Codex stops the owner's MCP process, the owner keeps the loaded threads registered at once only for a separate standby that published its entry.
  Otherwise, also beside another thread's plugin server, it starts a separate standby and waits for its entry with a five-second startup deadline.
  If the app server exits first, the owner deregisters the threads.
  Expiry reports the missing publication instead of waiting indefinitely.
  If the app server still runs then, the threads stay registered for the standby, which may still be starting, or for another thread's plugin server, either of which registers them anew when it takes over; with neither, the owner deregisters the threads.
  Child failure or no remaining loaded threads also ends this wait, and the owner then deregisters the threads.
  An ended thread deregisters without waiting for a successor that only its loaded siblings need.
  Until the successor registers, no process holds the thread's relay subject, so the Envoy listener, as it does for any session whose connection closed, answers a message to the thread `stopped` and keeps it in the session's own consumer; a send that asks `connected_only` is refused instead, with nothing kept.
  The listener reads the session as live for five minutes after the owner's last registration (`ENVOY_SESSION_LIVE_WINDOW`) and as unresponsive after that, and keeps a message sent in either the same way, naming that state as the answer's `recipient_state`.
  A Dispatch send to a role the thread holds is the exception: once the session reads unresponsive, the listener routes it by the role's rules instead of storing it for the thread, keeping it for the role's next live holder or handing it to a Legion daemon, and refusing it when the send names neither its sending session nor a keep time.
  The successor registers on a NATS connection of its own, so the listener restarts the session's consumer at its ack floor, the point up to which every message was acked (a session acks a message by answering its frame `done` once it has written or skipped it), and relays everything after that point again in stream order: each message the old owner left unanswered, and each it answered after one it left unanswered.
  A message at or below the ack floor is not relayed again, and the successor restores the old owner's delivery ledger from the plugin's state directory, so it drops a repeat of a message the old owner already finished, within 72 hours and 20,000 messages.
  A standby that never takes over leaves the registration standing until the listener's gone horizon, one hour after the owner's last registration (`ENVOY_SESSION_GONE_HORIZON`), after which its session reaper deletes the registration and the session's consumer within a minute.
  The listener's stream keeps each message for 72 hours, so an owner that registers the thread again within that time still receives what was sent to it.
  Shared-record scans read one record or end marker at a time. Only the elected owner's
  reconciliation loop collects ended records, after the runtime has finished and every saved
  registration has been removed by a successful, client-instance-guarded DELETE. Failed or
  disabled cleanup retains those files and the record. Collection skips those retained records
  unless they have markers from older generations to remove.
  The owner also removes records and end markers from a prior app-server incarnation at the same PID.
  It rechecks those records under the current incarnation's gate, so a replacement survives a stale scan.
  Prior-incarnation registration files remain as local evidence. The scan does not queue remote deregistration for them.
  If a record is already absent, collection removes its orphan end markers even when registration evidence remains.
  Record replacement, final registration publication and collection share a short cross-process gate for that app-server incarnation.
  Dead ticket holders, including Linux zombies, cannot block the gate.
  A live temporary publisher prevents incomplete tickets from being ignored, regardless of their age.
  Failed ticket release does not change a completed mutation's result or replace its error.
  The process reports the first release failure and retries autonomously, even without another acquisition.
  These retries block later same-process publications until the exact ticket is removed or disproved.
  A waiting hook can still cancel before publication.
  SessionEnd never waits for the gate. It publishes
  an immutable marker for the generation it captured, without recreating a missing directory.
  Collection rechecks the generation and removes the record before its matching marker, so a
  concurrent resume survives and a crash cannot make an ended record appear live.
  Markers for older generations can be removed while the current generation remains loaded;
  its record, its own marker and every registration file remain untouched.
- In a process of its own, `/new` switches to the new thread's transcript and inbox at its first prompt.
  Outside a registered pod it also moves the Envoy registration to the new thread's id.
  The new thread can receive messages while its MCP server waits for ownership; its Envoy tools become available when its MCP server takes over.
  In a pod, a Codex process other than the one `CODEX_ENVOY_POD_REGISTRATION_PID` names does not register with Envoy, and neither does a standby for it.
  Its Envoy tools answer `Envoy is off in this Codex`, with the process that variable names; its `dispatch` tool still acts as the recorded session.
- The `dispatch` tool requires `_meta.threadId` to identify the calling thread; a call that names none is refused.
  Its child gets that thread as `CODEX_THREAD_ID`; when the launcher supplies `AGENT_SESSION_OMP_ID`, Dispatch uses that registered id instead for authentication and its session state.
  The child does not inherit `ENVOY_SESSION_ID`, `CLAUDE_CODE_SESSION_ID` or `DISPATCH_SESSION_ID` from the server.
  With a pinned Dispatch server, the child uses the thread's latest turn directory, then its own record's directory, then the current same-process record's directory, then the user's home.
  Before starting it, the server pins `DISPATCH_URL` from its own environment or chosen envoy.json, so a checkout's `.envoy/envoy.json` cannot select a server or credential.
  Relative credential-file and sign-in-directory settings resolve against the server's directory (the copy of its build, for a build Codex installed in its plugin cache), not the checkout's.
  If that configuration names no Dispatch, the child runs in the server's directory instead, so no checkout file can turn Dispatch on.
  Bun's `--no-env-file --config=/dev/null` stops a checkout's `.env` and `bunfig.toml` preload from changing the child before the CLI starts.
  The child's `PATH` keeps only the server's absolute `PATH` entries, else `/usr/local/bin:/usr/bin:/bin`, so an empty or relative entry cannot make a checkout's program run as the `tmux`, `jj` or `git` that the CLI starts.
  On the shared Codex app server, Envoy tools also require `_meta.threadId`; alternate turn metadata no longer supplies a thread.
- A message reaches an idle session as a line the plugin queues with Codex's `thread/queue/add`,
  through the local app-server daemon or an app server of its own, which Codex takes as a new turn a few
  seconds later. One that arrives during a turn waits in the plugin's inbox, and the
  `PostToolUse` hook (`hooks/codex-tool-hook.ts`) hands it to the model in the turn's next
  request; one no tool call took is queued when the turn ends (`src/codex/codex-delivery.ts`).
  Codex runs that hook with the root's `session_id` for every thread it hosts: the root, a
  spawned sub-agent (which also gets an `agent_id`), the inline `/review` delegate and, from
  Codex source analysis (`codex-rs/core/src/hook_runtime.rs`; no run has tested one), a hosted
  worker. Only the root takes from the inbox. The hook takes when Codex names no `agent_id` and
  the thread ID in the `transcript_path` file name, parsed as Codex names rollouts
  (`rollout-<time>-<thread>[_<rollout>].jsonl`, optionally `.zst`), is the `session_id`. Any
  other thread, and a call with no transcript path or one Codex would not parse, takes nothing,
  so the message waits for the root's next tool call or for the turn-end queue.
  The notice that Dispatch did not store an answer comes the same way, so it starts a turn in an idle
  Codex session. While the session's transcript is unread it is tried again each second.
  A status line (an Envoy inbound outage, or its end) is never queued: it waits in the inbox for
  the hook's next tool call, idle or not, so it starts no turn.
  A person's Send or Aside is accepted on Dispatch and arrives as their own words; a `/` message
  is answered that it was not run.
  Whether a turn runs is what the session's rollout last said. The plugin reads the rollout
  through the file it last opened at the rollout's path, so a rollout moved away while the
  session runs still tells it: Codex keeps appending to the file it opened. "Load earlier turns"
  reads that file too. When another file takes the path's place, the plugin first reads the file
  it held to its end, then reads the new file on from after the last line it read, or whole where
  the new file does not hold that line, as a copy taken before that line was written does not.
- A BTW is answered by a separate `codex app-server` that forks the session's conversation
  ephemerally with plugins and hooks off, a read-only sandbox and no approvals
  (`src/codex/codex-cli.ts`); the session's own conversation is left as it was.
- The live view reads the session's transcript file into the frames the Agents page draws
  (`src/codex/codex-transcript.ts`, `src/codex/codex-agent-stream.ts`).
- Agents reach Dispatch through the server's `dispatch` tool, which takes the command's words as
  `args` and its standard input as `stdin` and runs `dist/dispatch.js` as the session: Codex puts no
  plugin command on the shell's `PATH`, and its default sandbox keeps shell commands off the
  network. Only `dispatch` has a manifest approval. The server marks `envoy_whoami` read-only
  because it reads the calling session's local identity. Direct messages remain writes.
  [Envoy tool approvals](codex/README.md#envoy-tool-approvals) explains how to allow them for
  selected sessions and what a refusal under `approval_policy = "never"` means.
  A Legion worker has nobody to ask, so the configuration Legion writes for it approves the Envoy
  tools its role uses (`docs/deployment.md`, "Implementer on Codex").
  The `dispatch` command itself takes host
  `codex` from `CODEX_THREAD_ID`, for a shell that can reach Dispatch.
  Since the tool runs outside the sandbox with no approval, it runs only the subcommands that
  `DISPATCH_TOOL_COMMANDS` in `src/codex/codex-server.ts` names, each classed by whether it starts
  a host process the caller names, changes the machine's shared sign-in, or writes a host file at
  a path the caller names; an unknown subcommand is refused. It refuses `proxy` and
  `login`, `api --method` (a write whose body can name another session as its actor) and
  `result --project` (a CI job's record, as no session). A refusal runs nothing and answers a tool
  error, `isError`, with `[exit 2]`. `tests/codex-dispatch-tool.test.ts` fails when the bundled
  `dispatch.js` gains a subcommand that list does not class.
  Not every write of an allowed command is the session's own: where the machine's identity is a
  device login, the routine refresh of that existing sign-in rewrites its one shared file,
  `AGENT_SECRETS_DEVICE_LOGIN_FILE` or `~/.config/legion/device-login.json` (`saveDeviceLogin` in
  `packages/cipher-client/src/device-login.ts`), keeping the same sign-in; no tool argument names
  that path.
  The allowed commands can still start these fixed helpers; no tool argument chooses their argv, working directory or environment:

  - `tmux display-message -p -t "$TMUX_PANE" …` to look up the pane from the server's environment.
  - `jj git remote list` and `git remote get-url origin` for repository metadata in the server-chosen directory.
  - A `!` token command from the account's own envoy.json, under `/bin/sh` in that file's directory.
    A checkout's `!` token is refused.

### Codex conversation frames

`tests/codex-conversation-kinds.test.ts` feeds the real rollout reader and publisher the committed
rollout and inbox fixtures, then compares every frame's kind, order and sender live and after replay.
It holds the children each result lists as started to the rollout's own spawn records, and the
committed `tests/fixtures/codex/conversation-kinds.frames.json`, which the browser case draws, to
every frame the live host published.
Run that file alone from this package:

```sh
bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/codex-conversation-kinds.test.ts
CODEX_KIND_BASELINE_ROOT=/absolute/path/to/merge-base-checkout \
  bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/codex-conversation-kinds.test.ts
```

The optional selector loads that checkout's reader, publisher and dependencies, without mocking
modules or changing the expected rows or fixture.
An older `transcriptEvents` reader reads each line independently; it has no reader-side inbox API.
The harness reports that limitation for each inbox-fed read and does not simulate the old server's
`expect` and `delivered` callbacks, so those failures alone do not prove an old server's sender tags.

`CODEX_KIND_FRAME_EVIDENCE=<absolute path>`, with or without the selector, writes what the host under test published, from the run's own live and restarted hosts, before any case runs, so a host that fails cases still leaves all of its output:

```sh
CODEX_KIND_BASELINE_ROOT=/absolute/path/to/merge-base-checkout \
  CODEX_KIND_FRAME_EVIDENCE="$TMPDIR/merge-base-codex-frames.json" \
  bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/codex-conversation-kinds.test.ts
```

The path must name a new file in an existing directory outside this checkout and the selected one: the run refuses any other before its hosts start, writes the file once with mode `0600`, and overwrites nothing.
The file is one JSON object:

- `producer`: the host's checkout (`root`), its reader (`reader`, `transcriptReader` or `transcriptEvents`) and, for a selected checkout, the modules it loaded (`modules`, `null` for this checkout's own host).

- `rollout` and `committedFrames`: the rollout fixture the host read and the `conversation-kinds.frames.json` the test holds it to, each as its `file` and the SHA-256 of its bytes (`sha256`).

- `live`: every frame the live host published while the viewer watched, in order.

- `replay`: the restarted host's whole answer to the viewer's replay request.

`packages/dispatch/e2e/agent-codex-kinds.e2e.ts` takes the file as `CODEX_BROWSER_HOST_FRAMES` (`packages/dispatch/e2e/README.md`, "End-to-end tests").

### Native Codex checks

`tests/codex-real.test.ts` and `tests/codex-real-terminal.test.ts` run the native Codex binary against a stand-in model.
Each file installs the plugin into its own Codex home so terminal and `exec` cases can run at the same time.
In CI, `bun_test_alone` declares the `codex` tool (`bazel/tools/defs.bzl`) and sets `LEGION_TEST_CODEX` to its verified executable.
The root `.codex-pin` holds the version and the `linux-arm64` integrity. `bazel/tools/tools.MODULE.bazel` holds the `linux-x64` integrity keyed by version.
Bazel and the worker image both use those pinned npm `dist.integrity` values.
`bun_test_codex` also supplies `LEGION_TEST_CODEX` to the role server test for parent approval and delegated caller refusal.
The tool controls `//bazel/tools:tool_codex_test` and `//bazel/tools:tool_codex_x86_64_test` use the same variable.
Without `LEGION_TEST_CODEX`, the two real plugin test files fail on GitHub Actions and skip in a local run.
Their reference cases also need a NATS server: the one at `LEGION_TEST_NATS_URL`, or, with that variable unset, a test-owned server they start with Docker.
The SessionStart/inbox, side-question and Stop rows need neither.
Run both files with the guard and preload of the package's `test:alone` command; `/path/to/codex` is the native Codex binary:

```bash
cd packages/claude-envoy
LEGION_TEST_CODEX=/path/to/codex bun test --parallel=2 --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/codex-real.test.ts tests/codex-real-terminal.test.ts
```

`scripts/check-codex-shared.sh <case>` runs the shared app-server checks with pinned Codex binaries.
Set `LEGION_TEST_PG_DSN` to a test Postgres server.
The check creates and drops its own database through the shared Dispatch fixture.
Before the first case it builds natsd, fixturebuckets, the listener and the Dispatch server from this checkout, and the plugin from the plugin source, and hands their directories to each case's `bun test` as `LEGION_ENVOY_STACK_BIN` and `LEGION_TEST_CODEX_SHARED_PLUGIN`, so no case's 480 s setup bound counts a build.
With `LEGION_ENVOY_STACK_BIN` already set, it uses that directory and builds no stack.
A case run without `LEGION_TEST_CODEX_SHARED_PLUGIN` builds the plugin itself.
The check exits 1 if the plugin build or any version fails, even if another version is unknown.
With no failures, it exits 2 (`UNKNOWN`) for a missing prerequisite, a failed stack build, a skipped case, or a version that a `CODEX_SHARED_VERSION_UNKNOWN` marker (below) makes UNKNOWN.
It exits 0 only when all versions pass.
The cases `listed`, `terminals`, `delivered`, `isolated`, `ended`, `resumed`, `first-prompt`, `ephemeral-first`, `stopped` and `own-process`
run on Codex 0.164.0, 0.170.0, 0.171.0, 0.172.0, 0.173.0 and 0.174.0.
The `ended` case starts B only after A's first turn ends and an owner entry is published.
It requires A's plugin server to be the owner before A unloads.
After that unload, it checks B's listing and nonce delivery, not the successor's identity.
It prints the observed successor PID and command.
The `first-prompt` case waits for all earlier standbys to stop before B's first prompt.
The `single-mcp` case runs on 0.172.0, 0.173.0 and 0.174.0, with B's first prompt after A's first turn ends.
It requires exactly one plugin MCP server and observes a standby start.
After A unloads, A must leave both rosters while B stays listed and receives its nonce.
No plugin MCP child of that shared app server may still be alive when B's model request arrives.
After B unloads, B must leave both rosters and every observed standby must exit.
The `concurrent-start` case runs on the same three versions, with both first prompts at once.
It prints the plugin MCP server count without asserting it, requires exactly one row per thread in both rosters,
checks concurrent nonce delivery only to each target, and checks B's listing and delivery after A unloads.
The `ephemeral-first` case starts an ephemeral thread E before the recorded thread A.
It checks that E never appears in either roster, including during E's initial turn.
When E unloads and its MCP server exits, A must stay listed once in both rosters and receive its nonce.
After A unloads, every observed plugin process, including standbys, must exit within ten seconds of
its `SessionEnd` hook, before teardown stops any process.
The `stopped` case runs four times on each version, and all four runs must pass: each of two orders once as it is and once Held.
The After-the-owner order starts B only after A's first turn ends and an owner entry is published.
The Together order starts B before A's first prompt and gives both first prompts at once; B's `thread/start` waits for A's plugin server to launch, and the prompts wait for both threads' plugin servers to publish live entries, each until the row's guard.
On 0.172.0, 0.173.0 and 0.174.0 its threads turn Codex's `mcp_lazy_stdio_startup` off, so that each starts its own plugin server: under that feature, on by default, Codex starts no server for a thread whose plugin tools are already in the tool cache that every thread of the app server shares, so B would start none if A's server had already listed its tools.
A Held run gives the built plugin one change of the test's own: each separate standby (`--codex-standby`) waits until the shared app server has exited before it does anything else, and the run says so before its threads start.
Each run then runs `codex app-server daemon stop`.
Within ten seconds of the app server's exit, neither thread may be in either roster, and every plugin process, including standbys, must have exited, before teardown stops any process.
Before the stop, each run prints every plugin process with its command line, and the server entries in `codex-servers/<app server pid>/` and the thread records in `codex-sessions/<app server pid>/` it read, each with the time it was written.
It prints the start of each `SessionEnd` hook that ran, the time the app server exited and when each thread had left both rosters.
It reads both rosters the moment it reads the app server's exit and prints whether each thread was still listed then.
For each DELETE of a thread's session, it prints when, relative to the stop and the exit, and the plugin process that sent it: a plugin server, or a standby (`--codex-standby`), named as the waiting standby when it had published its entry before the stop and as the late standby when it started after the exit.
A Together run confirms its order when the live entries of each thread's own plugin server were in place before the first thread record was written.
A Together run always runs the stop and its check, so a thread still listed after the stop fails it whatever its order.
A Together attempt that passes its checks but cannot confirm its order is UNKNOWN, and the run makes another attempt.
A thread counts as listed at the exit when it is in the listener's `GET /v1/sessions` then, because Dispatch's list is a copy that lags it.
On every version, a Held attempt that passes its checks with no thread listed at the exit is UNKNOWN, and the run makes another attempt.
An app server still running ten seconds after the stop is Codex's own hang: the case stops it by its PID, prints that attempt as UNKNOWN and makes another attempt, and a second hang leaves the run UNKNOWN.
A run makes at most four attempts, and only its last attempt is judged.
A version fails if any run fails; otherwise a run that ends UNKNOWN leaves that version UNKNOWN, so the case does not pass.
On 0.164.0, `ended` and the CLI load in `resumed` use `codex resume <thread id> <nonce>` in tmux;
other versions use `codex queue --resume`.
The 0.164.0 `terminals` case records the exit status and refusal of `codex agents --no-daemon`
and checks the other three launches.
Each `terminals` row prints `<row> served by <version>`.
For plain `codex` and `codex agents`, this is the shared app server's version.
For `codex agents --no-daemon`, it is that process's own version.
The `own-process` case also checks interactive Codex 0.154.0.
Every own-process launch must receive its nonce in the original tool turn's first request
containing the completed `sleep 4` tool output, including interactive launches.
Each `own-process` row prints its parent process's version as soon as the harness finds the plugin server.
A version mismatch prints `CODEX_SHARED_VERSION_UNKNOWN` as soon as the row finds its plugin server, and the check reads that marker anywhere in the log.
So one mismatched row makes the whole `own-process` run UNKNOWN, a later row's failure on its own binary's version included.
For `codex agents`, the terminal check presses `n` to start a task.
It repeats at most once every 750 ms while the footer shows `n new`.
The split Command Center of 0.174.0 can hide that hint, so the check presses `n` once there.
It reads the composer on the cursor's line, after any indent or the split view's `│` divider.
It waits for the complete prompt to appear in the active composer before pressing Enter.
If a terminal row exceeds its ten-second bound on a node with other workloads, rerun the case once
in an isolated Job.
Record the original run and its load beside that rerun; a second result over the bound fails the check.

Before its first `codex` command, each case writes `{"updater":{"autoUpdateEnabled":false}}` to `app-server-daemon/settings.json` in its fresh Codex home.
This disables automatic app-server updates.
Otherwise, Codex checks for a new release after five minutes and can restart the server on that release.
With automatic updates off, a daemon start launches no updater.
Cleanup reports `CODEX_SHARED_UPDATER <value> in CODEX_HOME <path>`.
`none` means no updater PID record exists or its process has ended.
A PID means cleanup stopped a verified updater.
An invalid record fails cleanup instead of producing a state line.

Every case but `terminals` and `own-process` starts its app server with `codex app-server daemon start`, under `RUST_LOG=error,codex_core::hook_runtime=trace,codex_hooks::engine::command_runner=trace` and `LOG_FORMAT=json`.
Its `app-server-daemon/daemon.stderr.log` then holds the new and close lines of each `run_session_end_hooks` span and each `SessionEnd` hook, with the hook's outcome and timeout, beside the lines Codex writes there with no `RUST_LOG`, now as JSON.
When a wait for a thread's `SessionEnd` hook times out, its error gives Codex's records of that close (`tests/codex-daemon-records.ts`), read only then: the logs database's row of the thread's unload, the spans and hooks of the trace in that window with their start, end, outcome, duration and timeout, which of them are this close's, and the thread's logs rows inside `run_session_end_hooks`.
Each record names its logs row or trace line, a record neither source holds is named as not found or not recorded, and a source that cannot be read is named with the reason.
The failure dump of `daemon.stderr.log` prints the last 12 of the lines it printed with no `RUST_LOG`, Codex's own now as JSON, and none of the lines the trace adds.

The plugin logs its parent executable when it starts.
The runner executes a recorded path with `--version` once, when a row or the case end first needs its version.
At case end, the runner prints `CODEX_SHARED_SERVED_BY <reported version>` with the plugin and parent PIDs.
Readable versions have the form `codex-cli <version>`.
An unreadable version is `unreadable`.
Each version's verdict line, and each run's line in `stopped`, ends with `(served by <versions>)`, or `(served by unknown)` when the run printed none.
The case's final `PASS` line lists the versions it ran on, with no such suffix.
A run that another version, or a version that could not be read, served prints a `CODEX_SHARED_VERSION_UNKNOWN` marker, which makes it UNKNOWN whether its assertions passed or failed.
A shared case with no plugin server prints that marker only when its assertions passed, so it is UNKNOWN when they passed and stays FAIL when they failed, since no other version is in evidence.
The grouped `own-process` check allows both binaries' versions, but each row must use its own binary's version.
In `stopped`, a version marker does not permit another attempt.

Terminals can create hidden title threads that copy user messages, including nonces.
The stand-in model returns valid title JSON and waits for registration only before an actual standalone tool call.
It records exempted requests in `title-requests.jsonl` under the fixture's scratch directory.
Each title evidence line prints the unique request number, thread id, `thread_source` and log path.
A request leaves the conversation checks only when all three conditions hold:

- Its real `x-codex-turn-metadata` header sets `thread_source` to exactly `thread_title`.
- Its thread id is absent from the case's native start/resume results and the plugin's `SessionStart` records.
- Neither the listener nor Dispatch lists its thread id.

Later roster reads and the final guard reject any exempted title thread that becomes a case thread or appears in either roster.
All other requests stay in the conversation checks, with the same nonce assertions and time bounds.
Before success, the case closes model intake and awaits every callback, including its guard and logging failures.
Permission-only fault tests report skipped when run as root, which can read mode-000 files.
The missing-record and invalid-JSON assertions still run independently.

Use `--no-trust` as a negative control: registration-dependent cases must fail when Codex does not trust the hooks.
Use `--plugin-ref <commit>` to build the plugin from that commit instead of the working copy.
The check requires Linux x64, Bun, npm, Go, Git and tar.
The `terminals`, `own-process`, `ended` and `resumed` cases also require tmux.

Native case cleanup first runs `codex app-server daemon stop` normally.
If the managed server remains alive after ten seconds, cleanup prints the elapsed time, server PID and observed live plugin PIDs and commands.
It also handles a daemon-stop subprocess that still waits after the server exits.
An empty plugin list is printed as `[]`.

Cleanup verifies process ownership before stopping exact PIDs and waits for their exit with a bound.
The daemon-stop subprocess has file-backed output and a bounded stop, so inherited output writers cannot hold cleanup open.
Cleanup also stops any test-owned updater that starts despite the setting.
Native daemon stop leaves that updater running.
Cleanup stops only a live `codex app-server daemon pid-update-loop` whose `CODEX_HOME` matches the test home.
An unreadable or invalid PID record fails cleanup, as does an unverified live process.
These failures produce no `CODEX_SHARED_UPDATER` state line.
This handles a native Codex shutdown hang reproduced without Envoy installed.
It does not change Envoy's product shutdown or the conversation assertions and bounds.

### Published Codex smoke

After release, `scripts/smoke-codex-shared.sh` checks the published plugin with an operator in an interactive terminal.
Install the requested Codex binary on `PATH`.
The smoke accepts six environment inputs:

- `CODEX_SMOKE_VERSION`: required binary version, default the version in the repository root's `.codex-pin`.
- `CODEX_SMOKE_MODEL`: model for both terminals, the resumed thread and `codex agents`, default `gpt-5.5`.
- `CODEX_SMOKE_CONFIG`: optional path to a readable, valid Codex `config.toml` for your provider and authentication.
- `CODEX_ENVOY_VERSION`: optional `@sjawhar/codex-envoy` npm release to install instead of the published marketplace plugin.
- `CODEX_SMOKE_MISROUTE_SECOND`: default `0`. Set `1` to send the second nonce to the first thread. This negative control must fail.
- `CODEX_SMOKE_NO_HOLD`: default `0`. Set `1` to leave Codex's automatic app-server updates on. This negative control, run past the updater's switch to a newer release, must read UNKNOWN at the next row and name the new version. Any other value reads UNKNOWN.

The smoke copies the supplied config into its fresh `CODEX_HOME` before plugin installation, without changing the source file.
With a supplied config, it runs no `codex login` command, including `login status`.
An unreadable or invalid config stops the smoke without a login attempt.
Without this input, the smoke retains its interactive Codex login behavior.

Right after it makes its fresh `CODEX_HOME`, before any `codex` command, the smoke writes `{"updater":{"autoUpdateEnabled":false}}` to `app-server-daemon/settings.json` there, which turns Codex's automatic app-server updates off.
Without that setting, Codex's managed updater installs the newest stable release about five minutes after the shared app server starts and restarts the server on that release, so the later rows would check a version other than the requested one.
With automatic updates off, a daemon start launches no updater.

Once the first and second threads have answered, the smoke reads the shared app server's PID from `app-server-daemon/daemon.pid`, and its start time and version through `/proc`.
A version other than `CODEX_SMOKE_VERSION` reads UNKNOWN, and the line ends with `(app server <version>)`, the version it read.
From then on, each row's verdict line ends with `(app server <version>)`, the version of that server.
Before a row prints its verdict, PASS, FAIL or UNKNOWN, the smoke reads the app server again.
A row that another app server served, with another PID, start time or version, reads UNKNOWN whatever the row's own checks found.
Its line names the version that served it and ends with `(app server <version>)` for that version.
When the smoke cannot read the app server, in L1 or in a later row, the line reads UNKNOWN and ends with `(app server unknown)`.

The smoke reads a thread's reply from the three records of its rollout that hold the assistant's text:

- a `response_item` message with role `assistant`, which Codex writes in every history mode;
- an `event_msg` record of type `agent_message`, which only the legacy history mode writes;
- an `event_msg` record of type `item_completed` whose item is an `AgentMessage`, which the default paginated history mode writes.

Text of a user or developer message, a tool, another agent or reasoning never counts, because the Envoy message that carries a nonce reaches the thread as a user message.

L2 judges each of its two threads, and L5 its one thread, from the replies in the thread's rollout:

- UNKNOWN, naming the thread, when the smoke can read no reply there, including when the rollout is missing or unreadable.
- FAIL when no reply holds the thread's own nonce, or when a reply holds the nonce sent to the other thread of L2.
- PASS otherwise.

L2 reads FAIL when either thread fails, even if the other thread's reply cannot be read, and reads UNKNOWN only when no thread fails and one or both cannot be read.

Each thread has answered its first prompt before it is judged, so a rollout the smoke can read always holds a reply.
The misroute control therefore reads FAIL, not UNKNOWN: the second thread's rollout holds its first reply, but not its nonce.

For L5, the smoke opens `codex agents` in a window of its own.
The operator presses `n` in that overview window to start exactly one new task, sends it a first prompt and waits for the answer.
The command center can start that task in the directory of the task selected in its list, so the smoke does not look for it by directory.
It takes the one thread that has an answer in its rollout and had no rollout before the window opened.
No such thread, or more than one, reads UNKNOWN.

The smoke requires Linux with readable `/proc` process files, plus `codex`, `dispatch`, `jq` and `tmux`.
Installing a specific plugin release also requires `npm` and `tar`.
On exit, it stops its tmux server and runs native daemon stop.
It then reads the native updater's PID record and verifies its command, exact `CODEX_HOME` and process start time through `/proc`.
Only that verified updater receives SIGTERM, followed by SIGKILL if it remains alive after five seconds.
Both waits are bounded to five seconds. An exited updater, including a zombie, needs no signal.
If ownership cannot be verified or the updater does not stop, cleanup reports failure and retains the temporary home.
Cleanup failure changes a successful smoke's exit status to 1 and preserves an existing failure or unknown status.

```bash
CODEX_SMOKE_VERSION=0.172.0 \
CODEX_SMOKE_MODEL=example-model \
CODEX_SMOKE_CONFIG="$HOME/.config/codex/smoke.toml" \
  bash scripts/smoke-codex-shared.sh
```

## Skills

The plugin ships the skills this section names.
`claude-envoy:using-dispatch` explains the work record, `claude-envoy:asking-well` covers questions
for a person, and `claude-envoy:dispatch-writing-specs` covers specs and plans.
`claude-envoy:dispatch-decision-support` finds linked earlier answers and repository principles for the caller's ask, without choosing for the person.
`claude-envoy:dispatch-first` is the injected routing text.
`claude-envoy:envoy`, `claude-envoy:agent-secrets`, `claude-envoy:asd-ste100` and
`claude-envoy:plain-words` cover messaging, credentials and writing.
`claude-envoy:spec-statement-review` is read only by a reviewer of a change request of The Spec,
before its approval request: what no program decides in the proposed statements, checks and terms,
and the line form of its answer.
The reviewer's pair, `claude-envoy:thermonuclear-code-quality` and
`claude-envoy:thermonuclear-deep-review`, ships here so both harnesses use the same rubrics.
`skills/` holds one relative symlink per skill into the repository-root `skills/`, which
stays their only source; the pack resolves each link into the skill's own files, since a published
package carries no link of this kind (`package.json`'s `prepack`, `scripts/pack-skills.sh`).
The Codex plugin packs the same skills directory.
With Dispatch configured, the `dispatch-first` hook puts its routing text into each session and subagent's context.
The `hooks/hooks.json` bullet of "Architecture" describes the events.

The other root skills stay out of this plugin because they belong to Legion's roles (`packages/pi-shared/src/role-skills.json` names each role's; the partition is in `scripts/pi-plugin-prepack.sh` at the repository root).
A phase worker on Claude Code loads this plugin alongside its role's generated plugins under `legion/` (below).
Link another root skill here only when a standalone Claude Code session needs it.

## Legion phase workers

A Legion daemon can run a phase worker (planner, implementer, tester, reviewer or merger) on
Claude Code when `legion.yaml` sets `worker_backends: {<role>: claude}`,
under either runtime (see `docs/deployment.md`, "Phase workers on Claude Code"). The daemon launches
`legion claude-bridge -- claude -p …` with this package and, as plugin directories, the
role's three generated plugins under `legion/roles/<role>/`, and a per-claim
`CLAUDE_CONFIG_DIR`. In that pane the MCP server:

- registers the session with the daemon once its transcript exists, claims the issue's Envoy role
  and reports ready (`src/legion-claim.ts`, over the claim boot `@sjawhar/pi-legion` shares);
- serves the `legion` tool: `read_record`, `handoff_complete` and `request_backward_move`, the
  phase ops `@sjawhar/pi-legion`'s tool serves, on the same schema and executor
  (`src/legion-tool.ts`);
- hands each Envoy delivery to the bridge's socket (`LEGION_CLAUDE_INBOX`), which sends it to
  Claude Code as a user turn (`src/legion-inbox.ts`): the bridge
  starts a turn with it when Claude Code is idle, and sends it as the next user message of the
  running turn otherwise. So the session advertises `steer` (Dispatch's Send) beside `aside`, and
  the bridge handles both alike. The bridge runs Claude Code with `--replay-user-messages` and
  answers a delivery only once Claude Code re-emits it as the user message it took, or with an
  error once Claude Code ended a step without taking it or exited; a relayed frame is `done` on
  that answer.

`legion/` is generated by `scripts/build.ts`. Every role loads three plugins at
`legion/roles/<role>/<plugin>`, which together hold the skills of that role's row of the role
skill table (`packages/pi-shared/src/role-skills.json`) and nothing of another row. `legion` holds
Legion's own skills from the repository's `skills/`, `@sjawhar/pi-legion`'s task agents
(`packages/pi-legion/agents/`) in Claude Code's
agent format and the phase reminder's hooks (`legion/roles/<role>/legion/hooks/hooks.json`).
`superpowers` and `compound-engineering` each hold the row's skills of that community package,
copied whole from the release this package pins in its `devDependencies`, with its LICENSE, under
the plugin name the package gives itself: a community skill calls its siblings by that name
(`superpowers:writing-plans`), and Claude Code names a plugin's skill `<plugin>:<skill>`. No other
file of a community package is copied, so neither its start hook nor its commands reach a role.
Every copied file is 0644 but the scripts a skill runs by their path rather than through an
interpreter (`SKILL_EXECUTABLES` in `scripts/build.ts`), which stay executable. A skill the role
prompts load whose release keeps it for a person's command (`MODEL_INVOKED` in
`@legion/pi-shared/role-skills`, the policy pi-legion applies too: compound-engineering's
`ce-dogfood`) loses its `disable-model-invocation` line, which Claude Code's `Skill` tool would
otherwise take to refuse it to the role.
Each role loads its own row.
The release builds `legion/` with the bundle and packs it into the published package.
A standalone Claude Code session does not load it.

## The bundle

The marketplace installs this package from npm, as `@sjawhar/claude-envoy`, into Claude
Code's plugin cache with no `node_modules`: Claude Code never runs an install script, and it
installs dependencies only when a supported lockfile sits beside `package.json` in the tarball,
which this one does not ship (the monorepo's lockfile lives at the repository root). So the
package declares no runtime dependency at all — every one of them is a `devDependency`, as
`@sjawhar/pi-envoy`'s are — and the four executables ship as built single-file Bun
bundles,
`dist/envoy-channel.js`, `dist/session-hook.js`, `dist/session-title-hook.js` and
`dist/dispatch.js` (the `dispatch` command, built from `@legion/envoy-client`'s
`bin/dispatch.ts`), with every dependency inlined (`@legion/contracts`,
`@legion/envoy-client`, `@modelcontextprotocol/sdk`, `nats`, `zod` and theirs; the package version
is inlined from `package.json`, so the MCP server reports `package.json`'s version, which
`.omp-plugin/plugin.json` repeats). `dist/THIRD_PARTY_NOTICES` beside them carries the license of
every third-party package they inline, written from Bun's metafile by
`scripts/third-party-notices.ts` at the repository root.

- The published tarball carries the bundles and `legion/`; nothing commits them, and `.gitignore`
  names both. `release.yaml` first tags the release `claude-envoy-v<version>`, when a commit since
  the newest release touches one of the `claude_envoy` paths in `.github/release-version-args.json`;
  commits outside them release nothing and leave the newest release standing. A run that finds an
  unfinished run of a newer push releases nothing and leaves its commits to that run. Then
  `claude_envoy_build` builds the bundles and packs them into the tarball with the rest of the
  package, and the `publish` job uploads that tarball to npm with provenance and creates the GitHub
  release.
  Nothing is pushed to `main`, so a release resets no merge queue. The hand-written plugin files
  (`hooks/hooks.json`, `.mcp.json`, `bin/` and `.claude-plugin/`) are packed from the same tree
  as the build beside them, so a change that makes one of them name a new or renamed bundle ships
  with that bundle in one release.
  `scripts/build.ts` takes its one mode and refuses a run that names none (exit 2); it never
  writes the package's own `dist/` or `legion/`. `--out <dir>` makes a new
  or empty directory outside the repository a runnable copy of the plugin built from the tree (its
  manifests, `.mcp.json`, `bin/`, `hooks/`, `package.json` and skills, the skill links
  dereferenced, with a fresh `dist/` and `legion/`), which is how to run an unmerged tree.
  `--out` accepts a read-only source `package.json`.
- `bun run verify-build <tar>` (`scripts/verify-build.sh`) is that job's build step: it builds
  the plugin twice into a scratch directory outside the repository and says so when the two builds
  differ, packs the two directories into `<tar>`, which must be outside the repository, and runs
  `release-push.sh check-built` over it, the member checks a build must pass before the job
  extracts it into the checkout it packs. It writes no file of the checkout, so running it on a
  pull request's tree changes
  nothing jj records; nothing a person runs locally writes `dist/` or `legion/`.
  Pull-request CI runs `//packages/claude-envoy:verify_build`. The release job extracts the
  checked tar with `release-push.sh extract-built`. This means a skill
  file that is executable but no script a skill runs by its path, a symlink or a file named with a
  space, or a bundle `BUNDLE_ENTRYPOINTS` no longer names, fails there instead of failing every
  release on main. Pull-request CI runs the private-name check of the build public-only in
  the `//packages/claude-envoy:pack` target (`tests/pack-check.sh`, in the `test-arm64` leg), over
  the tarball that target packs; the release runs it with the deployment's term list in
  `release.yaml`'s `claude_envoy_names`, a job of its own after the pack, since no job that runs
  dependency code holds that list.
- The build is `Bun.build`, target `bun`, `minify: false`, no sourcemap, notices included. Minification is off entirely, not case by case: the partial-disable form (`{whitespace: false, identifiers: false, syntax: false}`) still routes through Bun 1.3.14's minifying code-generation path, which picks a non-deterministic CJS/ESM interop check on repeated builds of this exact module graph — on top of the syntax minifier's own separate bug, truncating constant-folded multi-operand string concatenation in CI builds, that made the partial form necessary before this. A plain `false` bypasses that whole path; whitespace and identifiers stay readable as a side effect, so independent changes still merge at line level.
- The build runs only on the Bun version pinned in the repo-root `.bun-version`, because
  the bundler's own output depends on the exact Bun build, not only the declared version. Two
  separate, compounding causes made two builds of one tree disagree: the minify setting above (a
  non-determinism *within* one Bun build's own bundler) and a second, independent bug
  (LEGION-568) — `bun run verify-build` spawns a new "bun" process to run
  `scripts/build.ts`, and that spawn resolves "bun" from PATH rather than reusing whichever binary
  the caller invoked `bun run` with, so a devbox whose default Bun (a version manager's active
  version) differs from the pin would otherwise silently bundle with that *other Bun version*
  instead — confirmed directly between a devbox and the CI runner, same source, same lockfile,
  same `.bun-version`. Either alone could produce this symptom; the first investigation (LEGION-548
  round 5) found the first and mistakenly attributed a failure actually caused by the second to
  the build machine itself. The build now refuses outright when the running Bun does not match
  the pin, rather than publish whatever that other build produced: invoke the pinned binary's own
  path directly — not `bun run` — when a version manager's default differs from it.
- pi-envoy solves the same problem with `scripts/pi-plugin-prepack.sh` (at the repository root, the
  prepack of both Oh My Pi plugins). This plugin is a third released package of the same build and
  publish split, beside `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`, versioned and tagged from
  the tags as they are. A commit on `main` carried the build before, and every push to `main`
  resets the merge queue; publishing to npm takes that commit away without putting the build on a
  branch of its own, which was the design before this one and was rejected.

## Updates

The marketplace entry declares no `version` of its own, and the committed
`.claude-plugin/plugin.json` declares none either; the entry's `npm` source declares
`version: ">=1.0.0"`, a range that keeps an install off the 0.0.0 placeholder a person published
so that trusted publishing could attach to the package, and otherwise takes `latest`, which the
resolver prefers while it satisfies the range.
Claude Code names an installed plugin by the `version` of the `.claude-plugin/plugin.json` it
installed and never by the version the registry served, so `release.yaml`'s `claude_envoy_build`
writes the release's version into the `.claude-plugin/plugin.json` it packs, beside the one it
writes into `package.json`, and its
tarball check refuses a tarball without it: a package published with none is cached under the
name `unknown` and no later release reads as an update (measured on Claude Code 2.1.311). The
version a session reports is therefore the version that was published, which is what makes this
plainer than the derivation before it, where it was the first 12 characters of the commit the
plugin was installed from.
`claude plugin marketplace update legion-plugins` then
`claude plugin update claude-envoy@legion-plugins` installs the newest release, which the
Claude Code session loads. Claude Code's background auto-update does the same once it is on for
`legion-plugins`, which it is not by default: **Enable auto-update** on the marketplace under
`/plugin` **Marketplaces**, or set `"autoUpdate": true` beside `source` on the marketplace's
`extraKnownMarketplaces` entry, in whichever settings file declares it. A `version` committed in
either file would hold every install at that string until someone changed it, so a test holds
both committed files to none; the range is a field of the entry's source, not a version of the
entry.
A checkout's `package.json` version names no release either, for the same reason: the build job
writes the release's version into the manifest it packs.
On npm 12 or later, `claude plugin update claude-envoy@legion-plugins` fails with
`code EALLOWREMOTE`, unless the one command allows a fetch from a URL:

```sh
npm_config_allow_remote=all claude plugin update claude-envoy@legion-plugins
```

Claude Code fetches the package by its tarball URL on the registry
(`https://registry.npmjs.org/@sjawhar/claude-envoy/-/claude-envoy-<version>.tgz`) and not by its
name. npm 12 sets `allow-remote` to `none` by default, and with that setting it refuses to fetch a
package from a URL: `Could not download @sjawhar/claude-envoy@2.31.4 from the npm registry: code
EALLOWREMOTE` (Claude Code 2.1.325, npm 12.0.1). The same package fetched by its name passes, and
the package declares no dependencies, so the cause is in how Claude Code asks npm and no change to
this package or to the marketplace entry removes it. The variable applies to that one command, so
every other install on the machine keeps npm's default.
In a shell that a Claude Code session started, `CLAUDE_CONFIG_DIR` names that session's
configuration directory, so put `env -u CLAUDE_CONFIG_DIR` in front of the command to update the
default `~/.claude`. Each scope that holds the plugin (user, project) updates on its own, so run
the update in each one.
Each release publishes its own changelog entries into its GitHub release body, rendered from the
fragments its own commits added under `.changes/unreleased/`.
`CHANGELOG.md` is the history before that and stops where the fragments begin.

## How a message reaches the model

Nothing has to be enabled on the machine: the plugin carries a Claude Code mod (`hooks/mod.ts`,
loaded by the `modules` key of `hooks/hooks.json`), and the mod and this server meet on a Unix
socket of the session's own (`hooks/mod-protocol.ts`, `src/mod-link.ts`). Claude Code 2.1.310 or
newer runs the mod; below that it never connects, and a terminal session advertises no delivery
mode, so Dispatch refuses a message to it rather than reporting it delivered. The same holds for
a session started with `--bare` or `--safe-mode`, and one whose settings turn hooks or mods off
(`disableAllHooks`, or `allowManagedModsOnly` or `allowManagedHooksOnly` in managed settings).

That socket is `claude-envoy/ce-<hash of the session id>.sock` under the first of
`XDG_RUNTIME_DIR`, Claude Code's own configuration directory `CLAUDE_CONFIG_DIR`, and
`$HOME/.claude` whose whole path fits. Each is a directory only its own user can create anything
in, which is where ssh's `ControlPath` and gpg-agent put theirs; `TMPDIR` and `/tmp` are no bases,
since whoever else can write a directory can bind the path first and then read the conversation
and submit prompts as the person. The server also refuses a directory that is anyone else's or
open to anyone else, rather than binding in it, and a session whose environment names no base of
its own gets no link at all, with the reason on stderr. The name is the session id's hash
because the whole path has 100 bytes to fit in (Claude Code's bound on `HttpInit.socketPath`):
a macOS `/Users/<name>/.claude` comes to 62 bytes and a Legion pod's `CLAUDE_CONFIG_DIR` to 78,
where the id spelled out passed 100 on a macOS temp directory. A base whose path passes that bound
is passed over for the next, and the server says on stderr which path it passed over and where
the socket is: a Legion pane under tmux, whose `CLAUDE_CONFIG_DIR` is
`<state_dir>/claude/<claim token>`, passes the bound once the state directory and the claim token
together are longer than 54 bytes, and its socket goes under its home's `.claude`. A session
whose every base passes the bound gets no link, with the reason on stderr, never a base other
users share. One link serves one mod: the first mod instance to name itself holds it, and a
second Claude Code process booted on the same session id is refused and stops, so one
conversation is in the live view and a person's Send has one place to go.

The mod starts separate event and request workers from `session.start`.
Hooks queue events and wake the event worker, so HTTP calls do not inherit a cancelled turn's context.
The event worker sends batches in order and can reconnect while the request worker holds its existing poll.
Both workers share one bounded reconnect attempt.
The request worker consumes each poll response before starting another poll, without abandoning requests or repeating session operations.
The server holds a poll it has nothing to hand out for 5 s (`MOD_POLL_HOLD_MS`).
Claude Code run headless (`claude -p`) waits for the poll in flight before it starts a turn queued behind another and before it exits, so each such moment costs it up to one hold.
`CLAUDE_ENVOY_MOD_POLL_HOLD_MS` names a shorter hold, a whole number of milliseconds from 1 to 5000, which the real-binary tests that run Claude Code with Envoy on set to 250; the mod counts as connected for 10 s after its last poll whatever the hold.
A command a person sent that is still running after 10 s gets a reply saying so before its output; `CLAUDE_ENVOY_COMMAND_WAITING_MS` names a shorter wait in the same way.
A failed event batch is dropped rather than replayed.
An aborted turn is confirmed by its named `turn-complete` event, after the writer finishes any withdrawal note.
A tmux Stop whose three seconds pass before that event cancels the armed withdrawal and waits for the mod's answer until four seconds after the press: where the mod already committed the withdrawal, it answers once the note is appended, and the Stop is answered as stopped.

A person's own message from Dispatch's Agents page becomes the session's own user turn
(`src/user-turn-router.ts`): the frame is only a candidate, and what makes a turn is Dispatch
recording that this session accepted that attempt, whose stored body is what is injected. While
the session is idle it is the prompt of a new turn, in the person's own words. During a turn it
reaches the model at the turn's next request, by the Claude Code that runs:

- From 2.1.333 on it is a prompt that enters the turn (`$.prompt.submit` with `wait: false`), which
  the model reads as Claude Code words a line typed during a turn. Where the turn sends no further
  request, the prompt starts the next one. A Stop takes it out of Claude Code's queue. Where anything
  else drops it, such as an Escape or a `UserPromptSubmit` hook that blocks it, the mod writes it as
  a row, half a second later while the turn goes on. A row that Claude Code refuses is written again
  at the next turn's end.
  A card that the turn ended without reading gets no prompt of its own while such a message waits:
  the turn that the message starts reads its row.
- Before 2.1.333 the option is ignored and such a prompt waits until the session is idle, so the
  message is a row (`$.session.append`). From 2.1.326 on Claude Code heads each row of a plugin with
  "Note from the claude-envoy plugin, not from the user", so the row says that the user wrote it.

Claude Code takes no picture from a plugin, in a prompt or a row, so either is the message's text
alone. A card of another agent's message is a row on every version, under Claude Code's own heading.
A `/` message runs as the command it is and its output is the reply on Dispatch; `/model` and `/effort` set what they
name; a BTW is answered off to the side and adds nothing to the conversation. When a direct post
reached the session as a comment and Dispatch stored no try of such an answer or outcome, the session
gets a row with its text and the command that sends it again, and the row starts no turn. A pane with
no link to the mod gets it as a queued card instead, which starts a turn in an idle session. For a
direct message only the log says so. Every other frame
arrives as the rendered card that names its sender. A person's Send that arrives as a card, its
Dispatch attempt already spent (the copy Envoy sends again after the session's relay closed), names
its Dispatch message from the card's delivery, never from its words: the mod stamps that id on the
card's row, or the pane's inbox keeps it beside the card it wrote, and the live view draws that row
as the person's own, in the words the card delivered, so the Agents page places the stored message
where the session took it.

The Agents page reads Claude Code history from the native transcript on the session's host.
If the transcript read fails when the view opens, the view still shows recent live turns.
**Load earlier turns** retries the read without reopening the view.
Each row's time (`at`) is its place on the transcript's timeline: the row's own time, or a
millisecond after the row before it in the transcript, whichever is later. The live view, a
replay, a page and a read after a restart give a row the same place, so a viewer that orders rows
by that time alone draws them in transcript order, rows Claude Code wrote in one millisecond
included.
For a Codex session, the plugin keeps an index of the rows it drew from the session's rollout,
which holds where each row's line is in the file and no words (`src/codex/codex-history.ts`).
**Load earlier turns** reads only the lines of the rows a page selects, and checks each line's
digest and the row it draws against what the live view drew. A rollout that was replaced or cut
short gets no page, and the plugin says why on its standard error.

The live view draws each of a Claude Code session's tool calls by its kind (`src/claude-tool-kinds.ts`): `Read` reads, `Write`, `Edit`, `MultiEdit` and `NotebookEdit` edit, `Bash` executes, `Grep` and `Glob` search, `WebFetch` and `WebSearch` fetch, the task tools and `TodoWrite` update the to-do list, `Task` and `Agent` start a subagent, `SendMessage` acts on one (titled by its `summary`, else its message), `AskUserQuestion` asks, and every other tool is `other`.
A call's title is Claude Code's own description where its arguments give one, else its path, pattern or URL; its view comes from its arguments, and its result's from the result row's `toolUseResult`, such as an edit's `structuredPatch`.
Claude Code 2.1.310 records no exit code for a `Bash` result, so a command's result carries its output alone.
A call with no result reads incomplete once its turn ended, as Claude Code's own records say: a response that ends the turn, the row a stop that interrupts the turn writes, or the end of the Claude Code process that ran it, read also in a session taken up later; a prompt, a delivery or a task notification that comes while a call runs ends no turn.
A result whose call started a subagent or background work goes out with the status and end of that work, and any other result with its own.
The pinned to-do list folds the task tools' updates of the session and of each subagent, in the order Claude Code applied them (`src/claude-session-records.ts`).
A subagent's create carries no record of its task's id, so the plugin reads it from Claude Code's task store, `<Claude config>/tasks/<native session id>/`, which is also the list a session taken up again pins.
A to-do update's result says what the update changed in the list before it, read from the updates before it, so a history page that lacks the earlier list says it too; once every entry is completed and the session's next turn starts (a prompt's row, which Claude Code writes with its `promptSource`), the list leaves the `plan` frame.
A `TodoWrite` result the mod reports before the follower reads its row says it from its call's arguments, the whole new list; a task tool's update says it only once its row is read, since Claude Code can refuse an update with no error (`success: false`), which only that row records, so until then the row shows its call's status; an update Claude Code refused holds, once its row is read, the list as it stood, with no change.
A `TaskList` or `TaskGet` result, which reads the list and changes nothing, holds the list as it stood when the call read it, with no change: the updates read before its row folded, and before its row is read the list as the records hold it then.
Each subagent is found by its meta file beside the transcript (`<native session id>/subagents/agent-<agent id>.meta.json`, whose `toolUseId` names its call) or by its call's result (`toolUseResult.agentId`), and its own rows are followed while it runs.
A subagent a subagent's own call starts in the background is listed too, under that call and with its own page: Claude Code keeps its files beside its parent's, and that call's result names it (`agentId: <id>`).
Its state, and the status of the call that started it, are derived in pi-shared (`AgentWork`) from Claude Code's own records, which the plugin maps to lifecycle events (`src/claude-session-records.ts`, `src/claude-subagents.ts`).
A subagent run in the background reads running past its final response until a record of Claude Code's says how it ended, its row's latest activity is then the first line of its own last words, and a `SendMessage` call that resumes it after it ended runs it again as that call's work; the call that started it keeps the end of the run it started and still lists it, as it is now, and the `SendMessage` call lists none.
A subagent call's result names the child it started with its title, kind, state and transcript cursor, and goes out again whenever that entry changes, so its row keeps the child's last state once the child leaves the `subagents` frame, and once the records let go of the child past the frame's cap: a child leaves the frame when the turn after the one that took its end starts.
A turn starts at the first prompt after the session's last response or turn end, so the task notifications Claude Code hands an idle session before the one reply that answers them start one turn between them; each names the child it is about by its id (its `<task-id>` or `<tool-use-id>`, as the records read its end), a background command's naming none, and one read before the rows that link its child, as the notice of a subagent's own subagent is in a session taken up later, goes out again naming the child once those rows are read.
Claude Code 2.1.311's notice at a resume that a background subagent didn't finish is its own row under the task-notification origin, with no `turnOrigin`, written to the transcript alone (`queueTranscriptOnly`): it shows as Claude Code's notice naming that subagent, ends the subagent at the notice's time and starts no turn, so each subagent a restart cut stays pinned, incomplete, until the person's next prompt.
Background work a call started that runs on past the call's result, such as a command or a watch of the session's or of a subagent's, keeps that call in progress until a record of Claude Code's ends it.
A subagent the session stops with `TaskStop` reads incomplete from that call's result, since Claude Code hands the session its notice of the stop only once the session's next call returns; a task notification is read only from the rows Claude Code hands it in, never from the words of a queued prompt, which a person can type.
Once a subagent has ended, a call of its own with no result reads incomplete on its page.
Work with no end reads running while the session runs, and incomplete once the session's events end or the Claude Code process that wrote its records is gone; a restart of the plugin inside one Claude Code process ends nothing.
A subagent's entry carries a cursor that **Load earlier turns** of its transcript sends back, and the plugin answers with pages of the subagent's rows, finding the subagent among the ones the session's records hold.
An image a prompt or a tool result holds goes out as its type, its size and a cursor, which the plugin answers with its bytes, read from the row that holds it, the transcript's or a subagent's own file's, one piece of a page's budget at a time.
Each read checks the line's bytes against the digest kept for that line and answers nothing if they changed.
For a subagent picture whose line is no longer kept, the plugin finds the row again by its id in the file as it is now and keeps that line, so the picture then uses that row's current bytes.

The live view draws each of a Codex session's tool calls by its kind (`src/codex/codex-tool-kinds.ts`); its title and view come from its arguments, and its result's view from the record Codex completes for it (`item_completed`); its result's status and end come from that record where the call started no work, and from the work where it started some.
A code-mode script's nested call is a call and a result of its own at its record's place.
An output Codex writes with no call, such as the thread goal's objective, shows under the name its record gives.
Each `update_plan` result says what it changed in the list before it, so a history page that lacks the earlier list says it too.
When a turn starts, a done list leaves the `plan` frame, and each subagent that ended before that start leaves the `subagents` frame; Codex writes a subagent's end notice without starting a turn (`core/src/agent/control.rs:582-587` at rust-v0.171.0), so an ended subagent stays pinned until a later turn starts.
Each subagent is followed in its own rollout (`src/codex/codex-subagents.ts`), with a cursor for its rows; its state comes from its own rollout and from later wait or close records, never from the spawn call's record, which only links it to its call.
Its page and pictures are read through the file its rollout's follower holds, so a rollout that left its path while the subagent runs still answers them; while no follower holds one, after its rollout is let go or before a follower started again has opened it, they are read from the file at its path.
Once the session's work holds a subagent as ended, its rollout is let go when it has been read through, and a later record that names the subagent follows it again from the line after the last one read: in the same file, or in a new file at its path that holds that line, and from the first line of a new file that does not, since Codex can replace a subagent's rollout with a file of new lines alone or put a whole copy back (`rollout/src/recorder.rs:1843-1904`, `compression.rs:115-180` at rust-v0.171.0).
A subagent's own subagents are followed the same way, each listed under the subagent's call that started it.
A subagent that had ended and takes a later task, from a `followup_task`, a V1 `send_input` or a `send_message_to_thread`, runs again as that call's work, as Claude Code's `SendMessage` resumes one, so the call that started it keeps the end of the run it started; that call's row still lists the subagent, as it is now, as every row that lists a child shows it.
A V1 `send_input` whose record names its subagent `not_found`, which Codex writes where it held no such thread and the send failed, runs nothing.
A read of the rollout again, after `codex resume` or a plugin restart, reads the parent's records before a subagent's own: a parent's record that the subagent completed or errored says it ran, so it ends the subagent also where an earlier process's end had ended it before any of its own records was read, and the run of a later task the parent handed it stays that call's.
The result of the call that started subagents names each child it started with its title, kind, state and transcript cursor, and goes out again whenever a child changes; a subagent's notice names the child it is about by its id (`subagentIds`), read from its `agent_path`, and a multi-agent V2 subagent's message to its parent, its final answer among them, from its author.
The plugin maps those records, and each `exec_command` whose output says its process runs on, in a rollout that keeps every command's record, to pi-shared's `AgentWork`, which derives each subagent's state and the status of each call that started work; a `send_message_to_thread` or `wait_threads` result lists no task, and a `followup_task` call asks for none, since none of them starts one.
A call with no result reads incomplete once its turn ended: the rollout's `task_complete` or `turn_aborted`, or the end of the earlier Codex process that wrote it, read also in a session taken up later; a row that comes while a call runs ends no turn.
A turn Codex ended on an error, or stopped for any reason but a person's interrupt, shows the error under `Codex:` in the place of the turn's end, after the words and calls the turn wrote: the error a `task_complete` carries, or for a `turn_aborted` (`replaced`, `review_ended`, `budget_limited`) its error's words, else for a budget stop the words Codex's terminal shows for it ("Goal budget reached - the turn was stopped.") and for another stop its reason, since Codex keeps those words only in that record.
A turn a person interrupted shows Codex's own marker of the interrupt and no error.
A call a person's stop cut reads incomplete: Codex 0.171.0 marks it only by its output's fixed words (`aborted by user after <s>s`, an `exec_command`'s `Wall time: <s> seconds` then `aborted by user`, `aborted before dispatch`), so a result whose whole output is those words reads so.
Once a subagent has ended, a call of its own with no result reads incomplete on its page.
A picture carries a cursor for its bytes.

The plugin keeps a private row-identity index at
`<Claude config>/projects/.<native session id>.envoy-stream.jsonl`. It records row IDs, display
timestamps, stream step IDs, visibility flags, whether a row is an Envoy card this session
wrote, whether the live view drew a row at its place on the transcript's timeline, and the ID of
the Dispatch message a row was drawn as, so a resumed session, and a page of earlier turns past
the rows the session's own records still hold, can match rows it showed before.
It contains no conversation text, provider request IDs or model inputs.
The plugin only writes this file while the matching native transcript exists. Creating a
transcript reader (for example, the next time a session starts with live view enabled) removes
these index files when their matching transcripts are gone. If the plugin cannot read a project
directory, it leaves all index files for the next reader to check. The sweep does not touch
native transcripts or other files.

After Stop in a verified tmux pane, the first Dispatch slash command uses a fresh random recovery marker.
The prompt hook consumes only the exact guarded marker, without adding it to the transcript or starting a model turn.
A prompt is a marker only when the whole of it is `claude-envoy-recovery-` and a UUID: one that merely contains that prefix, such as a pasted log line, is submitted as typed, and a whole marker no guarded Send owns is dropped.
Changed input, a replacement slash command or added arguments refuse the delivery.
Marker admission and command submission keep the three-second deadline and the idle/readiness checks.
The plugin restores the previous draft and cursor before submitting the stored command through Claude Code's command API.
Claude Code resolves aliases itself, including `/cost` to `/usage`, without a plugin alias list.
The command then keeps its normal waiting, completion and no-output replies.
A native panel still waits for input at the terminal.
Claude Code shows `Prompt dropped by a hook: Dispatch is submitting your command.` because the hook consumes the internal marker.
That notice does not confirm command completion.

The plugin reads one envoy.json: `$CLAUDE_CONFIG_DIR/envoy.json` when `CLAUDE_CONFIG_DIR` is set,
else the file `ENVOY_CONFIG_FILE` names, else `${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json`,
with the `dispatch` section of a `<cwd>/.envoy/envoy.json` merged over it: its server only with the
token beside it, and its token only beside its own server. An `envoy` section in that checkout's
file is not read, which the channel server's notice says, and a checkout's file that is not valid
refuses Dispatch alone, only while `DISPATCH_URL` is unset. The chosen file's `dispatch` section
(`enabled`, `serverUrl`, `token`) and `envoy` section (`enabled`, `url`, `natsUrls`, `token`,
`natsSeed`, `natsAuth`, `inbound`) are resolved each on its own; `enabled: false` turns one off, a
missing file contributes nothing (each section is then on only when its variables name it), and a
`token` or `natsSeed` starting with `!` is a command whose trimmed output is the value.
`DISPATCH_URL`, `DISPATCH_TOKEN_FILE`, `DISPATCH_TOKEN`, `ENVOY_URL`, `ENVOY_NATS_URL`,
`ENVOY_TOKEN_FILE`, `ENVOY_TOKEN`, `NATS_NKEY_SEED_FILE`, `NATS_NKEY_SEED`, `NATS_AUTH` and
`ENVOY_INBOUND` each override their own field; a file's token or seed goes with a variable's server
only when it is the file's own. A `wss://` NATS URL uses TLS WebSocket; see
`packages/envoy-client/README.md`, "NATS connection", for certificate trust and reconnects. With
`NATS_AUTH=broker` and no seed the NATS connection presents the session's own broker token, which
a hub's NATS auth service admits to that session's subjects alone, and a `/clear` moves it to the
new id's token before the new id's relay subject is subscribed. With `ENVOY_INBOUND=listener` (or
`"inbound": "listener"`), a Claude Code or Codex session takes its inbound messages through the
listener's relay socket, `<ENVOY_URL>/v1/sessions/<id>/relay`, over HTTPS alone, with the session's
own broker token, rather than over NATS, and a `/clear` or `/new` opens the socket again for the
new id; it is refused beside `ENVOY_NATS_URL` or `envoy.natsUrls`, naming both, with a bearer for
the listener, with no broker route, and for a process that names no session. With the setting, a
listener at a plain http address of another machine turns Envoy off as a whole, its tools
included, a NATS server named or not (the token would cross the network unencrypted; a conflict
with a NATS server is named first; this machine's own listener may be plain http, and a session
not set to `listener` keeps plain http). The
socket carries no agent stream, so neither live view
takes its control subject and the Agents page shows nothing of the session's turns, which the
start notice says. The `open-asks` hook
hands the file on to the session's Bash as `ENVOY_CONFIG_FILE` beside `DISPATCH_HOST=claude`, and
the `dispatch` command reads the file `ENVOY_CONFIG_FILE` names whenever `DISPATCH_HOST` is set
(but for `dispatch login`, and for `dispatch proxy` without `DISPATCH_TOKEN_BROKER=1`); a
Bash with neither, as a subagent's can be, has `CLAUDE_CODE_CHILD_SESSION=1` and takes this plugin's
rule. With Envoy off the channel server lists no tool, refuses every call with
`Envoy is off for this session: <why>` (the section's notice or error), subscribes nothing, and
exits 0 when stdin ends. With Envoy on and no NATS server (`envoy.natsUrls` or `ENVOY_NATS_URL`),
or with its NATS seed refused, it serves the Envoy tools, which call the listener, and takes no
inbound messages: it registers nothing with the listener, its inbox stays empty, and
`envoy_subscribe` is refused with `inbound messages are off for this session: <why>`. Why a section
is off, and that inbound messages are off, is written once to its stderr
(`envoy-channel: no envoy.json at <path>: Dispatch and Envoy are off`, the section's error, what a
checkout's file holds that is not read, or `Envoy's inbound messages are off: <why>; the Envoy tools
still work`, `<why>` being `Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)` or the seed's
refusal). The variables are inherited from the environment that
launched `claude`
— `.mcp.json` passes through only `CLAUDE_PROJECT_DIR`, because an unset `${VAR}` in `.mcp.json`
is substituted as the literal text, which used to register a session as the literal id
`${ENVOY_SESSION_ID}`. Claude Code provides `CLAUDE_CODE_SESSION_ID` and `CLAUDE_PLUGIN_DATA`; set
`ENVOY_SESSION_ID` only to use a controlled identity for QA (the smoke does).

The session registers under a title, which Dispatch's Agents page shows in place of its session id:
`ENVOY_SESSION_TITLE` when it is set and holds a character that shows
(`ENVOY_SESSION_TITLE='review the listener' claude`), on one line. Otherwise it is the name the
person running the session gave it — `claude -n 'review the listener'`, `--name`, or `/rename` —
alone, with no short id after it, since a name somebody chose already tells its session apart.
Otherwise the title is a name and the first eight characters of the session id
(`work:review 3084299d`, `legion 3084299d`), so two sessions in one tmux window, or in one project
outside tmux, keep apart, and the id part follows the new id after `/clear`.

Claude Code hands the chosen name to a hook and to nothing else, as `session_title` on the
`SessionStart` and `UserPromptSubmit` payloads, so the plugin's hooks record it under
`${CLAUDE_PLUGIN_DATA}/titles/`, by session id, and the channel server reads that file every time
it registers. The `UserPromptSubmit` hook is a bundle of its own, `dist/session-title-hook.js`,
because Claude Code holds the prompt until it returns: it parses its payload and writes one file,
and costs about what starting `bun` at all costs. A rename therefore reaches the Agents page on
the session's next prompt and the registration heartbeat that follows it, within about two
minutes; nothing watches the file. Taking the name away removes the record, so the session
returns to the name-and-short-id title instead of wearing a name nobody chose any more, and a
name that is blank or invisible once cleaned falls back the same way; a name written on several
lines is put on one, not refused. Records untouched for thirty days are pruned as the channel
server starts — the titles, and the role files beside them — so a session resumed weeks later
still finds its name and its role, and neither directory grows for ever; a sweep that fails says
so on stderr and the session starts regardless.

Inside tmux that fallback name is `session:window` for a window whose `automatic-rename` is off
(one named with `rename-window` or `new-window -n`, one a program in it renamed through
`allow-rename`, or any window where the tmux configuration turns it off), else the tmux session's
name; in grouped sessions, the group's name, which tmux keeps even after the sessions are renamed
or end. A window index is never used, since tmux moves it under `renumber-windows`. The server
asks the tmux server `TMUX` names about the pane `TMUX_PANE` names, and uses the answer only when
that server's pid is the one in `TMUX` (a server started again on the socket gives out the same
pane ids) and the pane's process is one of the session's own ancestors (tmux hands a popup or
`run-shell` job a `TMUX_PANE` left over from elsewhere). Otherwise, and for a session named only
by digits (plain `tmux` names its first one `0`) in a window nobody named, the name is the project
directory's. The server works that name out once as it starts, with at most one
`tmux display-message` call bounded at one second (on a host without `/proc`, reading the pane's
process chain adds one `ps` call per step, each bounded the same way), so a later tmux rename
shows from the next start. The chosen name is read afresh on every registration instead, which is
why a rename needs no restart. The server also writes the title to the session's Dispatch state
directory, where the `dispatch` command reads it to stamp the session's Dispatch writes, so a
comment or message from the session carries the same name. With inbound messages or Envoy off it
writes it once, for the id the session starts with. It writes nothing when the session starts with
Dispatch off, or under the QA override `ENVOY_SESSION_ID`.

`claude -p` can run a session with this plugin, but it disables features that need terminal
input, including multiple-choice questions and plan approval.
Production Legion workers must have
MCP consent preconfigured and must not depend on local dialogs.

## Intentionally omitted

- **A delivery to a session with no mod:** a terminal session whose mod has not connected
  advertises no delivery mode at all, rather than taking a message nothing can show. Claude Code
  below 2.1.310 never runs the mod, so such a session takes nothing.
- **Permission relay:** remote permission decisions have no sender-authenticated reply path or
  reply-ack design here; carrying them would let unauthenticated Envoy payloads approve tool use.
  Dispatch asks stay on Dispatch.

## Manual smoke

`smoke-clear-rebind.sh` and `smoke-session-title.sh` are real manual smokes, never CI steps. Each
needs a live Envoy listener, NATS, Claude authentication and a configured model.

To exercise an unmerged checkout the way the marketplace would install it, register a development
marketplace with a `command` source in copy mode whose command builds a copy of the plugin with
`bun packages/claude-envoy/scripts/build.ts --out <dir>` (a new or empty directory outside the
repository, without `node_modules`) and prints it, install `claude-envoy@<dev-marketplace>`, and
run the smoke against that entry. Never `claude plugin marketplace add cybermonklabs/legion#<branch>`: the
marketplace name comes from the repository's `marketplace.json` and would replace the real
`legion-plugins` registration.

`smoke-clear-rebind.sh` checks the `/clear` handoff against the live listener. It starts Claude
Code with user settings left out (`--setting-sources project,local`) and the build under test from
`--plugin-dir` (`CLAUDE_PLUGIN_DIR`, default: a copy of the plugin it builds from this tree with
`scripts/build.ts --out` in its temp directory), sends `/clear`, and passes when the registry entry
has moved to the new session id, lists the new direct subject, and still lacks the old one two
heartbeats later. It also fails when the entry moves later than the handoff poll allows; with
`ENVOY_HEARTBEAT_MS=60000` that checks the poll rather than a heartbeat that happened to fall soon
after `/clear`. It needs `tmux`, `curl`, `jq`, `bun` (for the default build), an authenticated
`claude`, and the listener and NATS; it sends no prompt to the model and removes both ids' registry
entries when it exits. It runs its session on its own tmux server, on a socket in its temp
directory, and prints the `tmux -S <socket> attach -t <session>` line that
watches it. Pointed at an older build (an installed plugin cache directory), it reproduces the
stale subject that build leaves behind:

```bash
ENVOY_NATS_URL=nats://127.0.0.1:4222 packages/claude-envoy/scripts/smoke-clear-rebind.sh
```

`smoke-session-title.sh` checks that the name a person gave a session is what the plugin
registers. It starts a nats-server and an Envoy listener built from this tree, builds a copy of
the plugin from this tree in its temp directory (`scripts/build.ts --out`), runs that copy's
`dist/session-hook.js` and `dist/session-title-hook.js` on the payloads Claude Code's hooks
reference documents and its `dist/envoy-channel.js` as the session, and reads each title back
through the listener's `GET /v1/sessions`: the chosen name registers alone, a rename replaces it,
taking the name away brings the folder-and-short-id title back, and the `dispatch` command's stamp
in the session's Dispatch state directory carries the same name. Its negative control runs the
first case again against `BASE_REV` whole (default `0306bcbe16df-`, the last revision without the
chosen name): that revision's committed `dist/envoy-channel.js` against a listener built from that
revision, on a nats-server of its own, which registers the folder name instead. A listener built
from this tree refuses a registration from a bundle that old outright. `BASE_REV` must be a
revision that commits `dist/envoy-channel.js`. It needs `bun`, `curl`, `jq`, `go`, `git` and `jj`:
it builds the nats-server `packages/envoy` links into its temp directory, from that module's go.mod
and go.sum (`scripts/e2e/lib/nats-server.sh`'s `build_nats_server`), runs both NATS servers from
that build, and stops where the listener would refuse that server (any but v2.12.5 or later in 2.12,
or v2.14.0 and later). It needs no Claude authentication: the two hook payloads are written by the script, and
that the field arrives at all rests on Claude Code's documentation. A host without `/proc/net/tcp`
also needs `lsof`, which reads the port the base listener bound. Claude Code is not installed in an
issue pod's image, though it runs there from `bunx --package @anthropic-ai/claude-code@<version>
claude`, as `scripts/e2e/envoy-session-delivery.sh` runs it. Like the other two, it is never a CI
step:

```bash
bash packages/claude-envoy/scripts/smoke-session-title.sh
```

## Local checks

```bash
bun run --cwd packages/claude-envoy lint
bun run --cwd packages/claude-envoy typecheck
bun run --cwd packages/claude-envoy test
(cd packages/claude-envoy && bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/mod.test.ts)   # one file
bun packages/claude-envoy/scripts/build.ts --out "$(mktemp -d)"
```

`bun run --cwd packages/claude-envoy verify-build "$(mktemp -d)/built.tar"` builds the plugin
twice and compares the two builds, which is what the release's build job runs; nothing in a
checkout holds a built copy to compare against.
`bun packages/claude-envoy/scripts/build.ts --codex-out <dir>` builds the Codex plugin ("Codex
CLI" above); adding `--dist <built-dist>` reuses bundles built from the same source.
Under Bazel, the Codex packed-terminal and pruned-install fixtures reuse the `:built` output,
as the packed-plugin fixture does; ordinary non-Bazel runs still build from source.
`bun_test_artifacts` and `bun_test_codex_artifacts` link to the declared shared install store instead of extracting the full install.
The real-binary tests skip unless `LEGION_TEST_CLAUDE` names a Claude Code binary.
`tests/answers-claude.test.ts` runs the real Claude Code, the release `.claude-code-pin` at the
repository root pins, against a stand-in Messages endpoint and Dispatch: the list reaches the model
at startup, on `--resume`, after `/compact` and in a subagent. It skips without `LEGION_TEST_CLAUDE`,
except on GitHub Actions, where `bun_test_alone`'s declared `claude` tool (`bazel/tools/defs.bzl`)
names the pin.

The reference cases (`real references: …`) need a NATS server: the one at `LEGION_TEST_NATS_URL`, or, with that variable unset, a test-owned server they start with Docker.
The startup, resume, compaction and subagent cases need neither.
The Legion bridge case also needs `LEGION_TEST_LEGION` to name a `legion` built from this checkout: the one installed in the machine's image is not this checkout's.
Without the variable only that case skips; a value that resolves to no executable fails the file.

`tests/envoy-channel-stall.test.ts` runs a real NATS server and Envoy listener, so it runs only
with `LEGION_E2E_ENVOY_STACK=1`, and then builds both with `go` on `PATH`, or starts them from the
directory `LEGION_ENVOY_STACK_BIN` names (envoy-client's README says how). Run it with
`(cd packages/claude-envoy && LEGION_E2E_ENVOY_STACK=1 bun run test:stall)`, with that variable
set as the target sets it: that script is the command of `//packages/claude-envoy:bun_test_stall`,
which CI runs in the `test-arm64` leg after that leg's prepare step has built natsd and the
listener once and set `LEGION_ENVOY_STACK_BIN` to their directory, with the one guard of that
command, its `--timeout`, under the target's `deadline = 900`, and the row-deadline preload,
where a bare `bun test` of the file gets Bun's 5 s.

To run `tests/answers-claude.test.ts` locally:

```bash
mkdir -p "$TMPDIR/claude-code" && bun add --cwd "$TMPDIR/claude-code" --exact --no-save "@anthropic-ai/claude-code@$(<.claude-code-pin)"
cd packages/claude-envoy && LEGION_TEST_CLAUDE="$TMPDIR/claude-code/node_modules/.bin/claude" bun test tests/answers-claude.test.ts
```
