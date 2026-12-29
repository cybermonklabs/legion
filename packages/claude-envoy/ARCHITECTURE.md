# Claude Envoy architecture

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch: for Claude Code, what pi-envoy and pi-legion are for Oh My Pi.
It puts the session's Envoy messages into its conversation, makes a person's Dispatch post their own turn, puts the `dispatch` command on the Bash tool's `PATH`, and runs the Legion phase worker in a pane `legion claude-bridge` launched.
The Codex CLI plugin, `@sjawhar/codex-envoy` (`codex/`, `src/codex/`), is built from this source.
`AGENTS.md` has the rules, and `README.md` how each part behaves.

## Parts

- The MCP stdio server: the session's Envoy ingress and the `envoy_*` tools, and in a Legion pane the claim and the `legion` tool, on the Legion modules pi-legion runs (`packages/pi-shared/ARCHITECTURE.md`).

- The mod (`hooks/mod.ts`): a Claude Code mod the server reaches over a socket of the session's own, the only way a message reaches a terminal session's model.
  In a Legion pane, `legion claude-bridge` takes the deliveries instead.

- The build makes each role's Claude Code plugin from the sources an Oh My Pi role uses: pi-shared's role skill table, pi-legion's `agents/` and the pinned community skill releases.
  `LEGION_HOOKS` and `writeLegionHooks` in `scripts/build.ts` write the Legion hooks to `legion/roles/<role>/legion/hooks/hooks.json`.
  The shared `hooks/hooks.json` is for hooks that can run on a plain install, where there is no `legion` server.

- The Codex plugin is a package of its own: Codex's validator refuses a manifest naming its hooks file, so its hooks sit where Claude Code reads its own, and an npm install takes a package's root.

- An opt-in native Codex implementer runs a separate `legion` MCP server bundled with the worker's Claude Envoy build.
  Codex Envoy owns its thread's Envoy registration and Dispatch identity, and attaches the worker's role to that registration from a receipt containing the thread and role IDs.

## Invariants

- As in pi-envoy, inbound renders only through `renderInbound`, a person's turn comes only through `acceptUserTurn`, what a Stop told a person is read only through pi-shared's `src/stop-told.ts`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.
  Claude Code holds a message that waits for the running turn in memory alone, so it has no effect yet: its frame stays open until the message has its row or a Stop withdraws it.
  A repeat of that open frame takes its words from Dispatch's copy of the attempt (`readAttempt` in pi-shared's `src/stop-told.ts`), since Dispatch accepts an attempt once.
  A session without host records keeps them in `turns/<session>.json` (`waiting`) instead.
  Such a session's mod also remembers each event that it wrote in Claude Code's own store, and the server answers a card `done` once its line is in the transcript.
  A session has no host records where its Envoy id is not its transcript's id, or where it runs beside a Legion bridge older than the plugin: the plugin asks the bridge once, at its start, and such a session works as before.
  Where the launcher saves the session, the records are required, and no answer of the bridge turns them off.
  With records the mod remembers them only in memory, since the records find each message again: a card by its mark, a person's message by its saved UUID (`writeOnce` in `hooks/mod-writer.ts`).

- The shared host-record coordinator decides whether relay mail is handled; storage adapters only read, append and confirm.
  A Claude conversation receipt identifies a complete eligible transcript row, not a queued input or a mod response.
  A message is handled once a request of Claude Code has carried it and its row is on disk.
  While the process lives, the mod reports that request, and no row of the message counts before it (`carriedEnd` in `src/claude-record-delivery.ts`).
  After a restart, a row counts only where the resumed conversation still has it (`claudeConversation` in `src/claude-conversation.ts`): on the chain of parents from the newest row, or beside that chain and below a model answer in it, since Claude Code sends such a note too.
  Every reader asks `writtenRow` in `src/claude-rows.ts` who wrote a row and what its words are, and it goes by the writer that Claude Code names.
  Claude Code 2.1.358 stores a plugin's note once when it takes it, with its words as `heldContent`, and once more with the request that carries it: only the second line counts, since the agent has not seen the first.
  After a restart, a message whose first line the conversation has is not written again: Claude Code sends that line with its next request.
  That second line can follow the prompt that quotes the note, so `quotedNotes` in `src/claude-host-records.ts` looks both ways.
  A Retry of a message whose line Claude Code keeps back waits for that line, since it gets none of its own.
  Where a model answer follows and no request carried the line, the message goes back to Envoy, and its next copy is written anew.
  Local confirmation syncs that row; a pod asks its launcher to save it and reads the exact bytes back from the session database.
  The completion record is confirmed separately before the relay receives `done`.

- No step waits between the last check for a Stop and the launch of a command, so no Stop falls between them.
  Between the record of a started command and that check, the server also marks the command `started` in the turns file, the one entry by which a release without these records sees that it was started, so a return to it does not show the command as a card.
  A command runs on when its session is left, so all deliveries of one process share the commands that it runs: one that comes again waits for its own result, and only a command that no process runs any more is answered as not known.
  A message that a dead process or silent records kept from Claude Code for a minute after its take is late, by the host's saved time of the take.
  Late words show as a card; a late command does not run.
  If its record is still `queued`, its person is told that it did not run and can be sent as a new message.
  If `started` may have been saved, the person is told that its result is not known.
  Time spent only behind a running turn does not count.
  The file names each such mark in `host_records`, so a later takeover does not read it as something that release wrote, and this build decides nothing by it.
  One record holds the relay's position and every follow time, so a crash cannot save one without the other.
  Of the cards that wait for a request, the newest eight keep their frames open (`OPEN_CARDS_MAX`), since an edge listener leaves a session 16 frames unanswered and a person's message needs one of them.
  The text of an older one is saved in an `owed` record before its frame is answered, and the card stays unhandled.
  A start shows the saved cards first, in their order.
  A `/clear` takes them into the new session: its record holds them before the old one lets them go, so a kill between the two can show a card twice and loses none.
  At a `/resume` they stay with their session.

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
  Handled words that have only an ID are imported both as a message and as a comment, and a managed Codex handoff that needs one of the two takes the message.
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

- One place holds a person's message at each moment, and a Stop asks each place that can: the plugin's own queues, the mod or the bridge, and never Envoy.
  Its answer passes through the records last, so no place can name a message as withdrawn that the records do not hold as withdrawn.
  Dispatch marks the newest attempt that it made before the Stop, so the answer names a message only where the attempt taken back is that one and the session shows no copy of it.
  In a pod, the first copy of a message has an input UUID on record before it is sent, also as a card, and each later copy of the same words names it.
  Corrected words are a message of their own, with an input UUID of their own.
  So the bridge knows the copies as one message: a later one takes the place of one that still waits there or that Claude Code has not confirmed yet, and is refused once Claude Code confirmed one.
  A Stop calls no message withdrawn that Claude Code may have.

- A Codex conversation receipt identifies a complete row of one of the thread's rollouts.
  The return of `codex queue` means only that Codex stored the input, and the hook's output only that the hook wrote it.
  Going back starts another rollout under the same thread ID, and a fork's rollout names its source in `history_base`.
  The thread's records belong to one journal over all of its rollouts, so going back does not change it, while each row names the rollout that holds it.
  A hook's context labels a person's words with their message and attempt.
  Where the hook's own record of that context is lost, or names no identity because an earlier release put the message in the inbox, the label says which accepted attempt was shown.
  A label without an attempt, which an earlier release wrote, stands for the latest attempt accepted before the row.
  The reader takes each rollout of the thread whole, and each rollout of another thread only up to the point that names it, so a message that the source got after the fork still reaches the fork.
  A missing or unreadable rollout behind the thread makes its records unavailable, never empty, and so does the loss of a row that the records name.
  A rollout of the thread, or of an older thread of the session, that is there only in Codex's compressed form counts as unreadable, since a row that no record names would otherwise show again.
  Codex names a new session's rollout before the file exists, so a missing file at that path alone does not make the records unavailable.
  When a fork's records open, one look at its rollouts is enough, since Codex queues the SessionStart hook only once the fork's own rollout holds its history or the reference to it (https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/core/src/session/session.rs#L2162-L2179), and only that hook opens them.
  Codex writes on in a rollout that is archived or deleted while its session runs, so the transcript follower leaves its file only for a newer one.
  The reader keeps each rollout open and knows it by its inode, so it still reads one that is archived or deleted while the session runs.
  Opening a session's records again uses the store of the first opening, since only that store still holds a rollout that was deleted meanwhile.
  A rollout that holds a broken row, or whose last read failed, is read again from its first byte, since its end does not show whether an earlier row was put right.
  Only a file that is still at a path can confirm a row.

- A person's words carry no mark in a Codex rollout, so the server records each `codex queue` run of them before the run starts.
  A run without Codex's own answer that it stored nothing counts as one that Codex can hold.
  The completion itself names the run that its row used, so a crash cannot save one without the other.
  Codex writes an input's client ID in a row of its own, after the input, and gives words typed at its terminal an ID that is no UUIDv7.
  It takes its queue in order, so an input without a client ID belongs to the oldest open run of its words.
  A person can paste or quote a card, so words typed at the terminal are no card, and after a person's words in a hook context only a card's own mark counts.
  A queued post is no card either: a run names its message, and only the plugin's own card of that message prints the message's ID.
  The takeover reads an earlier release's runs before it reads the cards.
  A Codex delivery holds its place from the call that hands it over, so the next message does not wait for its row, and the cards of one turn share a hook.
  A message that finds the turn over, by its own look at the transcript or while it is prepared, first hands Codex what waited in that turn, so no message goes before an earlier one.
  A hook takes at most `HOOK_CONTEXT_MAX_BYTES` of cards, since Codex cuts the middle out of a longer context, and no row then shows a message that was cut.

- File-backed records use an OS advisory lock on a stable sidecar inode.
  The lock protects short read, repair, append and sync operations, and ends with its process.
  It is not a claim over delivery: no lock is held while a harness takes a message.

- In Codex, the shared host-record coordinator decides whether relay mail is handled; storage adapters only read, append and confirm.
  The completion record is confirmed separately before the relay receives `done`.
  Claude Code shares the server and the file store, and starts no session with records yet: it answers a repeat from `turns/<session>.json` and the delivery ledger.

- A Codex conversation receipt identifies a complete row of one of the thread's rollouts.
  The return of `codex queue` means only that Codex stored the input, and the hook's output only that the hook wrote it.
  Going back starts another rollout under the same thread ID, and a fork's rollout names its source in `history_base`.
  The thread's records belong to one journal over all of its rollouts, so going back does not change it, while each row names the rollout that holds it.
  A hook's context labels a person's words with their message and attempt.
  Where the hook's own record of that context is lost, or names no identity because an earlier release put the message in the inbox, the label says which accepted attempt was shown.
  A label without an attempt, which an earlier release wrote, stands for the latest attempt accepted before the row.
  The reader takes each rollout of the thread whole, and each rollout of another thread only up to the point that names it, so a message that the source got after the fork still reaches the fork.
  A missing or unreadable rollout behind the thread makes its records unavailable, never empty, and so does the loss of a row that the records name.
  A rollout of the thread, or of an older thread of the session, that is there only in Codex's compressed form counts as unreadable, since a row that no record names would otherwise show again.
  Codex names a new session's rollout before the file exists, so a missing file at that path alone does not make the records unavailable.
  When a fork's records open, one look at its rollouts is enough, since Codex queues the SessionStart hook only once the fork's own rollout holds its history or the reference to it (https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/core/src/session/session.rs#L2162-L2179), and only that hook opens them.
  Codex writes on in a rollout that is archived or deleted while its session runs, so the transcript follower leaves its file only for a newer one.
  The reader keeps each rollout open and knows it by its inode, so it still reads one that is archived or deleted while the session runs.
  Opening a session's records again uses the store of the first opening, since only that store still holds a rollout that was deleted meanwhile.
  A rollout that holds a broken row, or whose last read failed, is read again from its first byte, since its end does not show whether an earlier row was put right.
  Only a file that is still at a path can confirm a row.

- A person's words carry no mark in a Codex rollout, so the server records each `codex queue` run of them before the run starts.
  A run without Codex's own answer that it stored nothing counts as one that Codex can hold.
  The completion itself names the run that its row used, so a crash cannot save one without the other.
  Codex writes an input's client ID in a row of its own, after the input, and gives words typed at its terminal an ID that is no UUIDv7.
  It takes its queue in order, so an input without a client ID belongs to the oldest open run of its words.
  A person can paste or quote a card, so words typed at the terminal are no card, and after a person's words in a hook context only a card's own mark counts.
  A queued post is no card either: a run names its message, and only the plugin's own card of that message prints the message's ID.
  The takeover reads an earlier release's runs before it reads the cards.
  A Codex delivery holds its place from the call that hands it over, so the next message does not wait for its row, and the cards of one turn share a hook.
  What Codex's own queue is given is on record first, so a server that starts later looks for it there before it gives the message again.
  A Retry waits for its first attempt in the same way, also in the server that gave it:
  the first attempt's line answers for both, and the Retry goes to Codex only once Codex has the first no more and wrote no line of it.
  A message that finds the turn over, by its own look at the transcript or while it is prepared, first hands Codex what waited in that turn, so no message goes before an earlier one.
  A hook takes at most `HOOK_CONTEXT_MAX_BYTES` of cards, since Codex cuts the middle out of a longer context, and no row then shows a message that was cut.

- File-backed records use an OS advisory lock on a stable sidecar inode.
  The lock protects short read, repair, append and sync operations, and ends with its process.
  It is not a claim over delivery: no lock is held while a harness takes a message.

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

- The role records a wait declaration in the private native thread journal before calling the daemon.
  If the reply is lost, the lifecycle can reconcile an exact standing wait from the daemon.
  Receipts remain pending when the standing wait cannot identify their declaration.
  A PostToolUse take reserves its inbox receipt before moving the item.
  The inbox settles the take after the native app server reports successful hook context for the parent turn and the lifecycle matches its digest with the protected receipt.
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
  Envoy opens the journal on several connections from one thread, so a write transaction there never gives up the thread before it ends: a second one would block the thread that has to commit the first.
  A queue attempt gives up the thread once before each try for the journal's lock and then checks the queue, so a queue that closed before the last check stops the attempt.
  From the last check to the add nothing gives up the thread: a close after the commit would leave an attempt that nothing sends again.
  The inbox sweep can retry the same ID after Codex refuses the input before insertion or reports that its 100-slot queue is full.
  If the worker dies between recording the attempt and recording its reply, submission stays uncertain until Codex supplies evidence.
  The queue reply settles admission, and only exact parent consumption or confirmed hook completion settles a managed take.
  A delivery key exists only for an authenticated Envoy envelope and is independent of the native message ID.
  When the reminder adopts an authenticated daemon owed response, it records the observed wait in the protected thread directory for the active launch generation.
  The bridge writes a private consumption receipt after the native app server reports the exact parent input, preserving the declaration sequence and update acknowledgment version.
  When the sequence is zero, it also copies the same-generation observed wait.
  The lifecycle prefers the sealed target and then the declaration sequence.
  Recovery can use the exact observed wait in a zero-sequence receipt, so a later owed response cannot retarget the input.
  Queue acceptance or removal does not confirm consumption.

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
  A registration reaches the chain only through the session's `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`), which joins the registrations asked for while one waits into one and sends it inside the chain, so no step inside the chain asks the lane for a registration: it would wait for itself.
  Ending a visit at its DELETE invalidates its registration even before the shared identity changes, and a retry waiting in the chain must still be owed when it sends.
  A follow is saved before its registration as well as after it, since a session that changes during the registration skips the later save.
  The session takes over the topics of its registry row before it opens the relay, since its consumer can deliver at once and a post on a topic that the session does not know is answered `done` and never shown.
  It also saves them, since a topic that only the row still named would be gone once the listener drops the row.
  The opening does not wait for that save: until it lands, the next start finds the topic in the row again.
  The listener registers a controller's notice topic only for the holder of its role, so a session without the role keeps that topic in its consumer's filter, or the notices that it is owed are lost.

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
  In Legion this would hit an issue-pod role set to `claude` once the pods' Claude Code pin reaches 2.1.339: its socket goes under its `CLAUDE_CONFIG_DIR` on the issue volume, which is 9p under gVisor (`claudeConfigDir` in `packages/daemon/internal/runtime/sandbox/manifest.go`).

- No hook process trades this machine's device login: one detached reader per session does (`hooks/detached-reader.ts`), started so that it is no process of the hook's tree, group or session, and it exits only once the login's lock is let go.
  A host ends a hook at its timeout or on a cancel, and a trade may be refreshing the login, which spends its refresh token: an end before the new one is saved ends the login at the next refresh made more than five minutes later.

## Decisions

- The MCP server serves no Dispatch tool: the model reaches Dispatch only through the `dispatch` command, built from the same `@legion/envoy-client` CLI as pi-envoy's.

- No permission relay: no reply path here authenticates its sender, so one would let an unauthenticated Envoy payload approve tool use.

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
