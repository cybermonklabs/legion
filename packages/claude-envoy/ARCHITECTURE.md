# Claude Envoy architecture

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch: for Claude Code, what pi-envoy and pi-legion are for Oh My Pi.
It puts the session's Envoy messages into its conversation, makes a person's Dispatch post their own turn, puts the `dispatch` command on the Bash tool's `PATH`, and runs the Legion phase worker in a pane `legion claude-bridge` launched.
The Codex CLI plugin, `@sjawhar/codex-envoy` (`codex/`, `src/codex/`), is built from this source.
`AGENTS.md` has the rules, and `README.md` how each part behaves.

## Parts

- The MCP stdio server: the session's Envoy ingress and the `envoy_*` tools, and in a Legion pane the claim and the `legion` tool, on the Legion modules pi-legion runs (`packages/pi-shared/ARCHITECTURE.md`).

- The mod (`hooks/mod.ts`): a Claude Code mod the server reaches over a socket of the session's own, the only way a message reaches a terminal session's model.
  In a Legion pane, `legion claude-bridge` takes the deliveries instead.

- The session's way to Envoy (`src/native-channel.ts` over `src/claude-session-way.ts`), which is there only for a start that names the native path.
  It opens `@legion/envoy-client`'s session transport over the records of the open session, and the broker decides with each token whether the relay or the library carries the session's mail.
  What the mail host asks of the agent's program is in `src/session-mail-harness.ts` for both hosts, with `src/claude-mail-harness.ts` for Claude Code and `src/codex/codex-mail-harness.ts` for Codex.
  `src/native-dial.ts` opens the connection of either path for both, and the shared native registry stands in the place of the listener's client for the topics and roles.
  The released program names no path, so it has none of this: it asks for no path and takes its mail from the relay.
  Neither has a session in a Legion pane or behind a bridge, one without host records, or one that signs in to NATS without the broker.

- The build makes each role's Claude Code plugin from the sources an Oh My Pi role uses: pi-shared's role skill table, pi-legion's `agents/` and the pinned community skill releases.
  `LEGION_HOOKS` and `writeLegionHooks` in `scripts/build.ts` write the Legion hooks to `legion/roles/<role>/legion/hooks/hooks.json`.
  The shared `hooks/hooks.json` is for hooks that can run on a plain install, where there is no `legion` server.

- The Codex plugin is a package of its own: Codex's validator refuses a manifest naming its hooks file, so its hooks sit where Claude Code reads its own, and an npm install takes a package's root.

- An opt-in native Codex implementer runs a separate `legion` MCP server bundled with the worker's Claude Envoy build.
  Codex Envoy owns its thread's Envoy registration and Dispatch identity, and attaches the worker's role to that registration from a receipt containing the thread and role IDs.

## Invariants

- As in pi-envoy, inbound renders only through `renderInbound`, a person's turn comes only through `acceptUserTurn`, what a Stop told a person is read only through pi-shared's `src/stop-told.ts`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.
  Claude Code holds a message that waits for the running turn in memory alone, so it has no effect yet: its frame stays open until a request has carried the message and its row is on disk, or a Stop withdraws it.
  A repeat of that open frame takes its words from Dispatch's copy of the attempt (`readAttempt` in pi-shared's `src/stop-told.ts`), since Dispatch accepts an attempt once.
  A session without host records keeps them in `turns/<session>.json` (`waiting`) instead.
  Such a session's mod also remembers each event that it wrote in Claude Code's own store, and the server answers a card `done` once its line is in the transcript.
  A session has no host records where its Envoy id is not its transcript's id, or where it runs beside a Legion bridge older than the plugin: the plugin asks the bridge once, at its start, and such a session works as before.
  Where the launcher saves the session, the records are required, and no answer of the bridge turns them off.
  With records the mod remembers them only in memory, since the records find each message again: a card by its mark, a person's message by its saved UUID (`writeOnce` in `hooks/mod-writer.ts`).
  In such a session the server names the record of a card or a notice to the mod (`recordName` in `hooks/mod-protocol.ts`), and a card without that name is one of a session without records.
  A person's message has its attribution token instead.
  A status line has neither on the relay; on the native path it has the name of its record.

- The shared host-record coordinator decides whether relay mail is handled; storage adapters only read, append and confirm.
  A Claude conversation receipt identifies a complete eligible transcript row, not a queued input or a mod response.
  A message is handled once a request of Claude Code has carried it and its row is on disk.
  While the process lives, the mod reports that request, and no row of the message counts before it (`carriedEnd` in `src/claude-record-delivery.ts`).
  A step that ends at once without a piece sent no request, so the rows it began with go on waiting (`stepBegins` in `hooks/mod-writer.ts`).
  Where a turn ends by itself and a message still waits, one prompt quotes it and starts a turn (`pointAtUnread`).
  No second prompt quotes it where that turn fails too: its row stands in the conversation, so whatever request comes next reads it.
  A message whose row Claude Code still refuses then goes back to Envoy, which sends it again (`rows-given-back`), so an idle session keeps no message that nothing shows.
  On the native path a status line goes back too.
  A card that Envoy no longer keeps does not go back: the mod writes it for the next prompt (`isOpen`).
  A quoted message whose row is gone is not called withdrawn: the quote can stand (`mayStand`).
  A message that came during a turn, before the model answered in it, counts only at a step that begins after that answer (`awaitsAnswer` in `hooks/mod-writer.ts`), since an Escape before it can take the row out of the conversation.
  The same holds for a row that the mod writes again in a turn, which then stands below that turn's prompt (`writeHeld`).
  It holds too for a message that comes between a person's Enter and the start of the turn, while a prompt of the plugin waits in Claude Code's queue (`isBelowPrompt`).
  A turn that ends without an answer leaves such a message open: the next request carries its row where that stands, and the mod writes it again where it is gone.
  After an Escape the mod asks for a row twice more, as the next prompt enters and as its first step begins (`standingLeft`), since the row can stand until that prompt continues above it.
  A lookup that fails decides nothing: the mod asks again at the next of these points, and once more at the end of a turn whose request had the row, so that no prompt quotes what the model has read (`askOnceMore`).
  A line with a record starts no turn, so it ends as it stands in an idle session or at a turn's end, but after an Escape only with a request that finds it (`pointAtUnread`).
  Without records, a row that stands after an Escape ends there only where a request had carried it and the model had answered (`isCarried`); each other one ends with the next request.
  Where a Stop comes before a message has counted that was there when a step began, a request may have carried it: the mod lets go of a person's message (`rows-let-go`), and its person hears that the outcome is not known.
  Once a Stop has ended a message with a record, each later write of it is refused, however late Claude Code drops its prompt or refuses its row (`attributeRow` in `src/mod-session.ts` asks `mayWrite`).
  The mod asks only once each line before it is written, and again where another line got in front meanwhile (`writeAttributed` in `hooks/mod-writer.ts`).
  The question holds no other line back, since its answer can wait for a Stop that has a line of its own to write.
  Local confirmation syncs the row; a pod asks its launcher to save it and reads the exact bytes back from the session database.
  The completion record is confirmed separately before the relay receives `done`.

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
  Between the record of a started command and that check, the server also marks the command `started` in the turns file, the one entry by which a release without these records sees that it was started, so a return to it does not show the command as a card.
  A command runs on when its session is left, so all deliveries of one process share the commands that it runs: one that comes again waits for its own result, and only a command that no process runs any more is answered as not known.
  A message that a dead process or silent records kept from Claude Code for a minute after its take is late, by the host's saved time of the take.
  Late words show as a card; a late command does not run.
  If its record is still `queued`, its person is told that it did not run and can be sent as a new message.
  If `started` may have been saved, the person is told that its result is not known.
  Time spent only behind a running turn does not count.
  The turns file names each such `started` mark in `host_records`, so a later takeover does not read it as something that release wrote, and this build decides nothing by it.
  One record holds the relay's position and every follow time, so a crash cannot save one without the other.
  Of the cards that wait for a request, the newest eight keep their frames open (`OPEN_CARDS_MAX`), since an edge listener leaves a session 16 frames unanswered and a person's message needs one of them.
  The text of an older one is saved in an `owed` record before its frame is answered, and the card stays unhandled.
  A start shows the saved cards first, in their order.
  A `/clear` takes them into the new session: its record holds them before the old one lets them go, so a kill between the two can show a card twice and loses none.
  At a `/resume` they stay with their session, and each try to show one compares its session with the one that runs, so a try that a switch overtakes shows nothing.
  A card whose Stop told its person that the outcome is not known ends there, so no later start and no other session shows it.
  Before the mod writes a person's message, in their own words or as a card, it asks the server (`attributeRow` in `src/mod-session.ts`).
  The server answers `ended` where the save before the write comes late, or where a Stop has ended the card, and the mod then forgets the message.
  A late message comes again as a card; one that a Stop ended does not.
  Another agent's card asks nothing, so it is written again after a Stop.

- An abort during the start, or the launcher's answer that another process has the session, closes the session's records at once; otherwise only `shutdown` closes them after the start, once it has given the last saves their time.
  The last saves and that close share one limit, `SHUTDOWN_SETTLE_MS`: a store step that still runs has that long to finish, whoever called the store, and no step starts after it.
  Codex's rollout files then have the same limit once more to close, since that close waits behind a read or sync that may never return.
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
  Another hook can refuse such a prompt or change its words, and then its row does not carry the person's message.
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
  That holds for each attempt by itself, and also where Claude Code refuses the Stop's note.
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
  Outside a pod, all reads of what a fork came from have one minute together (`src/codex/codex-source-reads.ts`): the fork then goes on without that source and the recorded rows behind it, the log names it, and a message in it can show a second time.
  A rollout of the thread, or of an older thread of the session, that is there only in Codex's compressed form counts as unreadable, since a row that no record names would otherwise show again.
  Codex names a new session's rollout before the file exists, so a missing file at that path alone does not make the records unavailable.
  When a fork's records open, one look at its rollouts is enough, since Codex queues the SessionStart hook only once the fork's own rollout holds [its history or the reference to it](https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/core/src/session/session.rs#L2162-L2179), and no hook of the fork runs before that one.
  Codex writes on in a rollout that is archived or deleted while its session runs, so the transcript follower leaves its file only for a newer one.
  The reader keeps each rollout open and knows it by its inode, so it still reads one that is archived or deleted while the session runs.
  Opening a session's records again uses the store of the first opening, since only that store still holds a rollout that was deleted meanwhile.
  A rollout that holds a broken row, or whose last read failed, is read again from its first byte, since its end does not show whether an earlier row was put right.
  A broken row of the rollout that the thread writes is passed over, so a message that stands only there counts as not shown.
  A broken row in the part of an older rollout that a later one goes on from makes the thread's records unavailable.
  Outside a pod the same minute counts for it.
  A broken first row ends the search for older rollouts at once, since only that row names the one before.
  Only a file that is still at a path can confirm a row.

- `src/codex/codex-whereabouts.ts` alone answers where a message stands now, from the records, a managed role's handoffs, the inbox, the notes of its hooks, Codex's queue and the rollouts.
  It reads the rollouts last, since a message moves from a waiting place to a row and never back.
  Nothing goes to Codex before it has answered, and a place that cannot be read holds the message.
  After a minute of that, the agent gets one status line with the reason.
  A message that waits for such a place, for Codex or for the server's own next look lets later mail pass after about ten seconds at the longest.
  `codex queue` tells nobody the client ID of the entry that it makes, so the server knows that entry by its words and the time in its ID.
  A session that goes on after `/new` or `/resume` outside a pod asks the same about each session that it left in the last 72 hours, but only about what that session had when it was left: what it showed, or what Codex already held for it, does not show in the new one.
  It asks only about mail that came to it by the move: what the plugin handed on, a role's mail, and mail that the listener handed over with the role (`src/came-by-move.ts`).
  Mail that is its own from the start, such as a post on a topic that both sessions follow, shows in each of them.
  A session before that cannot be read holds the new one's mail for a minute at most, and the log names it.
  An older thread of a pod's own session has no such limit, since its messages are this session's own.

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
  A message that finds the turn over, by its own look at the transcript or while it is prepared, first hands Codex what waited in that turn, so no message goes before an earlier one.
  After a move to another session, a sweep that finds the role not known puts a message that it took back in its inbox, and a later sweep decides again.

- A hook takes at most `HOOK_CONTEXT_MAX_BYTES` of cards, since Codex cuts the middle out of a longer context, and no row then shows a message that was cut.
  Before a hook takes a card, it notes its own process, the Codex process that runs it, the turn and the `tool_use_id`.
  Its last act, after its whole output, is a note that it finished.
  If it cannot save that note, it exits with 1, and Codex drops the output.
  A card that has no row stays with a hook that still runs, however long that takes; later mail passes it.
  It goes back at once when the hook ended without the second note, since Codex takes a hook's output only after exit code 0.
  After a finished hook it goes back once that Codex process has ended or has left the thread, or once that same turn has ended and the `tool_use_id` stands in a call row of the rollout.
  In code mode a tool inside a script stands in no call row and can outlive its turn, so there the card goes back once the turn has ended and the note is ten minutes old, which is Codex's default limit for a hook.
  A server that starts again leaves such a card with its hook too: the card that comes again waits for that take, and does not enter the inbox a second time.
  The notes of a take go once the message has its row, or once it goes back.
  One case can still show a card twice: in code mode, another plugin's hook on the same tool that has a limit of more than ten minutes and still runs after that time.

- A person's message that Dispatch accepted just before Codex's server died, with no `codex queue` run on record, comes after the restart once, as a card and not as the person's prompt; a managed role keeps the accepted request, so there it comes as the prompt.

- File-backed records use an OS advisory lock on a stable sidecar inode.
  The lock protects short read, repair, append and sync operations, and ends with its process.
  It is not a claim over delivery: no lock is held while a harness takes a message.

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
  The role process publishes its receipt after the daemon accepts readiness, and Codex Envoy waits for the receipt and claims its role under one deadline while its ordinary tools remain available.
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

- The session advertises the delivery modes `sessionCapabilities` computes from what it can take now, never a constant, so Dispatch refuses a message nothing can show rather than report it delivered.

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
  The session takes over the topics of its registry row before it opens the relay, since its consumer can deliver at once and a post on a topic that the session does not know is answered `done` and never shown.
  It also saves them, since a topic that only the row still named would be gone once the listener drops the row.
  The opening does not wait for that save: until it lands, the next start finds the topic in the row again.
  The listener registers a controller's notice topic only for the holder of its role, so a session without the role keeps that topic in its consumer's filter, or the notices that it is owed are lost.

- Each session of a process has its own outage of the records (`recordsOutage`), and hears of it only while it is the open one.
  A fork that cannot save its follows has no relay to show whether a message waits, so its refused save counts as a start that failed.

- A session's stop waits for an answer that is being posted to Dispatch and for its record, because an answer without its record is a message that the session seems not to have taken.
  It waits at most 3 s from its start, because a post can take 60 s: the worker shim kills its program 5 s after SIGTERM, and in a Claude Code pane the bridge kills Claude Code 3 s after SIGTERM.
  The wait comes after the deregistration, so a process that is killed in it loses only that answer or its record.
  It does not wait for a command or a side question that still runs.
  A side question that is still queued at the stop is refused, and the stop waits at most 250 ms for the post of that refusal.
  In Claude Code the stop first closes the mod link, which ends a run that the mod has not answered yet with an error, so there it waits, within the same 3 s, for the post that says so.
  Without host records, an answer that comes after the stop is still posted and noted while the process lives: without its note, the session that opens again would not know the message.
  With host records the stop waits the same way, since an answer on its way has no other chance where nobody opens the session again, and the records stay open until the answer is recorded (`answersPosted` in `src/claude-record-delivery.ts`).
  There the wait begins with the save of the answer, which comes before its post: the process ends as soon as its stop does, so an answer that is still being saved would otherwise wait for the next start.
  A save that the store does not confirm within 1 s of the stop holds the post back no longer, or the process would end with the answer neither saved nor posted.
  An answer that was saved before its post is sent again by the next start where the 3 s end first, in the same words under the same key, and Dispatch holds it once.
  A side question or a command that still runs then, or whose accept is still at Dispatch, holds back only the close of the records, for at most 6 minutes: while the process lives, its late answer or refusal is posted and recorded.

- One session has one way to Envoy at a time, and only one path of it is open.
  While no path stands, the session claims and gives back no role, its follows wait in its records and in memory, and the `envoy_*` tools that need the registry say that there is no path yet.
  The relay can still carry out a side question or a command when the path moves: `stillHandling` in `src/claude-record-delivery.ts` names it until it ends, and a native copy waits for that end.
  Before the relay asks a side question it saves a `hand-over`, so where the process ends first, the native path shows the question as a card and does not ask it again.
  While the records do not take that note, the question waits, as a command waits for its own.
  A `/clear` or a stop during that wait refuses the question; a path move does not, since the native copy waits for its end.
  A relay that closes because the path moves gives each open message back and tells no person, since the same session gets the message on the other path.
  On the native path the session's topics are the list that its records hold, and the listener hears of no topic, role or session.
  Until Envoy has given that list, they are the follows that wait for its answer, and a start on the relay registers those.
  The live view goes over the library: `src/native-stream.ts` gives the control subscription a connection whose orders and frames are the library's, and there a stop can come without a way to answer it.

- After a `/clear` on the native path the old session's way stays until the new session has opened, and the new one claims the held role with the old one's ID.
  So no other session gets the role in between.
  `reassertRole` waits while that claim is open, since its own claim does not name the old ID: after a resume it can reach Envoy first, and while Envoy is silent it fails the heartbeat.
  A session that another `/clear` leaves before it opened ends nothing: the next one claims the role from the session that still holds it (`passOn` in envoy-client's `src/host/session-transport.ts`).
  At any other change of session but a Codex `/new` the old way only closes, since the same session can come back for its role.

- A Codex `/new` on the native path ends the old session as a `/clear` does, where the process serves one thread at a time and no pod names the session.
  The plugin takes a change of session for a `/new` only where the start hook said `startup` or `clear`, a person's turn is the first one of the new thread (`personBeganAt`), and the old thread ran no turn at that moment.
  The start hook alone does not tell, since an agent's `create_thread` also starts a thread as `startup`, while the agent that called it still runs.
  Where that agent's turn is already over, the new thread's id in that last turn tells the same (`lastTurnNames`), and nothing ends.
  Nothing ends either where the time of one of these two turns cannot be read.
  A new thread whose first turn comes from Codex's queue ends nothing, also when a person types there later: the plugin hears of a thread only at its first turn, so only somebody who queues for that thread by hand can begin it so, and by the time a person types the old session can run elsewhere.
  A `/resume`, a side thread, a fork and a compaction end nothing.
  In the shared app server nothing ends a session, so a thread that was on the native path is not deregistered at the listener after its end (`noteSharedCodexNative`).

- A Codex session has the native path only where the program gives it to `runCodexEnvoyServer`, with a broker sign-in and without the thread file of a Legion worker.
  Its cards and messages go through the inbox and `codex queue` as on the relay, and each counts as shown once its row is in the rollout.
  The plugin can take back what waits in the inbox, and says "not known" for what `codex queue` has got.
  So the token request names only the relay unless the program sets `takesBackQueued`.
  Before a release sets it, a test against the pinned Codex has to show that a Stop takes a message out of Codex's own queue and names it to its person.
  A line of Envoy's own that starts no turn waits in the inbox for the next tool use, so an agent that uses no tool reads it in a later turn.
  The mail host reads another session's record through `src/codex/codex-left-records.ts`, which takes no lock, takes nothing over and writes nothing: a record that cannot be read there is "not known".

- Whether a message is a repeat, handled or stopped is the mail host's word on the native path: the plugin shows, types and runs what it is given.
  A card that the relay kept as a debt (`owed`) still shows first at a start on either path.
  The records decide what a person hears of a Stop (`untoldStops` in pi-shared's `src/stop-told.ts`).
  The answer to a Stop names what Claude Code gave back within 1.5 s (`WITHDRAWAL_SAVE_MS`), and a withdrawal that is known later is told to its person.
  The mod takes back one message by its event and never says `withdrawn` on a guess: a message that it cannot place ends as `stop-not-known`, and its person is told at once, or at a later heartbeat or start while Dispatch does not answer.
  The mod gives some messages up before it writes the Stop's note, so where Claude Code refuses that note, each of those still ends, as `withdrawn` or as `stop-not-known` (`giveUp` in `src/placed.ts`), and the others stay for the next request.
  A person's message that comes while the Stop runs ends the same way where the mod gives it up, and its person is told at once.
  Where the host itself asked for the message back, as at a move of the path, the mod's word goes to the host alone, and no person hears of a Stop.

- Subscribe to the session's relay subject before registering its ID.
  In Claude Code, read the ID from the shared `SessionIdentity` at each use, since `/clear` opens a new session ID.
  Pass the original NATS `Msg` to the relay's consumer because an object spread drops its `data`, `headers` and `reply` getters.

- In a Codex pod, Envoy registration, NATS subjects and Dispatch use the pod's recorded session because Cipher trades only for that session.
  The launcher names the Codex process that may register, including when Codex runs its app server in that process instead of using a shared daemon.
  A second Codex can use Dispatch without taking over message delivery.
  A shared app server gives the registration to one loaded thread at a time, preferring its previously registered thread on owner takeover.
  The inbox, transcript and Codex queue still use the recipient thread's Codex id.

- The Codex server and its standby have one stop, `beginStop` (`src/codex/codex-process-reads.ts`): stdin's end, each signal, a throw and each way out begin it, and it kills each `ps` they started in the background before the rest of their teardown runs.
  From then on `psLater` starts no `ps`, and its answer, `the process is stopping`, is no process gone.
  `bin/envoy-channel.ts` installs the signal handlers once, for the Codex modes alone, before the server's or the standby's first read, and they stay until the process exits: a signal once the stop has begun ends the process by that signal as soon as those `ps` have exited.
  The stop holds for the rest of the process's life, so a process runs one server or one standby.

- The mod's socket lives only in a directory its user alone can create in, never `TMPDIR` or `/tmp`: whoever binds the path first can read the conversation and prompt as the person.
  Claude Code 2.1.339 and later also refuse a socket whose link count is not 1, and neither Claude Code nor the mod says so.
  A file system that reports two links for every socket, as gVisor's 9p does, then leaves the session with no mod: no live view, no `btw`, and outside a Legion pane no message reaches the model.
  The remedy is a private local `XDG_RUNTIME_DIR` (mode 0700), the first base the socket is looked for in.
  In Legion an issue-pod role set to `claude` gets that private base: the runtime tells it `XDG_RUNTIME_DIR=/var/run/legion/state/claude-run`, its own state directory under the fixed root, which comes from the pod's memory volume and no other role reaches, and the role's start wrapper makes it with mode 0700 before Claude Code starts (`claudeRuntimeDir` in `packages/daemon/internal/runtime/sandbox/manifest.go` and `startScript` in the same directory's `plugins.go`).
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
  `LEGION_CLAUDE_SESSION_ID` cannot be that sign: only a pod sets it, and a claim that finds it waits for the mark that the pod's launcher writes beside a saved transcript.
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
