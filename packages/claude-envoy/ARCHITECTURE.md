# Claude Envoy architecture

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch: for Claude Code, what pi-envoy and pi-legion are for Oh My Pi.
It puts the session's Envoy messages into its conversation, makes a person's Dispatch post their own turn, puts the `dispatch` command on the Bash tool's `PATH`, and runs the Legion phase worker in a pane `legion claude-bridge` launched.
The Codex CLI plugin, `@sjawhar/codex-envoy` (`codex/`, `src/codex/`), is built from this source.
`AGENTS.md` has the rules, and `README.md` how each part behaves.

## Parts

- The MCP stdio server: the session's Envoy ingress and the `envoy_*` tools, and in a Legion pane the claim and the `legion` tool, on the Legion modules pi-legion runs (`packages/pi-shared/ARCHITECTURE.md`).

- The mod (`hooks/mod.ts`): a Claude Code mod the server reaches over a socket of the session's own, the only way a message reaches a terminal session's model.
  In a Legion pane, `legion claude-bridge` takes the deliveries instead.
  On the socket of its present session the mod takes any server, and on the socket of each older session only a server that names the present one.
  After a `/clear` or a resume a server that has a mod keeps its socket until the server of another terminal asks for it.
  It then moves to the socket of the new session, and closes the older one once the mod polls at the new one, or after 10 s without such a poll.
  A second terminal that still has the older session open gets that socket: its server asks every 5 s, and its mod keeps looking.
  Where two terminals have used one socket, a server hands out requests only while its mod is in the server's own session, and after 10 s in two sessions it takes another mod (`src/mod-holder.ts`).
  While a message waits for that, the server reads its own session every 250 ms.
  After those 10 s the message waits for the mod's next connection or the next of the reads every 5 s.
  A mod that is gone for two looks in a row is given up, and each message that it took and did not answer goes back; a command or a side question ends without an answer.
  Each question of the mod to its server has 10 s for an answer, and the poll that waits for the server's requests has 15 s, since the server holds it for up to 5 s (`exchange` in `hooks/mod.ts`).
  Events without an answer go again under the same number, and the server takes a number of one mod once (`takenBatches` in `src/mod-link.ts`).
  It answers a repeat as taken before it asks whether it still serves that mod, since a refused batch goes again under a new number.
  One batch is out at a time, also when the mod looks for its server again, since the server drops a number below the last one that it took.
  After a poll without an answer the mod polls again under the same number, and the server gives it that number's open requests again (`handedOut`).
  The mod still runs what a late answer brings, and each request once.
  Claude Code gives the plugin no process number, so a mod and its server find each other through session ids alone.
  Three rules make them meet again once both name the same session, whichever way they got there:

  - The mod knows a socket for every session that its terminal has had, also for one whose id it never read: Claude Code names the session that ends.
    It forgets none, and one that refused it goes behind the others.

  - A server that has a socket stays there and asks nobody.
    It leaves only when a server without a socket asks for that one, and its own terminal has another session open now.
    Without a mod it also goes to the socket of its present session if that one is free, since a mod that starts anew knows only that socket.

  - Only a server without a socket asks, once per turn of its timer.

  `tests/mod-orders.ts` plays each order of three events against these rules: `/clear`, `/resume`, a new server, a new mod, a sleep and a closed terminal.
  On a busy machine, its clock can run on while a server's look still waits for its disk or its socket, so the first question of each look counts at the time that the look was due, and each further one when it is asked.

- The session's way to Envoy (`src/native-channel.ts` over `src/claude-session-way.ts`), which is there only for a start that names the native path.
  It opens `@legion/envoy-client`'s session transport over the records of the open session, and the broker decides with each token whether the relay or the library carries the session's mail.
  What the mail host asks of the agent's program is in `src/session-mail-harness.ts` for both hosts, with `src/claude-mail-harness.ts` for Claude Code and `src/codex/codex-mail-harness.ts` for Codex.
  `src/native-dial.ts` opens the connection of either path for both, and the shared native registry stands in the place of the listener's client for the topics and roles.
  A session without a server for the native path has none of this and takes its mail from the relay (`relayAlone` in envoy-client's `src/host/transport-path.ts`).
  Neither has a session in a Legion pane or behind a bridge, one without host records, or one that signs in to NATS without the broker, and with such a server these name no path.

- The build makes each role's Claude Code plugin from the sources an Oh My Pi role uses: pi-shared's role skill table, pi-legion's `agents/` and the pinned community skill releases.
  `LEGION_HOOKS` and `writeLegionHooks` in `scripts/build.ts` write the Legion hooks to `legion/roles/<role>/legion/hooks/hooks.json`.
  The shared `hooks/hooks.json` is for hooks that can run on a plain install, where there is no `legion` server.

- The Codex plugin is a package of its own: Codex's validator refuses a manifest naming its hooks file, so its hooks sit where Claude Code reads its own, and an npm install takes a package's root.

- An opt-in native Codex implementer runs a separate `legion` MCP server bundled with the worker's Claude Envoy build.
  Codex Envoy owns its thread's Envoy registration and Dispatch identity, and attaches the worker's role to that registration from a receipt containing the thread and role IDs.

- For GitHub events that Envoy cannot replay, the Claude Code server writes one pending file per interruption under `notices/` in the plugin data directory.
  `src/session-state.ts` keys files by session and claims one by renaming it.
  At `UserPromptSubmit`, `hooks/prompt-notice-hook.ts` sends the warning as a system message and as context for that prompt.
  It removes the claim after writing the output and returns it for retry if the write fails.
  Codex stores the warning as a status item in its thread's inbox for a prompt or tool hook.
  Neither host requests a turn for the warning.

## Invariants

- In a terminal session, a person's direct `!` line runs in the session's working directory.
  Claude Code supplies the parent process environment.
  Codex supplies the environment of the recorded app server, including when a standby handles the thread.
  If that environment is unavailable, the plugin refuses the command.
  A managed worker leaves execution to its launcher.
  Older workers receive the line as text.
  The person gets the result when the command ends.
  Claude Code offers the report as status.
  Codex keeps it for the next prompt or tool call in the original thread, even if the person leaves and returns.
  A model turn can stop while the command continues.
  A timeout or session shutdown stops the command and its children.

- A session run by the launcher registers and reports ready before its first message, without a transcript path, since that message creates the transcript.
  Its role claim keeps the first-turn wait and bound, giving the daemon time to send the first task before kept role messages.
  Nothing in this server ends that session, because the launcher decides when it ends.
  Where the server would stop a pane that the launcher does not run (Envoy or its inbound messages are off, or the registration, the ready report or the role claim fails), it logs the reason here and goes on.

- A Legion pane's server stops a pane that the launcher does not run with a SIGTERM to its parent, Claude Code, and sends it only while that parent is the process the server started under and is above process 1 (`endPane` in `src/legion-claim.ts`).
  Once that parent has exited, the kernel has given the server to a subreaper, such as the launcher, or to process 1, and `process.ppid` names that process, so the server logs both pids and signals nothing.
  The server then stops when its input closes, as after the pane's own SIGTERM, since Claude Code held the other end.

- As in pi-envoy, inbound renders only through `renderInbound`, a person's turn comes only through `acceptUserTurn`, what a Stop told a person is read only through pi-shared's `src/stop-told.ts`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.
  Claude Code holds a message that waits for the running turn in memory alone, so it has no effect yet: its frame stays open until a request has carried the message and its row is on disk, a Stop withdraws it, or no one can say whether it showed.
  A repeat of that open frame takes its words from Dispatch's copy of the attempt (`readAttempt` in pi-shared's `src/stop-told.ts`), since Dispatch accepts an attempt once.
  A session without host records keeps them in `turns/<session>.json` (`waiting`) instead.
  Such a session's mod also remembers each event that it wrote in Claude Code's own store, and the server answers a card `done` once its line is in the transcript.
  A session has no host records where its Envoy id is not its transcript's id, or where it runs beside a Legion bridge older than the plugin: the plugin asks the bridge once, at its start, and such a session works as before.
  Where the launcher saves the session, the records are required, and no answer of the bridge turns them off.
  With records the mod remembers them only in memory, since the records find each message again: a card by its mark, a person's message by its saved UUID (`writeOnce` in `hooks/mod-writer.ts`).
  In such a session the server names the record of a card or a notice to the mod (`recordName` in `hooks/mod-protocol.ts`), and a card without that name is one of a session without records.
  A person's message has its attribution token instead.
  A status line has neither on the relay; on the native path it has the name of its record.

- A role that the agent or Legion asks for is noted before the request (`askedRoleFile`), beside the record of the role that the session has (`roleStateFile`), and the note goes once what the answer changes is saved.
  Until then the role counts as wanted, so no heartbeat gives it back between the listener's grant and the record.
  The note also names the role that the session leaves for it (`leaves`), where it has one.
  A process that starts after a kill claims the noted role first, and softly.
  Once the session has it, the process gives the recorded role back and tells the agent of both; a refusal that names the session itself means that the killed process got the role, so it counts as having it.
  If another session holds the noted role, the process tells the agent so and restores the recorded role, or the one that the note says was left where the record names the refused role already.
  Where the record names the refused role and the note names no other, the session has no role.
  While the listener does not answer, the process restores the recorded role, gives nothing back and asks again at each heartbeat.
  A process leaves another process's note alone while it holds a role that it did not restore just before, since the writer may still run.

- The role changes of a session run one after another in a queue of their own (`moveRole`), each from the look at the role held to its last save.
  The queue is not `serialized`, since an answer can take minutes and the heartbeats go on meanwhile: a change enters `serialized` only to read, to save and to give a role back, and nothing in `serialized` waits for a change.
  Before the request and again once the listener has granted the role, `checkMove` asks whether the session is still the one that asked, is not stopping and has no other role from Legion.
  Where the second look or a save fails, the session keeps the role it had, `envoy_role_set` answers with the failure, and the granted role goes on the list of roles to give back, under the session id that asked for it.
  Where the session holds that role under its present session id, only the claim under the older id is given back.
  Where the listener has left the role under the older id to another process that runs that session, nothing is given back.
  The note of the request goes only once that list is saved.
  So where that save fails too, and in a stop, which saves nothing, the next process still knows of the role.

- A session has one role, so a role that it takes replaces the older one.
  The older role goes on the list of roles to give back (`leftRolesFile`) before the record names the new one, and leaves the list once the listener has freed it, so each heartbeat and the next process try again.
  A role is given back in the name of the process that held it when it moved.
  Where another process may hold it, as with two terminals on one session, this process first claims it softly and gives it back once that is granted: the listener grants it only when no process has renewed the claim in its live window.
  Each give-back names the number that the listener gave this process with the claim, and a give-back without an answer goes once more before the session asks for that role again (`createRoleHandBacks` in `packages/envoy-client/ARCHITECTURE.md`).
  The numbers are in memory, one for each role and session id, so a role that a `/clear` moves along leaves nothing owed to the next session id.

- A role whose request got no answer goes on the same list with a time, `until`, since the listener may have granted it, or may still get the request (`roleClaimMayLand`).
  Each heartbeat and the next process give it back until that time, whatever the listener answered before, and it leaves the list earlier only where the session gets the role by another request, or where the listener leaves the role under the older session id to the process that has that id now.
  It is no role that the session had, so no answer and no notice names it as the older one, and no process returns to it.

- A role is lost only where another session holds it: a heartbeat or a start then drops the role with its record and tells the agent once which session that is (`loseRole`).
  A refusal that names the session itself is no loss.
  A refusal that names no holder is a loss at once, since the listener hides that session from a lookup too.
  On any other refusal the process asks the listener who holds the role (`claimHeldRole`) and goes by that answer, since the role can have moved since the refusal.
  So it is no loss where the agent's own tool has taken the role back in between.
  This session made the claim, under an id from before a `/clear`, where the claim carries the client instance id of this process, or at a start that of the process that wrote the record.
  A claim that carries no client instance id is another session's.
  The claim does not say which process has the older id now, since another terminal can have resumed that session.
  So the process asks for the role once more with the older id as its predecessor, and the listener decides by the registration of that id (`roleSupersessionVerdict` in `packages/envoy/cmd/listener/role_holder.go`).
  Where the listener grants that, the role moves to the present id and is free at no moment.
  Where another process has the older id registered, the listener refuses, and the claim, that registration and the role record of the older id stay as they are.
  The role is then lost like any other, except one that is still to move from a session that a note names as the one before, for which the server waits.
  Where the listener leaves one of these requests without an answer, nothing is decided, and the next heartbeat asks again.
  A heartbeat first moves a role that is still to move from the older session id, and only then checks the role that it holds.

- On Codex each thread has a plugin server of its own, and only one of them serves the Codex process at a time.
  After a `/new` or `/resume` the server of the older thread can end before it has moved the role, or still be registered while the next server asks for it.
  So the hook that records the move also notes at the new thread which one the process left (`leftSessionFile`), and a server that starts in the new thread moves the role from there (`leftSession`).
  Where another process still has the older session registered, the role stays with it, and the server asks again at each heartbeat (`awaitsRole`) until that registration ends or expires.
  Until then the session counts as having no role, and the claim, the registration and the role record of the older session stay as they are.
  After `ROLE_CLAIM_WAIT_MS`, which is longer than a killed process keeps its registration or counts as live on the native path, the older session runs on elsewhere, so the agent is told once who has the role, and told again only if the role comes after all.
  Where the person moves on to a third thread while the role is still with the older session, the wait goes on there, and the time until the agent is told starts again.
  For that the server follows the notes from thread to thread up to the first one that has a role record or a noted request for a role (`threadsLeft`), whether it moved on itself or started in the third thread.
  In the older thread itself, that thread's own role record decides.
  Where the session has no role after that, the server goes on with the thread before it, at a start and at a heartbeat.
  The wait ends where the session takes another role, and where the older session no longer has that role.
  A note goes once the move of the role to its thread is settled, so a server that starts after a stop waits on.
  The native path waits in the same way, since there too only the server's own claim moves the role after a `/resume` and to a server that starts in the new thread.
  There a refusal that names no holder decides nothing, and the wait goes on.
  While the server waits for a role (`awaitsRole`), the transport does not tell the agent that another session holds it, and the server itself tells how the wait ends.
  In Claude Code another process with the older session is another terminal, so a session that a `/resume` opened asks once.

- In Claude Code the hook notes the session before a `/clear`, and only there, before it names the new session to the plugin server.
  A process can die between the two, and the next one can start in the new session, in the older one, or in another Claude Code.
  Each finds the note at the new session, so it waits for the role as on Codex and takes along the cards that the agent is owed.
  On the native path it also saves which sessions the new one replaces before it asks for a token, since Envoy moves the unread mail only for a session that is named there.
  The note goes only after that record is saved, since until then nothing else says where the mail is.
  Where the plugin hears that the person resumed a session, an older note at that session does not count, and the hook removes each note that names it (`forgetNotesOf`): the person is back in it, so its mail stays there.

- A claim that the listener took up before the `/clear` can register the older id again after it.
  That registration carries no client instance id, so the listener also grants the role to the process that starts after a kill.
  A process that takes the role from an older id, or gives back its own claim under one, ends that registration too.
  The listener keeps a registration that carries another process's client instance id, so a terminal that has resumed the older session loses nothing.

- A role that Legion gave stays: `claimLegionRole` notes the role for its `ChannelSession`, and `envoy_role_set` refuses another role there and sends nothing.
  A process whose Legion claim has not begun refuses nothing, since no file says who gave a role.

- The shared host-record coordinator decides whether relay mail is handled; storage adapters only read, append and confirm.
  A Claude conversation receipt identifies a complete eligible transcript row, not a queued input or a mod response.
  A message is handled once a request of Claude Code has carried it and its row is on disk.
  While the process lives, the mod reports that request, and no row of the message counts before it (`carriedEnd` in `src/claude-record-delivery.ts`).
  A retry has the message ID of the first send, so the row of its card is never the row that the first send waits for (`observeEnds` in `src/mod-session.ts`).
  Local confirmation syncs the row; a pod asks its launcher to save it and reads the exact bytes back from the session database.
  The completion record is confirmed separately before the relay receives `done`.
  A step that ends at once without a piece sent no request, so the rows it began with go on waiting (`stepBegins` in `hooks/mod-writer.ts`).

- Where a turn of Claude Code ends by itself and a message still waits, one prompt quotes it and starts a turn (`pointAtUnread`).
  A row that Claude Code answers while a turn ends waits for that prompt with the others (`ending`).
  No second prompt quotes it where that turn fails too: its row stands in the conversation, so whatever request comes next reads it.
  A prompt that starts no turn is sent again, but at most four prompts in all quote one message (`WAKES_MAX`), and one that comes after its messages were read goes in without their words (`isNeeded`).
  A message whose row Claude Code still refuses then goes back to Envoy, which sends it again (`rows-given-back`), so an idle session keeps no message that nothing shows.
  On the native path a status line goes back too.
  A card that Envoy no longer keeps does not go back: the mod writes it for the next prompt (`isOpen`).
  A quoted message whose row is gone is not called withdrawn: the quote can stand (`mayStand`).
  A message that came during a turn, before the model's answer, counts only at a step after that answer (`awaitsAnswer` in `hooks/mod-writer.ts`), since an Escape before it can take the row out.
  At the turn's end it counts only where its row stands above the turn's last answer (`placeOf`).
  A step can count a row that its request did not have, so the end of an answered turn checks each counted row the same way, and the prompt of that end quotes each that still waits (`checkCounted`).
  The same holds for a row that the mod writes again in a turn, which then stands below that turn's prompt (`writeHeld`).
  It holds too for a row that is written between two turns, while a prompt of the plugin waits in Claude Code's queue (`isBelowPrompt`).
  A turn that ends without an answer leaves such a message open: the next request carries its row where that stands, and the mod writes it again where it is gone.
  After an Escape the mod asks for a row twice more, as the next prompt enters and as its first step begins (`standingLeft`), since the row can stand until that prompt continues above it.
  A lookup that fails decides nothing: the mod asks again at the next of these points, and at the end of a turn whose request had the row, so no prompt quotes what the model has read (`askOnceMore`).
  A line with a record starts no turn, so it ends as it stands in an idle session or at a turn's end, but after an Escape only with a request that finds it (`pointAtUnread`).
  Without records, a row that stands after an Escape ends there only where it stands above the turn's answer; each other one ends with the next request.
  Where a Stop comes before a message has counted that was there when a step began, a request may have carried it: the mod lets go of a person's message (`rows-let-go`), and its person hears that the outcome is not known.
  It does the same, once the save ends, with a held message whose line Claude Code still saves as the Stop comes (`isStopped` in `hooks/mod-writer.ts`).
  Once a Stop has ended a message with a record, no later write of it has its words, however late Claude Code drops its prompt or refuses its row (`attributeRow` in `src/mod-session.ts` asks `mayWrite`).
  The mod asks only once each line before it is written, and again where another line got in front meanwhile (`writeAttributed` in `hooks/mod-writer.ts`).
  The question holds no other line back, since its answer can wait for a Stop that has a line of its own to write.

- After a restart, a message's row counts only where the resumed conversation still has it (`claudeConversation` in `src/claude-conversation.ts`): on the chain of parents from the newest row, or, for a note, beside that chain and below a model answer in it, since Claude Code sends such a note too.
  A takeover also counts a row that has a model answer below it on its own branch, since a request carried that row.
  Every reader asks `writtenRow` in `src/claude-rows.ts` who wrote a row and what its words are, and it goes by the writer that Claude Code names.
  A row that names no plugin as its writer and begins like the output of a command is a person's message only where a saved UUID and the message's words name it.
  Claude Code 2.1.358 stores a plugin's note once when it takes it, with its words as `heldContent`, and once more with the request that carries it: only the second line counts, since the agent has not seen the first.
  After a restart, a message whose first line the conversation has is not written again: Claude Code sends that line with its next request.
  That second line can follow the prompt that quotes the note, so `quotedNotes` in `src/claude-host-records.ts` looks both ways.
  A Retry of a message whose line Claude Code keeps back waits for that line, since it gets none of its own.
  Where a model answer follows and no request carried the line, the message goes back to Envoy, and its next copy is written anew.

- No step waits between the last check for a Stop and the launch of a command, so no Stop falls between them.
  Two terminals that resume one conversation after a kill share its record file, and look for an earlier start and save their own under one lock of it, so one of them runs a saved command.
  The one that finds the start of the other there reads the records again, and ends the command with its result where that is saved by then.
  The saved start names the process that runs the command: the plugin's server, which gets the result (`src/command-starters.ts`).
  While that process lives, the other terminal gives each copy back to Envoy, logs why once and tells nobody anything, so the person hears only the result.
  Once it has ended, the other terminal reads the records once more, since the result can have come just before the end, and answers a start that still has none as not known.
  A start is answered as not known at once where it names no process, the reader's own process, or one that cannot be read or that this machine does not have.
  Where the first terminal lives on and never saves a result, the person hears nothing from the other one until the first one ends.
  Between the record of a started command and that check, the server also marks the command `started` in the turns file, the one entry by which a release without these records sees that it was started, so a return to it does not show the command as a card.
  A command runs on when its session is left, so all deliveries of one process share the commands that it runs: one that comes again waits for its own result, and only a command that no process runs any more is answered as not known.
  A message that a dead process or silent records kept from Claude Code for a minute after its take is late, by the host's saved time of the take.
  Late words show as a card; a late command does not run.
  If its record is still `queued`, its person is told that it did not run and can be sent as a new message.
  If `started` may have been saved, the person is told that its result is not known, under a key that is saved before the first try.
  Time spent only behind a running turn does not count, also not for a server that starts again.
  The turns file names each such `started` mark in `host_records`, so a later takeover does not read it as something that release wrote, and this build decides nothing by it.
  One record holds the relay's position and every follow time, so a crash cannot save one without the other.

- Of the cards that wait for a request, the newest eight keep their frames open (`OPEN_CARDS_MAX` in `src/open-cards.ts`), since an edge listener leaves a session 16 frames unanswered and a person's message needs one of them.
  The text of an older one is saved in an `owed` record before its frame is answered, and the card stays unhandled.
  The native path does the same, since its library gives a session 16 messages at a time, and its mail host saves that record (`oweCard` in `packages/envoy-client/src/host/session-mail-host.ts`).
  After a move back to the relay, a card whose copy waits for the native path's end counts among the eight.
  A start shows the saved cards first, in their order.
  A `/clear` takes them into the new session: its record holds them before the old one lets them go, so a kill between the two can show a card twice and loses none.
  At a `/resume` they stay with their session, and each try to show one compares its session with the one that runs, so a try that a switch overtakes shows nothing.
  A card whose Stop told its person that the outcome is not known ends there, so no later start and no other session shows it.
  Before the mod writes a person's message, in their own words or as a card, it asks the server (`attributeRow` in `src/mod-session.ts`).
  The server answers `ended` where the save before the write comes late, or where a Stop has ended the card, and the mod then forgets the message.
  A late message comes again as a card; one that a Stop ended does not.
  Another agent's card asks nothing, so it is written again after a Stop.

- A new server does not know the writes of the server before it, so it refuses each, and it sends their messages again.
  While a write waits for its question, the mod answers such a copy at once: a copy that waited there would hold up the session's other mail, and a write that Claude Code never answers would hold the message for good.
  The write that hears the refusal acts on the copy, where one has come by then (`writeAttributed` and `attributeLine` in `hooks/mod-writer.ts`).
  A line asks again under the copy's token and keeps its words, but only where the copy is a person's message too: behind a card the line loses them, and the mod writes them as a note.
  In an idle session the copy waits behind the first one's prompt, so that line loses its words too, and they come as a new prompt.
  A person's message that has no row yet enters the running turn as a new prompt (`goesAnew`).
  Where no turn runs it goes back to Envoy, and after an Escape it waits for the person's next prompt.
  A message that had a row is written again as that row, since its server follows the first row that it heard of.
  `tests/mod-writer-server-orders.test.ts` plays every order of up to three or four events after such a change of servers, and its titles name the faults that it leaves out.

- An abort during the start, or the launcher's answer that another process has the session, closes the session's records at once; otherwise only `shutdown` closes them after the start, once it has given the last saves their time.
  The last saves and that close share one limit, `SHUTDOWN_SETTLE_MS`: a store step that still runs has that long to finish, whoever called the store, and no step starts after it.
  On Codex the saves have 1.5 s (`savesAtStopMs`), because Codex kills a server only 2 s after its SIGTERM; a delivery that is still under way has the shorter limit there too, since it can wait for Dispatch or for a run.
  A record that such a delivery has already handed to the store, and that waits there behind a slower save, counts as a save.
  Codex's rollout files then have `SHUTDOWN_SETTLE_MS` to close, since that close waits behind a read or sync that may never return.
  A change of the followed topics that still waits for an earlier save is handed over as the process leaves the session, and at a stop before the session counts as stopping (`leave` of the delivery ledger), since no save begins after that.
  So `shutdown` waits for the last save of the running session and of each one that the process left (`replayWriters` in `src/envoy-channel-server.ts`): within that limit where they have host records, and with no limit where they have none.
  On the native path the plugin keeps each change of the followed topics until the records have it, and at a stop it saves what is left once the store calls under way have ended (`saveFollows` in `src/native-channel.ts`).
  Where the limit passes first, the tool's answer says that the change is not saved, the log names the session, and its next start follows the topics saved before.
  A session that is opened again while such a save still runs goes on from what that save holds: without host records it keeps its writer, and with them its new writer waits behind the old one.
  So no older save lands after a newer one.
  A shutdown waits for no conversation row, since nobody may write it any more: the next start finds a row that came later, and shows the message again where none came.
  A store that has read its records never makes their directory again, so a late look brings no removed directory back.

- Claude's host-record file and transcript retain their original session binding across a restart.
  A session keeps host records only when it is served under its transcript's ID, since they find a message's row by that ID.
  A keeper receipt also names the launch generation and opening, so a replaced process cannot confirm a new process's writes.
  The launcher never takes a replaced process back, so its first `stale-owner` answer ends this process's Envoy traffic for good, while a store that is only unavailable is asked again without end.
  That end answers no open message `done`, and it leaves the registration, the consumer and the role, since they belong to the replacement.
  Only the log says so, since that process goes with its pod.
  The agent is told that its records do not answer only once that costs it something:
  after a message, or a start that cannot open the records, has waited more than a minute.
  A store that leaves a call open counts like one that refuses it, also while the records open, since a lock that another process keeps and a sync that hangs give no answer at all.
  That line goes round the records, since they are what fails.
  A pod's keeper pads the host-record file with bare newlines (`packages/daemon/ARCHITECTURE.md`), so each reader of that file skips an empty line.
  A record file that is missing, or holds no whole record, where a record was before is unavailable until an explicit whole-history recovery succeeds;
  a failed read is never evidence of absence.
  Only a host with a record writes marks on a card.
  So the takeover of a session without a record saves that the record was lost (`recordLostAt`) where its history has such a card of its own from the last 72 hours.
  A fork is a session of its own, and Claude Code writes what it inherits only with its first prompt, after the start read the history.
  So a card row that is older than the session's first record counts by the identity it prints, and a later one only by this session's marks.
  A person can paste or quote a card, so a row that Claude Code marks as a person's own words is no card:
  words typed in a terminal, and a post that an idle terminal took as a prompt.
  For other rows, an earlier release lists in `turns/<session>.json` which post each row holds, and the takeover saves each entry as a `person-row` record, so such a row is no card at a later start either.
  That list also names the plugin's own card of a post, which stays a card.
  It prints the ID of its post, and a pasted card cannot, since it is older than the post that holds it.
  A post that is nothing but a pasted card still counts as that card where the list does not name its row and it came through the pod's bridge or into a running turn.
  The list keeps the newest 1,000 rows, and it goes with a disk that is not kept.

- What an earlier release saved names less than today's records do.
  An attribution without words matches by its UUID alone, and an attempt without an event by its message.
  An attempt in the old list names no mode, so it is imported as an Aside and as a Steer, and a managed Codex handoff that needs one of the two takes the Steer.
  A Codex run is imported even where no row shows it, since Codex can still write that row, and a run that is no longer in the old bounded list of attempts counts as the first attempt.

- A person's message enters a running turn of a terminal session as a prompt from Claude Code 2.1.333 on, and before that, or where Claude Code drops that prompt, as a note that the mod appends.
  Claude Code runs none of the mod's own hooks for a note, so the host saves the attempt before the write, and the row's UUID after it, before the message counts as handed over.
  A prompt that enters a turn, an idle prompt and a composer prompt do pass the mod's `session.append` hook, so their UUID is saved before the row.
  From 2.1.326 on, the note starts with a line that says that the user wrote it (`personRow`), which each reader of the row takes off again.
  Another hook can drop such a prompt or change its words, and then no row carries the person's message.
  Claude Code keeps the line of a prompt that a hook refuses, so the mod refuses none: where the words may not go in, a sentence stands in their place (`withText` in `hooks/mod.ts`).
  A Send through the composer is answered as refused only where its line has no words of the person (`isOver` in `hooks/mod.ts`).
  The line of a typed prompt is never taken for that Send's (`claimAppended`).
  Where the mod cannot tell the two apart or gives no answer after Enter, the person hears that the outcome is not known (`ComposerSendUnsure` in `src/mod-session.ts`).
  Where a crash or a failed append leaves a note without its saved UUID, the host looks for its row before it hands the message over again.
  The row must be the plugin's own note with the saved digest of the words and no card mark, no older than its own save and no newer than the save of the next note, and no other message may hold it.
  The host saves the UUID of the row that it finds, so no other message with the same words takes that row.
  A prompt that quotes the note again labels it with its message and its attempt, and that label decides whose row it is.
  A label from before the attempt was printed names only the message, and then the time decides between that message's attempts.
  Without a label the time alone decides: the mod saves, writes and saves again for one note before it starts the next, so of equal words the first open row belongs to the first open attempt.
  For the same reason, a row written in the millisecond of an attempt belongs to that attempt and not to the one before it.
  After a failed append or an unanswered request the row can still come, since Claude Code stores a row a moment after it makes it and the mod can still hold the request, so the host waits for the row first.
  A Stop takes back a note that is not written yet, and the mod then never writes it.
  A Stop waits for none of these saves, so the mod counts a written note as unread before the host has saved its UUID.
  Where a withdrawal is saved too late for the Stop's answer, the records keep what the person was told: that the outcome is not known.
  A message that comes again is judged by its row first, and only one without a row by what Dispatch shows of a Stop.
  Where Dispatch does not answer that read, or in Codex the accept, or refuses the session's sign-in, the message goes back, and the log gets one line for each session and cause (`returnsLog` in pi-shared's `src/stop-told.ts`).
  If Dispatch accepted a command before a crash but no start was saved, the session recovers its authoritative words into the command path, at the terminal and bridge alike.
  It starts once within the minute, and is answered as not sent after it; a saved start never runs again.
  Authoritative words recovered from Dispatch can turn an ordinary message into a command, so they pass the same command decision before any queued record is written.

- One place holds a person's message at each moment, and a Stop asks each place that can: the plugin's own queues, the mod or the bridge, and never Envoy.
  Its answer passes through the records last, so no place can name a message as withdrawn that the records do not hold as withdrawn.
  Dispatch marks the newest attempt that it made before the Stop, so the answer names a message only where the attempt taken back is that one and the session shows no copy of it.
  A Retry made after that Stop does not change which earlier attempt the answer can name.
  In a pod, the first copy of a message has an input UUID on record before it is sent, also as a card, and each later copy of the same words names it.
  Corrected words are a message of their own, with an input UUID of their own.
  So the bridge knows the copies as one message: a later one takes the place of one that still waits there or that Claude Code has not confirmed yet, and is refused once Claude Code confirmed one.
  A Stop calls no message withdrawn that Claude Code has or can have had.
  Where an earlier copy is on record and its row is missing, that copy can have run, so a Stop of the later copy says that the outcome is not known.
  Only a bridge that still knows the earlier copy can say that it did not run; a terminal session has the record alone.
  The host itself tells the person of each attempt that the Stop took back and Dispatch does not mark, once the records hold the withdrawal; what became of another attempt of the message changes nothing in that.
  A person's message that has its line, and that no request has carried yet, is one that Claude Code has, as the person's turn or as a card: the person is told that its outcome is not known.
  So is one whose line has a saved name and is not on disk yet, since Claude Code writes its lines a moment later.
  That holds for each attempt by itself, and also where Claude Code refuses the Stop's note.
  The same is told of a person's card that is on its way to Claude Code as the Stop begins (`isHandedCard` in `src/claude-record-delivery.ts`), and the mod, which asks before it writes, does not write that card after the Stop.
  The Stop's answer does not wait for a card.

- A Codex conversation receipt identifies a complete row of one of the thread's rollouts.
  The return of `codex queue` means only that Codex stored the input, and the hook's output only that the hook wrote it.
  Going back starts another rollout under the same thread ID, and a fork's rollout names its source in `history_base`.
  The thread's records belong to one journal over all of its rollouts, so going back does not change it, while each row names the rollout that holds it.
  A hook's context labels a person's words with their message and attempt.
  Where the hook's own record of that context is lost, or names no identity because an earlier release put the message in the inbox, the label says which accepted attempt was shown.
  Where that record is lost, each label at the start of a paragraph counts if the session accepted the attempt that it names: no message of a hook that gave Codex several shows again, and one whose exact label another message quotes counts as shown.
  A label without an attempt, which an earlier release wrote, stands for the latest attempt accepted before the row.
  The reader takes each rollout of the thread whole, and each rollout of another thread only up to the point that names it, so a message that the source got after the fork still reaches the fork.
  A missing or unreadable rollout behind the thread makes its records unavailable, never empty, and so does the loss of a row that the records name.
  Outside a pod, a fork waits a minute at most for a source that it cannot read (`src/codex/codex-source-reads.ts`).
  Sources that it has not read yet share that minute, and one that it read before gets a minute of its own.
  A source that was read, but not what lies behind it, counts as read, and each session has its own minute.
  The fork then goes on without that source and the recorded rows behind it, the log names it, and a message in it can show a second time.
  A rollout of the thread, or of an older thread of the session, that is there only in Codex's compressed form counts as unreadable, since a row that no record names would otherwise show again.
  Codex names a new session's rollout before the file exists, so a missing file at that path alone does not make the records unavailable.
  When a fork's records open, one look at its rollouts is enough, since Codex queues the SessionStart hook only once the fork's own rollout holds [its history or the reference to it](https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/core/src/session/session.rs#L2162-L2179), and no hook of the fork runs before that one.
  Codex writes on in a rollout that is archived or deleted while its session runs, so the transcript follower leaves its file only for a newer one.
  The reader keeps each rollout open and knows it by its inode, so it still reads one that is archived or deleted while the session runs.
  Opening a session's records again uses the store of the first opening, since only that store still holds a rollout that was deleted meanwhile.

- A rollout that holds a broken row, or whose last read failed, is read again from its first byte, since its end does not show whether an earlier row was put right.
  So is one that changed but did not grow, since a person can put its first row right in place.
  A broken row of the rollout that the thread writes is passed over, so a message that stands only there counts as not shown.
  A broken row in the part of an older rollout that a later one goes on from makes the thread's records unavailable.
  Outside a pod, the minute that a fork waits for a source counts for it too.
  A broken first row ends the search for older rollouts at once, since only that row names the one before.
  The rows behind it are then not missed, but a rollout of the session's own threads that lost a recorded row still holds the mail.
  Only a file that is still at a path can confirm a row.
  A row of any other file counts as absent: its message stays open, and the messages after it go on.
  The session looks for that row until the file is back at a path, and the message is then settled without a second showing (`find` in `src/claude-record-delivery.ts`).
  The pause between two looks for one message doubles from 250 ms to at most 30 seconds, and so does the pause of a copy that Envoy sends again (`retryPauseMs` in `packages/envoy-client/src/host/record-delivery.ts`).
  A file at its path that cannot be read, or a folder that cannot be listed, is an outage of the records instead, and every message waits until it ends.

- `src/codex/codex-whereabouts.ts` alone answers where a message stands now, from the records, a managed role's handoffs, the inbox, the notes of its hooks, Codex's queue and the rollouts.
  It reads the rollouts last, since a message moves from a waiting place to a row and never back.
  Nothing goes to Codex before it has answered, and a place that cannot be read holds the message.
  After a minute of that, the session whose message waits gets one status line with the reason.
  That session alone hears of the end, also where a person has left it (`outageOf` in `src/codex/codex-server.ts`).
  A message that goes back to Envoy while such a place cannot be read ends no outage: the place is read on until it answers (`watchUnread` in `src/codex/codex-takes.ts`).
  A message that waits for such a place, for Codex or for the server's own next look lets later mail pass after about ten seconds at the longest.
  `codex queue` tells nobody the client ID of the entry that it makes, so the server knows that entry by its words and the time in its ID.
  An entry whose ID tells no time counts by its words for a card alone, since a card carries marks and a person can have typed the same words.
  A session that goes on after `/new` or `/resume` outside a pod asks the same about each session that it left in the last 72 hours, but only about what that session had when it was left: what it showed, or what Codex already held for it, does not show in the new one.
  It asks only about mail that came to it by the move: what the plugin handed on, mail to the session that was left, and the mail of the role that this session held then (`src/came-by-move.ts`).
  Envoy's own notices in place of such mail are asked about too.
  A notice that stands for no message has no identity, so it names the session that it is about, and the move decides for it as for the mail: with a role it goes to the next session, and without one it waits in its own session's inbox until a person is back there (`place` and `decide` in `src/codex/codex-delivery.ts`).
  A server that starts for that session drops it, as it does everything that waits there.
  The mail of a role that it claims by itself later is its own.
  Mail that is its own from the start, such as a post on a topic that both sessions follow, shows in each of them.
  A session before that cannot be read holds the new one's mail for a minute at most, and the log names it.
  An older thread of a pod's own session has no such limit, since its messages are this session's own.
  Only a rollout of such a thread that is damaged from its first row, or whose first row names a history that nothing can go on from, does not hold the session: it goes on without what lies behind that rollout, and the log names it.

- A status line waits for the next prompt or tool call of its thread, whichever comes first (`hooks/codex-prompt-hook.ts`, `hooks/codex-tool-hook.ts`).
  A hook that is killed before its output gives it back: the next hook finds the note of a process that has ended, and shows the line (`returnLostLines` in `src/codex/codex-inbox.ts`).
  Where an outage of the records, or of a place, is over by then, the line is dropped, and its end with it if the session has read no other line about it (`dropWhereOver`).
  The one about a damaged record file says to repair or remove it, and what a removal loses (`damaged` in `packages/envoy-client/src/host/records.ts`).
  A whole file of another session, or one with a record that only a newer release can read, gets no such advice.
  A line names its session and its outage, by the time at which that began, so a hook and a later visit know which lines belong together (`StatusLine` in `packages/envoy-client/src/host/records-outage.ts`).
  A new line about the records takes the place of one that no hook has shown, and once the records answer that one goes away, so nobody reads advice about a file that was put right (`placeStatusLine` in `src/codex/codex-delivery.ts`).
  Both lines about the listener wait and show together.
  The end of an outage of the records, or of a place, is told only where a hook took a line about the same outage (`hasReadOutage` in `src/codex/codex-inbox.ts`).
  A line that waited while its session was left goes before the next prompt there can show it, except the end of an outage that the session has read about, and what is still true is told again (`discardStatusLines` in `src/codex/codex-inbox.ts`, `sessionChanged` in `packages/envoy-client/src/host/records-outage.ts`).
  The server reads a move from two files, each at its own time, so a line goes to the inbox of the session that it is about and not of the thread that runs, and it replaces a line of that inbox alone.
  That is the session at the moment when the line is told, also where the line then waits behind a message (`status` in `src/envoy-channel-server.ts`).

- A person's words carry no mark in a Codex rollout, so the server records each `codex queue` run of them before the run starts.
  A run without Codex's own answer that it stored nothing counts as one that Codex can hold.
  All tries to save a run share one ID, and each looks for the record first, so a save whose answer was lost leaves no second run that a refusal does not close.
  The saves of a person's attempt, its refusal and its row for Claude Code follow the same rule.
  The completion itself names the run that its row used, so a crash cannot save one without the other.
  Codex writes an input's client ID in a row of its own, after the input, and gives words typed at its terminal an ID that is no UUIDv7.
  It takes its queue in order, so an input without a client ID belongs to the oldest open run of its words.
  A person can paste or quote a card, so words typed at the terminal are no card, and after a person's words in a hook context only a card's own mark counts.
  The record that a hook kept of its context settles which parts of it are cards, also in a fork's copy: the fork reads the record in the inbox of the thread that the hook ran in.
  A queued post is no card either: a run names its message, and only the plugin's own card of that message prints the message's ID.
  The takeover reads an earlier release's runs before it reads the cards.
  A Codex delivery holds its place from the call that hands it over, so the next message does not wait for its row, and the cards of one turn share a hook.
  What Codex's own queue is given is on record first, in every kind of session, so a server that starts later looks for it there before it gives the message again.
  A Retry waits for its first attempt in the same way, also in the server that gave it:
  the first attempt's line answers for both, and the Retry goes to Codex only once Codex has the first no more and wrote no line of it.
  In a pod, a `/new` can stop the older thread's delivery between the record of a hand-over and its `codex queue` run.
  The process keeps what it knows of its own runs over the change of threads, so the new thread gets such a message at once, and waits for a run that has started (`codexAdds` in `src/codex/codex-takes.ts`).
  It does not hand on that a run has ended well, since Codex can have such a message out of its queue before it writes a line of it.
  A message that finds the turn over, by its own look at the transcript or while it is prepared, first hands Codex what waited in that turn, so no message goes before an earlier one.
  After a move to another session, a sweep that finds the role not known puts a message that it took back in its inbox, and a later sweep decides again.

- A hook takes at most `HOOK_CONTEXT_MAX_BYTES` of cards, since Codex cuts the middle out of a longer context, and no row then shows a message that was cut.
  Before a hook takes a card, it notes its own process, the Codex process that runs it, the turn and the `tool_use_id`.
  Its last act, after its whole output, is a note that it finished.
  If it cannot save that note, it exits with 1, and Codex drops the output.
  A card that has no row stays with a hook that still runs, however long that takes; later mail passes it.
  It goes back at once when the hook ended without the second note, since Codex takes a hook's output only after exit code 0.
  After a finished hook it goes back once that Codex process has ended or has left the thread, or once that same turn has ended and the `tool_use_id` stands in a call row of the rollout.
  With a shared app server the note also names the load of the thread, since such a server ends a load and not a process.
  A turn that a move or a kill left open has ended too, once the thread has begun another turn, also in a later rollout.
  In code mode a tool inside a script stands in no call row and can outlive its turn, so there the card goes back once the turn has ended and the note is ten minutes old, which is Codex's default limit for a hook.
  A server that starts again leaves such a card with its hook too: the card that comes again waits for that take, and does not enter the inbox a second time.
  The notes of a take go once the message has its row, or once it goes back.
  A take that cannot be looked up keeps its notes for a later look, and holds back no other message (`clearShown` in `src/codex/codex-takes.ts`).
  A message that goes back from a hook, or that Codex's queue no longer holds and no row shows, says in its last line that it may be a repeat (`mayBeRepeat` in `src/codex/codex-inbox.ts`).
  A text that a session has saved keeps the words of the release that wrote it, so each reader of saved texts looks for every line of `REPEAT_LINES` in `packages/envoy-client/src/host/identity.ts`, and a new wording keeps the earlier ones there.
  A managed worker's message that Codex never admitted comes again without that line, since the handoff journal says that no turn had it.
  One that was taken unread out of an older thread's queue says so only where the last line of the copy there did, since a message can quote that line, and one that comes from the session before by a move never does, since that is another conversation.
  One case can still show a card twice: in code mode, another plugin's hook on the same tool that has a limit of more than ten minutes and still runs after that time.

- A person's message that Dispatch accepted just before Codex's server died, with no `codex queue` run on record, comes after the restart once, as a card and not as the person's prompt; a managed role keeps the accepted request, so there it comes as the prompt.

- File-backed records use an OS advisory lock on a stable sidecar inode.
  The lock protects short read, repair, append and sync operations, and ends with its process.
  It is not a claim over delivery: no lock is held while a harness takes a message.
  A new sidecar is empty, and every reader takes an empty sidecar as a missing one, so taking the lock syncs neither the new sidecar nor its directory.
  The sidecar holds a mark once the records are set up.
  A new mark is written only after the record data and its directory entry are synced.
  When the write or sync of a new mark fails, the store empties the sidecar again, and a start that finds it empty writes and syncs the mark anew; a mark that was already there stays.
  When the sidecar cannot be emptied, the error names both failures.
  A process that dies after it writes the mark and before its sync returns leaves the mark, and the next start trusts it.

- `src/kept-file.ts` reads every small file that says something about one message: an earlier release's lists and take markers, an inbox item, a hook's notes, a queue run, and the whole words of a long card.
  A missing file says nothing.
  A damaged file never becomes readable again, so it counts as missing, and the log names it once.
  Any other failure means that the answer is not known, so the caller waits or opens the records again: a file counted as empty there would show a handled message a second time, or hide a new one for good.

- An earlier release's delivery list names each card by its event ID, and the takeover gives the card of that ID in the transcript the dedupe key from the list.
  So an event that comes again under another envelope counts as handled.
  On Claude Code, each later start also takes in the cards of the conversation that the record lacks, since an earlier release can have run in between, and it writes nothing where there are none.
  A card whose record says that a Stop took it back, or that its outcome is not known, keeps that record, though its row stands in the conversation.
  Where a key hides a message only for 72 hours, they count from the time of the card's line, as for every other card.
  In a Codex fork, the takeover also reads the `codex queue` runs of each thread that the fork comes from, since their queued posts stand in the fork's history too.

- The Codex bridge registers and readies the daemon claim with the thread ID and transcript path returned by the native app server before accepting the first task.
  The role server compares Codex's per-call `_meta.threadId` with the bridge marker and binds the daemon's claim to that thread, boot token and launch generation.
  The role process keeps the issued secret in the bridge's private temporary directory before requesting readiness.
  The worker's Unix account defines the file access boundary.
  The role process publishes its receipt after the daemon accepts readiness, and Codex Envoy waits for the receipt under a deadline while its ordinary tools remain available.
  Its role claim then follows the rule of every Legion claim (`packages/pi-shared/ARCHITECTURE.md`), so an Envoy outage that outlasts that deadline does not end it.
  A Claude Code pane and a Codex thread claim through one function (`src/legion-role-claim.ts`), which keeps asking for a role that an earlier process of the same session still holds and gives up where another session holds it.
  A thread that ends or is left while its claim waits makes no further try, and a role that the listener grants it after that is given back.
  A thread that is resumed under the same id attaches its role again where the earlier claim did not land.
  Where it is resumed before that claim has ended, it waits for the end, and claims once more if the thread has no role then.
  The role server prepares a working copy through the runtime's Legion executable using the branch of the authenticated claim's active task and the runtime's issue workspace.
  The fixed command and its subprocesses run under the native filesystem restrictions that protect the worker's claim and model credentials.
  Handoff snapshots the authenticated task's working copy and checks the pushed commit through the same launcher.
  Update readiness uses that launcher to read the pushed head with Jujutsu's `--ignore-working-copy` option.
  Remote Git operations use the authorized repository from the launch and a private, read-only configuration.
  Local working copies use the retained checkout.

- Two private files say which session a Codex process serves: the session record moves the transcript and the inbox, and the session handoff moves the registration, the followed topics and the role.
  One function writes both, and the record comes first (`src/codex/codex-served-session.ts`).
  So after a kill between the two, nothing more goes to the session that was left, and its mail goes back or waits until the next prompt or start ends the move.
  In the other order, copies for the new session could show there while the server still queued the same messages for the older one.
  A side question that comes between the two waits and holds up no other message; after 20 seconds, the limit of the start hook, its asker reads that it was not sent.

- The role records a wait declaration in the private native thread journal before calling the daemon.
  If the reply is lost, the lifecycle can reconcile an exact standing wait from the daemon.
  Receipts remain pending when the standing wait cannot identify their declaration.
  A PostToolUse take reserves its inbox receipt before moving the item.
  The inbox settles the take, and confirms the receipt, once the parent rollout shows the message.
  The lifecycle never gives a take back, because it does not look for that row.
  The relay receives `done` only after the shared coordinator has also recorded the conversation row.
  Failed writes return items to the inbox, and startup preserves unresolved handoffs owned by the same parent across Envoy and lifecycle restarts.

- Before accepting a person's managed message, Envoy retains the exact keyed Dispatch request and any known wait target in the private parent-thread journal.
  After restart, the same authenticated session can use Dispatch's retained response, after checking the accepted message, attempt, and session.
  While Dispatch does not answer that request, refuses the session's sign-in or has a server error, the message stays open and the request goes again under the same key.
  No such try counts as a failed delivery: the third counted one would put a notice with a summary in place of the person's words.
  If Dispatch answers that request only with "already accepted", the message comes as a card, once.
  Nobody was shown it, and more tries would end in a notice with its summary.
  A kept handoff serves only the attempt and the words that it was made for, under whichever event or mode that attempt comes back.
  One without an attempt, which an earlier release stored, serves only its own event.
  So a Retry of a taken message, which Dispatch refuses, comes as a card of its own.
  A message that comes back as a card finds its kept handoff by the card's own identity, also where the card shows its payload as text.
  A restarted server submits a kept handoff only once its host records are open, because the run that they record is what later says whose words the conversation shows.
  The inbox's `sent/` names each such run with the message's identity too, so a start that lost the record file rebuilds the runs from there.
  Before inbox staging, Envoy transfers the accepted body, its attempt and its wait target to one native client ID, which a server take keeps across fallback and restart.
  A handoff that an earlier release stored has no attempt, so its label then has none either.
  Receipt setup finishes before the queue attempt becomes durable.

- Envoy opens the journal on several connections from one thread, so a write transaction there never gives up the thread before it ends: a second one would block the thread that has to commit the first.
  A queue attempt gives up the thread once before each try for the journal's lock and then checks the queue, so a queue that closed before the last check stops the attempt.
  From the last check to the add nothing gives up the thread: a close after the commit would leave an attempt that nothing sends again.
  The inbox sweep can retry the same ID after Codex refuses the input before insertion or reports that its 100-slot queue is full.
  If the worker dies between recording the attempt and recording its reply, the next one looks for the input in Codex's queue and in the rollouts, and gives it to Codex again under the same ID where neither has it.
  The queue reply settles admission, and only exact parent consumption or the message's row in the rollout settles a managed take.
  A delivery key exists only for an authenticated Envoy envelope and is independent of the native message ID.
  A program's relay delivery key is scoped by its subject (`envoy.program.<subject> <key>`), so its caller-chosen key cannot be mistaken for the daemon's update ask and leave a declared wait standing.
  When the reminder adopts an authenticated daemon owed response, it records the observed wait in the protected thread directory for the active launch generation.
  The bridge writes a private consumption receipt after the native app server reports the exact parent input, preserving the declaration sequence and update acknowledgment version.
  When the sequence is zero, it also copies the same-generation observed wait.
  The lifecycle prefers the sealed target and then the declaration sequence.
  Recovery can use the exact observed wait in a zero-sequence receipt, so a later owed response cannot retarget the input.
  Queue acceptance or removal does not confirm consumption.

- Codex reports a finished hook before it writes the hook's context.
  So that report ends the wait that the message answers, but only the row in the parent rollout settles the take.

- A step that meets a locked journal runs again from its start until the lock is gone, so everything it does before it has the lock must be safe to repeat.
  A step that also places a file or uses the one request of an acceptance does that once: it commits nothing, or it begins with `BEGIN EXCLUSIVE`, after which its commit cannot meet a lock.
  `retryLockedUntil` ends the repeat: with the program's input or its stop, and for a `declare_wait` that Codex cancelled, until the daemon has the wait.
  From then on only the Legion tool's stop ends it, because the daemon's answer must be recorded.
  After its last lock, a `declare_wait` gives up the thread once and then checks for a cancel or a stop, because neither is seen while SQLite holds the thread.
  The end of the Legion tool's input ends its waits for the journal only: a completion under way still reaches the daemon.
  The tool hook does not repeat: Codex stops a hook after 10 seconds and shows nobody what it took, so at a lock the messages go back to the inbox.

- Nothing opens the journal's file beside SQLite once the file exists.
  On Linux, a close drops every lock that the process holds on the file, so another program could write inside an open transaction, whose commit then fails.

- The session advertises the delivery modes `sessionCapabilities` computes from what it can take now, never a constant, so Dispatch records a post nothing can show as a failed delivery rather than report it delivered.

- Every message into a terminal session goes through the mod's `session.message`.
  A resumed session gets its mail before its mod connects, so a delivery waits for the mod rather than failing, since a third failure gives the message up.

- Every registry write goes through the session's one `serialized` chain:
  the listener merges topics and never removes one, so a write out of order restores what was removed.
  Nothing in the chain waits without a bound, since shutdown's deregistration queues behind it.
  So the opening of the next session does not wait for a save that the store of the session before it still refuses.
  A step in the chain waits for a save only until the store refuses it or has not answered for 5 s: a fork whose first save is refused leaves the chain without a relay, and its relay opens as soon as that save goes through.
  A registration reaches the chain only through the session's `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`), which joins the registrations asked for while one waits into one and sends it inside the chain, so no step inside the chain asks the lane for a registration: it would wait for itself.
  Ending a visit at its DELETE invalidates its registration even before the shared identity changes, and a retry waiting in the chain must still be owed when it sends.
  A follow is saved before its registration as well as after it, since a session that changes during the registration skips the later save.
  Each unsubscribe names exact topics, and what the listener has not confirmed is owed in the session's records or its replay file: the agent's as `unfollowed`, a person's in its own `removal` record where the session has records.
  A person's is asked for again until the listener answers, and the next start asks for one that is still open or was refused.
  The agent's is asked for again by the next heartbeat and the next start, but only while the row still names the topic.
  A topic that the row holds and the session does not have is owed nowhere, since each start and each heartbeat that can read the saved list compares the two and takes it out.
  Only the first start whose saved list has no mark `rowTaken` follows such a topic instead (`packages/envoy-client/ARCHITECTURE.md`).
  Where `envoy-agent` brought the session's messages before this start, the saved list is made new first, from the row and from what the agent asked of that program (`ENVOY_ASKED_FILE`, same document).
  The fallback server saves nothing: a new process begins with an empty list.
  It changes that list one tool call at a time (`inOrder` in `src/fallback-server.ts`), since each subscribe sends the whole list and a refused one takes its topics back.
  The session takes over the topics of its registry row before it opens the relay, since its consumer can deliver at once and a post on a topic that the session does not know is answered `done` and never shown.
  It also saves them, since a topic that only the row still named would be gone once the listener drops the row.
  The opening does not wait for that save: until it lands, the next start finds the topic in the row again.
  The listener registers a controller's notice topic only for the holder of its role, so a session without the role keeps that topic in its consumer's filter, or the notices that it is owed are lost.

- One session can have two live processes, as after a resume in a second terminal, and one Codex thread can have two programs.
  What such a session follows is its saved list and not what one process has in memory, so each process reads the list and takes over what the other one changed (`takeSavedFollows` in `src/envoy-channel-server.ts`).
  It does so before each registration, at a follow, and before it answers `done` for a message on a topic that it does not follow.
  An unsubscribe does not read the list first, since one that waits can be overtaken by a stop, a move or a newer follow: it ends at once what the process holds, and the other process takes that over at its next read.
  So where the other process has followed a topic that this one has not read yet, an unsubscribe of it here leaves it in both, and the answer names it only where this one was following it too.
  Where the other process was asked by name for a topic that this one holds only through its wide form, and this one has not read that yet, an unsubscribe of the wide form here ends the topic in both.
  Each of the two can happen for at most one heartbeat while the list can be read, and while it cannot, until it answers again.
  A follow asked for after the other one's unsubscribe wins, whichever is saved first.
  An unsubscribe that waits for an older save of its list counts from the end of that save.
  A start and a heartbeat read the list once more after the listener's row, so a topic that the other process followed in between is not taken off.
  A topic that is taken over has the follow time of the process that was asked for it first, or a message from between the two follows would be answered and not shown.
  That process saves the topic before the time, so until the time is there, the other one judges by the time of the topic's saved line, and leaves the topic out of each position that it saves.
  While the list cannot be read, a process that runs or starts registers what it has in memory, and takes off the row only what it still owes an unsubscribe for.
  A message on a topic that it does not follow then waits as each followed message does, and a stop or a move to another session gives it back to the listener.
  While the native path stands, the process makes none of these reads, since each registration reads the list there itself (`takeSaved` in `src/native-channel.ts`).
  A registration decides what it follows by one read, since a topic that the other process leaves between two reads would be followed again.
  Where a change waits, it reads the list once before that too, to see whether the change still counts.
  The first read on a path ends each topic that left the saved list since this process last read or wrote it, and no topic that was never saved.
  A follow or an unsubscribe from before the path opened goes to Envoy, unless the saved list agreed with it once, after its save or at the read of a repeated follow, and says otherwise by now: then the other process had the later word.
  A follow that the agent asks for after that read keeps its mark for the next registration, or an end from before it would count as the later word.
  Both processes follow each topic, so the one that saves a message first shows it, and where both save it at the same moment it can show in both terminals.
  A message whose line the first process had written before it ended, with nothing after that line, shows in the other one only after its own next request.
  A session without host records has no such list: each process writes its whole replay file, so the last one to write decides what the next start follows.
  Another loss is open: an unsubscribe of one process that is on its way while the other one follows the same topic takes the topic off the row until that one's next heartbeat, and a message from that gap is mostly lost.

- Each session of a process has its own outage of the records (`recordsOutage`), and hears of it only while it is the open one.
  A fork that cannot save its follows has no relay to show whether a message waits, so its refused save counts as a start that failed.
  Dispatch hears how many of a person's messages wait for the session's records, in calls to the records alone and in the queue behind such a wait, never in reads of the conversation (`heldMessages` in `packages/envoy-client/src/host/held-messages.ts`, `counts` and `waitsForRecords` in `src/claude-record-delivery.ts`).
  On the native path the mail host counts them, with the session's one reporter (`openClaudeSessionWay`).

- A session's stop waits for an answer that is being posted to Dispatch and for its record, because an answer without its record is a message that the session seems not to have taken.
  It waits at most 3 s from its start, because a post can take 60 s: the worker shim kills its program 12 s after SIGTERM, and in a Claude Code pane the bridge kills Claude Code 3 s after SIGTERM.
  The wait comes after the deregistration, so a process that is killed in it loses only that answer or its record.
  It does not wait for a command or a side question that still runs.
  A side question that is still queued at the stop is refused, and the stop waits at most 250 ms for the post of that refusal.
  In Claude Code the stop first closes the mod link, which ends a run that the mod has not answered yet with an error, so there it waits, within the same 3 s, for the post that says so.
  Without host records, an answer that comes after the stop is still posted and noted while the process lives: without its note, the session that opens again would not know the message.
  With host records the stop waits the same way, since an answer on its way has no other chance where nobody opens the session again, and the records stay open until the answer is recorded (`answersPosted` in `src/claude-record-delivery.ts`).
  There the wait begins with the save of the answer, which comes before its post: the process ends as soon as its stop does, so an answer that is still being saved would otherwise wait for the next start.
  A save that the store does not confirm within 1 s of the stop holds the post back no longer, or the process would end with the answer neither saved nor posted.
  An answer that was saved before its post, where the 3 s end first, goes out again when Envoy sends its message again on the session's next open relay, in the same words under the same key, and Dispatch holds it once (`owedAnswer` in `src/claude-record-delivery.ts`).
  Claude Code opens that relay as it starts.
  Codex opens it only at the first prompt after a start, since its server learns the thread from the SessionStart hook, which Codex runs then (`waitForRecord` in `src/codex/codex-server.ts`).
  A refusal is saved in the same way before its post, also one that the end of a visit sends (`oweAnswer` in `src/claude-record-delivery.ts`): so a message that its person was told to send again does not show later, and a command that they read as not sent does not run.
  A side question or a command that still runs then, or whose accept is still at Dispatch, holds back only the close of the records, for at most 6 minutes: while the process lives, its late answer or refusal is posted and recorded.
  Where a session is left and opened again in one process, a side question that its first visit still answers waits for that answer in the second one (`runningTurns`), and holds up no other message.

- With host records, a Claude Code session saves that it hands a message over before it writes it: a `hand-over` for a card or a side question, the attempt or the row's name for a person's words.
  The next process reads these at its opening.
  Where no record and no row shows how such a message ended, it comes again with a last line that says that it may be a repeat (`openHandOvers` in `src/claude-record-delivery.ts`).
  The native path saves and asks the same (`beginCard` and `mayHaveSeen` in `src/claude-mail-harness.ts`).
  A failed write in a process that lives adds no line where the mod said so within 30 s, since that process then knows that the message was not shown.
  On the native path that holds for a card after a `/clear` too: the harness keeps the cards that it has begun and not shown for every session of the process (`knowsHandOver`).
  Where the mod that took a message is gone, no one knows whether it showed, so it comes again with the line in the same process as well.
  The same holds where Claude Code took the message as a prompt and no line of it came within 2 s (`MessageUnsure` in `src/mod-session.ts`).
  A step of Claude Code that is still open keeps its message, however long it takes, since a busy Claude Code answers late and no call takes the step back: a repeat would show the message twice.
  After 30 s (`SHOW_TIMEOUT_MS`) the host therefore asks the mod whether it still has the message (`forRepeat`).
  Where it has, the request stays open and its late answer counts (`isStillAtWork` in `src/mod-link.ts`), a repeat joins that first copy, and the writes behind it go on (`openWrites` in `hooks/mod-writer.ts`).
  A message whose step never ends stays open until the mod is given up or the process ends, but a person's message ends once its line stands.
  A prompt that leaves no line a second time stays open until the process ends: another plugin can change a prompt's words, and each repeat would show them once more (`goesBackUnseen`).
  A row that goes back although a quote or an earlier line of it can stand comes with the line too (`mayStand`).
  A message that a Stop has ended does not come back in this way, and a command is not sent again.
  A Codex session saves a `hand-over` for a side question only, because the records of its takes decide about each card.
  A comparison of a row with a message's words leaves the line out (`spokenWords` in `src/taken-lines.ts`), because Claude Code can still hold the copy without it.

- Claude Code answers no side question while a hook still checks a prompt.
  So one that passes the limit of `model.fork` can have waited, or its answer took that long: its asker reads that no answer came and may ask again, and the log has the link's own reason.
  Claude Code refuses one with the word `nothing-to-fork` where the session has answered nothing since it was opened, and its asker reads that in plain words.

- With host records, a side question that comes while the session takes no messages, or that comes again after its process ended, is not asked.
  It shows as a card, unless Dispatch shows an answer to it.
  Where Dispatch cannot say, the question waits.
  The card starts a turn in an idle session.
  A session without records passes such a question over (`passOverLateBtw`).

- One session has one way to Envoy at a time, and only one path of it is open.
  While no path stands, the session claims and gives back no role, its follows wait in its records and in memory, and the `envoy_*` tools that need the registry say that there is no path yet.
  The relay can still carry out a side question or a command when the path moves: `stillHandling` in `src/claude-record-delivery.ts` names it until it ends, and a native copy waits for that end.
  As the path goes back to the relay, native itself ends what it could not take back, and the relay's copy waits for that end before the record is read (`endsOnNative`).
  Before the relay asks a side question it saves a `hand-over`, so where the process ends first, the native path shows the question as a card and does not ask it again.
  While the records do not take that note, the question waits, as a command waits for its own.
  A `/clear` or a stop during that wait refuses the question; a path move does not, since the native copy waits for its end.
  A relay that closes because the path moves gives each open message back and tells no person, since the same session gets the message on the other path.
  On the native path the session's topics are the list that its records hold, and the listener hears of no topic, role or session.
  A person's unsubscribe goes to Envoy there, and Dispatch hears that it is carried out once Envoy has answered.
  Until Envoy has given that list, they are the follows that wait for its answer, and a start on the relay registers those.
  The live view goes over the library: `src/native-stream.ts` gives the control subscription a connection whose orders and frames are the library's, and there a stop can come without a way to answer it.
  That connection gives orders only to a reader of its own session, since the live view can change its session before the plugin does.

- After a `/clear` on the native path the old session's way stays until the new session has opened, and the new one claims the held role with the old one's ID.
  That way takes no more mail from the moment that the plugin knows the new session (`leave` in `src/native-channel.ts`), and each card names the session that it came for, so no message of the old session shows in the new one by way of the old one.
  So no other session gets the role in between.
  `reassertRole` waits while that claim is open, since its own claim does not name the old ID: after a resume it can reach Envoy first, and while Envoy is silent it fails the heartbeat.
  A session that another `/clear` leaves before it opened ends nothing: the next one claims the role from the session that still holds it (`passOn` in envoy-client's `src/host/session-transport.ts`).
  At any other change of session but a Codex `/new` the old way only closes, since the same session can come back for its role.

- A Codex `/new` on the native path ends the old session as a `/clear` does, where the process serves one thread at a time and no pod names the session.
  The plugin takes a change of session for a `/new` only where the start hook said `startup` or `clear`, a person's turn is the first one of the new thread (`personBeganAt`), and the old thread ran no turn at that moment.
  The start hook alone does not tell, since an agent's `create_thread` also starts a thread as `startup`, while the agent that called it still runs.
  Where that agent's turn is already over, the new thread's id in that last turn tells the same (`lastTurnNames`), and nothing ends.
  That turn is in the thread's newest rollout file, since Codex can go on with a thread in another file than the one that its start hook named.
  Nothing ends either where the time of one of these two turns cannot be read.
  A new thread whose first turn comes from Codex's queue ends nothing, also when a person types there later: the plugin hears of a thread only at its first turn, so only somebody who queues for that thread by hand can begin it so, and by the time a person types the old session can run elsewhere.
  A `/resume`, a side thread, a fork and a compaction end nothing.
  In the shared app server nothing ends a session, so a thread that was on the native path is not deregistered at the listener after its end (`noteSharedCodexNative`).

- The released program gives `releasedNative` to the Codex server and to its standby, so a signed-in Codex session has the native path on the same terms as a Claude Code session.
  Each thread asks for its own paths with its own trades, also where one server serves several threads (`startCodexThreadRuntime` in `src/codex/codex-server.ts`), so a token of one thread opens no connection of another.
  A Codex session that Legion starts (`LEGION_CODEX_THREAD_FILE`) names no path and stays on the relay, since its broker settings come from the worker's receipt (`codexRoleBroker` in envoy-client's `src/codex-pane.ts`) and the sign-in of the native path reads those of the process.
  A session whose broker token comes from a file has it in no plugin, since such a session trades no token itself (`pathServers` in envoy-client's `src/envoy-settings.ts`).
  Its cards and messages go through the inbox and `codex queue` as on the relay, and each counts as shown once its row is in the rollout.
  The plugin can take back what waits in the inbox or in Codex's own queue, and says "not known" for what Codex may have begun or does not answer for within 4 s (`takeBack` in `src/codex/codex-takes.ts`).
  Where Codex confirms a removal after that time, the message goes back to Envoy, since no line of it can come any more.
  That limit is below the 5 s for which the next session waits for the old one's words, so a message that stays in the queue shows there as a possible repeat.
  `tests/codex-native-relay-recovery.test.ts` shows on the pinned Codex that its queue gives back a message that no turn has taken, and only that one.
  A line of Envoy's own that starts no turn waits in the inbox for the next tool use, so an agent that uses no tool reads it in a later turn.
  The mail host reads another session's record through `src/codex/codex-left-records.ts`, which takes no lock, takes nothing over and writes nothing: a record that cannot be read there is "not known".

- Whether a message is a repeat, handled or stopped is the mail host's word on the native path: the plugin shows, types and runs what it is given.
  The mod writes one event once, so a card goes to it under the event ID of its identity, which is a new one where an operator gives the message again.
  A card that the relay kept as a debt (`owed`) still shows first at a start on either path.
  The records decide what a person hears of a Stop (`untoldStops` in pi-shared's `src/stop-told.ts`).
  The answer to a Stop names each message whose newest attempt Claude Code gave back within 1.5 s (`WITHDRAWAL_SAVE_MS`), and a withdrawal that is known later is told to its person.
  The mod takes back one message by its event and never says `withdrawn` on a guess: a message that it cannot place ends as `stop-not-known`, and its person is told at once, or at a later heartbeat or start while Dispatch does not answer.
  The mod gives some messages up before it writes the Stop's note, so where Claude Code refuses that note, each of those still ends, as `withdrawn` or as `stop-not-known` (`giveUp` in `src/placed.ts`), and the others stay for the next request.
  A person's message that comes while the Stop runs ends the same way where the mod gives it up, and its person is told at once.
  Where the host itself asked for the message back, as at a move of the path, the mod's word goes to the host alone, and no person hears of a Stop.

- Subscribe to the session's relay subject before registering its ID.
  While nothing is subscribed to it, a registration sends nothing and fails, since the listener would accept it and the session would be told that it receives again.
  Each heartbeat subscribes to it again while the connection is open, whatever left it without a subscription.
  In Claude Code, read the ID from the shared `SessionIdentity` at each use, since `/clear` opens a new session ID.
  Pass the original NATS `Msg` to the relay's consumer because an object spread drops its `data`, `headers` and `reply` getters.

- In a Codex pod, Envoy registration, NATS subjects and Dispatch use the pod's recorded session because Cipher trades only for that session.
  The launcher names the Codex process that may register, including when Codex runs its app server in that process instead of using a shared daemon.
  A second Codex can use Dispatch without taking over message delivery.
  A shared app server gives the registration to one loaded thread at a time, preferring its previously registered thread on owner takeover.
  The inbox, transcript and Codex queue still use the recipient thread's Codex id.

- The plugin server that owns a Codex process serves the Envoy tools of the process's other threads on a socket in a `codex-envoy-tools-XXXXXX` directory under the temporary directory, which it locks with an exclusive `flock(2)` before it binds and holds locked until it ends (`src/codex/codex-tool-link.ts`).
  Once it serves, it sweeps that temporary directory: it tries to remove a `codex-envoy-tools-XXXXXX` directory only after it takes that directory's lock itself and checks that the path still names the directory it locked, and a removal that fails leaves the directory to a later sweep.
  The kernel lets the lock go however the owner ends and in whatever PID namespace it runs, but a lock holds only within one filesystem lock domain.
  Two gVisor Gofer mounts that are set up independently for the same backing directory are separate lock domains, even in one gVisor sandbox, and so are sandboxes or hosts that share a directory through a mount that keeps `flock(2)` locks local to each of them, such as NFS mounted with `local_lock=flock`.
  The sweep is not supported on a temporary directory that spans lock domains: there it can remove a live owner's socket.
  The sweep keeps a directory that it cannot open or lock, an entry that is not a directory, and each `codex-envoy-XXXXXX` directory, which holds no such lock; in a temporary directory that it cannot read, it removes nothing.
  An owner whose new directory another owner's sweep took, or another process locked, before it locked it makes another; after eight attempts that gave it no locked directory it serves from a new `codex-envoy-XXXXXX` directory, as below, and those of its new directories that remain stay for later sweeps.
  An owner that fails to start before it holds the lock leaves its new directory to a later sweep.
  An owner that closes stops serving, removes the endpoint it published, and removes its own directory if the path still names it, before it waits for its sweep to end, so a slow removal elsewhere does not keep its socket open.
  The socket's path is the temporary directory's path followed by the 30 bytes of `/codex-envoy-tools-XXXXXX/sock`.
  An owner never renames a socket directory, so the directory a sweep holds and removes is never one an owner serves from under another name.
  A removal follows the path, as a separate step after the check that the path still names the directory, so a directory that another process puts at that path between the two steps is removed in its place, even while that process holds its lock; no owner or sweep puts a directory at a path that it did not make.
  Before it makes its directory, an owner tries, without waiting, the exclusive lock on the temporary directory that owners and sweeps use, and lets it go at once when it gets it; a lock that another process holds does not stop it.
  Where the file system refuses that lock (`EOPNOTSUPP`, `ENOTSUP`, `ENOLCK`, `EINVAL` or `EBADF`), the owner makes no `codex-envoy-tools-XXXXXX` directory: it serves from a new `codex-envoy-XXXXXX` directory, which no sweep removes, even one that runs at the same time, and tries to remove it when it closes.
  An owner that cannot open the temporary directory to read it (`EACCES`) makes its `codex-envoy-tools-XXXXXX` directory all the same, and the lock on that directory decides.
  An owner refused the lock on its new `codex-envoy-tools-XXXXXX` directory alone serves from a new `codex-envoy-XXXXXX` directory too, and that empty `codex-envoy-tools-XXXXXX` directory stays until a sweep can lock it; a sweep that holds it at the same time removes only that empty directory.
  A killed owner's `codex-envoy-XXXXXX` directory stays.

- The Codex server and its standby have one stop, `beginStop` (`src/codex/codex-process-reads.ts`): stdin's end, each signal, a throw and each way out begin it, and it kills each `ps` they started in the background before the rest of their teardown runs.
  From then on `psLater` starts no `ps`, and its answer, `the process is stopping`, is no process gone.
  `bin/envoy-channel.ts` installs the signal handlers once, for the Codex modes alone, before the server's or the standby's first read, and they stay until the process exits: a signal once the stop has begun ends the process by that signal as soon as those `ps` have exited.
  The stop holds for the rest of the process's life, so a process runs one server or one standby.

- The mod's socket lives only in a directory its user alone can create in, never `TMPDIR` or `/tmp`: whoever binds the path first can read the conversation and prompt as the person.
  Claude Code 2.1.339 and later also refuse a socket whose link count is not 1, and neither Claude Code nor the mod says so.
  A file system that reports two links for every socket, as gVisor's 9p does, then leaves the session with no mod: no live view, no `btw`, and outside a Legion pane no message reaches the model.
  The remedy is a private local `XDG_RUNTIME_DIR` (mode 0700), the first base the socket is looked for in.
  In Legion an issue-pod role set to `claude` gets that private base: the runtime tells it `XDG_RUNTIME_DIR=/var/run/legion/state/claude-run`, its own state directory under the fixed root, which comes from the pod's memory volume and no other role reaches, and the role's start wrapper makes it with mode 0700 before Claude Code starts (`ClaudeRuntimeDir` in `packages/daemon/internal/runtime/rolestart/env.go` and `startScript` in the same directory's `argv.go`).
  Without it the socket would go under the role's `CLAUDE_CONFIG_DIR` on the issue volume, which is 9p under gVisor, and the role would lose its mod once the pods' Claude Code pin reached 2.1.339.

- No hook process trades this machine's device login: one detached reader per session does (`hooks/detached-reader.ts`), started so that it is no process of the hook's tree, group or session, and it exits only once the login's lock is let go.
  A host ends a hook at its timeout or on a cancel, and a trade may be refreshing the login, which spends its refresh token: an end before the new one is saved ends the login at the next refresh made more than five minutes later.

## Decisions

- The MCP server serves no Dispatch tool: the model reaches Dispatch only through the `dispatch` command, built from the same `@legion/envoy-client` CLI as pi-envoy's.

- No permission relay: no reply path here authenticates its sender, so one would let an unauthenticated Envoy payload approve tool use.

- The SessionStart hook of each host keeps, in `<transcript>.envoy-sources.ndjson` beside the transcript, which Envoy sessions wrote it and which ones it comes from (`src/transcript-sources.ts`), and the server reads that file for every registration and agent stream answer.
  It lies beside the transcript and not in the plugin's data directory, since a session can be resumed or forked under another install of the plugin, such as a Legion role's.
  Its name does not end in `.jsonl`, because Claude Code takes each such file there for a transcript.
  It names Envoy sessions, so a transcript that is served under another id later, as `ENVOY_SESSION_ID` and a Codex pod allow, still names the session that wrote it first.
  It holds one line for each start that says something new, and the hook never writes the file again: two hooks can run on one transcript at one moment, and each would drop the other's session.
  The list is all of its lines together, and it is whole only where each of them is.
  So a line that an earlier start with the same id left can name a session too many, and can never hide one.
  A successful source-entry write waits for `datasync` before the hook returns and the host can write later transcript words; the launcher's retained transcript relies on that ordering, and a failed recording keeps the hook's warning-only behavior.

- Words that the host itself carries over make a source, and words that somebody writes anew are a message.
  A fork, a branch, an import, a pulled cloud session, a resume with a history and a plan that is approved into a new session go on with the text of another session as it stood.
  The first prompt that another thread's agent writes with Codex's `create_thread`, an Envoy message, text that a person pastes, a file that the agent reads, and what an extension or a client puts into a session that it opens can reach a running session at any time, so no list of sources could be complete for them.
  The host's memory is neither: it is a store that a session searches or is given notes from, as it reads a file or an issue, and what a store may give to whom belongs to the store.
  Claude Code has one that is on by default (auto memory, in `projects/<project>/memory/` of its config folder), and Codex has one that is off by default (`memories`).

- What a transcript comes from is `incomplete` until a proof makes it `none` or `sessions`, and one function for each host knows the proofs: `claudeSources` in `src/claude-transcript-sources.ts` and `codexSources` in `src/codex/codex-transcript-sources.ts`.
  Each is given the list that an earlier start left and judges a later start too, and `keepTranscriptSources` only adds what it says to that list.
  Each start waits for the source file's data sync even when it adds no entry, because another hook may have appended the same entry without syncing it yet.
  A wrong `none` shows somebody a conversation that is hidden from them, and nobody can take it back; an `incomplete` too many costs a reader one session.
  So a sign that is missing proves nothing, and neither does an option or a source that nobody has judged.
  A parent's own list counts only as far as that parent proved it, and a start that proves less than the whole keeps the list from being whole for good.
  So a session from before the plugin kept the file, and every fork of one, stays `incomplete`, and a reader must not take that for `none`.
  Only the sources `resume` and `compact` go on with a transcript, so only they can rest on a whole list; every other start is judged as a first one, whatever list an earlier start with its id left.

- The places where each host starts a session are the rows of `CLAUDE_PLACES` in `tests/transcript-sources.test.ts` and of `CODEX_PLACES` in `tests/transcript-sources-codex.test.ts`, each with where the host does it, and a new version of the host needs this list read again.

- A Codex thread began in its own session where the hook's source is `startup` and the rollout proves the rest: its first line can be read, has the thread's own id, comes from a release from 0.155.0 on and has no `forked_from_id`, and nothing but settings stands before the first turn.
  Before 0.155.0 a fork, and a thread that a client resumes with a history of its own, start as `startup` too.
  A pre-release proves nothing, whatever its number: the places are read in releases alone.
  In every release a client can put items into a new thread before its first turn (`thread/inject_items`), and the rollout does not show whether they are its own or another thread's.
  It can do so in a running thread as well, and no hook sees that, so such words count as the thread's own, and a later start with `resume` or `compact` keeps a whole list whole.
  A thread that Codex imported from another agent has the header of a new one, and only its source, `resume`, tells them apart.
  A fork names its parent in `forked_from_id`, passes the same checks, and that parent's list has to be whole.
  Its `history_base` has to name the parent too: a fork that copies rows has none, and one that goes on from another rollout, as after `thread/revert`, holds words that the list beside the parent's first rollout does not cover.

- A Codex pod serves every thread as one Envoy session, so it speaks for the rollout that its live view follows, and it sends its state before the first row of the next one, for a viewer who keeps watching.
  A switch clears the previous transcript's to-do list and subagents under its own source statement before stating the next transcript's sources, and a read owned by the previous transcript cannot publish into the next one.

- A Claude Code session began in itself where the hook's source is `startup`, the process has served no other session, the transcript has no row yet, and each option of its command line is one that is known to open no conversation (`src/claude-launch.ts`, from the `--help` of 2.1.311 and 2.1.358).
  `--continue`, `--resume`, `--fork-session`, `--from-pr` and `--teleport` are missing there because they open a conversation, `--cloud`, `--environment`, `--desktop` and `--background` because they hand it to another process, and `--input-format` because a client can then write another agent's answers.
  An option of a later release makes the session `incomplete` until somebody adds it there.
  A command line speaks for the first session of its process alone.
  Each later start of its transcript is judged by the same options, with `--resume`, `--continue` and `--fork-session` beside them: these go on with a list that already says where the transcript comes from, and a compaction shows the arguments that its process was launched with.
  `--resume` with a file goes on under the id that the file's rows name, and the model then answers from the words of the file, which the transcript of that id does not show, so it proves nothing.
  In a Legion pane it is also one that `legion claude-bridge` starts the session with: only the bridge writes into that session's `--input-format stream-json`, and it writes a user's turns and control messages there, where another program can write an assistant's answers.
  Under tmux and in a pod alike, the bridge tells Claude Code in `LEGION_CLAUDE_BRIDGE_SESSION` which session it started, and the hook compares that with the session's own id.
  A `claude` that an agent starts in the pane inherits the variable, so one with another id is judged as any other, and one that resumes the pane's own id counts as the bridge's: what such a process adds is the agent's own doing.
  `LEGION_CLAUDE_SESSION_ID` cannot be that sign: only a pod sets it, and a claim that finds it waits for the mark that the pod's launcher writes beside a saved transcript, except when `ENVOY_LAUNCHER_SOCKET` is set, that is, when the launcher runs the session.
  A machine without `/proc` shows the command line only through `ps`, without its quotes: such a line can prove that nothing in it opens a conversation, but never which session a fork copies.
  A word of the prompt looks like an option there, so for a later start a line that names a `.jsonl` file proves nothing, whatever else it holds.
  Linux before 4.2 gives no more than 4096 bytes of a command line, so a line of that length can be cut off and proves nothing.

- The parent of a Claude Code session is what 2.1.311 and 2.1.358 show of it at SessionStart, and its list has to be whole.
  `/branch` stamps `forkedFrom.sessionId` on each row that it copied.
  A fork by `--resume <id> --fork-session` shows its parent only in the process's arguments, since Claude Code writes the copy after the hook.
  That copy keeps the `forkedFrom` of an older `/branch`, which then names a grandparent, so the mark counts only while the hook sees the copy already written.
  After `/clear` it is the session that the process served before, which the hook's handoff names: a plan that a person accepts with a cleared context starts a session with the source `clear` as well, and that begins with what the session before it wrote.
  A `clear` whose transcript has a row already is no cleared session.

- The Claude Code hook reads the handoff of its process, writes its own session there, and only then reads transcripts, so a hook that is cut off while it reads leaves no older session for a later `/clear` to name.
  Where it cannot write the handoff it removes it.
  A process without a handoff counts as one that has served no session, so after such a hook a later `startup`, or a fork that has no row yet, in the same process is judged by the arguments of its launch.
  No release is known to open a later session with the source `startup`.
  A hook that never starts leaves the session before it in the handoff, and a `/clear` after that names the wrong one.
  The hook of each host reads transcripts for four seconds at most, and Codex's for less where less is left, since it has twenty for all its work, and what it has not read by then proves nothing.
  Claude Code can start the server before its hook has run, so the first statements of a session can be `incomplete`; the hook touches the handoff once the list stands, which makes the server register again, and the next watch has the state sent again.

- `/teleport` in a running Claude Code session loads a cloud session's rows after the hook, or with no hook at all, and marks each of them with `remoteSourced`.
  So no list can say it, and the server looks for that mark in a transcript whose list is whole, as does the hook in the transcript of a parent.
  A mark that the server found counts for as long as it serves the session, also where the transcript is lost, and a file that took the transcript's place is read from its start.
  The server reads only what the transcript gained since its last statement, for 50 milliseconds at a time, and says `incomplete` until it has read to the end.
  While somebody watches, the live view asks for the statement of its held transcript before each row or work list that it shows, whichever way it comes, and sends its state first where the statement changed.
  It asks for no update of an answer that is still being written.

- The server keeps the place of a list only once the transcript is written there: a list can stand alone where an earlier start with the same id was left before its first prompt, and the transcript then comes in another folder.
  Until then it searches every project's folder again, but once for all the frames of one turn of the event loop.
  Two places prove nothing, since only one of them is served.

- These sessions stay `incomplete`, and so does every fork of one:

  - A Claude Code fork by `--continue --fork-session`, with the session picker or with a session's title.

  - The background copy that `/fork` makes in Claude Code 2.1.358, whose process shows no session.

  - A Claude Code session with `--input-format stream-json`, which a program other than a Legion pane's bridge drives, as the Agent SDK does: that input also takes answers of an assistant.

  - A Claude Code session into which `/teleport` pulled a cloud session.

  - A Claude Code session of a Legion pod whose source list the keeper cannot prove whole under the rule in [packages/daemon/ARCHITECTURE.md](../daemon/ARCHITECTURE.md#agents-workspaces-and-pods).

  - A Codex thread of a release before 0.155.0 or of a pre-release, one that a client resumes with a history of its own, one that `thread/revert` cut back, and one that starts with the source `clear`.
    One Codex process serves several threads, so nothing shows which of them a cleared one follows.

  - A Codex fork of a thread in the old form, which copies the rows, and one at a turn that its parent inherited from another thread.

  Once such a session is resumed, the list also has the ids that its rows name (`requestSessionId`, which Claude Code 2.1.311 does not write).

- `.omp-plugin/plugin.json` declares an empty `mcpServers`, so Oh My Pi starts no server from this plugin: the server needs Claude Code's session identity, and Oh My Pi gets Envoy from pi-envoy.

- A Codex plugin server copies its installed version out of Codex's plugin cache into the plugin's state directory and runs its children from the copy (`src/codex/codex-runtime.ts`): Codex deletes an old version's directory when it installs a new one, also under running servers.
  The copy is per build, not per version, since a local marketplace installs different builds under one version.
  Each process that runs from a copy records itself in it, and a copy goes only when none of the processes it records still runs and it was last touched three days ago or more; a deleting server moves the copy away whole first, and when a starting server touched it meanwhile, puts it back, or leaves it where it moved it when the path was made again, since that server may work in it.
  Codex runs a turn's hooks from the directory of the version the turn started on and checks them against its files, so the server puts a deleted version back there, whole, while a newer version is installed.
  It puts nothing back otherwise: Codex starts new sessions on the greatest version installed, so a version put back after a rollback would undo the rollback, and one put back after a removal would undo the removal.

## Build and deploy

Claude Code installs a plugin without `node_modules` or an install script, so the package declares no runtime dependency: each executable is a Bun bundle inlining everything, the workspace packages among it.
Nothing commits `dist/` or `legion/`: `scripts/verify-build.sh` builds them twice on the pinned Bun and fails when the builds differ, in pull-request CI and in the release, which packs both packages at one version, publishes them to npm and tags `claude-envoy-v<version>` (`.github/workflows/release.yaml`).
Bazel keys each test that reads the archive of `//packages/claude-envoy:built` by the archive's bytes, so two builds of the same sources must give the same bytes on any machine, or those tests run again.
Claude Code installs from `.claude-plugin/marketplace.json`, Codex from `.agents/plugins/marketplace.json`, and the worker image carries a build (`README.md`, "The bundle" and "Updates").

## Where to start

- `src/envoy-channel-server.ts`

- `hooks/mod.ts`

## Component notes

- `.dispatch/architecture/claude-envoy-bridge.md` at the repository root: the Claude Code plugin.
