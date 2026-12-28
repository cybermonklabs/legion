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
  and continues the turn once when any is due (below, "Turn-end stale-ask check").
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
  After a restart, the pane writes a restored Send's take once Claude Code's transcript holds that
  attempt's own row, or a row under its message's tag alone while Dispatch's thread holds that one
  attempt.
  A Send whose line a guarded bridge held back gets its take once such a row and thread prove it written.
  The card of each Dispatch delivery, a comment that mentions the session included, counts after
  the mod confirms its row or taken prompt, or the pane confirms its step.
  A BTW counts only after its side answer is posted, not after a failed question's error reply.
  A command counts after its final reply is posted, never at a still-running notice.
  An attempt a Stop withdrew gets no take from an answer, since none posts on it,
  while a terminal row the session recorded before the Stop keeps its take.
  A restart's recovery of a command's reply, and a relay that closes before the command ran,
  post the recovered answer and record the take its live final reply would,
  so Codex's refusal and an interrupted command count once their reply posts,
  and a not-sent command records none: its `not_sent` outcome counts.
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
  first write's record where that record saved. Claude Code holds a waiting prompt in memory alone, so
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
  can deliver it twice. In a Legion pane, the first start after a run of a bridge that kept no
  journal can leave a Send never run, answered with the cannot-tell reply ("How a message reaches
  the model", below). A message that fails three times is replaced by one notice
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
gives each plugin (`plugins/data/`), and adds to Codex's message queue through `codex queue`;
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
  build's `dist/` and `package.json` once into the plugin's state directory,
  `runtime/<version>-<digest>/` (`src/codex/codex-runtime.ts`), and works in that copy: the
  `dispatch` tool's command and the owner's standby run from it, and the children that take the
  server's directory, such as `codex queue`, start in it. Each server and standby that runs from
  a copy records itself in the copy's `users/` (its pid and its start) and touches the copy at
  start and every hour, which keeps it from a server that cannot see the process. The
  next server to start deletes a copy only when it was last touched three days ago or more and
  none of the processes it records still runs. A server that cannot make the copy runs where
  Codex installed it and says so on stderr.
  Codex checks a plugin's hooks against the version's directory before each run
  (`codex-rs/hooks/src/engine/plugin_trust.rs`), so the hooks of a session started from a deleted
  version fail until the session restarts, and each new version's hooks wait for a person's
  approval; no path in `hooks/hooks.json` changes either.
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
  If the app server still runs then, another thread's plugin server takes over; with none, the owner deregisters the threads.
  Child failure or no remaining loaded threads also ends this wait, and the owner then deregisters the threads.
  An ended thread deregisters without waiting for a successor that only its loaded siblings need.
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
- A message reaches an idle session through `codex queue`, which Codex takes as a new turn a few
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
  A Send's fallback card carries no native Dispatch marker, so its row is never taken as the Send's native row and never posts the Send's write receipt.
  The synchronous `UserPromptSubmit` admission hook (`hooks/codex-admission-hook.ts`) claims each
  Send's stable Dispatch marker for the native host's PID and process start before a user row or
  model call; `PostToolUse` uses that same claim.
  A live claimant or marked native row blocks a duplicate.
  On resume, accepted Sends with neither are queued again, irrespective of old queue contents.
  A `PostToolUse` take that cannot decide a claim puts the message back in the waiting lines.
  A prompt with no Send's marker always continues.
  A resumed terminal (`codex resume`, by thread id, `--last` or the picker) runs no `SessionStart`
  hook until the next prompt, so the server names the session by the transcript that host holds
  open and starts it at once; a Send accepted before the stop is then queued with no prompt.
  A host that has run no prompt is asked through `codex app-server`'s `hooks/list` whether it
  resolves this plugin's synchronous admission hook, enabled and trusted; a host that passes
  `--dangerously-bypass-hook-trust` itself runs its enabled hooks untrusted, and a `--profile` is
  replayed as the features it sets.
  Native `config/read` layers, not files discovered by the plugin, decide which trusted project
  and session settings override a profile; a disabled or untrusted project layer cannot erase
  the profile's disabling feature.
  A missing, disabled or untrusted admission hook, or one whose configuration cannot be verified,
  refuses a Send before acceptance, with no queue or inbox handoff.
  The live view immediately says it did not reach the agent and how to fix the hook.
  After updating the plugin, enable and trust its new `UserPromptSubmit` hook in `/hooks`, then
  resend any refused Send.
  The same refusal settles older accepted-but-unwritten reservations while the host lives.
  A Send the host already wrote is not refused: recovery posts its write receipt instead.
  A claim store the server cannot read now, as one held past its read's 5 s wait, tells it
  nothing of the hook or of the Send: the Send is neither refused nor queued, and its frame or the
  next recovery pass asks again.
  A false capability verdict is cached for the actual host start and configuration fingerprint,
  and a hook/configuration/trust change invalidates it; a failed lookup is asked again at the
  next check.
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
The selector refuses a simultaneous `UPDATE_CODEX_FRAMES=1`, which would overwrite the head fixture.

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
  that answer;
- drives the phase reminder (`src/legion-phase-hook.ts`) from the hooks Claude Code fires against
  `legion_phase_hook`. Claude Code cancels a running `Stop` hook when a person interrupts the turn,
  and the cancellation reaches the server: a cancelled `Stop` settles nothing, or gives back the
  reminder it counted, which the timer then brings.

The inbox supplies a stable native user UUID for each delivery.
A person's Send and its replay card use the same UUID, not their text or envelope ids.
After restart, the bridge checks this session's native transcript before it acknowledges or writes the delivery.
An existing user UUID acknowledges the original write without another turn.
An absent UUID still permits delivery, even when the plugin already recorded acceptance.
A failed transcript read leaves the frame unanswered.

The server writes each line once the line before it is written, not once that line is answered: the bridge keeps the lines in its own queue, in order, answers each by its id, and reports a line held where it waits behind input Claude Code has not decided.
The server pairs each answer with the line it names by that id, not by the order of the lines on the connection.
A frame the server hands Claude Code through the mod (a person's slash command, a BTW, an effort or model pick) waits for each earlier frame's first answer, since the bridge keeps no order for it, and each frame queued behind it waits too.
Every line carries the person's wait start, `wait_start` in RFC 3339: when the server took the frame into its queue, which can come well before the line, as behind a card whose cut body is read whole first.
Where the bridge sets `LEGION_CLAUDE_INBOX_WAITING` to its own inbox socket, the server announces each such waiting frame on a connection of its own with a `waiting` line, `{"kind":"waiting","id":…,"uuid":…,"legacy_uuid":…,"message":…,"wait_start":…}`, under the id and row ids its line carries or would carry.
It ends the announcement by closing that connection: as a frame handed over through the mod starts or leaves the queue, and for a frame of a line once the bridge has answered that line.
The bridge reports a queued or announced frame held 20 s after its wait start while a frame ahead of it has no take answer.
An older bridge sets no such variable, so it gets no waiting line, and it ignores `wait_start`.
A line the server wrote on a connection that ended before the bridge answered it is offered again with no failure counted toward the give-up, since the bridge read it and may still run it; a connection that never opened carried nothing, and its failure counts.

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
users share.
One link serves one mod: the first mod instance to name itself holds it, and a second Claude Code process booted on the same session id is refused and stops, so one conversation is in the live view and a person's Send has one place to go.
Under the Legion bridge each post also names the inbox of the bridge run its Claude Code belongs to (`LEGION_CLAUDE_INBOX`), and the link refuses a mod naming another inbox than its own even where that mod posts first:
after the bridge alone is killed, the old Claude Code ends a few seconds after the next run's starts on the same session id, and its mod could otherwise take the new server's link and leave the new Claude Code with no live view.

The mod starts separate event and request workers from `session.start`.
Hooks queue events and wake the event worker, so HTTP calls do not inherit a cancelled turn's context.
The event worker sends events in order, as many to a post as fit, and can reconnect while the request worker holds its existing poll.
Both workers share one bounded reconnect attempt.
The request worker consumes each poll response before starting another poll, without abandoning requests or repeating session operations.
The server holds a poll it has nothing to hand out for 5 s (`MOD_POLL_HOLD_MS`).
Claude Code run headless (`claude -p`) waits for the poll in flight before it starts a turn queued behind another and before it exits, so each such moment costs it up to one hold.
`CLAUDE_ENVOY_MOD_POLL_HOLD_MS` names a shorter hold, a whole number of milliseconds from 1 to 5000, which the real-binary tests that run Claude Code with Envoy on set to 250; the mod counts as connected for 10 s after its last poll whatever the hold.
A command a person sent that is still running after 10 s gets a reply saying so before its output; `CLAUDE_ENVOY_COMMAND_WAITING_MS` names a shorter wait in the same way.
Claude Code 2.1.310 and 2.1.311 refuse a `$.http.fetch` body over 4,194,304 characters before it leaves the process, so no post of the mod's is longer (`MOD_POST_CHARS_MAX` in `hooks/mod-protocol.ts`).
A step's snapshot holds the step's whole text so far, so each carries each text and reasoning part only as far as the live view shows it, 16,000 characters: an answer of any length then settles in the live view when its step ends.
Any other event too long for a post, such as the row of a long answer or prompt, crosses in pieces, one post each, which the server joins before it reads the event.
An answer to a request too long for a post goes as the reason it cannot be posted, and the server's request rejects with that reason, as a failure that may have written (`wrote: "maybe"`), since the answer it replaces may be a write's.
A post that fails all the same loses only the events it carried, which are not posted again; the rest go on after the reconnect.
Where its fetch threw, as on a socket a plugin restart closed, the mod tells the server in its next post, and the server's stderr says the post failed, with its size, how many events and answers were lost and Claude Code's error, and names Claude Code's limit only where the post was over it.
The mod holds at most 2,048 events while it cannot post them and drops the oldest past that; its next post tells the server how many it dropped, by kind, and the server's stderr says so.
Each refusal and each failed result the mod answers names what it may have written, `wrote`, `nothing` or `maybe`, set where the refusal is made, and the server reads a Send's outcome by that field, never by the refusal's words; one with no such field, as an older mod's, reads `maybe`.
The answer to a write of an Envoy event also says whether the mod's write-once record of it saved (`record`), and an answer that does not say, as an older mod's, reads as unsaved.
Where its store refuses to read that record for an event a frame names, the mod writes nothing and answers a failure of class `maybe` that carries the store's words, which the server writes to stderr, so the Send gets the cannot-tell reply rather than run.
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

Acceptance reserves an attempt but does not prove a transcript write.
New plugins request optional write receipts and send a positive receipt only after a native write signal.
An accept with an unresolved commit, a lost committed answer or no stored body authorizes neither a fallback card nor a native turn.
Claude Code and Codex use the shared acceptance boundary to reject that handoff and leave the frame for listener redelivery.
Recovery reads the existing acceptance first.
Each step that acts on a Send's or an Aside's attempt in this process takes the attempt's one owner first: a frame's accept, a recovery pass's step, each refusal and reply posted on the attempt, and the handoff to the host.
A BTW's reply, including its moved-session refusal, takes no owner because no accept, recovery or handoff acts on its attempt.
Moved-session replies for Sends and commands still take the owner.
A Stop records its withdrawal without taking the owner, and every path that would write the Send, settle a frame of it or show it as a card reads that record as its action on the attempt.
A frame Dispatch accepted owns its attempt's handoff until the frame ends: another frame that would recover the attempt meanwhile returns to the listener, and its next copy recovers it once the first frame has ended.
A recovery pass's step for an attempt another step holds waits its turn without holding up the pass, and stderr says so (`the recovery of attempt <message>#<attempt> waits behind another action on that attempt`) and says again when that step has ended.
When its turn comes, the step leaves alone an attempt whose accepting frame has not ended yet, and an attempt another step settled.
When Dispatch finds no acceptance (`RECOVER_NO_ACCEPTANCE`), recovery makes the ordinary accept, also for an attempt a Stop withdrew.
Dispatch serializes that request with the earlier process's request on the message's lock.
The accepts are idempotent for this session, regardless of which acquires the lock first.
Its answer supplies the turn, or the card on a final refusal, unless a Stop withdrew the attempt.
A withdrawn attempt reaches neither host nor card, and its accepted answer finishes the withdrawal when the Stop's answer is owed.
A final refusal retires its reservation without a card, except Dispatch's stale refusal (`ACCEPT_STALE`) of an attempt a Stop withdrew, described below.
After that accept settles, this process asks the recovery route about that attempt no more, and confirms its native write directly.
Another accepted attempt of the message (`ACCEPT_ALREADY_ACCEPTED`) retires the reservation.
After a fresh accept, a fallback card waits until its reservation is durably retired.
If that retirement fails, Claude Code and Codex retain the reservation and return the frame to the listener without a card.
After a final recovery refusal, they keep the card even when retirement fails: Dispatch's refusal is final, so a later recovery cannot deliver the Send.
If recovery cannot answer within the existing client call, the current ordered slot ends so later Sends to the same session can arrive.
A definite first token-check refusal keeps its handled-card boundary; legacy successful accepts without receipt metadata keep their existing behavior.
Dispatch first reconciles an unresolved reservation one hour after acceptance, using the listener's existing gone horizon.
It leaves live and unresponsive sessions alone, including arbitrarily long model steps.
When the session is gone, it records `write_receipt=unconfirmed` and a failed delivery that can be sent again.
This outcome is not a stored command refusal.
The original message can still arrive if the original session resumes.
A late native receipt corrects the outcome to delivered without writing another turn.
A stored reply remains authoritative.

A frame of an attempt this session already handled, and holds no reservation of, keeps its card, with one exception: a Send that a release before write receipts accepted while its Legion pane stopped or its pod was replaced, beside a bridge that kept no journal, and never handed to Claude Code.
That release recorded the attempt handled before it asked Dispatch, and its closing relay answered the frame it never handed over with the moved Send's reply ("The session closed before the agent saw this message. The message can reach the agent if this session resumes.") and returned the frame to the listener.
The restarted session first asks Dispatch to recover its acceptance of the attempt.
Where Dispatch holds none, that release may have stopped between recording the attempt handled and accepting it, but it also kept as a card an attempt whose accept failed, and a second accept would deliver that Send again.
So the session accepts such an attempt only where Dispatch's thread shows it this session's, never accepted, not withdrawn, not failed and unanswered, and the words check below finds none of the message's words; that one accept states that the earlier release recorded the attempt handled (`handled=before_receipts`), so Dispatch takes it past its minute, and an accept that fails without committing is made again with the same statement.
Where Dispatch refuses that accept because the attempt failed or another attempt runs the Send, the frame shows nothing; any other refusal keeps the card.
It asks only of an attempt that release handled, which the turn file names (`handled_before_receipts`): the plugin writes that list wherever it writes a handled attempt, so a file with handled attempts and no such list is one a release before write receipts wrote, and its first restore takes each attempt it holds handled as that release's.
A new pod's turn file died with the old pod's disk, so it names no attempt that release handled there: a frame of such a Send makes a fresh accept, which Dispatch answers with that release's acceptance, made with no write receipt and naming a reply, as it answers a repeat accept, and this session's own moved Send's reply in that answer settles nothing.
The session then adds the attempt to that list (`recordBeforeReceipts`) before its reservation goes, so that frame, and each later frame of the attempt, after a restart too, goes by Dispatch's thread and Claude Code's transcript as below, which keep its card only where they say so, as for a message of neither words nor a picture's link.
A recovery pass that Dispatch answers so, as where the accept's answer was lost, records the same and leaves the Send to its frame, since no pass hands Claude Code a Send as the person's turn: that frame's accept never decided the Send, so the session never acknowledged it, and the listener delivers it again until the session does.
A frame of any other attempt the plugin handled itself, whose reservation it retired, or which it refused before any accept, keeps its card and asks Dispatch nothing.
Where Dispatch holds this session's acceptance with no write receipt, and the attempt's one answer is this session's moved Send's reply, read by its author and its words from Dispatch's thread of the message, or there is none, the Send goes to Claude Code as the person's own turn: in a pane, as one line under the attempt's own row id, whose row is tagged as the message.
Where Dispatch holds no answer of the attempt, the earlier process may have handed the Send over before it died, and where the answer is the moved Send's reply, a later process of that release may have shown the frame as a card since; so either way the turn follows only where Claude Code's transcript holds none of the message's words, in a user row or in an input Claude Code took mid-turn (a `queued_command` attachment), dated from 2 s before Dispatch stored the message on.
A message of pictures alone, which the line rule below leaves no words of, is matched by the links its body gives the pictures, which its own turn and its card both write, and a message of neither words nor a picture's link keeps the card.
Where Dispatch or the transcript cannot tell whether Claude Code has the Send, since a read of either fails, Dispatch refuses the recovery for a reason that says nothing of the Send, or its answer says nothing of the attempt, the frame stays unresolved, with no turn and no card, and the session announces it to the bridge on a waiting line with reason `undecided_input` until a redelivery's reads decide it.
A row holds the message's words where its lines, read without pictures, surrounding spaces or empty lines (`comparableLines`), hold the message's lines one after another: Claude Code folds inputs that waited behind a turn into one row, so the message's lines may stand beside other inputs' in it, while a line that says more than a line of the message is another input.
A row holds them too where a card in it, alone or folded behind other inputs, carries them (`readInboundCard`): a card writes the message's words on one line of its own (`body`), which no line of the message says alone.
A card whose event cut the body (its `body_note` says the body is its first part only) holds them where its words are the message's first part, the last of its lines a start of the message's next line, since the cut can fall inside a line; a stand-in card of an event the bus refused whole carries no words, and holds them where it names the message (its payload's `id`): the agent may have read the message whole through either.
Where this session recorded a row delivered as the message by identity (`deliveredRowLink`), as it records the row of a Send's turn or card that the Legion bridge wrote and a row Claude Code's mod named as the Send, that row is the Send's: a frame of an attempt Dispatch holds accepted then hands Claude Code nothing, as a turn or as a card, and posts no reply, so the Send runs once and the cannot-tell reply never says of it what is not so.
In a terminal session and in a pane whose Legion bridge takes no receipts, a Send this session holds reserved, whose write receipt is still to post, has one record in the turn file (`attempts`), which its frame, a recovery pass, a Stop and a give-up all read their answer from; each state of the record is saved before the step it allows, so a failed save leaves the step to the next frame or recovery pass.
A pane whose bridge takes receipts keeps each Send's receipt alone, beside the bridge's own record of the Send.
Where records are kept, such a Send is decided by a row of its own attempt: one under that attempt's own row id or the id the bridge handed its line over again under, or one its writer named as that attempt, never a row of the message's tag alone or of another attempt.
Where the turn file holds such a row and no record of the write, as a restart between the two records leaves it, the Send's frame, or a recovery pass if it comes first, takes the Send once the row sync finds the row in the transcript: it records the write and posts the write receipt, and hands Claude Code nothing.
Where the row sync finds the row missing from the transcript, as a machine crash before the transcript's fsync leaves it, the Send gets the cannot-tell reply once, recorded, so a later process posts nothing more, and nothing is handed over.
A turn file of receipt states alone, as a pane beside a bridge that takes receipts saves it, gives each reserved Send the cannot-tell reply once and hands it over no more, until a read or a live row finds the Send's own row, which then takes it with one write receipt, also after that reply; a written Send whose receipt waited for that bridge's take posts its receipt once a sync finds its own row, and gets the cannot-tell reply where none is there.
A row the mod stamped as the message alone, as it stamps a card's in a terminal session, is that card's, and decides nothing for another attempt of the message, which is handed over as usual.
A give-up of a Send whose record holds a row, a held row's link or the mod's "prompt" answer posts no give-up reply, since Claude Code may have the Send, and the next recovery pass answers it from that record.
A row is the message's by identity where its id is one the Legion bridge writes a line of the message under (its tag, or an attempt's own row id), where it is the row id the bridge handed an attempt's line of the message over again under (`row_uuids`), or, for a row under Claude Code's own id, where its writer named the row as the message, as the row the mod answered the write with or recovered and the row the mod stamped as the message are, which the turn file marks (`exact`).
A row recorded as the message by its words alone, as a release before write receipts recorded each row it linked to a Send and as this release records the prompt row of a Send an idle terminal session took, of which the mod names no row, is no such row, since another input may have said the same.
It still shows that a row of the Send's words reached Claude Code, which the transcript may no longer hold, so the frame is decided as below where a row holds the message's words, whatever the transcript holds now.
Otherwise, where a row holds the message's words, nothing but those words ties it to the Send, so whether Claude Code has the Send cannot be told: the frame hands Claude Code nothing, as a turn or as a card, nothing records the Send written or taken, the attempt gets the cannot-tell reply (`NATIVE_WRITE_UNKNOWN_REPLY`, coded `transcript_unread`) on the terms of a card's cannot-tell reply (below), and the frame is answered `done`.
The reply is recorded in the turn file as owed before it posts and as posted after, so neither a recovery pass nor a later frame posts it again, and one whose save, read or post fails is owed to the next frame or recovery pass.
Where this session's own moved Send's reply answered the attempt, the cannot-tell reply replaces it in Dispatch (`answeredByOwnMovedReply`), so the person reads the cannot-tell reply in its place.
A later frame of the attempt hands nothing over either, also after a restart whose turn file holds no record of the reply: Dispatch's thread then holds the attempt answered with the code.
A row that a terminal session's router, or a pane's on a released bridge, holds while Sends of its words are in flight, which the turn file links to each of them by its words until the hold ends (each record's links, and `held_links` for an earlier release), may be any of theirs: after a restart, each of those Sends gets the same reply once, from its frame where one comes back and otherwise from a recovery pass, is handed over no second time, and no Stop withdraws it.
So does a Send the mod answered "prompt" before any row of it came, since the turn file records that answer before the frame is acknowledged.
While more than one Send of the same words is in flight, every row of those words is held until as many have come as there are Sends, and they then go oldest first, each with its own write receipt.
A Send whose write ended with no answer, at the mod's late answer or a released bridge's line left unanswered or answered not taken (below), counts among them while its record is still handed, since its row may still come: no row of those words goes to another Send until as many have come as there are Sends, the row that falls to its place goes to no Send, and it leaves once its next write's answer, a Stop's mark or withdrawal, or a cannot-tell answer moves its record on.
Each Send awaited by its words, alone or in such a group, waits `ROW_SYNC_WAIT_MS` (10 s) from its own write's answer, and where its row has not come by then, it gets the same reply once, final, with no write receipt, from the first recovery pass after that bound, up to one heartbeat (`SESSION_HEARTBEAT_MS`, 90 s by default) after the bound, which `ENVOY_HEARTBEAT_MS` changes; a Send whose write ended with no answer counts until 30 s from its person's wait start, so a group with one ends no earlier, and gets no reply at the group's end, since its own frame decides it.
Where only its words tie a row to the Send, its handed record keeps their digest, so after a restart, which cuts its write short, the Send counts among the Sends of those words in flight as one whose write ended with no answer, until its frame or a Stop decides it.
An earlier release ignores `held_links`, as it ignores `row_uuids`, and its rewrite of the turn file drops it, so a restart after that rewrite hands such a Send over again.
Where the Send goes as the turn and the Legion bridge answers its line `transcript_unread` or `legacy_unknown`, as its first start after a bridge that kept no journal does where a restored row of its words may be the Send, the attempt gets the same reply on the same terms, since the turn file holds no reservation of it that recovery could answer.
Any other answer (another session's reply, a real reply, an error reply that gave another reason, a withdrawal, a failure), an acceptance with a write receipt, which a release with write receipts made and may have written, and a refusal of the recovery because another attempt of the message is accepted, which runs it, or because the message does not exist, make the frame hand Claude Code nothing, as a turn or as a card, and post nothing: the person has read that outcome, or the Send may already have run.
An acceptance Dispatch records as no user turn keeps the card, and so does a session with no Dispatch, which no read could ever decide the frame for.
Afterwards the message's card on Dispatch still shows the moved Send's reply, and nothing is posted twice: the acceptance stays one without receipts, so no write receipt is posted, and a moved Send's reply that a closed relay posts for the frame returns the reply Dispatch already stores.
The Send becomes the turn whenever its frame comes, moved Send's reply or no answer alike, with no bound of the plugin's own: Envoy's stream keeps a frame for its duplicate window (`DELIVERY_DUPLICATE_WINDOW_MS`), past which no relay brings it, so a session that resumes long after its stop, past the listener's gone horizon too, still gets the Send once as the person's own turn.
Dispatch's card of a Send that goes as the turn with no answer then reads the earlier release's acceptance as delivered, since no cannot-tell reply holds the attempt.
The words check above keeps a late frame from being a second run: where the earlier process handed the Send over before it died, its row holds the words, and where a later process of that release showed the Send as a card, the card in the transcript holds them, so the frame goes neither as the turn nor as a card.
A row of the same words that is not the Send, such as the Send's words typed into the pane after the Send, makes the Send one that cannot be told though it never ran: it never runs, and the person reads the cannot-tell reply.

For receipt-aware accepts, Claude records each native write before posting its receipt.
If a process dies after the bridge's native write but before that record, the host's own transcript still proves that the session has the Send.
Before that record, the server reads Claude Code's transcript on to the Send's row, a user row or a fold attachment that names it, and fsyncs the file, and its directory the first time it sees the file, so a written receipt never claims a row that a machine crash on a disk that comes back could lose: a tmux session's, a kept volume's, a person's machine.
Where the bridge takes receipts (`LEGION_CLAUDE_INBOX_RECEIPTS`), the server makes no fsync of the transcript: the bridge reports a take only once it has synced the Send's row, and the receipt waits for that take.
That holds for what a server restored too, where its session ran before beside no such bridge: every reservation restored still reserved or written waits for the bridge's take of its line, which the server asks for by handing the line once more marked `row_seen`, and every Send whose row a saved failure holds (`row_sync_failures`, below) stays one that cannot be told, since the bridge's handle cannot see the writeback error the earlier server's handle saw.
The server then reads the transcript on to such a Send's row to place it against the failure, and makes no fsync.
Elsewhere the server is the transcript's one syncer, and it keeps one handle to the file open from its first sync until the session ends, so each writeback error the kernel records after that reaches it: Linux reports an error once to each file open when it happened, and to a file opened later only while no file has seen it (`lib/errseq.c`), so a second syncer, or a handle opened per sync, could see a success where the error went to another.
This rests on Claude Code never fsyncing its transcript.
A row that has not come within 10 s leaves the write unsaved and the receipt to a later frame or recovery pass.
A failed fsync of the file holds every Send whose row starts below the file's size after that failure, for good, since the kernel may have dropped those pages and a retried fsync can succeed without writing them: each such Send's write stays one that cannot be told (`sync_failed` in the turn file), and recovery answers it with the error that says so, coded `transcript_unread`, so Dispatch keeps the attempt held rather than failed.
The transcript is append-only, so a Send whose row starts at or past that size was written after the failure: it gets an fsync of its own, and its write receipt once that fsync succeeds, while one that fails records the new size the same way.
A failed fsync of the directory holds every Send of that file, since each row needs the one directory entry.
Each such failure is kept in memory at once and saved in the turn file (`row_sync_failures`: the file's device and inode, its size after the failure, and whether the directory's fsync failed) with the next save of the turn file that succeeds, so a restarted server holds the same Sends, also one no sync had asked for before the restart, rather than fsync them again: its fresh fsync could succeed without writing the pages the failure dropped.
A new file that takes a failed file's device and inode is held by that record too, the safe side.
A restart before any save that succeeds after the failure loses it.
While every read of the transcript fails, the bridge's journal keeps each Send's records and grows, because no rewrite can tell which rows exist; the growth ends at the first good read.
Codex's host has no such transcript and syncs nothing.
Restore reads each unresolved reservation's user row before publishing routing or allowing a Stop to withdraw it.
On a bridge that sets `LEGION_CLAUDE_INBOX_ATTEMPT_ROWS` to its own inbox socket, the server writes a person's Send, and a card of that same attempt, under a row id that names the message and the attempt (`inboxAttemptUUID`), with the message's tag beside it as `legacy_uuid`.
The exact row id is the legacy message UUID with its low 31 bits XORed with the attempt (1 to 2,147,483,647), leaving every other bit, including version and variant, unchanged.
The bridge can therefore recognize a legacy/exact pair even after a restart: they agree outside those bits, a probabilistic match with 91 random bits for UUIDv4 message ids.
A family match only holds a line back when one side is legacy; two exact ids of different attempts never block or prove one another, and native-write proof always compares the full exact UUID.
A row of one attempt is then evidence of that attempt alone: a retry's card never makes an earlier attempt written, and the bridge never answers that attempt's handoff as taken because of the card's row.
That bridge writes no such line where the transcript holds a row of the message's tag, or an echo of a line of it was seen: Claude Code took a line of the message, an earlier release's Send or a card of it, so the bridge takes the attempt's line, or its card, on that row, journals that take naming the row, and answers it as any take, the settled line of a line marked `take_receipts` waiting for that row's sync.
While a sent line of the message's tag that no read found a row of, or a queued one, may be the same Send, the bridge writes nothing and answers `legacy_unknown`; a line of the message's tag that comes after one of the attempt's own id is answered `superseded`.
At the first start after a run of a bridge that kept no journal, which the bridge tells by a journal that holds no record of a read of the transcript (after an upgrade from an earlier release, or a first start refused before Claude Code started), a card of an attempt that nothing else links to a row, whose words a restored user row, or the queued_command attachment of an input that came mid-turn, holds as the message's body, as the line rule reads both (`comparableLines` in `packages/contracts`), written no earlier than 2 s before the card's envelope time, floored to the second as the card writes it, is answered `transcript_unread` and never written, and that answer is journaled, so a later start gives the same answer and never hands the card over.
A person's Send's line gives the time of its frame's envelope as `published_at`, in RFC 3339 and floored to the second as the card writes it, so at that start the Send's own line is answered the same way where a restored row of its words was written no earlier than 2 s before that time: an earlier release's bridge that passed Claude Code no row id left the Send's row under an id Claude Code made, and the plugin's own record of the Send may have gone with the pod that held it.
That holds whatever the number of the cards and Sends of one text that wait together and of that text's rows, equal numbers included: none is taken, and each is answered `transcript_unread` (the server's cannot-tell reply for a Send's line) and never written.
A row of the same words that is not the Send, such as text typed into the pane from 2 s before the message was published on, makes the Send answered cannot-tell though it never ran, and the person reads the cannot-tell reply.
Of the Sends of one text that wait together none is handed over, so one never written never runs, and each reads the cannot-tell reply, which for a card an earlier plugin release showed the bridge posts itself.
A card of an earlier plugin release whose message Dispatch cannot read is held, so where the earlier release's bridge never wrote it, it never runs, and the person reads the undecided input's held line.
Each start records how far its first read of the transcript went, so a start whose journal holds that record matches no new row by its words, and its owed replays go out as at any restart: at a roll forward after a rollback to an earlier release, a Send whose replay the bridge's journal still owes, and that the earlier release's bridge ran during the rollback, runs a second time.
An agent's message's line gives the time Envoy's stream stored its frame as `stored_at`, the NATS server's time and never an envelope time a sending pod set, so after a restart whose read of the transcript keeps failing, the bridge tells an agent's message stored after its newest read of the transcript from one that read may hide, as it tells a person's Send by `published_at`.
A bridge whose pane names no Dispatch hands such a card of an earlier plugin release over as a card, as an earlier release's bridge does; only a tmux daemon with no `dispatch_url` starts such a pane, and the tmux host configuration that agent-infra writes always sets one, so only a daemon run by hand has this limit.
After a rollback, the earlier release leaves an interrupted slash command's attempt unanswered, since the plugin's turn file saves such a command as started, until a roll forward runs the session under the plugin again, which posts the reply that its result is unknown, and no reply claims that it was not sent; if the release is never rolled forward, that attempt stays unanswered for good.
On any other bridge the server keeps writing the message's tag alone (`inboxUserUUID`), as an earlier release did, which that bridge deduplicates against an earlier release's row or queued line, so the message is written once.
A Send with its own row counts as written: no Stop names it, no frame hands it over again, and recovery confirms it only after Dispatch authorizes the attempt.
Where the mod is connected (Claude Code 2.1.310 or newer), a row of its own attempt that Claude Code appends after that read counts the same way, at once, when the mod reports the append: the bridge can write a line the dead process handed it after the restarted process read the transcript.
A pane whose Claude Code runs no mod reports no such append, so there that row counts only at a later read of the transcript, and until then a Stop still withdraws and names its Send although the bridge wrote it.
For a pending Send too, a pane's native append confirms only the Send whose actual inbox row id it carries, never another attempt whose text happens to match; on an unguarded bridge the actual message tag still needs the authoritative thread check.
The live view maps restored exact row ids back to their candidate messages even when this process has no pending handoff for them; the exact UUID names the attempt, and `dispatchMessageId` names the message.
A row under the message's tag alone, from an earlier release or a bridge without the guard, can be any attempt's, a later attempt's card included, and so can such a bridge's answer `taken`.
Either is an attempt's evidence only where Dispatch's thread of the message holds that one attempt; the session's own reservations and handled attempts do not prove it.
Otherwise, or where the thread cannot be read, the attempt is unknown: it does not count as written, no frame hands it over or writes it again, and a miss on its own row id writes nothing while that row is there.
A guarded bridge's `legacy_unknown` or `superseded` answer leaves the attempt unknown the same way, and is no write whatever the thread holds; a row of the message's tag that Claude Code appends afterwards is evidence under the rule above.
A bridge's `transcript_unread` answer leaves the attempt unknown the same way: the bridge gives it, while its Claude Code has reported no `command_lifecycle` state of an input the bridge wrote, to a Send it wrote whose step ended without the Send's echo once no read of Claude Code's transcript has decided the Send within 30 s of that step's end, whether the reads failed or one never ended, and to each later Send of that row id until a read that started after that step's end succeeds; a card of that row id gets a plain refusal until then and is not written; and it gives it to a Send queued before its first read of the transcript that succeeds once no read has succeeded within 30 s of the Send's arrival, a Send it never wrote and never writes afterwards.
A line that names no Dispatch message, such as an agent's message or a card, gets a plain refusal at that bound instead, and the bridge keeps it, writing it once where the first read that started after its step's end and succeeds finds no row of it, or, for a line queued before the first successful read, where that first read finds no row; since each redelivery is refused until then, the server may show the session its failure notice for the message after its third refusal, before the bridge writes the message.
On a bridge that sets `LEGION_CLAUDE_INBOX_RECEIPTS` to its own inbox socket, every line carries `take_receipts: true`, and the bridge may answer it `undecided`, `take_unrecorded` or, for a line that names no Dispatch message, `frame_unrecorded`.
None of these is a refusal: none counts toward the give-up after three refusals, the relay keeps the frame with `progress` replies, a person's Send stays not yet known, and later frames go on.
A failure notice or a phase reminder the bridge holds counts as shown only once the bridge's `settled` line takes it, and the wait holds back no frame behind it: a held failure notice that the bridge then refuses is a notice not shown, so the frame it names goes back to the relay unrecorded, and a held reminder that the bridge then refuses is uncounted and written again from the reminder's timer.
A person's Send that the bridge answers `frame_unrecorded` is refused, since the bridge could not record it before its hand-over and keeps no line of it, but that refusal counts toward no give-up either: the server answers the frame `nak` and nothing else, so the relay offers it again until the bridge records and takes it, a Stop withdraws it, or the bridge answers it `withdrawn`, and no failure notice ever names it.
Every other refusal of a Send still counts toward the give-up after three.
The failure notice that gives up a person's Send's frame, as a turn or as its card, never carries the Send's words, which are the frame's summary: where the transcript holds a row of the Send, under its attempt's id or its message's tag, the session has it, so no notice is shown and the frame is recorded as shown; otherwise the notice names the Send's Dispatch message and attempt in place of its words, and Dispatch keeps the words.
A bridge that answers a line not taken (`{"id":…,"ok":false,"error":…}`), or sends the `refused` line of a held one, adds `"drop":"hook"` or `"drop":"prompt_check"` where Claude Code dropped the line for good: a `UserPromptSubmit` hook removed it from the queue or blocked it at its turn's start, or a prompt_check result named it.
Where that is the bridge's last answer of a person's Send's line and its frame is given up, at the relay's third failed delivery or the bridge's third refusal, the server posts the Send's error reply that names that last drop on Dispatch before the failure notice (`GIVEN_UP_REPLIES` in `src/user-turn-router.ts`: a hook in the session blocked it, or Claude Code refused it before the turn began; earlier offers may have met the other drop, so neither text says how often), as one action on the attempt, unless the transcript holds a row of the Send or the session holds its write, its withdrawal or the Send itself.
The reply goes through the session's reply route, which asks Dispatch again under its key while Dispatch gives no answer, never into the session, whose hook can drop the failure notice too; it has no reason, so Dispatch fails the attempt and clears its hold, and the server records the attempt settled, so the frame is answered `done` though nobody was shown the notice, and a later frame of it hands nothing over.
An answer or a `refused` line with no `drop`, as an older bridge's, posts nothing.
A reply whose post still fails past the reply route's retries is saved owed in the turn file (`given_up`), and each recovery pass, a later one in this process or the first at the next start, posts it once where Dispatch answers the attempt accepted and unsettled; a written receipt or a reply Dispatch holds by then settles the attempt, and the owed reply is dropped unposted.
A person's Send that this session keeps as its card, never accepted as its own turn (Dispatch refused the accept for good, or an earlier frame of the attempt was already handled), gets the same error reply when its frame is given up after the same lasting drop, with one difference: first the server reads Dispatch's thread of the message, and posts only where the attempt there has no `accepted_at` and is unanswered: not settled, and holding no `reply_reason`.
Such a card that the bridge answers `transcript_unread` (`InboxLegacyConflictError`), as its first-start rule does where a restored row of its words may be the Send, was never written, and whether Claude Code has the Send cannot be told: the server posts the cannot-tell reply a Send's line answered `transcript_unread` gets (`NATIVE_WRITE_UNKNOWN_REPLY`, coded `transcript_unread`) on the same terms, and also where the thread shows the attempt accepted with no write receipt, as a release before write receipts accepted each Send, since the reply's code fails nothing and that acceptance reads delivered while nothing has told whether Claude Code has the Send; it answers the frame `done` with no failure notice once Dispatch holds the reply.
A card a guarded bridge holds back `legacy_unknown`, where an earlier release's line of its message may be the same Send, is never written either, and gets the same reply with the same code, as a Send's line held back so does.
An attempt that a process of this session accepted may have run, and an error reply with no code would fail it, so where the thread shows the attempt accepted, the give-up reply is not posted, nor the cannot-tell reply where the acceptance holds a write receipt, and nothing is owed; where it shows the attempt answered, the server records the attempt settled and posts nothing.
A card's reply whose read or post fails is saved owed in the turn file (`card_replies`, with the reply it owes), and each recovery pass reads the thread again and posts it once on the same terms; it never asks Dispatch to recover or accept the attempt, which could take the card's attempt as a turn.
Once Dispatch holds the give-up reply, the person's card reads `Failed:` with the reply's words, not `Sent`.
The cannot-tell reply's code keeps the attempt's state at Dispatch, which stores only the code, so the card reads not yet known: "Waiting for the session to confirm a transcript write or store a reply." over the cannot-tell words, with no same-mode Retry.
While any delivery is held, or a line of a person's Send marked `rehand_uuid` waits for its answer (below), the server keeps a receipts connection to the bridge, opens it again whenever it closes, and saves the held deliveries in the turn file's `inbox_holds`, so a restarted server opens it by itself.
It acknowledges each `settled` and `refused` line, and applies a line once per delivery and refusal number: `settled` takes the delivery; a refusal below the third keeps an agent's frame the bridge holds in its own queue, and returns any other held delivery to the relay as an inbox refusal; the third gives the delivery up with the session's failure notice.
The server's opening line of each receipts connection lists what else it reads, `"reads":["transcript_unread","taken","rehand","handoff"]`, and the bridge sends a `transcript_unread` line (`{"kind":"transcript_unread","id":…,"uuid":…,"error":…}`) only on a connection whose opening line lists it: for a held Send whose take is durable and whose row no sync has covered, within the bridge's bound or for good.
The server answers it as it answers that code in the answer to a line: the Send's write cannot be told, a recorded one too, its frame is handed over no more and counts toward no give-up, and the cannot-tell reply posts once, coded `transcript_unread`; then the Send is watched, as below, for the `settled` line the bridge sends where a later sync covers the row, which posts the write receipt.
It acknowledges the line with `{"kind":"ack","id":…,"uuid":…,"of":"transcript_unread"}`, with no count, once the reply is recorded.
Where the answer or the line carries the bridge's report of the take (`"taken":{"reason":…}`), evidence other than the Send's row proved that Claude Code took it: the server posts that report as the attempt's taken receipt (`write_receipt: "taken"`, the report in `taken`) in place of the cannot-tell reply, and still watches the Send for the `settled` line, whose write receipt replaces it.
Where an echo or a result naming the Send proves its take only after a `transcript_unread` answer or line that carried no report, the bridge sends a `taken` line, `{"kind":"taken","id":…,"uuid":…,"taken":{"reason":"row_unsaved"}}`, on each receipts connection whose opening line lists `taken`, until it is acknowledged: the server posts its report as the attempt's taken receipt over the cannot-tell reply, or in its place where that reply has not posted, posts a report it already posted no second time, and sends `{"kind":"ack","id":…,"uuid":…,"of":"taken"}` once the receipt is posted; a watch the `settled` line already ended posts nothing more, and that line's write receipt still replaces the taken one.
Dispatch's own refusal of that receipt, `404 MESSAGE_NOT_FOUND`, `403 ACCEPT_FORBIDDEN`, or a `400` for a report whose form it does not take, comes again at every later post of it, so the server acknowledges the line with nothing posted and says so on stderr.
Its router's `404 NO_ROUTE`, from a build older than the receipt or an older replica during a rolling deploy, keeps the line unacknowledged on the open receipts connection: the server asks Dispatch again after 1 s, each wait doubling up to 30 s, until Dispatch takes the receipt, and says so on stderr once.
A line is acknowledged only once the turn file holds what it changes: a `settled` line's take (`take_pending`, `late_writes`), a watched Send's `refused` line's reply posted and recorded, a `transcript_unread` line's reply recorded and its watch saved (`late_writes`), and the end of the hold either of the first two decides (`inbox_holds`).
The bridge never sends an acknowledged line again, so a server that dies before those saves gets the line again after its restart, and a save that fails reopens the receipts connection, where the bridge sends it once more.
While such saves, or a restored watch's read of Dispatch's thread, keep failing, the wait before the connection reopens doubles with each failure in a row, from 250 ms up to 30 s, and stderr says so once as the failing starts and once as an acknowledged line ends it.
A restarted server that gets a watched Send's `refused` line again reads Dispatch's thread first: an attempt already failed there took the reply before the restart, so it is posted no second time.
Each `frame_unrecorded` frame is written again, byte for byte, on each new receipts connection, and a bridge that holds it answers from what it holds.
An answer `taken` from such a bridge proves no write by itself: only the Send's own row, or the `settled` line the bridge sends of that take, confirms it, and the server watches the Send for that line, saved in `inbox_holds`, with no hold of the frame.
A `settled` line proves it, since the bridge sends that line only once a read of the transcript found the Send's row and an fsync covered it: the server posts the write receipt once, at that line or at the row, whichever comes first, whether the mod's event of the row came before the line, comes after it or never comes, as where the mod has no link to the session.
That holds for a person's Send this server handed over and the bridge answered taken, for the hold of one it handed over, for a hold a restarted server restored from `inbox_holds`, and for a Send watched after `transcript_unread` (below); a restored Send whose row a saved fsync failure holds (`row_sync_failures`, above) stays one that cannot be told.
A person's Send whose write the server recorded while its receipt waits for the bridge's take, with no hold of its line, is handed to the bridge once more, after a restart and when a frame of it comes back, under the same ids, marked `row_seen` and with no content: the bridge that took its line may have ended before it answered.
The bridge never hands such a line to Claude Code, and its handover record alone does not answer it taken: the bridge answers it taken from its journal's take of the attempt or a read of the transcript that finds its row, refused where the journal holds a refusal of the attempt, and, for an attempt an earlier bridge handed over, as its restart decides that attempt; otherwise `undecided`, keeping it owed until its row or that decision decides it, whose take then comes as a `settled` line.
A bridge that predates the mark refuses the line as malformed, and the receipt stays held.
A recovery pass asks Dispatch to recover such a Send at most once in one process (`TAKE_WAIT_RECOVERS`), and each frame of it that comes back recovers it once.
A line that hands a person's Send over to such a bridge also carries `rehand_uuid: true`: the server can take the Send handed over again under another row id.
Claude Code drops a line at a Stop's cancel, and skips a line whose `uuid` it has already read, answering it with an echo alone, so a bridge that hands such a line over again writes it under a row id of its own.
Before it writes the line under that id, the bridge announces it on a receipts connection whose opening line reads `rehand`, `{"kind":"rehand","id":…,"uuid":…,"row_uuid":…}`, and waits for its acknowledgement, `{"kind":"ack","id":…,"uuid":…,"of":"rehand"}`, which the server sends once the turn file holds the id (`row_uuids`, which an earlier release ignores); a malformed `rehand` line closes the connection, as any malformed receipts line does.
The line handed over again can be one the bridge has not answered yet, so the server keeps a receipts connection open while such a line waits for its answer, and a `settled`, `refused` or `transcript_unread` line of a line still waiting, which comes on the other connection, waits for that answer.
The bridge names the id again as `row_uuid` on the line that carries the take: the answer to the Send's line, a `row_seen` line's included (`{"id":…,"ok":true,"row_uuid":…}`), or its `settled` line (`{"kind":"settled","id":…,"uuid":…,"row_uuid":…}`), which the server also saves before it takes the answer or acknowledges the line.
Every receipts line and acknowledgement stays keyed by the line's own `uuid`, and `row_uuid` comes only where it differs from it; a take without it was taken under the line's own id.
Claude Code's row under that id is then the Send's own row, also for a Send watched after `transcript_unread` (below): the live view draws it tagged with the Send's message (`dispatchMessageId`) from its first frame, as history does, and it confirms the Send's write, so the write receipt posts once; a restarted server maps it the same way from the turn file.
A row whose id no announcement saved before it came, as where only a take line names it, is matched from the user rows the server saw that matched no message, at most the last 64 and none older than an hour, tool results never among them; its frame went to the live view untagged, while history tags it.
A restarted server finds the row by the saved id, in its read of the transcript or as a row Claude Code appends; a row the server saw only before the restart, or one gone from those 64 rows or that hour, whose id only a later take line names, waits for the next restart's read.
A line without the mark, from a server that predates it, is never announced: after a lasting drop the bridge hands it to Claude Code again under a row id of its own with no `rehand` line, since such a server keeps no row id to map, and where nothing shows the line left Claude Code's queue the bridge holds it undecided, and its next start decides it.
A line of a person's Send this session accepted as its user's turn also carries `handoff_record: true`, and the opening line of each receipts connection lists `handoff` too.
Beside such a bridge the accept asks Dispatch to hold the Send's handoff pending until that record (`handoff=required`).
Where Dispatch's answer, to the accept or to a recovery, holds it pending, the server saves that in the turn file (`handoff_pending`) before the bridge gets the line, since the bridge asks for the record again after a restart, before any frame of the Send comes back.
Before the bridge writes such a line to Claude Code, it sends `{"kind":"handoff","id":…,"uuid":…}` on each connection that reads it and waits, with no bound, for `{"kind":"ack","id":…,"uuid":…,"of":"handoff"}`, which the server sends once Dispatch holds the attempt's handoff record (`POST /api/v2/messages/{id}/deliveries/{attempt}/handoffs`); a record Dispatch does not take leaves the line unacknowledged, and the reopened receipts connection gets it again.
So while a Dispatch that serves the route cannot take the record, no Send of the session reaches Claude Code, and the queue behind it waits; a Stop withdraws a waiting line as it withdraws any queued line.
A Dispatch older than the record answers it with its router's `404 NO_ROUTE`, a code no handler answers: its build serves no such route and could read no record.
The server then sends the ack with no record, writes one stderr line saying Dispatch has no route for a Send's handoff record, and acknowledges each later handoff line at once, asking Dispatch nothing, until ten minutes after that answer; the next handoff line after them asks for the record again, so a Dispatch rolled forward gets it, and another `404 NO_ROUTE` starts ten more minutes with no new line.
Until those ten minutes have passed, no accept asks Dispatch to hold a handoff pending, since none of its records could be made.
A record Dispatch takes ends the fallback, and a later `404 NO_ROUTE` starts it again with a stderr line of its own; the server keeps it in memory, so a restarted server asks for the next record at once.
For a Send whose handoff Dispatch holds pending, the fallback waits: a Dispatch that answered so serves the route, so its `404 NO_ROUTE` can come from a replica of an older build during a rolling deploy, and the record is asked for, and the line held, as for any other refusal, with no fallback started.
That wait ends once Dispatch's router has answered handoff records `404 NO_ROUTE` for ten minutes with no record taken and no Send answered with its handoff pending since, which is longer than a rolling deploy lasts, as where Dispatch is rolled back while the pod keeps this release: the server then sends the ack with no record, writes one stderr line saying Dispatch has no route for a Send's handoff record, naming the Send, and starts the ten minutes of fallback above.
It keeps the start of that wait in memory too, so a restarted server holds such a line for up to ten minutes again.
Any other refusal, a 5xx, a timeout, or a 404 with another code or none, leaves the line unacknowledged as above.
Dispatch reads the record at its gone deadline: a gone session's Send whose handoff is recorded may already have arrived, and one whose handoff is pending holds no record that it was handed over, so it fails `unconfirmed` and can be sent again.
This server hands such a Send to Claude Code only after its record, but a bridge that predates the mark hands the line over unasked.
A person's Send the bridge answers `transcript_unread` is watched after its cannot-tell reply: the server saves it in `inbox_holds` and keeps the receipts connection open for it, with no hold of the frame and no count toward the give-up, and saves in `late_writes` whether the bridge's later `settled` line and the Send's own row have come.
It posts the write receipt at that `settled` line, after the cannot-tell reply, which stays as posted, but for a `taken` line's receipt over it (above), also across a restart and whether or not the row has come; a line that comes before recovery has recorded the cannot-tell reply posts the receipt once that reply is recorded.
The row tags the Send's message: the `settled` line tags the row it names, and a restarted server reads Claude Code's transcript for a watched row that has not come, as it does for a restored reservation.
That holds also for a Send whose own row the server recorded before the bridge's `transcript_unread`, as the answer to its line or as a receipts line: beside such a bridge the server syncs no row, so that row is no durable write, and the Send gets the cannot-tell reply once, and its write receipt only at the bridge's later `settled` line.
A `refused` line that says a Stop withdrew the Send (`"withdrawn": true`) posts the bridge's withdrawal with the Stop's words, and any other `refused` line posts that the session never took it.
No Stop withdraws an unknown attempt or names it, with its attempt or with `null`: it may have run, and a withdrawal would show it as not run and make Dispatch store nothing of its real reply.
Where Dispatch holds it accepted and unsettled, recovery answers it with an error that says its delivery cannot be told; an error sets no reply, so a real reply from the session that comes later is stored as the attempt's reply.
If the transcript is missing or unreadable while a reservation needs that check, restore still builds the router, and only the restored reservations that needed the read wait: no recovery settles one, a frame of one returns to the listener without a card or a handoff, and no Stop withdraws one, with two exceptions.
Where the Legion bridge answers a Stop naming the message of such a reservation, and that reservation is the message's only candidate attempt, the line the bridge withdrew can only be its own: the Stop withdraws and names it, since otherwise the next read would find no row of it and hand its frame over again.
A candidate is an attempt of the message whose write is neither recorded nor confirmed and that the Stop could take: one it could withdraw, and also one whose write cannot be told (a row or answer under the message's tag alone, or a guarded bridge's hold), which the Stop never withdraws but whose line the withdrawn one may be.
Beside another candidate attempt of the message, the line may be that attempt's, and the Stop neither withdraws nor names the reservation whose read failed.
That other attempt can be one the bridge holds, one whose write cannot be told, one waiting in this server's queue or a reservation the Stop withdraws on its own record: a retry whose frame failed while the bridge kept its line queued is one, whether its next frame waits in the queue or it is still a reservation.
The turn file saves that reservation in `unknown_writes`, so it stays unknown across a restart as an attempt with a row under its message's tag alone does.
A later read that finds its own row, or a row of its own that Claude Code appends, counts it written and drops the saved mark; a later read that finds none leaves it unknown, and recovery answers it with the error above.
The mark is no evidence of a write: where no row or answer under the message's tag was seen, Dispatch's thread holding that one attempt proves nothing, and recovery's error is the reservation's only answer.
The other: in a terminal session and in a pane whose bridge takes no receipts, a record still reserved that no write of it may have run, one never handed over or one whose every write was refused having written nothing, holds no Send at any host, so the Stop withdraws and names it at once: every save of the turn file fsyncs the file and its directory, and no host write starts before the handed save's fsyncs return, which the handed-save case of `scripts/e2e/guest-power-loss.sh` checks across a cut of the power.
A record an earlier release saved shows nothing of its writes, and waits for the read as the others do.
Where no host's answer names a handed Send whose read is pending, the Stop marks it, and beside a bridge that takes receipts it marks a restored reservation that bridge may hold, so no frame hands it over after the Stop.
Every other message, command reply and Stop answer recovers meanwhile.
Each recovery pass reads the transcript of the same session id again, and the first read that succeeds settles each waiting reservation by the same rule; a read after a `/clear` moved the session reads nothing.
Under the QA override `ENVOY_SESSION_ID` a `/clear` moves Claude Code to another native session and leaves the session id as it is, so there every read is of the native session the restore's first read named: once the mod reports another, a read reads nothing, and the reservations keep waiting.
Where no native session id is known, neither the restore nor the live view reads a transcript, and the restore's reservations wait as for an unreadable one.
With no such reservation, restore does not read the transcript.
If the receipt fails after the Envoy frame was acknowledged, startup and heartbeat recovery retry it without another host handoff.
This evidence survives the bounded handled-attempt and row histories until Dispatch confirms the write or answers authoritatively with a stored reply or refusal.
Delivery and append observation share one pending confirmation and never repeat a successful confirmation.
Before a handoff, the attempt's owner reads its saved withdrawal, native write, confirmed outcome and the prompt the session still holds unwritten.
A second frame hands the host nothing when any of those stands, even when Dispatch computed its recovery answer before the saved outcome.
After posting a composer refusal or dropped-prompt reply, Claude Code records the attempt's confirmed outcome before releasing its owner.
Either reply posts, and a row the session refused puts its record back to reserved, only where the mod's answer says its write wrote nothing and the record shows no earlier write that may have run (`nothingWritten`); an answer that may have written, as a call that threw or an answer too long to post, keeps the record handed, so no frame hands the Send over again, and it gets the cannot-tell reply, or, where a Stop covered the write, is left unknown.
A later Stop does not name or withdraw that answered Send, even before the next heartbeat.
A reply Dispatch took whose record cannot then be saved is reported on stderr as posted, not as a failed post; its reservation stays, so recovery saves the record from Dispatch's answer, and a Stop's error reply that this process already posted is not posted again.
If the bridge's inbox rejects a handoff, the router drops its expected row.
A redelivered frame of that attempt can then hand the unwritten Send to the inbox again.
A released bridge's answer that Claude Code ended the step without taking the delivery is the exception: that bridge gives it also after it wrote the line, where the step ended before Claude Code echoed it, so the Send stays handed, as after a line left unanswered, no frame hands it over again, and it gets the cannot-tell reply.
The server knows that answer by its exact words alone, since that bridge sends no code, and only where neither `LEGION_CLAUDE_INBOX_ATTEMPT_ROWS` nor `LEGION_CLAUDE_INBOX_RECEIPTS` names the bridge's own inbox: beside a bridge that journals its lines the same words follow a non-take its journal proved, and the Send is handed over again.
Codex reads its saved write and confirmed outcome again after its asynchronous admission check, before any refusal or queue.
The server restores turn state before it subscribes its relay.
A Send therefore cannot bypass acceptance because it arrived during startup.
Legacy or null receipt metadata keeps the legacy delivery behavior.
A Send that a Stop withdrew before Claude Code took it, at the bridge, while it still waited in this server's queue, while its accept was still open, or before its accept started, confirms no write.
The Stop records the withdrawal in the session's turn state at once, whatever the accept answers, and settles the frame and answers the live view only once that record is on disk, so no restart after the answer can write the Send.
The Legion bridge's own record of a Send it withdraws is in its journal, which this server does not read, so the server records that withdrawal itself before the Stop's answer names the Send.
A Send the person stopped before any output can run at the next restart, and a cancel that is not confirmed shows nothing as withdrawn.
A Send handed to the bridge or to the terminal's mod, by this server or by the one before its restart, may still be held there, and so may a plain reservation, still reserved, that a server beside a bridge that takes receipts restored, or one whose line went to that bridge on a connection that ended before it answered: the Stop names such a Send withdrawn only where that host's own answer says it removed the Send untaken, since a cancel can end with Claude Code starting it.
Otherwise the Stop names nothing of it, and the Send stays owed and is never handed over after the Stop: its own row settles it, or, in the terminal, a row of its words taken under the same-words rules, also after a restart where the server can still count the Sends of those words, or else the cannot-tell reply comes once 30 s from the person's wait start have passed, or at the bridge's own answer at its bound where that can still come.
A row of its words that comes after that reply is due settles nothing, and in the terminal the reply is final.
Where the bridge writes each line under the attempt's own id, the Send's own row, found live or by a recovery pass's read, still replaces the reply with the write receipt, and beside a bridge that takes receipts so does that bridge's `settled` line of the Send's line: the turn file keeps such a reply one its own row can still replace (`cannot_tell_own_row`), and the receipt posts once the bridge's take is in, which a line marked `row_seen` asks for.
If the delivery socket closes after the Stop snapshots the queue, the server finds the actual attempt in its current durable reservations before recording the withdrawal.
A restored reservation that the Stop's snapshot held is left alone where a frame accepted after the snapshot still owns its handoff when the Stop records its withdrawals, and no answer to the Stop names its message.
Where the bridge's answer, or the terminal's mod's, names the message, an attempt already reserved at the snapshot remains a candidate even if its returned frame now owns the handoff: that attempt may own the withdrawn line, so the Stop records its withdrawal before naming it, and the frame then hands nothing over.
An attempt first reserved after the snapshot whose frame still owns its handoff is not such a candidate: its fresh Send had no line at the bridge before the press, so it goes on after the Stop.
Where Dispatch answered a Send's accept without a write receipt, a closed relay reads the attempt's withdrawal under its owner before posting the moved Send's reply, and marks the attempt before the post begins.
The mark stays for as long as the handled-attempt history, and a Stop never withdraws a marked attempt whose frame has not yet handed its line to the bridge, even while the reply is being posted, even where the bridge names the message, and whatever frames of other attempts come: the reply promises the Send can still arrive, and a saved withdrawal would prevent it.
The mark counts the message covered, so that the bridge's withdrawal of the attempt's earlier line does not count as a withdrawal no attempt here accounts for, only while every frame of the message that this process's bounded frame history holds named the marked attempt.
That history keeps the entries of the newest 1,000 messages (`HANDLED_ATTEMPTS_MAX`): once a message's entry is evicted, a later frame of the marked attempt makes the mark cover the message again, even while another attempt's line still waits at the bridge.
Once a frame of another attempt has come, before the reply or after it, the line the bridge withdrew may be that attempt's, and where no attempt here accounts for it the Stop's answer leaves that message out (below).
Such an accept retires the reservation, so a later frame of the marked attempt can still reach the bridge as a card carrying the Send's words.
A recovery pass's step that holds the attempt does not keep the Stop away: the record only adds the withdrawal, which the step reads.
Stopped answers carry `withdrawn_attempts`, parallel to `withdrawn`, from the same recorded withdrawals.
Each bridge-held, queued or restored attempt is a separate entry, even when several share a message id.
A Stop that withdraws a restored older attempt leaves a newer handed attempt alone unless the bridge withdrew it too or the terminal's mod withdrew its unread person row.
The mod's commit names apart the messages whose rows its note withdrew (`rows`, beside `withdrawn`), and the server names an attempt by its row only where the commit names that row: the Stop's own snapshot of the unread rows comes before the commit, and a row can leave the watch after it, read by a step that began before Escape landed, or join it, stored after the snapshot.
With a mod built before it could say, the snapshot decides.
For an unread row named by the terminal's mod, the server resolves its attempt from this session's person-message handoffs and held reservations, leaving out the armed waiting attempts by attempt key (`handledAttemptKey`), not message id.
The server records the withdrawal of that attempt in the session's turn state before the answer names it, as it does a Send the bridge withdrew: the mod's note keeps no record the write path reads, and the mod writes one Envoy event once, so a frame of the attempt under another event id would write the Send again.
A retry that became a card contributes no person-message handoff: the mod's note withdraws only person rows, never cards.
When no attempt or more than one can account for a row, the server logs the message id and sends `null` for that entry in `withdrawn_attempts`.
Dispatch applies its newest-at-the-press rule only to that entry; every known entry keeps its attempt.
A bridge ID that matches no unsettled attempt is left out of the Stop's answer, which still answers the Stop's outcome with every withdrawal it identified: no record of this session holds that withdrawal, so naming it would show Not run a Send this session could still write.
A stderr line names it, and the bridge's own answer of the line it withdrew settles it, through the frame of it this process holds or the refused line to the watch that holds the attempt, also after a restart, and that path posts the withdrawal's reply once.
A Stop answers only once its record of every withdrawal, cover and mark is on disk, on the bridge path and on the tmux path: a save that fails keeps them in memory, where every frame and recovery pass reads them, and goes again until one lands, so the Stop never names a withdrawal a restart could lose, no frame or recovery pass hands such a Send to Claude Code meanwhile, and no error reply posts for a save.
Where no save ever lands, the Stop gives no answer, and Dispatch's own bound on the Stop answers it.
A withdrawal's record holds across a restart, and stays while the attempt's reservation is held, while the session neither holds a reservation of the attempt nor has handled it (its refusal, below, is still owed), or while its answer is owed apart from the write receipt (below).
A withdrawal made again keeps the first one's reason and time, or none, and while its save fails it stays in memory as it is, with whatever happened to it in between, a duty a native write gave it, a confirmed refusal or a Stop's word that no answer names it, and the save goes again until one lands.
Once settled, a withdrawal leaves with the confirmed receipt or handled mark that shows it settled, when the bounded history drops that record, so it never reads as owed again.
Retiring the reservation of a withdrawn attempt whose handled mark the history already dropped gives the attempt that mark back, since only a handled attempt holds a reservation, so the withdrawal still answers its frames and reads as settled.
A redelivered frame of its attempt answers the withdrawal again until Dispatch holds it, and is not written.
A frame of an attempt the Stop withdrew before its accept started makes no accept, and no frame of a withdrawn attempt becomes a card, also where Dispatch refuses its recovery for good.
A relay that closes while a frame of a withdrawn attempt waits posts no reply on it, also where a Dispatch without write receipts answered its accept: a moved Send's reply says the Send can reach the agent if the session resumes, and a withdrawn Send never runs.
Where the bridge withdrew the Send and no Stop's answer of this server named it, that frame posts the bridge's reason as the refusal.
A server cannot know whether a stopped answer of the process before its restart named a bridge withdrawal it reads back from the turn file, or whether that answer reached Dispatch: a frame of such an attempt posts nothing and hands the bridge nothing.
Once that answer is owed (below), the frame's accept or the recovery pass posts the Stop's error reply, only where Dispatch holds the attempt accepted and unsettled; a frame whose accept asked before the answer was owed and that finds it owed afterwards starts that pass.
One Stop's answer names at most 100 entries (`AGENT_STREAM_LIMITS.withdrawnMessages`), counting attempts rather than distinct messages: first the withdrawals the bridge or the terminal's mod made, then the Sends waiting in this server's queue, then the restored reservations.
Restored reservations count against no admission bound, so one Stop can withdraw more than that.
Each withdrawal past the bound stays withdrawn and on disk, is left out of the answer, and is owed its answer at once rather than after the window below: a waiting Send's frame posts the error reply, a bridge withdrawal's frame posts the bridge's reason, and the recovery pass the Stop starts posts the error reply for a restored reservation where Dispatch holds it accepted and unsettled, and for an unread row the terminal's mod withdrew whose write is recorded or confirmed.
A later Stop names none of them again.
A Stop's own withdrawal whose answer never reached Dispatch is owed that answer once Dispatch can no longer record it: 65 seconds after the record (the live view's 5-second wait for the Stop's answer and its 60-second late window), in the process that made it and after a restart alike.
The turn file keeps when each withdrawal was recorded in `withdrawn_recorded_at`, a list of `[attempt key, milliseconds]` beside the `withdrawn` pairs.
A release before write receipts knows neither list: it ignores both, and its next save drops both, as it drops every list but `handled`, `commands` and `rows`.
The plugin writes `withdrawn_recorded_at` wherever it writes `withdrawn`, an empty list included: a withdrawal it gives no time is one no answer of the Stop names, which is owed at once, also after a restart.
Where the save that drops an unnamed withdrawal's time fails, a restart owes it once its window from the saved time has passed.
The first frame or recovery pass whose request starts after that posts the error reply if Dispatch holds the attempt accepted and unsettled.
For a saved reservation, recovery that finds no acceptance makes the ordinary accept and reads that answer by the same rule.
This still covers an earlier process's accept committing after `RECOVER_NO_ACCEPTANCE`: Dispatch serializes the accepts on the message's lock.
If the unaccepted path's accept returns `ACCEPT_STALE`, no session holds the attempt accepted and no later accept can commit.
Recovery keeps that withdrawn attempt's reservation until its owed Stop error reply posts and confirms; a stale refusal before the answer is owed keeps it waiting.
For a Send this process never handled and holds no reservation of, recovery reads the message from Dispatch (`GET /api/v1/messages/{id}`) under the attempt's owner once the answer is owed: where the attempt shows `withdrawn_at`, Dispatch recorded the Stop's answer, and where it shows a reply (`reply_id`) or a host failure (`state` failed with no `write_receipt_expired_at`), Dispatch already holds its outcome; either way recovery confirms the refusal and posts nothing.
Where it shows none of these, recovery posts and confirms the refusal, without accepting it or creating a reservation.
A read that fails proves neither, posts nothing and leaves the withdrawal for the next pass.
A refusal whose post or confirmation save fails remains recoverable on the next pass.
Any Stop withdrawal of an attempt whose native write is recorded, before the withdrawal or after it, takes the same read and post: a confirmed write receipt shows the Send delivered and says nothing of the Stop.
An unread row the terminal's mod withdrew is one, and so is a row whose write the mod answers only after the Stop's commit.
Its withdrawal owes the Stop's answer apart from that receipt, by the same window above, or at once where unnamed.
The turn file names such a withdrawal in `withdrawn_after_write`, and keeps it past the withdrawal bound until the refusal is confirmed.
A release before write receipts ignores that list too, as it ignores `withdrawn` and the times above, and its next save drops all three, so after a rollback to such a release and an upgrade back the plugin has forgotten those withdrawals and posts no error reply they still owed.
The native-write evidence stays as it is.
The mod's acknowledgment of the written row (`nativeWrite`), arriving while the Stop's error reply is being posted, keeps its unposted receipt: the reply's record settles only the Stop duty, and the queued native settlement posts the write receipt under the attempt's owner.
The shared withdrawal completion reads the native evidence again rather than confirming that unposted receipt.
If the receipt post fails, the saved write survives a restart with its Stop duty already settled, so recovery posts the receipt without another Stop error or host handoff.
Restore evidence that a transcript read finds while the error is being posted, and an acknowledgment that arrives once the Stop error is recorded as the outcome, record no write receipt; the attempt keeps the Stop's error, since the Stop withdrew the row.
A frame that confirms the write leaves any independent Stop duty to the owned thread check, without a redundant receipt-confirmation save.
A request that started before the answer was owed posts nothing.
Overlapping Claude Code recovery calls share one pass unless a withdrawal becomes owed during it.
The pass records which attempts were owed at its start and reruns for a newly owed answer, including a withdrawal a Stop leaves unnamed.
An attempt Dispatch already settled gets no reply, and any other final acceptance refusal, which names another owner or a settled outcome, retires the reservation without a card or a reply.
A command a Stop withdrew gets no command reply.
Where the Stop's answer never reached Dispatch, it gets the error reply by the same rule.

On resume, the plugin retries a missing command reply without running the command again.
An interrupted command whose result was lost reports an unknown result.
A resumed Codex slash refusal reports that Codex did not run the command.
A Codex slash refusal whose post failed on its frame is posted once by the next recovery pass, and no later pass asks Dispatch about that attempt.
See `codex/README.md` for Codex's durable native admission boundary and focused published-host proof.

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

### The attempt orders

The attempt-order transition covers and seeded orders run outside every package's `bun run test`, in Bazel targets of their own.
A CI run that changes their inputs runs the model targets `//packages/pi-shared:bun_test_models_*` and the affected hosts' order targets: `//packages/claude-envoy:bun_test_orders_claude_<variant>_<index>`, `//packages/claude-envoy:bun_test_orders_codex_<kind>_<index>` and `//packages/pi-envoy:bun_test_orders_pi_<kind>_<index>`.
Each target holds one shard of one variant (`ATTEMPT_ORDERS_VARIANT`, its kind and handoff mode), so it builds that variant's orders alone; `_ORDER_SHARDS` in each package's `BUILD.bazel` gives each variant's shard count.
Together a host's order targets run one eighth of the host's transition cover and the seeded orders of two seeds: 2471, which each target's `env` sets, and a second seed.
The eighth and the second seed come from the SHA-256 digest of the targets' own Bazel inputs, which a genrule beside them writes over their srcs and data and the Bun macro's pins, install inputs and runner (`attempt_orders_digest`, which Claude Code's and Codex's targets share, since they name the same inputs, and `attempt_orders_pi_digest`), so a test result is a pure function of its inputs and Bazel's cache holds.
The eighth is the digest's first 8 hex digits as an integer modulo 8, and the second seed its next 8 hex digits as an unsigned 32-bit integer (`packages/pi-shared/test/attempt-order-shards.ts`).
So one change runs one eighth of each cover, and the next change to the same inputs most likely another.

Each target prints, for its variant, the eighth and where it came from (the digest's first 12 hex digits, or the variable that overrode it), both seeds, what its shard holds of each selection, and the line that runs its shard's orders again, in the host's package directory.
Set `variant` to the target's variant, `index` and `count` to the shard's index and count, and `eighth` and `second` to the cover's eighth and second seed the target printed:

```bash
(cd packages/claude-envoy && ATTEMPT_ORDERS_VARIANT=$variant ATTEMPT_ORDERS_SHARD=$index/$count ATTEMPT_ORDERS_SEED=2471 ATTEMPT_ORDERS_EIGHTH=$eighth ATTEMPT_ORDERS_SECOND_SEED=$second bun run test:orders:claude)
(cd packages/claude-envoy && ATTEMPT_ORDERS_VARIANT=$variant ATTEMPT_ORDERS_SHARD=$index/$count ATTEMPT_ORDERS_SEED=2471 ATTEMPT_ORDERS_EIGHTH=$eighth ATTEMPT_ORDERS_SECOND_SEED=$second bun run test:orders:codex)
(cd packages/pi-envoy && ATTEMPT_ORDERS_VARIANT=$variant ATTEMPT_ORDERS_SHARD=$index/$count ATTEMPT_ORDERS_SEED=2471 ATTEMPT_ORDERS_EIGHTH=$eighth ATTEMPT_ORDERS_SECOND_SEED=$second bun run test:orders:pi)
```

`ATTEMPT_ORDERS_EIGHTH` takes `0` to `7`, or `all` for the whole cover.
Without `ATTEMPT_ORDERS_VARIANT` a run takes the shard of every variant of the host.
Each of it and `ATTEMPT_ORDERS_SECOND_SEED` overrides what the digest gives, and the targets name the digest's file in `ATTEMPT_ORDERS_DIGEST_FILE`.
A run that needs the digest and has neither its override nor a readable digest file is refused at once, with a message naming the variables, and so is a malformed value of any of them.
A failure names its selection, its index in the whole selection with the call that rebuilds it, and for a cover order its eighth.
Each Bazel target has a 60-second timeout. A direct Bun run applies its 60-second timeout to each test case: one case per shard for Claude Code and Codex, and one per order for Oh My Pi.

To run the whole cover and both seeds for a host, set `eighth=all`, leave `ATTEMPT_ORDERS_VARIANT` unset and run its command for every index from `0` to `count - 1`. Increase `count` before starting so that each run still fits its timeout; a whole cover has about eight times as many transition-cover orders as one eighth.
