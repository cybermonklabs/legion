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

- The Codex plugin is a package of its own: Codex's validator refuses a manifest naming its hooks file, so its hooks sit where Claude Code reads its own, and an npm install takes a package's root.

- An opt-in native Codex implementer runs a separate `legion` MCP server bundled with the worker's Claude Envoy build.
  Codex Envoy owns its thread's Envoy registration and Dispatch identity, and attaches the worker's role to that registration from a receipt containing the thread and role IDs.

## Invariants

- As in pi-envoy, inbound renders only through `renderInbound`, a person's turn comes only through pi-shared's `acceptUserTurn`, for a frame, or `recoverReservations`, for a reservation the session saved, each on the body Dispatch stored, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.
  Claude Code holds a message that waits for the running turn in memory alone, so its frame stays open and `turns/<session>.json` keeps the text that `acceptUserTurn` returned, until the message has its row or a Stop withdraws it.
  A repeat of that open frame takes its turn from the kept text, since Dispatch accepts an attempt once.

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
  The relay acknowledges the take after the native app server reports successful hook context for the parent turn and the lifecycle matches its digest with the protected receipt.
  Failed writes return items to the inbox, and startup preserves unresolved handoffs owned by the same parent across Envoy and lifecycle restarts.
  Before accepting a person's managed message, Envoy retains the exact keyed Dispatch request and any known wait target in the private parent-thread journal.
  After restart, the same authenticated session can use Dispatch's retained response, after checking the accepted message, attempt, and session.
  If Dispatch answers that request only with "already accepted", the message comes as a card, once.
  Nobody was shown it, and more tries would end in a notice with its summary.
  A kept handoff serves only the event that it was made for.
  So a Retry of a taken message, which Dispatch refuses, comes as a card of its own.
  Before inbox staging, Envoy transfers the accepted body and its wait target to one native client ID, which a server take keeps across fallback and restart.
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
  Each refusal and each failed result the mod answers carries the class of what it may have written, `nothing` or `maybe`, set where the refusal is made, the one place that knows, and the server tells a Send that never ran by that class alone, never by the refusal's words (`ModWriteClass`, `hooks/mod-protocol.ts`): Claude Code's drops, and another plugin's, reach the mod as free strings that no match on their words could class.
  A refusal or result with no class, as an older mod's, reads `maybe`: a plugin updated in place can pair such a mod with a newer server, and a missing class read as `nothing` would tell the person that a Send that may have run never did.

- In a Legion pane, the delivery queue hands each line to the bridge once the line before it is written, never waiting for its answer (`src/envoy-channel-server.ts`).
  The bridge's own queue keeps the order, holds a line behind one Claude Code has not decided and reports it held, saves it across a restart, lets it pass an undecided line at that line's bound, and a Stop withdraws a queued line there.
  A Stop names a Send withdrawn by this session's own record only where no host may hold it: a Send handed to the bridge or the mod, by this process or an earlier one, and beside a bridge that takes receipts a restored plain reservation still reserved or a line whose connection ended unanswered, is withdrawn only on that host's own answer that it removed the Send untaken, the bridge's withdrawn lines or the mod's withdrawn rows, since the host's cancel can end with Claude Code starting the Send (`src/attempt-record.ts`, `src/user-turn-router.ts`).
  Where no such answer names it, the Stop names nothing of it, and the Send is never handed over after the Stop: before that answer the Stop saves it left unknown, or, while a write of this process still holds it, covered until that write ends, and left unknown where the write ends unanswered or with an answer after which it may have written (`UserTurnState.stopCovered`).
  Its own row then gives it its outcome, as does a row of its words for a terminal Send the mod may have taken as a prompt, under the same-words rules, where no other Send of those words in flight may own that row; or else the cannot-tell reply comes at its bound, which the bridge's answer at its own bound sets where that answer can still come, and otherwise the person's wait start, saved with the Send, plus the bridge's 30 s (`UNKNOWN_SEND_BOUND_MS`), so no reply comes while the host may still start the Send.
  Where records are kept, once that cannot-tell reply is on its way to Dispatch or posted, a Stop names nothing of the Send, also where the bridge answers that it removed the line untaken: Dispatch would record the withdrawal over a reply that says the Send may have run, and the person would read Not run (`cannotTellPosting`, `src/user-turn-router.ts`).
  The bridge's removal then posts its late withdrawal reply once, after Dispatch has answered the cannot-tell reply (`withdrawnLate`).
  A queue that waited for each answer would keep a Send behind an undecided line out of the bridge's sight, with no held line for the person.
  A line still waiting for the bridge's answer when the connection to the bridge ends is offered again with no failure counted toward the relay's give-up, since the bridge read it and may still hand it to Claude Code (`src/legion-inbox.ts`).
  The inbox pairs each answer with the waiting line it names by that line's id, never by the order the lines were written (`src/legion-inbox.ts`), since several lines wait on one connection at once.
  A frame handed to Claude Code through the mod (a person's slash command, a BTW, a pick) keeps no order the bridge keeps, so it waits for each earlier frame's first answer, and every frame queued behind it waits with it.
  While they wait, the queue announces each of these frames to the bridge on a connection of its own, under the id and row ids its line carries or would carry, so the bridge reports it held as it reports a queued line; the announcement is display state alone, and the queue still delivers the frame.
  A frame of a line ends its announcement only once the bridge has answered that line, so the bridge holds the line before the announcement ends, and a close that raced the line cannot clear the frame's hold.
  Every line carries the person's wait start, taken as the queue accepts the frame (`wait_start`), since a frame can wait in the queue before its line is written, as behind a card whose cut body is read whole first.

- A record still reserved that no write of it may have run, one never handed over or one whose every write was refused having written nothing, holds no Send at any host, since every save of the turn file fsyncs the file and its directory and no host write starts before the handed save's fsyncs return.
  So in a terminal session and in a pane whose bridge takes no receipts a Stop withdraws and names such a record at once, also while the restore's read of the transcript is pending, and a record an earlier release saved, which shows nothing of its writes, waits for that read.
  While that read is pending no Stop withdraws a handed record, or beside a bridge that takes receipts any restored reservation, by this session's own record: the Stop marks the handed Send its frame would hand over once the read finds no row of it, and beside that bridge a restored reservation the bridge may hold, so no frame hands it over after the Stop, and it is answered as a Send the Stop left unknown is (above).
  The Stop answers the person only once its withdrawals, covers and marks are on disk, since Dispatch marks Not run each Send the answer names and a restart after the answer must find each of them: they share one save, which goes again on the write queue until one lands, and they stay in memory meanwhile, where every frame and recovery pass reads them.
  A save that fails posts no error reply, and where no save lands the Stop sends no answer, and Dispatch's own bound on the Stop answers it.

- A terminal Send a Stop left unknown, which the mod may have taken as a prompt, waits for a row of its words under the same-words rules (`src/user-turn-router.ts`).
  It waits until its cannot-tell reply is due, the same bound in a group of Sends of the same words, where a live member still waits its own answer plus 10 s, so a row of those words that comes after it is no Send's, and the reply is final.
  Its mark saves, in the same write, the key its words are matched on, a SHA-256 digest and never the words, so a restart waits for that row again with that same bound, and Sends of the same words after the restart join it.
  The restart takes that wait up only where it can count the Sends of those words in flight again: where another saved record still awaits an answer whose words the file does not keep (a handed or prompt-taken Send, or a mark an earlier release saved with no digest), or a row held before the restart is linked to a mark of those words, the mark rests on its cannot-tell alone, so no row goes to a Send it may not be.

- Every registry write goes through the session's one `serialized` chain: the listener merges topics and never removes one, so a write out of order restores what was removed.
  Nothing in the chain waits without a bound, since shutdown's deregistration queues behind it.
  A registration reaches the chain only through the session's `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`), which joins the registrations asked for while one waits into one and sends it inside the chain, so no step inside the chain asks the lane for a registration: it would wait for itself.
  Ending a visit at its DELETE invalidates its registration even before the shared identity changes, and a retry waiting in the chain must still be owed when it sends.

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

- Every body the mod posts fits Claude Code's own limit, 4,194,304 characters (`MOD_POST_CHARS_MAX`, `hooks/mod-protocol.ts`): Claude Code 2.1.310 and 2.1.311 refuse a longer `$.http.fetch` body before it leaves the process.
  A step's snapshot holds the step's whole text so far, so a whole snapshot of an answer past the limit would never reach the live view, and the answer would never settle there.
  Each snapshot carries each text and reasoning part only as far as the live view shows it, the agent stream's own 16,000-character cut (`modStepPartText`), since that cut is all any reader of a snapshot takes.
  Every other event is read whole, a row by its words and a pane card by the digest of its text, so one too long for a post crosses in pieces, one post each, and the server joins them before any reader sees the event (`src/mod-link.ts`).
  An answer to a request too long for a post goes as the reason it cannot be posted, which the request's caller rejects with, of class `maybe`, since the answer it replaces may be a write's.
  A post whose `$.http.fetch` throws all the same, as on a socket a plugin restart closed, is told to the server in the next post, since a mod has no surface of its own to say it on, and the server's stderr says the post failed, with its size, what was lost with it and Claude Code's error, and names the limit only where the post was over it.
  The mod's queue holds at most 2,048 events while it cannot post them and drops the oldest past that, since the live view rebuilds from the session; the next post tells the server how many went, by kind, and the server's stderr says so, so no event is dropped with no word.

- A Send's native write is saved, and its write receipt posted, only once its transcript row is durable (`src/claude-transcript.ts`), since Claude Code never fsyncs its transcript.
  Each transcript has one syncer, since Linux reports a writeback error once to each file open when it happened: the bridge, where it takes receipts, and otherwise the plugin, which keeps one handle to the file open from its first sync until the session ends.
  A failed fsync holds unknown for good each Send whose row it may have lost, since a retried fsync can succeed without writing the pages the kernel dropped.
  The turn state saves each failure before the Send's answer, so a restarted plugin holds the same Sends.

- The plugin asks the Legion bridge for take receipts only where the bridge names its own inbox (`src/legion-inbox.ts`), since a variable inherited from an older bridge's parent advertises nothing.
  With such a bridge, a held answer holds a delivery rather than refuse it, and only the bridge's settled or refused line decides it: while any delivery is held, the plugin keeps a receipts connection open, and the turn state (`src/user-turn-state.ts`) keeps the held deliveries, so a restarted plugin opens it again.
  The turn state also keeps since when the bridge has held at least one of the session's held deliveries unanswered without a break, so a restarted plugin's late accept of a Send that waited behind that hold still says so (`handled=behind_bridge_hold`, pi-shared's `acceptUserTurn`); a delivery the bridge answered taken or `transcript_unread`, which the plugin only watches, is held no more.
  It keeps the reason a reservation's first accept stated for coming late beside the reservation, so the retry of an accept Dispatch failed without committing states it too, also after a restart, and the Send runs as the person's own turn rather than as a card.
  A Send's write receipt then waits for both its durable row and the bridge's durable take, and the bridge's settled line gives both.
  Before acknowledging that line, the plugin saves any row id it names, the write-receipt retry and the bridge's take, also where only the line's attempt identity remains and this process holds no hold or reservation, but for an attempt it handled whose reservation it retired: that attempt has no receipt to post, and a reservation made again would have recovery ask Dispatch about it at every heartbeat.
  A restarted plugin posts that saved retry without another settled line, and clears it once Dispatch confirms the receipt.
  Dispatch takes a repeated receipt of the same attempt idempotently, so a crash after the post and before its retry is cleared changes no outcome.
  A Send the bridge answers `transcript_unread` is watched the same way, with no hold of its frame: its write receipt follows the cannot-tell reply, at the bridge's later settled line.
  Where an echo or a result naming the Send proves its take only after that answer or line, the bridge sends a `taken` line of the take, which the plugin posts as the attempt's taken receipt over the cannot-tell reply, or in its place where that reply has not posted, until the settled line's written receipt replaces it.
  A Send the bridge answers taken is watched the same way, with no hold of its frame: the bridge sends a settled line of that take too, and the write receipt posts at the Send's own row or at that line, whichever comes first, since the plugin hears of the row only over Claude Code's mod link, which may be down.
  A Stop whose bridge answer withdrew a Send watched after a `transcript_unread` answer takes its attempt where it is the message's only candidate, records its withdrawal and names it, and the bridge's refused line of it, which waits for any Stop still waiting for the bridge's answer, then posts nothing more (`src/envoy-channel-server.ts`, `src/user-turn-router.ts`).
  A message the bridge withdrew that no attempt of this session accounts for is left out of the Stop's answer, which still answers the Stop and names every withdrawal it identified: no record of this session holds that withdrawal, so naming it could show Not run a Send this session could still write, and the bridge's own answer of the line, to the frame this process holds or as its refused line to a watch, posts that withdrawal's reply once.

- Beside a bridge that takes receipts, a line that hands a person's Send over is marked `rehand_uuid`, since Claude Code skips a uuid it has read: the bridge may hand it to Claude Code again under a row id of its own after Claude Code dropped it for good, and the plugin saves that id before it acknowledges the bridge's announcement of it, so it reads each row under that id as the Send's own (`src/user-turn-router.ts`).
  A Send whose write is recorded while its receipt waits for the bridge's take, with no hold of its line, goes to the bridge once more after a restart, and when a frame of it comes back, marked `row_seen` and with no content, which the bridge never hands to Claude Code; only that take posts the receipt, so recovery does not keep asking Dispatch about it.

- A line of a person's Send this session accepted as its user's turn is marked `handoff_record`: when the bridge asks, before it writes the line, the plugin records the Send's handoff in Dispatch and only then acknowledges, so Dispatch's gone deadline can tell a Send that may have arrived from one with no record of a handoff (`src/legion-inbox.ts`, `src/user-turn-router.ts`).
  Beside a bridge that asks for the record, a Send whose accept reserved a write receipt owes that record and reaches Claude Code only after it, also across a restart, since a Dispatch that reserves write receipts serves the route.
  While Dispatch does not take the record, that Send, and every line behind it, waits in place: the record is asked again after 1 s, each wait doubling up to 30 s, with the receipts connection kept open and its other lines acknowledged, and stderr names the held Send once, and again once Dispatch takes its record.
  A rate limit, an authentication failure, a 5xx, a timeout, a Dispatch that is down, and a 404 or 403 that something in Dispatch's place wrote each wait with no bound, since such a Dispatch may still take the record, so a lasting authentication failure holds the session's queue until the credentials work again.
  Dispatch's own refusal for good, of a message or attempt it cannot find (`404 MESSAGE_NOT_FOUND`) or from a caller that is not the accepting session (`403 ACCEPT_FORBIDDEN`), gives the Send up: its reservation is retired with no reply owed, stderr names the cause, and the plugin acknowledges the bridge's line `handoff_refused`, so the bridge retires the line unwritten and the lines behind it go on.
  That ack costs no compatibility: no released bridge sends a handoff line, and a bridge that does not read the ack holds the line, since it writes one only on its `handoff` ack.
  A `404 NO_ROUTE` from Dispatch's own router can come from an older replica during a rolling deploy, so an owed Send waits on it too, but only until that router has answered handoff records so for ten minutes (`HANDOFF_ROUTE_RECHECK_MS`), longer than a rolling deploy lasts, on one clock for the whole plugin from its first such answer since Dispatch last took a record or answered an accept with its handoff pending.
  The Send then goes with no record, stderr names it, and its record is asked again on the same timer, holding nothing, until Dispatch takes it or the attempt settles: a Dispatch rolled back while a pod keeps this release's image takes no record and shows the person no held line, so a wait with no bound would keep that Send and every later line from Claude Code with no word to the person.
  The start of those ten minutes is kept in memory, so a restarted plugin waits up to ten minutes again.
  A Send whose accept reserved no write receipt, as a Dispatch with no write receipts answers it, owes no record: on such a `404 NO_ROUTE` it goes with none at once, and for ten minutes no such Send asks again and no accept asks Dispatch to hold a handoff pending, which no record could then end.
  In a session that keeps records, a Send Dispatch answered with its handoff pending gets its record before its hand-over in the same way, its frame held in place in the frame queue while the record waits, so no later frame overtakes it.

- A frame of a person's Send whose attempt this session holds reserved, and has not counted written, is recovery's whatever fails it: it is answered `nak` with no failure counted toward the relay's give-up and no failure notice (`src/envoy-channel-server.ts`).
  Only the Send's own outcome settles that reservation: its take and write, a refusal with its reply, the cannot-tell reply, a Stop's withdrawal or Dispatch's gone deadline, which a recovery pass or a later frame of it reaches, so a notice that the Send is not coming back would be false.
  A lasting drop is the Send's own outcome too, and its frame counts toward the give-up, whose error reply settles the attempt failed.
  The give-up and its notice stay for a frame of which the session holds no reservation, as an agent's message or a card, and for an attempt whose reservation has settled.
  Of those, a line the bridge may still hold or could not record (`src/legion-inbox.ts`), and a Send a release before write receipts recorded handled of which Dispatch or Claude Code's transcript cannot tell yet whether Claude Code has it (pi-shared's `UserTurnUndecidedError`), which a redelivery's read decides, count toward no give-up either.
  The failure notice of a person's Send's frame names the Send's Dispatch message and attempt where the Legion bridge reads the frame's event id, since the bridge holds the Send's line by its message id, never the frame's event id, and keeps the notice of a Send it holds from Claude Code.

- Where the bridge's last answer of a person's Send names Claude Code's lasting drop of it and the frame is given up, the channel server posts the Send's error reply on Dispatch, naming the drop, before the failure notice (`src/envoy-channel-server.ts`, `src/user-turn-router.ts`).
  The reply never goes through the session's inbox, whose hook could drop it too, and the frame is answered `done` only once Dispatch holds the reply.
  A reply whose post fails is saved owed, and a later recovery pass posts it only while Dispatch shows the attempt accepted and unsettled, so an attempt that something else settled gets none.
  A Send this session keeps as its card gets that reply only where Dispatch shows the attempt not accepted and unanswered, since a reply would fail the attempt where some process of this session accepted it.
  A card the bridge never wrote because it cannot tell whether Claude Code has the Send gets the cannot-tell reply where Dispatch shows the attempt unanswered and either not accepted or accepted with no write receipt, as a release before write receipts accepted each Send: that reply's reason fails nothing, and such an acceptance reads delivered while nothing has told whether Claude Code has the Send.
  It posts too where the attempt's one answer is this session's own moved-Send reply, which says only that the relay closed before Claude Code had the Send: Dispatch puts the cannot-tell reply in that reply's place, and another session's moved-Send reply stays the attempt's answer.
  Either reply whose read or post fails is saved owed, and each recovery pass tries it again on the same terms.

- A Send that a release before write receipts accepted, which saved no reservation of it, becomes the person's own turn only where no row of Claude Code's transcript holds its words (`HandledSendRecovery.words` in pi-shared, `src/user-turn-router.ts`).
  Where a row holds them, nothing but the words ties that row to the Send, which may be another input that said the same, so whether Claude Code has the Send cannot be told: its frame hands Claude Code nothing, as a turn or as a card, records no write or take, and the attempt gets the cannot-tell reply on the card's terms above.
  The same holds where Dispatch already holds the attempt answered with the cannot-tell reason, and where the bridge answers such a Send's line `transcript_unread`, since recovery holds no reservation to answer it from.
  Where this session recorded a row delivered as the message by identity (`deliveredRowLink`, `src/user-turn-state.ts`), as it records the row of a Send's turn or card that the Legion bridge wrote and a row Claude Code's mod named as the Send, that row is the Send's: a frame of an attempt Dispatch holds accepted that comes back then hands Claude Code nothing and posts no reply, so the Send runs once and the cannot-tell reply never says of it what is not so.
  A row is the message's by identity where its id is one the Legion bridge writes a line of the message under, or the id the bridge handed an attempt's line of the message over again under (`row_uuids`), or, for a row under Claude Code's own id, where its writer named the row as the message, which the turn file marks (`exact`).
  A row recorded as the message by its words alone, as a release before write receipts recorded each row it linked to a Send and as this release records the prompt row of a Send an idle terminal session took, is no such row, since another input may have said the same; it still shows that a row of the Send's words reached Claude Code, which the transcript may no longer hold, so the Send gets the cannot-tell reply whatever the transcript holds now.
  A Send such a release recorded handled and never accepted, as a stop between the two leaves it, goes by the same check, which decides whether pi-shared makes its late accept (`handled=before_receipts`).
  So does a Send whose first accept Dispatch answers with such a release's acceptance naming a reply, as Dispatch answers a repeat accept: a new pod's turn file died with the old pod's disk, so it holds no record that the release handled the attempt, and this session's own moved-Send reply in that answer settles nothing.
  The turn state then records the attempt handled by such a release (`recordBeforeReceipts`, `src/user-turn-state.ts`), before the reservation goes, so each later frame of it, after a restart too, goes by the same check and never becomes a card.
  A recovery pass that Dispatch answers so records the same and leaves the Send to its frame, since no pass hands Claude Code a Send as the person's turn: that frame's accept never decided the Send, so the session never acknowledged it, and the listener delivers it again until the session does.
  A Send of pictures alone is checked by the links its body gives them, which its own turn and its card both write, and one with neither words nor a link keeps its card.
  Where Dispatch or the transcript cannot tell whether Claude Code has the Send, since a read of either fails, Dispatch refuses the recovery for a reason that says nothing of the Send, or its answer says nothing of the attempt, such a frame stays unresolved, with no turn and no card, and the session announces it to the bridge on a waiting line with reason `undecided_input` until a redelivery's reads decide it, so the person reads the Send held rather than delivered (`src/user-turn-router.ts`).
  Where Dispatch shows the Send's outcome already reached the person or lies with another attempt or session, or holds an acceptance with a write receipt, which a release with write receipts made and may have written, the frame hands Claude Code nothing, as a turn or as a card, and posts nothing.
  Any other such frame no read can decide keeps its card, which shows the Send once.

- In a terminal session and in a pane whose Legion bridge takes no receipts, a Send this session holds reserved, with its write receipt still to post, has one record in the turn file (`attempts`, `src/user-turn-state.ts`), and one function reads every answer of it from that record: its frame's, a recovery pass's, a Stop's and a give-up's (`decide`, `src/attempt-record.ts`), so no two of them can answer it differently.
  A pane whose bridge takes receipts keeps each Send's receipt alone beside the bridge's own record of the Send, and its Stop and give-up keep their own conditions.
  The server knows which kind of bridge it has before it builds the turn state, and builds the state of that kind (`RecordTurnState` or `ReceiptTurnState`), which the router branches on.
  Each state of the record is saved before the step it allows, so a death or a failed save between the two leaves the earlier state for the next frame or pass to act on, and never a step that no record shows.
  What the hosts answered of the Send's writes is saved with its record (`wrote`), and one predicate beside `decide` reads from it and from the class of the answer that ended a write whether nothing of the Send was written (`nothingWritten`), so a terminal session's refusal tells the person the Send did not run, or puts its record back to reserved for another hand-over, only where no write of it may have run.
  An answer after which a write may have run keeps the record handed, and no frame hands the Send over again: a mod failure of class `maybe`, as a call that threw or an answer too long to post, is saved as such and gets the cannot-tell reply, and one a Stop covered is left unknown.
  A Send handed over with no row of it after a restart is handed over again only where a guard keeps its second write from reaching Claude Code twice: in a terminal session the mod's write-once record of the write's Envoy event, from which it answers a second write of that event (`writeOnce` in `hooks/mod-writer.ts`), where that record may cover it (below); in a pane whose bridge takes receipts that bridge answers a line of an attempt its journal holds (`answeredFromJournal`, the daemon's `recovery.go`); and in a pane whose bridge takes no receipts but writes each line under the attempt's own id (`InboxRows` `attempt`, `src/legion-inbox.ts`), that id guards it.
  The mod keeps that record only under an event id, so the handed save keeps the Envoy event id of the frame that hands the Send over, or none where that frame carries none, and no record in another state keeps one; beside the mod `decide` hands a restored handed record over again only to a frame that carries that same event id, and only where the mod gave that write no answer, as where the server died or its request timed out while the mod went on, which leaves the mod's own record of it (`writeOnceMayCover`, `src/attempt-record.ts`).
  Otherwise, as for a frame with another event id or none, or a write the mod answered with a failure, after which it keeps no record, the Send is handed over no second time and gets the cannot-tell reply at its bound, and its frame meanwhile sets it awaiting a row of its words again, so such a row that comes first takes it with its write receipt.
  The mod saves its record of an event after the write it makes (`remember`), so a death between the two can write the Send twice: that gap is the accepted bound on an unsaved write.
  The answer to such a write says whether the mod's record of it saved, and one that does not say, as an older mod's, reads as unsaved.
  Where its store refuses to read the record of an event a frame names, the mod writes nothing and answers a failure of class `maybe` that carries the store's words, which the server writes to stderr, since the mod has no surface of its own: while the store fails a Send gets the cannot-tell reply rather than run, and none runs twice.
  The mod keys that record by the session's id, which a `/clear` moves, so a Send handed over again after a plugin-only restart, with a person's `/clear` inside the same Send's life, is written twice: a known limit beside that gap.

- A released bridge, in a pane whose bridge takes no receipts and names a line by the message's tag (`InboxRows` `message`), ignores the tag, writes each line under a fresh uuid and keeps no journal, so nothing guards a second write there: such a pane never hands that Send over again, and it gets the cannot-tell reply once, as for a row of its words the restore read finds (`unguardedPane`, `src/attempt-record.ts`).
  That answer is final: where records are kept only the Send's own synced row supersedes a cannot-tell reply, such a bridge writes no row under the attempt's own id, and a row of its words never does.
  Such a bridge also answers that Claude Code ended the step without taking the delivery where the step ended before Claude Code echoed a line it wrote, which Claude Code may still start, so that answer leaves the Send handed as an unanswered write does: no frame hands it over again, and it gets the cannot-tell reply.
  The plugin knows that answer by its exact words alone, one constant matched whole, since such a bridge sends no code, and only where neither the attempt-rows nor the receipts variable names the bridge's inbox: beside a bridge that journals its lines the same words follow a non-take its journal proved, and the Send is offered again.

- Where records are kept, a Send's own row recorded by identity decides it before anything else: a row under its attempt's own id, under the id the bridge handed its line over again under, or a row its writer named as that attempt, never a row of the message's tag alone or of another attempt of the message, as a restart between that row's record and the write's leaves it.
  Such a row shows the Send reached Claude Code: it is taken, its write recorded once the row sync finds the row in the transcript, and its write receipt posts.
  Where the row sync finds the row missing, as a machine crash before the transcript's fsync leaves it, the Send gets the cannot-tell reply once, recorded, with nothing handed over.
  Where that row lands later and a sync finds it durable, it supersedes the cannot-tell reply: the take is recorded as the live path records it, and the write receipt posts once.
  Beside a bridge that takes receipts and writes each line under the attempt's own id, the cannot-tell reply of a Send a Stop left unknown is superseded the same way: its own row, live or at a recovery pass's read, also after a restart, or the bridge's settled line of its line, records its write over the reply, and the write receipt posts once the bridge's take is in, since that bridge syncs the rows.
  The reply of a Send that bridge answered `transcript_unread` stays until the bridge's settled line, since the bridge said no sync covered its row.
  The answers hook lists a targeted message only once a take marker or a saved row shows it taken, so no write is saved without its take, and a restart records the take of each Send its file shows ran (`syncedWrite`, `src/user-turn-router.ts`; `takeOwed`, `src/user-turn-state.ts`).
  A row the mod stamped as the message alone, as it stamps a card's in a terminal session, is that card's: it decides only whether a Stop may withdraw the card (`cardRow`), and nothing for another attempt of the message.
  A Send the mod took as a prompt, and one a held row was linked to while it wrote, come last, and after a restart get the cannot-tell reply too.
  A give-up posts no give-up reply where the record holds a row, a link or the prompt mark, since Claude Code may have the Send; a recovery pass answers it from that record.

- At each save the turn file also keeps the fields the previous release and a bridge that takes receipts read, derived from the records and never read back where records are kept but for one field (`src/user-turn-state.ts`): going back to that release keeps what it recorded, and a pane that restarts beside a bridge that takes receipts, as an upgrade does, gives each Send it may have handed over the cannot-tell reply once, unless the Send's own row shows it written, and hands none over again, since that bridge's journal never saw the earlier bridge's line.
  Beside each record saved written the file confirms its take (`take_confirmed`), since this plugin's own sync made its row durable, so that bridge posts its write receipt without asking for a take of its own.
  That field also keeps each record confirmed after its Send ran, and is the one field read back where records are kept: a confirmed record keeps no other sign that its Send ran, and a restart needs that sign to record a take that a process ended before recording.
  A file of those fields alone, as a pane beside a bridge that takes receipts saves it, restores where records are kept with each reserved Send owed the cannot-tell reply and never handed over again (`restoredRecords`), until a read or a live row finds the Send's own row: that row is its write, so a take syncs it and posts the write receipt once, and once the reply has posted, a sync that finds the row durable supersedes it with that receipt.
  A sync that supersedes a posted cannot-tell reply and fails, or that a process end cuts off, runs again at the next recovery pass, which records the Send's take as the live path records it.
  One that finds the row missing runs again in that process only once that row is found, since each pass would otherwise wait out the sync's bound again for a row nothing has written: at the row's own append, which the router matches to the record resting on it (`observe`, `src/user-turn-router.ts`), or at a recovery pass, which reads the transcript once for it with no wait and no fsync (`readLandedRows`).
  Either way the row supersedes the reply with one write receipt.

- Where records are kept, a Send that a file of those fields alone holds written while its receipt waited for that bridge's take (`take_pending`) rests on its own row, whose sync comes before its receipt, since no bridge's take of it can come where records are kept.
  Its recorded write counts as written only where a read of the transcript holds that row or the one the bridge handed its line over again under: the restore's read, which a pane's restore makes for such a Send, or a recovery pass's single read with no wait, as in a terminal session, which makes no restore read.
  Then that receipt posts once whatever Dispatch answers, as the agent's own reply or a host refusal settles such an attempt with its receipt still pending.
  The pass reads for such a Send also where a Stop's withdrawal of it owes its answer apart from the receipt (`withdrawn_after_write`), as the restore's read counts it, so its receipt posts, and so does the Stop's reply where Dispatch holds the attempt accepted and not settled, in whichever order the pass reaches them.
  Where no read finds such a row before something decides the Send, nothing counts the write: the take's sync of the row decides it where Dispatch holds it unwritten, and an attempt Dispatch answers settled is confirmed with no receipt.
  A Send whose withdrawal owes its answer apart from the receipt and that no read counted keeps its withdrawal instead, and the Stop's reply posts where it is owed and Dispatch holds the attempt accepted and not settled, with no sync.
  A write counted on evidence other than its own sync, a read, a live row or a watch's take, whose sync in a recovery pass then finds the row missing, becomes the owed cannot-tell reply, which drops that count, and the pass walks it again once its walk ends: where recovery asks Dispatch, an attempt still unwritten there gets the reply once, and one something else settled is confirmed with nothing posted.
  A Send a Stop withdrew keeps its withdrawal there, since no answer replaces a withdrawn record: only the count drops, and the walk gives the Stop's reply where it is owed and Dispatch holds the attempt accepted and not settled.
  Only a session whose bridge takes receipts watches a Send its bridge answered `transcript_unread` (`late_writes`); where records are kept, a restore neither keeps nor saves such a watch.
  A watch whose take came, on the Send's own row or the one the bridge handed its line over again under, is the exception to the owed reply: the Send rests on that row, which the bridge's settled line proved written, so its row is synced and its write receipt posts once, whatever the file's receipt state says and whatever Dispatch answers; a Send the file holds withdrawn keeps its withdrawal, unless that withdrawal owes its answer apart from the receipt (`withdrawn_after_write`), and every other watch is dropped.

- Where records are kept, an error reply's post is recorded from the record standing once it posted (`answerPosted`), never as whatever record stood before: an owed answer of that kind becomes posted, any other record before its answer becomes that answer posted on its row, and a record its own row's sync already moved to written or confirmed stays as it is.

- In a terminal session, where the mod writes a person's Send, and in a pane whose released bridge writes each line under a fresh uuid (`InboxRows` `message`), the row a Send becomes carries no id that ties it to the Send, so a row is the Send's by its words only for a Send whose write's answer names no row, one the mod answered "prompt" or the bridge answered taken, and only for a row that came after that Send's write began (`src/user-turn-router.ts`).
  The bridge's taken answer then waits for the row's sync, as the Send's own row's does, and the write receipt posts once.
  While a Send of a row's words still writes, the row may be that Send's own, which only the write's answer can tell, so the router holds the row until that write ends: an answer that names the row makes it that Send's, and once no Send of its words writes, the row goes to the Send of its words whose answer named no row, or to none.
  While more than one Send of the same words is in flight, written with no row yet or still writing, no row of those words can say whose it is, so every such row is held until as many have come as there are Sends, and they then go oldest first, each to a Send whose write began before it; a Send leaves the group when its write ends with no take, but for one that ended with no answer, when a Stop withdraws it, when it takes a row by its own id, or when its wait ends.
  A Send whose write ended with no answer, as at the mod's late answer or a released bridge's line left unanswered or answered not taken, stays in the group while its record is still handed, since its row may still come: it counts against the rows of its words, so none goes to another Send until as many have come as there are Sends, but it takes none of them and carries no held row's link, since its own frame decides it, and the row that falls to its place is no Send's.
  It leaves once something moves its record on: its next write's answer, a Stop's mark or withdrawal, or a cannot-tell answer.
  Each Send awaited by its words, alone or in a group, waits `ROW_SYNC_WAIT_MS` (10 s) from its own write's answer, so a group's bound is its latest member's answer plus that wait, and a Send that joins late gets its full wait; one whose write ended with no answer counts until `UNKNOWN_SEND_BOUND_MS` (30 s) from its person's wait start, so a group with one ends no earlier.
  A Send whose row has not come by its bound gets the cannot-tell reply once, with no write receipt: a recovery pass past the bound saves it, for each member of a group with fewer rows than Sends that awaited a row, and then posts it, and a Send whose save fails stays out of every group and take until the next pass saves it; a Send whose write ended with no answer gets no reply there, since its own frame decides it.
  The pass runs with no timer of its own, so the reply comes up to one heartbeat (`SESSION_HEARTBEAT_MS`, 90 s by default) after the bound, and `ENVOY_HEARTBEAT_MS` changes it.
  That answer is final, since no row that comes later can say whose it is.
  Where only its words tie a row to a Send, its handed record keeps their digest, so after a restart, which cuts its write short, that Send counts in its words group as one whose write ended with no answer, until its frame or a Stop decides it.

- Before anything acts on a held row, the turn file records it as a link by its words in the record of each Send of its words in flight then (`src/user-turn-state.ts`), any of which the row may be.
  A Send's link stays while it writes and, once its answer names no row, while the row is held, and goes where its write ends any other way: rejected, refused, withdrawn, or answered with another row.
  The links tag no row and are no take, and the row's record, or the end of the hold with the row no Send's, ends them.
  A restart that finds such a link cannot tell whether Claude Code has the Send, so the Send is handed over no second time and gets the cannot-tell reply once: from its frame where one comes back, or from a recovery pass, since no frame comes back of a Send the mod took as a prompt, whose frame the relay settled (`src/user-turn-router.ts`).
  The same holds for a Send the mod took as a prompt before any row of it came: the record saves the mod's answer before the frame is acknowledged (`RecordTurnState.promptTaken`).
  No Stop withdraws such a Send, linked or answered (`UserTurnRouter.canWithdraw`, `src/envoy-channel-server.ts`); a death before the link is saved still hands the Send over again.
  The live view draws a held row only once the router has decided it: once, with the message decided, and before every later frame (`src/agent-stream-runner.ts`).
  No read of the transcript draws the held row or any row after it meanwhile (`src/claude-transcript.ts`).
  The write's own bound, or a group's, caps the hold, and a stop of the view, the end of the mod's events or the end of the conversation draws what waits then, with the message the router has decided by then, if any.

- A line that hands a person's Send to the Legion bridge gives the time of its frame's envelope (`published_at`, `src/user-turn-router.ts`), so after a run of a bridge that kept no journal, the bridge's first-start rule can weigh a restored row of its words written no earlier than that time, less the difference the listener's clock and Claude Code's may have, and answers the line `transcript_unread`, never writing it, where such a row may be the Send's; an older bridge ignores the member.

- A card's line to the Legion bridge gives the time Envoy's stream stored its frame (`stored_at`, the relay's `Envoy-Stored-At`), the NATS server's clock and never the sending host's (`src/envoy-channel-server.ts`), so after a restart whose read of the restored transcript keeps failing, the bridge lets a card past the delivery that read left owed only where that time proves the card newer than its journal's newest read; an older bridge ignores the member.

- No hook process trades this machine's device login: one detached reader per session does (`hooks/detached-reader.ts`), started so that it is no process of the hook's tree, group or session, and it exits only once the login's lock is let go.
  A host ends a hook at its timeout or on a cancel, and a trade may be refreshing the login, which spends its refresh token: an end before the new one is saved ends the login at the next refresh made more than five minutes later.

## Decisions

- The MCP server serves no Dispatch tool: the model reaches Dispatch only through the `dispatch` command, built from the same `@legion/envoy-client` CLI as pi-envoy's.

- No permission relay: no reply path here authenticates its sender, so one would let an unauthenticated Envoy payload approve tool use.

- `.omp-plugin/plugin.json` declares an empty `mcpServers`, so Oh My Pi starts no server from this plugin: the server needs Claude Code's session identity, and Oh My Pi gets Envoy from pi-envoy.

- A Codex plugin server copies its build's `dist/` and `package.json` out of Codex's plugin cache into the plugin's state directory and runs its children from the copy (`src/codex/codex-runtime.ts`): Codex deletes an old version's directory when it installs a new one, also under running servers.
  The copy is per build, not per version, since a local marketplace installs different builds under one version.
  Each process that runs from a copy records itself in it, and a copy goes only when none of the processes it records still runs and it was last touched three days ago or more; a deleting server moves the copy away whole first, and when a starting server touched it meanwhile, puts it back, or leaves it where it moved it when the path was made again, since that server may work in it.
  Codex's hook check reads the version's own directory, so nothing in the plugin keeps a running session's hooks after that deletion.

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
