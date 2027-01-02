# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener.
pi-envoy, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or registration lane.
The `dispatch` command bundle is in `@legion/dispatch-client`; the source modules are here until a later map moves them.
This package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay, the delivery ledger, durable host records and the topic policy the hosts share.
  A host keeps for itself only how it shows a card, warns and persists, but the Oh My Pi plugin holds more of the records than that (below).
  The Oh My Pi, Claude Code and Codex plugins keep durable host records (`src/host/`).
  A Claude Code session keeps none where its Envoy id is not the id of its transcript, or where it runs beside a Legion bridge that is older than the plugin; there it answers a repeat from the delivery ledger.
  With records, a host adapter stores them and finds or confirms exact conversation rows, shared policy decides whether a delivery is handled, and the ledger's saved file or entries are read only to take them over.
  The running part of the records (`src/host/record-runtime.ts`) joins the delivery, the store hold and the outage line to one session's journal, waits for a message's own line, and saves the follows, the relay position and each loss that the agent was told.
  Oh My Pi's plugin runs on it and supplies the journal.
  Claude Code and Codex have a running part of their own (`packages/claude-envoy/src/claude-record-delivery.ts`), since there a message's line is not its record.
  Each of the two plugins has its own copy of the rule for which hand-overs of an earlier process have no end yet (`earlierHandOvers` in `packages/pi-envoy/extensions/envoy.ts`, `openHandOvers` in `claude-record-delivery.ts`).

- Role mail and session mail (`src/native/`): the session's side of the role service and of its own mailbox, by which a session holds a role, follows topics, reads its mail and confirms what its host has handled.
  `openSessionMail` (`@legion/envoy-client/session-mail`) opens all of it over one connection, and "Role mail" and "Session mail" below say how it is divided.
  A plugin opens it once a sign-in names the native path, and session mail's host side also uses its types, its clock and its sign-in.

- Session mail's host side (`openSessionMailHost` in `src/host/session-mail-host.ts`): what the native library calls, over a session's durable host records.
  "Session mail host" below has the rules that a plugin keeps.
  `src/host/session-mail.ts` holds the types between the two: the library's own, and the fields that the host reads and the library does not give yet.
  It settles each message by the rules that the relay's hosts use for a repeat, a command and a Stop, and the plugin's harness supplies what differs between the programs (`SessionMailHarness`): it shows a line, takes one back, runs a command, and speaks to Dispatch.
  Which messages the program carries out for Dispatch is one rule for every plugin (`isPersonsTurn` in `src/delivery.ts`): a person's direct message, and each side question, whoever asked it.
  A Stop takes back only those that a person wrote, so a side question of another session keeps its place and gets its answer.
  Mail to the own address of a session that this one did not replace waits for that session, on every host and in both forms of the address (`isOtherSessionsSubject`).
  It shows nowhere here, and Dispatch is not asked for it.
  Each `save` of the library is one record, so a crash keeps all of it or nothing, and a line that the agent is owed is shown from the record, also after a restart.
  An append that got no answer is looked for in the store by its record id before it is tried again, since what reads `view.records` in an older build applies the second copy too and could so follow an ended topic again.
  A record that its schema refuses never goes to the store: the call that wanted it fails, and a message that needs it is refused for good, so neither holds back other mail.
  That holds for a result of the harness too.

- On the host's side, a `hand-over` record without an end marks its message as a possible repeat at the next start, also one that a program saved for a subagent's message.
  A card that the host gives has one from before the harness queues it, and it ends with the message, or with a second record once the harness has given the card back unseen (`takenBack`).
  Two cards get theirs later: one that the harness takes over where it already waits, and one of Codex, which saves it only where the card could not be taken back.
  A harness that saves one for each card says which of these messages it knows not to have shown, and those come again without the mark (`knowsHandOver`).
  A harness can save a card that waits long for the agent (`owe` of `show`): the host saves the card's text as `owed` and answers the library, and the card stays with the harness until its line stands.
  Dispatch gives no take for a side question, so the host asks for none and saves a `hand-over` before the question runs: one with that record and no answer is a card at the next start, and does not run again.
  The relay of the same program can still carry out a side question or a command when the path moves, and the program can still hold a person's message that the relay typed.
  The harness names that work with `stillHandling`, and a native copy waits for it and takes its outcome, so nothing is asked, run or answered twice.
  Where the relay gives the work up, the copy is put off, and when it comes again the record decides.
  A person's message that waits in the program from the path before is taken over before Dispatch is asked (`takeOver`), since its line can be written while Dispatch answers.
  It can then still wait for an earlier message here, and a Stop or a move back in that time asks the program for it as well.
  As the path goes back to the relay, the native host lets a Stop that is under way end, gives back what the harness has not begun (`handBack`), and stays open beside the relay only until what it began has ended.
  The relay's copy of such a message waits for that end (`untilEnded` of the session's transport) and then reads the record, and no other message waits.
  A Stop on the relay therefore asks that host too (`stopUnfinished`), and the waiting copy counts as withdrawn only where the record says so.
  It also ends each saved card of a person that has not shown yet (`openSavedCards`).
  The next native path and the end of the session close that host first, and then the record decides as after a restart.
  A harness takes up an attempt that this session accepted before only where the host says so: the records hold no end, no Stop and no line of it, and no other copy of it is open.
  Losses of one mailbox, or of one role, of which the agent has not read yet are one line: the host takes the line of the first back, and saves all of them in one write once the joined line stands.
  That line has the id of each of them, so a kill before the write shows none twice.
  A line on topics that slept names those of the list that the library had when it asked for its mail, not what the agent changed since.
  Where the loss comes with a list, the line names the topics of that list, so it leaves out one that Envoy has put off.
  Where a corrected return of a project comes before the agent has read the first one, the host takes that line back.

- A card carries a mark for each name of its message (`marksOf` in `src/host/card-correlation.ts`), and Claude Code's mod tells two cards with one event id apart by the first mark alone.
  Only the native path knows the digest of the publication, so its mark comes last: else a card that one path is still writing has another name on the other path, and is written twice.

- For session mail, one place says whether the agent has a message: its row in the conversation, then an answer that is owed, then a saved end, then the records of the sessions that this one replaced.
  A start, a repeat and a Stop all ask it.
  So a command whose card stood when a crash came before its answer is still answered, and a Stop never says of a message with a row that it did not run.
  Where the line of a message would say that it may be a repeat, or that another session has handled it, a Stop says that it does not know whether the message ran.
  It says so too where it cannot learn that in time, for example while the session before still ends: Dispatch waits only `AGENT_STREAM_INTERRUPT_ANSWER_MS` for the answer to a Stop, so `stop()` ends before that, and never says "not run" on a guess.
  A save that takes longer goes on after the answer.
  A message that comes while a Stop runs is not in that Stop's list, and the program can still take it back in the same step.
  The host then saves the words of the Stop as an `owed` answer and ends the message, so its person reads the end while the session goes on, and no later start shows it (`endGivenUp`).
  Where a Stop does list the message, that Stop alone ends it, and its person reads one end.
  A Stop that failed leaves its messages in the program, and the next Stop or the next move asks for them again (`mayAskBack`).

- Mail of a session that this one replaced is read as that session's own, and a line says that it may be a repeat, except where this process ended that session itself.
  A command in such mail does not run, since Dispatch lets no session take an attempt of another: the host answers in its own session's name, as a follow-up without an outcome.
  A Stop that takes back such mail tells its sender in the same name, since Dispatch passes over a withdrawal of another session's attempt: one write saves the words of the Stop as an `owed` answer and ends the message, and the message is not in the list that `stop()` gives.
  Dispatch stores an answer in that name only if the listener names this session among the successors of the one that the message was sent to, and otherwise refuses it for good.

- A message or a loss that the harness rejects for a moment holds back the messages behind it, of the session's mail or of the same role: the host puts them off too, and the library gives all of them again in their order.
  A loss behind it is put off as well, and so is what comes of the same mail before each of those has its answer.

- At a start the library gets back the saved list and the changes that have no answer yet.
  It always gets a time from which mail can be missing too: the last saved one at which Envoy confirmed the session's list, also without a saved list.
  Before any such time it is the one at which the host noticed that its record was lost, or else that at which the session first opened its mail: each can be too early, and never too late.
  The host saves that first time before it opens the mail, and does not open it while the save fails: a program that stopped before its first list would otherwise leave a later time to its next start.
  The library also gets back the newest record of projects that the host saved, and `lost` only where the host has none.
  If such a record stands when the host finds that its record of messages was lost, or is saved after that, the host itself tells once what may be missing.
  The host never saves such a time as a confirmed one, so a line on missing mail still says "or earlier" where nothing was confirmed.
  Envoy can tell one loss twice, in a page and with a list.
  The second line is left out where the first one covers its time (`tellsLoss`) and the agent surely has not read that one (`isUnread` of the harness).
  Where the page's line still waits for the agent, the list's line is saved as owed all the same, and the record of the page's line ends both (`linesToCome`): a program that stops before that tells the loss at its next start.
  If Envoy names a last handled message that the record does not know, the record counts as lost, from its first time on, unless a completion in it is of the session's own mailbox (`logStoredAt`): then the conversation was put back.
  Each message of that mailbox waits for this check, also where a Stop takes it back, so a start that stopped before the check leaves no such completion.
  A saved list, `repeats`, and completions of the relay or of a role can stand without the check, so they do not count.
  After a role that this session held is lost without a name, nobody may hold it, and the library claims nothing by itself.
  So the host claims it again at once, and the agent reads of the loss, and that the session holds the role again if the claim succeeds.
  A second such loss within a minute of the claim is told and waits for the agent: a host that cannot keep the role would claim it without end.
  A role that an earlier session of this program still has is claimed at once in that session's name, once for each such session, and the agent reads nothing of it: a claim of the session in between may never have reached Envoy.
  A message shows what its `envelope` says, and a CI event without its text shows in place of its reference the line that names it and says why.
  That line has the source `github`, as the event's own text has: with the source `envoy` of the reference, the next program after a crash would not know the event again, and the agent would read it twice.
  A copy of a comment can name the key of the mention that this session had for a role (`mention_dedupe_keys`), and the host then finds that mention by it, whether the copy is the session's own mail or the role's.
  If a project's return is timed before its loss, the line puts the earlier time first; it changes neither saved time.
  A topic that the library adds back after Envoy's list had lost it is told, although the saved list has it: its messages can be missing, and another program of the agent can have ended it on purpose.
  A refusal that answers no change of this session, as of a topic that only Envoy's old path had, is told once for each move to this path; each removal is told.
  A topic that the service takes off leaves the list of the same save too, and its line shows.

- A session's outages (`src/host/session-outage.ts`): one memory of who told that no messages arrive, for each session of a program and for both paths.
  A silence is told by the path controller, by the library's heartbeat or by the library's mail.
  The library counts a message that waits for the agent behind a long tool call as silent mail, so the host tells no silent mail while the harness has one (`isHanded`), and tells it after the last of them where it still stands.
  The agent reads one line when the first of them tells it, and that messages arrive again once each has told its end: a heartbeat can be answered while the session's mail still stands still.
  The session's record names an outage before its line shows, and the end after that shows, so a program that resumes the session tells an end that is still owed: for the session's own mail, and for a role once it holds that role again.
  The line of an end carries the id of its outage, and a program that resumes the session first looks in the conversation for the ends that the record still owes, so a kill between the line and its save repeats nothing.
  A refusal of the path, of the sign-in or of the session is told once, also during a silence, and has the same one end.
  The record names each refusal by its outage and the digest of its words before its line shows, so a program that resumes the session does not tell it again before that end.
  A start looks for those lines in the conversation too, and does not count one that a kill kept out of it.
  Mail or news from Envoy, and a silence that the path controller tells, end that memory: the same refusal is told again after them.
  News that the library already had when Envoy refused ends nothing: a save that was under way then, and each one that begins within a second of the refusal or of the end of such a save.
  A path or a sign-in that was refused works again once a connection stands; missing rights and a refused session can last on a connection that stands, so only mail or news from Envoy ends them.
  A line that did not reach the conversation does not count as told: it gets no end, and the next source that tells the silence writes it.
  An end waits until its line is known to stand, and the line of the next silence waits for that end, so the agent reads them in order.
  An end that did not reach the conversation stays owed: the next mail or the next connection tells it again.
  Where the same silence stands again by then, the end of that one is the end of both.
  A library that has stopped tells no end.
  So its silent connection then counts as the path's silence, and so does the silence of a role of which the agent has read; one of which it has not read is forgotten.
  The path's silence ends as soon as a connection stands, on either path.
  Silent mail that a stopped library leaves behind ends when a relay stands.
  Under a new library it ends after 150 seconds of one unbroken connection, since a library tells silent mail after two minutes; if this one tells it too, only its word ends it.

- A role's silence is in the same memory.
  One outage silences the roles too, and their own requests go out again up to 60 seconds after the connection is back.
  So a role's silence is told only after 90 seconds without an answer in which no silence of the session stood, and those begin again in full once the session's last one has ended.
  A claim that Envoy answered while it does not count the role as free yet is no silence: the agent reads once that it is pending, and then that the session holds the role.
  The agent also reads that the session holds the role where the claim had no answer for two minutes, or where the plugin says with `tellGrant` that its tool has stopped waiting.
  The plugin can give `tellGrant` words of its own, such as which role was given up for this one: a grant is told once, in those words or in the host's.
  Where another session has a role that this one asked for just before its program ended, the agent reads the host's line alone.
  `src/host/session-roles.ts` holds what the agent knows of each role, its open claims and the claims that the host makes again.
  The line on a loss is saved before it shows, so what follows it for that role waits until it has shown.
  A role that is lost, refused or given up ends its silence without a further line.
  After a loss that names no holder the agent also reads that the session holds the role again.
  Once a lost role is claimed again, only a silence that begins after that claim is told.
  After a refusal the library keeps asking for the role and tells its silence once, so a further claim of the agent leaves that silence as it is.

- Transport selection (`src/host/transport-path.ts`): a session gives each connection path-filtered broker token functions.
  A token reaches a connection only when its answer selects that path, with authority on native.
  One decision picks the path and its servers together (`choose`), and a factory dials the `servers` of its input, so path and address cannot differ.
  Neither list stands in for the other, since a NATS client may use any server of its list.
  Without a server for the native path the token request names only the relay, and an answer that names native all the same starts no transport and is told as an unavailable path.
  A selectable path change closes the old transport before a new factory starts, and the newest answer after that close decides which one; ordinary drops stay inside nats.js or the native library.
  Every answer that reaches a connection, also one read from the broker client's cache, counts as the newest one, so no later decision follows an older one.
  A connection that stands keeps its token while an incomplete renewal is held back, and a relay that stands is kept until native delivery modes are known; a relay that still dials or has dropped is closed.
  Factories honour their signal during startup and report each connection's up and down transitions, including its first admission.
  The controller tells the agent of a silence only after two minutes in which no transport runs, since the native library tells its own outages and two sources would tell one outage twice.
  A native start that keeps failing counts as such a silence, since no library runs to tell it; a relay that fails to start or loses its connection is not told.
  It adds none to a notice that the path is unknown or unavailable while that notice stands.
  Delivery modes are read from a function for current presence, never used to restart a running native library.
  A pending mode update retains the last known list, since removing a capability from presence makes the library refuse queued mail in that mode.
  While a session has no path, a tool that needs one names the reason of the last failed trade (`noPathYet`).

- A signed-in session of a released plugin (Oh My Pi, Claude Code or Codex) without a server for the native path runs no controller: it starts its relay itself (`relayAlone` in `src/host/transport-path.ts`).
  A list that the session leaves out counts as no server (`nativeListLeftOut` in `src/envoy-settings.ts`).
  It names only the relay in its token request, and its listener, NATS and Dispatch clients share that one trade.
  Where the answer names native all the same, it starts no relay, tells its agent that once with the reason, and asks again after 30 seconds.
  A connection that stands goes on, and nothing is told while its token lives.
  An answer with the problem `try_again` is a token that the hub refuses, so the session trades once more without a word on paths, once for each such answer, and its relay takes that token.
  It does not where its own record says that it was on native (`wasNative`), or after the hub has refused that second token while it was alive: then it waits for an answer that names its path.
  A session without a broker sign-in, one whose token comes from a file, and a Codex session that Legion starts name no path.

- The released plugins pass the native library to their sessions as `releasedNative` (`src/host/native-build.ts`).
  Its modules load at the first step on the native path, so a session on the relay loads none of them but the clock.

- Session transport (`openSessionTransport` in `src/host/session-transport.ts`): the one owner of a session's way to Envoy where the plugin has the native path.
  It joins the path controller, the session mail host and the library, and the plugin supplies its harness, its records, its sign-in and the start of its relay.
  A session without a server for the native path opens none and starts its relay itself.
  The mail host stays open until the library has stopped, since the library's last receipts need the host's answers.
  Where another session takes this one's place, that session's record names this one before this one ends: a stop in between then loses no mail.
  An end that Envoy did not take is not sent again, since the new session names the old one at each start until Envoy has answered for it or the old one has run again.
  The old session ends once the new one is open, each role that moves has a word there, and the old host has answered each call that it had open: its answers do not count any more after its end.
  It waits five seconds for the opening, and five more for the rest.
  A further session that replaces the new one opens only once that move is over, or after ten seconds, since until then the role is still on its way and the ids of that move are missing.
  Where the new one had not opened yet, it never will: the further session takes the place of the session before it, claims the roles from that one and ends it (`passOn`), over any number of sessions that never opened.
  A role is taken by force only at the epoch that its lease has just named, so a holder that came in between keeps it.
  `opened` runs at each opening of the library, and the plugin says there again which roles it wants: a library that opens after a time on the relay knows none.
  `roleAnswered` says of a role whether this session holds it, for what the plugin keeps only while it does; while the host claims a lost role again, it says nothing.
  `awaitsRole` names a role that the plugin asks for again until its holder lets it go: the host does not tell the agent that another session holds it, and the registry gives such a claim up only where the plugin says so (`giveUpClaim`).
  `claimUnderWay` has the words for that time, so that a tool that is asked who holds the role does not name this session.
  A tool that is asked to claim the role in that time waits for this claim instead of taking the role.
  An order of the live view comes with `reply` where Dispatch waits for an answer.
  The answer goes out on the connection that the library holds then, since a Stop can end long after its order, and `reply` gives false without one.

- One list holds the deliveries that `envoy_inbox` answers (`src/host/session-inbox.ts`), on either path.
  The host names the sender in its own form, and gives the identity of a message where a repeat must not be listed again.

- The native registry (`src/host/native-registry.ts`): it stands in the place of the listener's client for the topics and roles of a session on the native path.
  Its topics are those that the session's records hold as followed; the session's own address and a role are none of them, and neither is a subagent's address, which the plugin names.
  Where a role is lost and the host does not claim it again, the registry answers the next soft claim, the heartbeat's, as refused and sends none: the plugin then drops the role, and only its agent claims it again.

- Dispatch access: the HTTP client, the `dispatch` command and its settings, bundled by `@legion/dispatch-client`.
  The source modules are here; this package holds the credentials, error types and the config file reader they use.
  An issue read takes the links in texts from the server's short form, which bounds the mentions alone, and every link set on purpose to the issue from the graph read, so no number of mentions hides one.
  Where the server has no short form, the read says that the links in texts are unavailable.
  Where the short form runs past the server's time limit, the read asks for it once more without the mentions, and says that they were not read.
  The links that end at a part of the issue, such as a check, come from the graph read with `within=true`; a server that refuses it leaves the read as it was.
  The client reads two forms of the graph read, a list of links and a list of the things that hold them,
  because the second is to replace the first at the same address and an installed command has to outlive that.

- Credentials: `@legion/cipher-client` exchanges a machine's identity or presents a token written by the session runtime.
  The broker gives a token a past time only to a trade that names one, so a read command asks `GET /api/v2/me` for the past time of its token only where it did not trade that token itself or named one.
  In token-file mode, each HTTP request and each new NATS connection takes its own snapshot of the file; no client-side renewal runs on a live connection.
  Every Dispatch and listener HTTP attempt, including the local proxy's upstream request, disables connection reuse: Bun can replay an idempotent request after a kept connection breaks, but its one-use proof is already spent.
  Only an explicit retry in the client or proxy can send another attempt, with a fresh proof and the original idempotency key where the write has one.
  A path-selecting host opts into a new trade before an admitted token could be presented again on redial.
  Until that trade answers, its dials end before CONNECT with the error code of a missing token file: a server with a fallback user admits a CONNECT that has no credential, and that user may read other sessions' mail.
  It presents the admitted token again only where the newest answer is native with another list of projects of the same person or service, the admitted token has not expired, and the hub has not refused it since: the hub takes no token of another list while it holds the session's old one.
  That token is the last one that the hub admitted on native; it outlives its transport, and counts only for the same session acting for the same person or service.
  For a token that a person approved, `on_behalf_of` also holds the sign-in, so after a new approval the old token does not count, and the session waits until the hub frees the old list.
  An answer for which the admitted token stood in is not used again after the next drop, so each reconnect asks the broker first and can still find the relay.
  Until the connection is back, the credential then gets the admitted token as the answer, since the native library ends its role calls once it sees other rights; the next planned renewal brings it the new answer.
  An unpresented renewal survives its planned reconnect; callers without that option can still redial with a live token while the broker is away.
  The credential tells its token functions each token that a connection stood with, since another sign-in has a credential of its own and cannot know it.

- The Envoy tools' descriptions, one wording for every host; the Envoy skill (`skills/envoy/` at the repository root) supplies the working guidance they leave out.

It depends on `@legion/contracts` and `@legion/cipher-client`, and on no host package.

## Invariants

- The shell runner accepts one command at a time for each session.
Each host supplies the session identity, working directory and shell environment.
  Hosts check the sender before invoking the runner.
  The runner checks for a managed worker, shutdown and a session change before execution.
  The command releases its place when it exits.
  A slow handover to the agent cannot hold the reply or block the next command.
  If the session closed before the report was ready, the reply says that the agent did not receive the output.
  A timeout or host shutdown stops the command's process group.
  Stopping a model turn does not.

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.
  On the native path a card writes its sender's role with that role's project, which it reads from the sender's claim: the message's own project is the one it was sent to.

- A host without records answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed; otherwise it answers `nak` and the frame stays on the stream.
  The consumer redelivers what is not acknowledged, so the delivery ledger records what the host wrote and keeps a frame from showing twice.
  A ledger save waits for the one before it and is dropped once the host has left the session or stops, so each host calls `leave` first: that hands over at once what no save holds yet, frames and followed topics alike.
  `leave` and `followedChanged` answer whether the change was saved, and the agent is told `FOLLOW_NOT_SAVED` where it was not.

- A frame that tells of a gap or a replaced stream moves the session's saved place at once only where the host answers that it stored the notice.
  A place saved before the notice would lose it at a kill, so a host that only holds the notice in memory, or cannot tell, answers nothing, and the place moves with the next message that it writes.
  A loss without a listener key has its own notice ID.
  The saved position keeps the waiting notice separate from the last confirmed loss.
  On the first stream or the current stream, the client waits for that save before it answers `received`.
  A failed write returns `nak` so the listener can send the frame again.
  After a failed save, the client retries the write before it accepts another frame, even when the listener omits the gap flag.
  The cursor stays before each refused frame until its redelivery.
  After a restart the client uses the same ID, even if the listener no longer reports the loss.
  Oh My Pi saves the notice in its replay journal.
  Claude Code confirms it at the next turn after the write.
  Codex keeps the line in the thread's inbox until a hook writes its full output.
  An unread line starts no turn.

- A host with durable records makes the effect durable, commits its completion record, then answers the relay `done`.
  A conversation effect names its original session, journal incarnation and exact saved entry or byte range.
  A side question or command names the confirmed Dispatch answer instead.
  Admission releases the next harness handoff without settling the earlier frame.
  A copy that waits for the outcome of an earlier message, such as a Retry of a question whose answer is still open, is admitted as soon as that message is, so it holds up no later one.
  A storage outage keeps the frame pending with progress and never enters delivery failure give-up.
  While the records do not answer, one hold (`createStoreHold`) stops the whole session: no other message shows, no command or side question starts, and nothing is answered `done`, since what the session handles then could not be recorded and would come again.
  One caller asks the store for all of them, so the store is not asked once per message.
  A call that the store leaves open for more than a few seconds counts as no answer too, so a lock that another process keeps, or a sync that hangs, holds the session and is told like a refusal.
  The agent is told after a minute without an answer, and that minute starts again at each answer, so a call from before an answer never tells again of an outage that is over.
  The time that a host's records were silent counts from the question, not from the refusal, and calls that overlap count once (`createStoreSilence`).
  A command that has waited for 60 seconds of such silence does not start.
  A row that changed or is gone is an answer of the store, so it holds only its own message.

- One function, `hostRecord` (`src/host/records.ts`), makes each record of a host.
  It decides by the record's kind whether a build that does not know the kind may pass over it, or has to stop at the file.
  What a host asks of its records has one rule beside the others in `src/host/`: `queuedCommand` finds the text that is saved for a command that has not started.

- One function, `sendDispatchAnswer` (`src/host/dispatch-answer.ts`), sends the answer to a side question and the outcome of a command on every host with records.
  While Dispatch does not answer, does not accept the session's sign-in, or runs an older build that has no route for the answer, it sends the same text again until the session ends.
  On the relay the message's frame stays open for that time.
  On native the `owed` record of the answer also holds the delivery that it answers, so Envoy hears at once that the message is handled, and later mail does not wait.
  The next start sends an answer that is still owed, whether or not its message comes again, and the completion follows once Dispatch has the answer or has refused it for good.
  Each try is one request: the function gives `post` the options of a client that sends no second one, since the client's own tries would come on top of the waits.
  Two cases are left to the client: it asks once more with a renewed sign-in, and about every three seconds, for up to 20 seconds, while Dispatch still works on a request with the same key.
  Dispatch's `reply` routes answer a repeat for the same attempt with the first reply that they stored, so sending again posts nothing twice there.
  A follow-up on a message is known by its text: Dispatch stores the same words of the same session under the same answer once.
  Claude Code and Codex save the answer to a side question and the outcome of a command before they send it, as an `owed` record with one idempotency key.
  If the process ends before Dispatch has it, the next one that gets the message sends exactly that text under that key.
  It asks the model nothing again, and it does not say that the outcome is not known.
  Only a copy with the same words gets that answer, in whichever mode it comes, and an answer that is ready waits at most five seconds for its save, since a person must not wait for the session's store.
  A direct post has only the key, which Dispatch forgets after 24 hours, so a copy that comes later than that can post its answer a second time.
  Where Dispatch refuses the answer for good, the agent gets a notice with the text, and the host records the outcome only once a kill cannot lose that notice.
  If an earlier try may have stored the answer, the notice says so and tells the agent to read the conversation first.
  After a restart, the notice of Claude Code and Codex for a saved answer says so too, since the earlier process can have sent it.
  Oh My Pi no longer knows of that try after a restart, so there the notice gives only the refusal.
  Oh My Pi writes a notice's row only after it took the notice, so there the plugin first saves the notice as an entry of the journal that also holds the record.
  A notice names the attempt that it is about and its recipient, so a restart finds its row and shows it no second time.
  Once the sign-in or the older build has kept an answer waiting for `WAIT_NOTICE_MS`, the agent is told so, one time; an outage is told to nobody.
  That notice goes out beside the tries, since a session can take it only after a long turn, or not at all, and the answer must still go.
  A host needs no retry and no notice of its own for these answers: once the outcome is on record, a repeat of the frame sends nothing.

- Each follow and each removal of a topic takes the next number of its process (`createTopicTurns` in `src/host/removals.ts`), and both spellings of an issue's topic share one.
  A request ends a follow only where the topic was not followed again since that removal, and an answer of the listener ends a saved unfollow only where it was not followed again since the call was sent.
  The check and the change are one step.
  A topic that another process of the session brought takes no number here, since only the saved time of its ask can say whether a removal is the later word.
  It stays where a removal was asked for no more than `FOLLOW_CLOCK_ALLOWANCE_MS` after that ask, since a topic too many is better than a lost one.
  A call of the agent is counted from when it is asked for, not from when its turn comes.
  In Oh My Pi a follow that was carried out keeps the number of its ask beside the one of its landing, the agent's unfollow compares with the former at its turn, and what it ends gets a new number then.
  A follow that the program makes for a role, a notice or a start is no ask of the agent, so an unfollow that waits does not leave the topic to it.
  Oh My Pi can move to another session in the same process, so the numbers, the follows that wait and the late calls that can still come are kept apart for each session (`moveTo`).
  A session that continues another one, such as a fork, starts with the numbers of that one.
  Each try of a removal reads the newest number when it is sent (`newest`), since an unsubscribe leaves after each subscribe asked for before it, so its answer also ends the debt of a newer unfollow from before that try.
  While a person's removal waits for its save, it overtakes each follow that was asked for before it, and changes nothing else (`waitToRemove`).
  Such a removal keeps the number of its ask and ends with a newer one (`leftAt`), so a read of the listener's list that began between the two does not bring the topic back.
  Two follows that still wait are left alone: one that the agent asked for after the person's request, and, where the request names `X.>`, one that names `X` itself.
  Neither keeps the topic: the request ends the follow that stands, and the one that waits follows the topic anew at its turn.
  It may never have that turn, since the call can be stopped or the session left, and then the topic stays gone.
  Once the save stands, only the topics that it ended count as removed, so a topic that it left keeps the time of its follow.
  A removal that nobody asks for at that moment takes no number for a topic that a waiting follow asks for, and leaves it at the listener (`removeUnawaited`).
  Such removals are the end of a role or of a task subagent, what a start takes out of the row, and a request that goes on after a kill.
  So a follow that still waits is not carried out where the topic was unfollowed after it, and its answer says so.
  In Oh My Pi this counts from the turn of the agent's unfollow: a follow whose turn comes first is carried out, and the unfollow then ends it.
  An unsubscribe that names no topic ends each follow that still waits, too (`awaited`).
  The numbers are in memory only: a restart gives each saved follow its saved time, and sends each unfollow again that the listener has not confirmed.
  A host saves that time when the follow is asked for (`adoptFollows`), not when its registration is answered: the registration can wait behind another one, and a saved follow without a time counts as older than every removal.

- A host names exact topics to the listener, in an unsubscribe and in a registration.
  `removalTopics` makes the list of an unsubscribe once, with the base of a wildcard and both spellings, and `removeTopics` leaves out what is followed again and sends nothing where nothing is left.
  A list that the client widened would take off a base that is still followed beside its wildcard, or bring one back that was unfollowed.
  A removal that the listener has not confirmed is a debt, and each host says for each kind of removal where that debt is saved or why it has none.
  The listener's answer ends each debt from before the call was sent, for each topic that the call named, unless the topic was followed again since (`isFollowedAgain`).
  A follow that only waits does not keep that debt, since it saves its own state when it is carried out.
  A topic that the call left out keeps its debt.
  The saved list of owed unfollows also names the topics that only a running task subagent follows, since a crash would leave them at the listener.
  In memory the delivery ledger keeps the two apart (`relayedSubjects`), so the end of a subagent clears no unfollow that the session still owes.
  Another process of the same session can end a topic that this process still follows, so both hosts save a repeated follow.
  Claude Code saves it with the time of that ask, and only where the saved list no longer holds its topic (`takeChanges`).
  On the relay path of Claude Code and Codex the saved line of a leave carries the time at which that leave was asked for, and not the time of its writing (`save` in `createFollowWriter`).
  The line of a person's removal carries the time of the request in Dispatch, or that of its writing where this is earlier or the request has none (`removalClaim`).
  A topic that the other process left stays where this process was itself asked for it at that time or later (`ownAskAt`).
  It then counts as followed from the first such ask, as a topic does that is followed twice.
  With the time of the leave, a removal by Dispatch from between the leave and that ask would end the topic at the next start.
  Only the newest 16 asks are kept (`ASKS_KEPT`), so after more of them a late message from before those is passed over.
  Oh My Pi reads only its own copy of the transcript and does not see that end, so it saves each repeat (`followAlways`): a topic that is still held stays as it is, and one that was left comes back with the time of its first follow.
  It saves that repeat after the list of the same call, so it leaves out each topic that was unfollowed since the follow was asked for.

- A session takes the topics of its listener row into its follows only once, at its first start under this rule, since an older plugin did not save each follow.
  The saved list then has the mark `rowTaken`, and from then on a topic that only the row holds is no follow: the start takes it out, because a late call can have put it there.
  Until the listener has answered that read, its list may name the topic of a message that the session does not follow, so the host can have such a message go back instead of confirming it (`mayBeListed` in `src/consumer-delivery.ts`).
  In that time an unsubscribe of Oh My Pi saves each named topic that the session does not hold as owed (`unfollowed`), so the next read that is answered ends the topic instead of following it, also after a restart.
  A new follow of the topic ends that debt, and so does the listener's answer to the removal, also for a name that the list does not have.
  Each read that is answered sends all those removals, so the debts add up only until then.
  A topic that the unsubscribe did not name can still be followed at that read, and the answer says both in `warnings`.
  Where the agent leaves such a topic while the host already acts on the list, the list does not count as read, and the next heartbeat reads it again.
  The host asks for each topic of the list again before it follows it, so a topic that a person took off or a subagent left in that time stays away, also where the listener has already confirmed the removal.
  A topic that a subagent left and whose removal is still owed does not become a follow of its parent.
  Where a second live process of the session follows the topic, its removal at that read takes it off the row until the second process registers again.
  A running host takes such a topic out too, at a heartbeat.
  Claude Code takes out each topic that the saved list does not hold, and none where it cannot read that list, so a topic that only another process of the session was asked for stays (`packages/claude-envoy/ARCHITECTURE.md`).
  Oh My Pi takes out only a topic that it removed itself, and only where a late call can have put it back (`expectLateCall`).
  That is so where a try of a registration that named the topic got no answer, a 5xx or a 408, and where a start took the topic off the row, since a killed process can have left a call on its way.
  It looks once, at its first registration at least 20 seconds after that try or start, when no such call can still arrive.
  It looks only in the row of the session that the call was for, so where the process has moved on, it looks once it is back.
  A registration that was answered cannot arrive after the unfollow, since an unsubscribe goes out after each registration asked for before it.
  Each other topic that came back can be a follow of another process, so it stays, and the next start takes it out if no saved follow names it.
  One loss is left: where a late call was possible, and another process of the session follows the topic before that look, its follow goes off the row.
  While that other process runs, its own next heartbeat puts the topic back; where it has ended, nothing does, and the topic stays off the row, without a word to the agent, until the next start of the session.
  A list without a follow has no mark, and so has one that was saved while the row could not be read, so the next start asks the row again.
  An older plugin that runs in between keeps the mark, so a follow that it could not save is lost at the next start of the newer one.

- Legion can run an agent with `envoy-agent` beside it at one start, and with the plugin at the next.
  The plugin's saved list then misses what the agent followed and left in between, so the row is no witness of a late call: it holds what the agent asked for.
  The file of `envoy-agent` with what the agent asked for (`envoy-asked.json`) shows that this happened, and Legion names it to the plugin in `ENVOY_ASKED_FILE`.
  Before the plugin restores its follows, it makes its saved list new (`takeFollowsOfEnvoyAgent` in `src/host/saved-follows.ts`).
  It keeps the saved topics that the row still has, adds those that the file names, and owes an unfollow for each one that the agent was still leaving.
  A saved topic that was asked for after the time of that file stays too, also where the row lacks it or the agent had left it through `envoy-agent` before.
  It reads the row, saves the list and then marks the file with `taken_over`, in this order.
  Claude Code saves the list only while the records still give the same one, and makes it again otherwise, since another process can follow or leave a topic in between.
  Oh My Pi saves it without that look.
  The list names the state of the file that it was made from (its words and its time), and a second list from the same state counts for nothing.
  So a process that ends before the mark, or a second one that is late, takes back nothing that the agent did since.
  A topic that the new list lacks and does not name as left is no leave for another running process of the session: that one keeps it, and saves it again at its next read.
  Where that process ends before this read, the saved list has lost the topic for the next start.
  A time in the list's `ended` names no leave either: it is when the session lost a controller's role, and the session still follows the topic of that role.
  A topic that the list names as left counts as left at the time of that file and not of the list, since `envoy-agent` left nothing after it wrote the file, and an unsubscribe that the list only copies is older still.
  A file that names another session is left alone, and where its words are damaged, all of the row stays.
  The mark takes only the topics out of the file, since `envoy-agent` still needs the rest, and `envoy-agent` drops the mark when it writes the file again.
  Where the listener does not answer, nothing changes, and the session tries again as for each other failure of its opening.
  Until then `envoy_unsubscribe` is refused, since the session cannot say yet what it follows, and a topic that it took for left would come back.
  Where the listener has no row, the saved topics stay: it deletes the row of a session that is stopped for long, which says nothing about what the agent wanted.

- One function, `heldMessages` (`src/host/held-messages.ts`), tells Dispatch how many of a session's messages wait for its records, for the live agent view: the host says only when each wait starts and ends.
  A message that waits in the host's serial queue (`queued`) counts too while a message ahead of it in that queue waits for the records, since it cannot pass that message.
  The delivery coordinator names each of its questions as one to the records or one about the rows of the conversation (`waitsForRecords` in `src/host/record-delivery.ts`), so a host whose conversation lives outside its records counts only the first.
  On the native path the mail host names its own waits too (`held` in `src/host/session-mail-host.ts`): those of a person's message, and of no other.
  It reads the records before it asks for the message's row, since a host can wait for its records in that question too, and such a wait does not count.
  One session has one reporter for both paths, since a second one would erase the first one's number.
  The number goes out once a message has waited 10 seconds, again when it changes, as 0 when no message waits, and once at each start.
  An end sends nothing: Dispatch shows the number only while the session is live, and keeps the last report until the session's next start reports the present value.
  So at a stop or a leave the host ends the reporter before it lets any wait go, or the waits it lets go would send a smaller number.
  Oh My Pi can change the session's id before it tells the plugin, as when another process takes the session's file; the reporter of the id it left then sends nothing.
  A host that can open one session twice takes its reporters from `heldMessagesOfSessions`: the later one of a session sends its first report only once the earlier one's last request is answered, so Dispatch keeps the newer value.
  No delivery waits for that report, and a Dispatch without the route (404, 405 or `API_ROUTE_ENDED`) or one that refuses the session with 403 hears nothing more until the next start.

- A person's request to unsubscribe has one owner for every host with records, `createRemovals` (`src/host/removals.ts`): the host only says what it follows, how it saves, and how it asks the listener.
  A request is known by its event id, so it ends a follow once, and a follow made later stays, also when the same request comes again after a crash.
  A removal event without an id ends no follow, and the log names its topics.
  It ends only follows of topics under `notifications.dispatch.`, and `X.>` also ends `X`, unless the agent asked for `X` by its own name.
  The topic of an issue has two spellings, with its project and without it, and the listener holds them as one interest.
  So a request that names one spelling ends both (`topicForms`), and a follow made again in either one stays.
  One spelling of `X.>` also leaves an `X` that the agent asked for in the other.
  The request is saved in one batch with an ordinary `follow-change` (`removalClaim`), so a fork and an older plugin read it as any other unfollow.
  The follow change is the first record of the batch, so a kill that cuts the batch leaves the topic out and the request open.
  Only the first process on a session's records writes the batch; a second one ends in its memory only what the records no longer follow.
  Each save of the follows and each such batch go through one queue (`createFollowWriter`), and a list that was made before the batch is saved without the topics that the batch took out.
  So no list that waited brings a topic back, and a follow made after the batch stays.
  On the native path `createNativeRemovals` (`src/host/native-removals.ts`) gives that owner the session's native records, and the batch also holds the unfollow for Envoy.
  Dispatch hears there that the request is carried out once no unfollow of its topics waits for Envoy's answer.
  The session reads Dispatch's open requests at each opening of the native path, after a gap in its mail, and at a reconnect after three days.
  The second process also takes those topics, and no others, out of the follows that it compares its next list with, so its next save ends no follow of the first one.
  The writer answers with the list that it saved where it is another one, and the delivery ledger keeps that one as saved, so a follow made again is not taken for a saved one.
  The host ends its follows and asks the listener only once the batch is saved, and the notice stays unanswered until then, so no restart undoes what the listener or Dispatch was told.
  While the records do not answer, the request therefore stays open and the follow goes on.
  A host whose start still has to bring follows back gives `followsBack`: no request is carried out before that, but the question for open requests goes out at once.
  At its turn at the listener, the unfollow leaves out each topic that is followed again by then.
  A request whose topics are all followed again is confirmed without asking the listener.
  Any other request is confirmed only by a success of the listener; a 404 is asked again.
  The agent gets the notice of a refusal before the refusal is saved, so a kill or a failure between the two loses no notice: the next start tells it again.
  Oh My Pi knows that notice by the id of the request, so there it shows only once.
  Open requests are asked for at a start, after each gap, and at a connection three days after the last answer, since the relay keeps the notice for 72 hours.
  The report to Dispatch waits for the listener's confirmation, and no message waits for the question, the unfollow or the report.
  Every page of open requests is read before a report goes out, since each report moves the later rows up.

- Where only Dispatch's list brings a request that is older than 72 hours or has no time, the agent is told which of its topics the request ended, since no message says it any more (`carryOutListed` in `src/host/removals.ts`).
  In the first 72 hours the list says nothing to the agent, since the message itself still comes, so a message that is lost in a younger gap ends its topic without a word.
  The agent is told once the end is saved, since a word from before the save could name a topic that stays, so a kill between the two loses the word.

- A person's request can come before Envoy's first list, and it says nothing about the topics that it does not name.
  So its follow change does not count as a list (`givesList` in `src/host/saved-follows.ts`), since a follow that still waits for Envoy would otherwise end at the next start.

- A follow counts as later than a person's request where the host made it after Dispatch's `created_at` of the request, with `FOLLOW_CLOCK_ALLOWANCE_MS` for the difference of the two clocks.
  So a topic that the agent follows within two seconds after a person asked to remove it can still be ended by that removal, whichever of the two reaches the session first.
  The agent then sees the removal as a message after the answer to its follow, and a later follow stays.
  Where the event names no readable time after 1970, the time at which its frame was stored counts.
  The two spellings of a topic share the later of their two times, and each task subagent's follow has its own.
  Where Envoy ends one spelling and the session still follows the other, that time stays.
  So a follow that Envoy refuses still counts as the agent's newer ask for the topic, and a person's removal from before that ask does not end it.
  The agent's own follow counts from its ask, also where the topic had a later time before, since the clock can have been set back.
  Where a start or a role follows the topic once more, the later of the two times counts, and the one from before counts as now where it lies ahead of the clock.
  The native path saves no relay position, so at a start the time comes from the saved line with the name that the agent used (`lastAskAt` of `savedFollows`).
  That line counts for each topic that the name stands for, and the time in a relay position counts where it is later.
  A saved line with a name has the time of the ask, also where the line waits for the relay's position, since a request from between the two would otherwise count as older.
  A process that brings topics back after another one's removal saves them all in one write, each with its own time, so a stop of the process leaves out all of them or none.
  A crash of the machine inside that write can leave the first of them alone in the file of Claude Code.
  The times are taken when the save is asked for, and asks from several times become several lines of one write (`linesByAsk`).
  A name whose ask is not known, such as one from an older file, gets a line with the time 0 and not with the time of its writing.
  On the native path an ask for names that the session was asked for before saves one more such line for each of them (`saveRepeatedAsk`).
  On Oh My Pi's relay all names of one ask share a line (`followAlways`).
  Claude Code saves none on the relay, so there only the first ask counts after a start and for another process.
  Claude Code and Codex save such a line also where only another process had saved the name, since a request from between the two asks would otherwise end the topic there.
  The ask does not wait for the line of `saveRepeatedAsk`, a failed save is only logged, and each line is written only while the saved list still holds its name, its topic was not left since its last saved ask and no line has the time of that ask for it yet.
  No such ask is left out because another one was saved shortly before, since a request from between the two would end the topic after a start.
  A topic that a role asked for has no name, so its line lists it as `unnamed`, and the time counts in the same way.
  On the native path this holds for the topic of a task subagent too, since there the session has one list for both.
  A topic that only Envoy's list brought has no ask, so an older request ends it, in a running process as after a start.
  A move to another session, but not a fork, forgets the times of the follows (`forgetFollowTimes`), since the next session restores its own.

- A follow has three times, and only the ask decides about a person's request.
  The time in a relay position says from when mail counts, and the time of the line that took a topic out says when it was left.
  A request is judged in the step that saves its removal (`claimIn`), by the asks that the records hold at that moment (`lastAskAt`) and by those of this process (`isAskedAfter`).
  So no process keeps a time of another one in memory, and an ask that the other one has just saved counts.
  The first try does not know the saved asks, so where they change the answer it saves nothing, and the next try has them.
  A saved ask counts only where it is later than the one of this process.
  The line that this process saved has exactly its own time, and the rule for another process's ask would keep a topic that a person asked to end a second later.
  A saved ask that lies ahead of the clock counts as made when this process began, since every new request would be older than it.
  Once the clock has passed the time of such an ask, it counts with that time again.
  Where Envoy's list leaves a topic out, the time of its ask stays, since nobody here ended the topic, and the list can bring it back.
  An unfollow of the agent and a person's removal forget it where the saved list holds the topic.

- At a start, a saved ask that lies ahead of the clock counts as now, and the time in a relay position does not, so that on the relay a start with a clock that is behind keeps the topic.
  Five orders with a wrong clock still end wrongly.
  On the native path, after a follow with a clock that ran ahead, a request from before the next start is passed over after that start.
  On the native path, a start with a clock that is behind ends a topic by a request from before the follow.
  After a follow on the relay with a clock that ran ahead, requests are passed over until the clock has caught up, also after a start on the native path.
  On the relay, a request from between two follows ends the topic after a start with a clock that is behind that request.
  Where the clock goes back by more than the time since a follow, a topic that one of two processes leaves comes back through the other one.

- Some orders still end wrongly.
  An ask that another process has not saved yet does not count, so a request that is carried out before that save can end the topic.
  A line from an older release can have the time of its writing, so a request from between the ask and that line is passed over.
  After the clock was set back, a saved ask from before counts as the later one where another process made it, or this one before its last start.
  On the native path, a request from between the agent's ask and a later one of its task subagent leaves the topic to both.
  A role that is claimed while Envoy's list already has its topic asks for nothing, so that topic has no time.
  While Envoy's list lacks a topic, an unsubscribe of the agent saves nothing, and a person's removal is saved without an end of the ask.
  So where the list then brings the topic back, a request from before the ask leaves it.
  After a saved ask that lay ahead of the clock, a request from between the start of the process and that time leaves the topic once the clock has passed it.
  A removal counts from the person's request, which can be up to `FOLLOW_CLOCK_ALLOWANCE_MS` before the follow that it ends, so the start of that follow can count for the next one of the topic, and mail from between the two is shown after a start.
  Where two processes of a session run, one can save an older list of Envoy's after the other has saved a newer one, and a topic that was followed in between goes with no word to the agent.

- Handled identities stay for the conversation's lifetime without count eviction.
  One function, `repeats` (`src/host/identity.ts`), decides whether a copy is a message that a host with records already holds: against the records, a delivery in work, a line whose record a crash lost, and a line of an earlier release.
  It compares the names of the two copies (`namesOf`), and an index only finds candidates for it.
  Event ids and eligible dedupe keys are source-bound; session mail also binds the sender and the SHA-256 of the exact words.
  The listener makes its notice of a too large message anew for each copy, with another id and other numbers, so that notice is known by the id of the message it stands for (`frameIdentity`).
  The words themselves stand in the card alone: a host's file can hold the record of a message that was meant for another agent.
  The names of a session's message leave its source out, since its card does not print one.
  A session can have the name of a source, so a card that prints such a name and wants no reply fits both, and it is read as the session's: that identity also holds the words' digest, and so hides no event of the source.
  An attempt is named as Dispatch's own key names it, by the message, its recipient and the number, so a copy in another mode is the same attempt.
  The mode counts in one case: an attempt that was passed over, such as a late side question, hides only copies in its own mode, since nobody saw it and it started nothing.
  A copy that was passed over because another session of the same program had it (`heldElsewhere`) hides no other copy that would show, since this session never saw it.
  A corrected text of an attempt is a message of its own, also under the same key, and what a host keeps of the words, such as their row and input, stands under that text (`wordsKey`).
  A different attempt repeats only within 72 hours of the time when the agent saw the first one, which is the line's own time and not the time of its record.
  A copy that only the 72 hours hide gets a record of its own, so that it stays hidden after them.
  A release without records does not say in which mode a person's message came, so a Retry of it in the other mode is hidden too, and the host first tells its sender (`tellHidden`).
  A copy that shows to nobody by rule hides only copies that show to nobody too, since the same event can also come by a route that shows it.
  A card carries one mark for each name, a short hash under the store's secret, so a line alone answers as its record would, and a pasted or forged card answers nothing.
  The names are therefore a stored form: once a build has shipped, a changed name shows each message again that only its card remembers.
  A host that waits for a message's own line asks `findRow`, and only the delivery of a new copy asks `findRepeat`: the line of a Retry hides a third copy, but it does not show that the first attempt was seen.
  A Stop's not-known outcome replaces a withdrawal saved for the same attempt, since a withdrawal that the Stop could not save in time can still reach the records first.

- A command is decided where it starts (`begin`), by the id of its message alone: the look for an earlier start and the save of this one are one locked step of the store (`appendIf`), so once any copy has started, no other one runs, whatever words, mode, attempt or recipient it names.
  A start can name the process that saved it, and the host says whether that process still works (`CommandStarters`): while it does, a copy ends with the host's error, and nothing is saved or told.
  Once it does not, the records are read once more before the copy is recovered, since the result can have come just before the end.
  A copy whose start is refused because another one was first also reads the records once more, so a result that is saved by then is its end.
  It does so only once, since the records can let a Retry with a key of its own start each time that they are read.
  Before any copy has started, only a copy of the same attempt or key is kept from its start: a Retry with a key of its own is a message of its own, so the host asks Dispatch for it, and shows it as a card where Dispatch refuses.
  A Stop that took back one copy of an attempt holds for each other copy of it, so the person who reads "not run" is not wrong a moment later.
  A message stays open until its start is saved, and a Stop takes it back there (`takeBack`), whatever it waits for: a host keeps no list of its own that a message leaves earlier.

- Record projection validates an append batch before exposing any of it.
  Adapters commit the bytes before publishing the prepared projection.
  `hostRecord` makes every record and throws `InvalidRecordError` for one that its schema refuses, so no store is asked again and again to save it; a frame that ends so is answered as done, with one log line.
  Optional unknown records remain byte-for-byte intact, and unsupported required records or unreadable initialized storage stop handling rather than become an empty history.
  A new value in a kind that an older build knows stops that build, also with `required: false`, so a session would take no mail after a rollback.
  So a build that adds an outcome, a mode or a follow operation gives that record the next `format`, and `required: false` where an older build may go on without it.
  The older build then keeps the record's bytes and knows nothing of it: it can show that message again.
  The kinds `native-session`, `notice-shown` and `operator-replay` always say `required: false`, and the projection refuses them otherwise: an older build then keeps their bytes and goes on.
  A `notice-shown` whose notice no readable record holds counts as shown and changes nothing else, since a later build can have saved that notice in a record of which this build keeps only the bytes.
  On the native path a session takes its mail straight from Envoy, without the listener's relay.
  What the native path saves in one step is one record, since a file adapter cuts a torn tail at the last newline: a crash can keep the first records of a batch and lose the later ones.
  So a step that changes what the session follows is inside its `follow-change` record.
  The projection refuses a record that names another session, whatever its kind.
  A fork copies the first session's entries, so its store leaves those out before projecting them.
  So no list, change or notice of the first session counts for the fork, and a host that lets it go on with the follows saves them in a record of the fork's own.

- `computeLegacyTakeover` makes the records of completed legacy effects and replaces the follows at each detected older-writer takeover, and its records have new ids each time.
  `legacyTakeoverSteps` computes the same records one card or person at a time, so a host can pace the work.
  Completions of a legacy effect that follow the last initialization belong to a takeover that ended before its initialization was written.
  A takeover leaves them out when it decides what was handled, and skips a card whose whole set of names one of them holds.
  It also takes the earliest time of these completions as its own time, which the initialization keeps as the first upgrade,
  so its result matches one takeover that was not stopped, also for a command sent between the two starts.
  What an earlier release marked as taken, where no line names the message, hides nothing by itself in Claude Code and Codex, and the words decide when a copy comes (`src/taken-lines.ts` of claude-envoy).
  The copy stays hidden, and its sender is told, where an unnamed line from five minutes before the note until the upgrade holds its words or Dispatch's present ones, or where that cannot be read.
  The lookback allows for a note written after the message's line.
  A command is never decided by words: what was noted does not run again, also after 72 hours, and the sender is told that its result is not known.
  An `owed` record keeps what the host still has to do for a message that nobody brings back whole: a card whose frame is already answered, or an answer on its way to Dispatch.
  It makes no message handled, and a completion of the message ends it.
  Only the native host answers a copy of such a message as handled, since its start sends the answer without the copy.
  It notes `oldestOpenStoredAt` and `listConfirmedAt` as a completion does, since it can be the last record before a kill.

- A store can hold one record twice, when a host appends it again after an append that got no answer.
  The projection applies it once and keeps only the bytes of the second copy, so no reader of `view.records` applies it again.
  An older build's projection applies it once too, but keeps the second copy whole, so what reads `view.records` there, such as `savedFollows`, applies it twice and could bring back a topic that was ended in between.
  So a host looks in its store for the id before it appends a record again.

- A session whose first list has not come keeps a follow or its end only as an open change (`unlistedWishes`), since a saved list would count as the whole one.
  The registry reads the open follows in place of the list (`follows` in `src/host/native-registry.ts`): an end finds the follow that it ends, and a second registration repeats no follow.
  A start on the relay registers the open follows, saves the list, and releases at the listener what was ended.
  The listener warns of a topic that Envoy's native path refuses, and the relay leaves out one that reaches the inbox of another session, so the host tells the agent of both (`wishesOnRelay`).
  It tells them once, at the first registration, and a kill between the two leaves them untold.

- On the native path the first list that Envoy gives replaces the follows that Envoy was asked for and has answered, as each later one does.
  `native.list` keeps that list as Envoy gave it, and the follow fields of the same record hold it with the changes that have no answer yet: an older build, or a return to the relay, reads only those fields, and would otherwise follow a topic again that the agent has ended.
  A topic that those fields have, and neither that list nor an open follow, was followed on the relay, perhaps by another live process of the session (`notAtEnvoy` in `session-mail-news.ts`).
  That holds also for a topic that left the saved list since Envoy gave its list, and was followed again then (`leftSinceListed` in `savedFollows`): Envoy's list still names it only because the unfollow is under way.
  So neither Envoy's answer to that unfollow nor a list from before that answer ends the topic, also where the listener's answer to a registration has closed the open change before (`answeredByListener`).
  Nor does Envoy's word that such a topic was changed elsewhere (`changed_elsewhere`), since that change is the session's own unfollow, and the agent hears nothing of it.
  Any other reason of Envoy ends it.
  The agent is told of that end, unless an open unfollow makes it the session's own (`isOwnEnd` in `noticesOf`).
  It is no own end where a spelling of the topic that the session still follows ends with it.
  A new list does not take it off, or the session would lose a topic that its agent was told it follows, and Envoy is asked for it at once.
  The first list has none before it, so a saved topic that it lacks stays too, unless an open change or the same news ends it.
  A topic that Envoy takes off ends in both of its spellings, since the relay can have saved the other one.

- Only the session's own unfollow makes a topic count as left (`leftSinceListed`): one that it saves for Envoy, or a topic that is gone from a list saved on the relay.
  A topic that Envoy itself ends does not count as left, nor does one that the session still follows in its other spelling.
  It stops counting as left once Envoy ends it, or a list of Envoy brings it back into a saved list that lacked it.
  A list that names the topic while the saved list has it already changes nothing, since Envoy can have made that list before the unfollow.
  It also stops counting as left once Envoy has answered the newest ask for it with a list.
  The ask alone is not enough, since Envoy's word of the earlier unfollow can still come while the ask is open.
  The listener's answer to a registration closes that ask too (`answeredByListener`), but it says nothing of Envoy, and its line holds no list of Envoy.
  Until Envoy's answer, an end from elsewhere is passed over as well.
  The host cannot tell such an end from the session's own unfollow, so the topic stays, and no message is lost by that.

- The line that saves a list of Envoy also holds a follow of each topic that the session follows and that list lacks (`made` of `stepOfNews`), and the host hands it to Envoy right after the save.
  A role's topic and the session's own addresses get none, since they are not asked for as follows.
  That is one place for all hosts, and it waits for no heartbeat, in which a message of the topic could be missing.
  The follow has the mark `wasFollowed`, since it only repeats what the saved list has: a person's end that comes while it is open ends the topic, also where the person ends its other spelling.
  It names nothing in `asked`, so it is no new ask of the agent.
  A line that makes such a follow is saved only while its topic is still saved, and is made again otherwise, so a topic that another process ends meanwhile does not come back.
  A line that only hands on an open follow needs no such check, since an end that comes meanwhile is later than that follow.

- A follow that Envoy has not answered with a list (`unansweredAsk` of `savedFollows`) counts as asked only for the process whose library has it, since another process that saved it can have ended before it was sent.
  The host keeps the ids of the changes that its library has (`atLibrary` in `session-mail-host.ts`): from the opening, from each hand-on, and those that the library made.
  Where a list, a registration or a waiting follow of the session names a topic that Envoy lacks and that has such a follow, the host hands on that same change, and saves nothing new.
  A registration and a waiting follow say so with `unless-asked` (`change` in `session-mail-host.ts`).
  Without it a follow is a new change each time, with an answer of its own.
  Each spelling of a topic has its own such follow, and one in the other spelling counts only where the topic has none of its own (`unansweredAskOf`).
  Two topics can therefore name one follow, and it goes to the library once.
  It does so once, so neither a list nor a registration repeats the ask in this process, also where the listener's answer has closed it.
  Of two live processes each asks once, and Envoy's list holds the topic once, since a call names topics to add and no ids.
  This is about follows only: an unfollow that a process saved and did not send is given to Envoy by the next start.

- A topic that was left after a follow of it was asked for stays ended, also where Envoy gets that follow only then (`leftSinceAsked` in `savedFollows`).
  The follow can wait in the library of a process that hears nothing of the end in another one, and that library still sends it.
  Only a saved end that is later than the follow counts, and only an unfollow of the session on either path or a person's unsubscribe request.
  An end that comes in Envoy's own news does not count, since Envoy's next answer can have the topic again.
  A topic that the saved list only lacks does not count as left: a follow from before the first list has no saved topic, and another process can save that first list without it.
  Nor does the session's own address, which the relay keeps apart from the list.
  `savedFollows` works it out from the order of the lines, and nothing is saved for it, so an older process of the session reads the same record.
  Such a follow does not bring the topic back into the saved list.
  Where Envoy's list has the topic while that follow is open, or in the answer to that follow, the host saves one unfollow and hands it on.
  The agent hears nothing of that.
  A start gives the library an unfollow in place of such a follow, and leaves every other open follow as it is (`changedOnRelay`).
  It saves that only while the records still give the same answer, and works it out again otherwise, since another process can follow the topic again in between.

- Some cases stay in which such a topic comes back, and the agent can leave it again.
  A topic that was left through `envoy-agent` while a follow of it was open comes back, since the line of that takeover does not say which of the two was later.
  A follow that the listener's answer has closed counts only with Envoy's own answer to it, so a list that another process hears before that answer brings the topic back.
  That answer does not count either where the topic was followed on the relay and left once more after the follow, or where the library made the follow itself, since `savedFollows` has no id of the follow then.
  A topic that a person takes off Envoy's list directly comes back where Envoy gets an older follow after that, since the saved line does not tell such an end from any other end of Envoy.
  Three more orders need a second process that acts in the same moments:
  Two processes have the same open follow, Envoy has answered one of them and then the unfollow, and the other one gives Envoy its copy after that.
  A process registers by a read of the record from before another process followed the topic and left it.
  A process saves a change once more after another one had Envoy's answer to it and left the topic, and the session then starts again.

- Envoy's answer to the newest ask of a topic is its word on that ask, where its newest list lacks the topic (`isAskOver` in `stepOfNews`).
  The topic ends, also where it had been left and followed again before, and where the listener's answer had closed the ask.
  The agent is told once: with Envoy's reason where the answer names the topic, and as changed elsewhere where nothing in the answer does.
  The library leaves the list out of an answer that changes nothing in the last one that it gave, so the host keeps that one (`listOfLibrary`) and ends the topic only where the saved list lacks it too, since another process can have saved an older or a newer one.
  Where another process follows a topic on the relay after the list was saved, nothing tells this process, so its next registration asks.

- An ask for a topic that Envoy takes off while the ask is under way is not saved, and it does not go to Envoy (`takenOffIn` in `src/host/session-mail-news.ts`).
  A registration picks its topics from a list that it has read before, and by the save the agent can have read that the session does not follow the topic.
  The rule rests on what the process knew at the pick (`sync` gives it back), and not on the list at the save, since the removal can be saved between the two, and a tool of the agent can read the list again there.
  Where such a read has ended the topic before the save, the registration does not make it known again, so an ask from after that read is a new wish.
  In Oh My Pi, an ask of the agent or of a task subagent, and Legion's ask for a topic of a role, therefore read the list before they begin.
  An ask of the agent or of a subagent reads it once more when it begins: a removal that the first read finds is older than the ask, and one that only the second finds is told as a refusal.
  A start of Oh My Pi reads it before it takes its saved topics, since it can then wait for the holder of its role, and a removal from that time needs a list to be compared with.
  In Claude Code an ask of the agent can wait for an earlier registration or for the stop, so its time decides: one from before the removal ends with it, and a later one is a new wish.
  An ask from before the native path ends with the removal where the session's records had it already (`savedHere`).
  At a stop nothing looks again between the read and the append, so a removal that is saved between them loses to an ask that waits.
  The session's own unfollow does not count, so an ask that follows it is saved.
  A person's removal that comes as a message of Dispatch is saved as the session's own unfollow, so an ask that is saved after it brings the topic back.
  A topic that only Envoy's list lacks still stands in the saved one, so its ask is saved too.
  The append looks again, since another process of the session can save the removal after the first look.
  Each refused append leaves out at least one ask, so there is at most one refusal for each, and the asks that are left are saved.
  The host then ends the topic at once, and the tool's answer names it as refused.

- Where the newest open change of a topic is an unfollow, and the saved list has the topic, none of its open changes counts for the next list (`standing` in `stepOfNews`).
  The topic was followed on the relay since, and an older open follow would keep it against a person who takes it off.
  An open unfollow does not count either where a later open change of the topic is a follow, also where the same news answers that follow.
  That unfollow can still reach Envoy afterwards, and Envoy's next list without the topic then makes a new follow of it.
  Another process can hear of that end first, as changed elsewhere: the topic stays there too, and Envoy is asked for it again (`isAskedAgain`).
  Any other reason of Envoy ends it there, and the agent is told, since the open unfollow is not the cause.

- The place of Envoy's list (`at` in `native.list`) is kept whole, also with fields that this build does not know, so the library can add one without a change here.
  Only a `bigint` needs one, since JSON has none: `listSeq` and `cameBy` are saved as digits (`session-mail-news.ts`).
  Nothing here compares it, since only the library can judge by it whether the list still counts; the host reads `untold` there, the topics of the list of which the agent has not heard yet.
  `projectRecord` is the library's own record of its projects: it is kept whole too, and the host reads it only for a saved card: whether its project is lost (`hasLost`), and whether the session before a move had the project by name (`hadByName`).
  The changes that the library made itself (`libraryChanges`) stand in front of every open change of the host, although they are saved later: the last change of a topic counts, and an end that the agent made while the list was on its way has to stay the last.
  A change that is saved again while it waits replaces the earlier copy whole and keeps its place, also in `libraryChanges`, since the last change of a topic counts.
  So the save that tells the agent of a topic that was added again can take `wasFollowed` off every follow of it that waits.
  On the relay, a follow or an end saves only what changed since its process last read or saved the follows (`followChange`).
  A topic that leaves `unfollowed` there and is not followed again was released at the listener, so its open changes end with that record and do not go out again on the native path.
  A relay position holds only the follow times that its own process knows, so a topic that is still followed keeps its earlier time where a later position names it with a later time or not at all, and a topic that was left keeps its time until the next position, since a start finds by it a topic whose end was never saved.
  In Oh My Pi an unfollow of the agent or of a person ends that time sooner, once the listener has confirmed it.
  Only a follow after such an end moves the time forward: a second process can follow a topic that is still followed, and a message from before its follow must still be shown.
  From then on the time of the ended follow no longer counts, also where a process that has not read of the end saves it once more.
  Oh My Pi saves the position of a new follow before its line, so at that line a time from the leave or later counts as the one of the new follow.

- A topic that the agent asked for by its own name stays when the agent removes `<topic>.>`, until the agent names the topic itself (`src/host/followed-topics.ts`).
  In Oh My Pi the agent's unfollow changes nothing until its turn, so one that is stopped before then leaves every topic and every name as it was.
  A follow and an unfollow of one topic wait in different queues (`subscriptionTurns` and `sharedInterestTurns`), so their turns need not run in the order of the asks.
  That is why a follow that was carried out keeps the number of its ask, and so does a name: at its turn the unfollow ends only what was asked for before it (`unfollow` in `src/host/removals.ts`).
  The follow keeps the number of its landing beside that, since it is new to a removal that was sent before it landed, whenever it was asked for.
  A follow from before the unfollow that still waits loses the topic, unless the unfollow names only `<topic>.>` and the follow names `<topic>`.
  The unfollow leaves `<topic>` to such a follow and to each newer one that waits: the topic stays on the listener's row, so no mail is lost while the follow waits, but the saved list leaves it out.
  Where that follow is stopped before its turn, `<topic>` goes on to each other follow that still waits for it, and with none of them it is unfollowed then.
  A follow that begins to wait only while the unfollow saves keeps nothing: the unsubscribe goes out, and that follow registers the topic anew at its turn.
  Where the process stops or is killed before that turn, or the session is left before the follow is registered, the session's next start takes `<topic>` out of the row.
  The same function decides what a person's removal ends, but there only follows that were carried out count, since Dispatch lists only the topics that match an event of the page and so names `<topic>.>` alone.
  The step that saves the request asks it with the names in the records at that moment (`claimIn` in `src/host/removals.ts`), so a name that another process of the session saved or dropped counts, and a restart or a second process ends the saved topics and no others.
  A name that the own process has not saved yet counts too: the host first hands its list over, and the claim adds what a failed save left open.
  No list says which follows the agent asked for after the request, so `createRemovals` names the topics of those that were carried out to the claim, and it leaves them out.
  The follow changes keep those names in `asked`, so the rule holds through a restart and in a fork.
  On the native path the host saves the names in a change of their own after the follow (`saveAsked`), and such a change does not count as a list of topics.
  An older build passes over the names, and one that saves the removal of a topic says nothing about its name, so the reader ends the name with the topic.
  A host without records keeps the names only while its process runs, so after a restart `<topic>.>` takes both.
  An unsubscribe request names only topics that the session no longer follows in either spelling, and does not go out where none is left: the listener takes an empty list for every topic and role of the session.
  The removal of `<topic>.>` names `<topic>` to the listener also where the agent had ended that one before, since a registration of an older build lists both there.
  The removal by a `task` subagent of Oh My Pi names only the topics that the subagent still followed.

- `src/host/follow-answers.ts` builds the answers of `envoy_subscribe` and `envoy_unsubscribe`, and decides when a session refuses them, so an agent reads the same on each host.
  `test/follow-answers-conformance.ts` holds one table of cases for a session with its messages on, with them off, and while it stops.
  The tests of Oh My Pi, Claude Code and Codex each run the whole table, so a host that leaves a case out fails.
  Oh My Pi also writes the answer as text.
  Where the session's records do not hold the change yet, Oh My Pi adds `saved: false`, and Claude Code and Codex say it in `warnings`.
  Claude Code's fallback server uses the same builders without `registration_error`: it keeps no follows and tries nothing again, so a registration that fails there undoes the change and throws.
  Its unsubscribe request names `<topic>` together with `<topic>.>`, unless it still follows `<topic>` in either spelling.

- A completion names the time in Envoy's log only for mail of the session's own mailbox, and a refused message does not move `lastHandledStoredAt`: a later time would hide unread mail from the notice about missing messages (`missingSince`).
  Each completion also notes when the log stored the oldest own message that is still open (`oldestOpenStoredAt`) and when Envoy last confirmed the session's own list (`listConfirmedAt`), since nothing else can name them after a kill.
  For `oldestOpenStoredAt` only the last completion or `owed` record that knows the native path counts, and one without it says that none was open.
  A record knows that path if it has `logStoredAt`, `messageId` or `oldestOpenStoredAt`.
  The relay, a takeover and an older build write none of the three, so their records leave the old value, which can then only be too early.
  For `listConfirmedAt` the newest one that any completion saved counts: the library has none from a restart until the first answer without a gap, and the one saved before is still true.
  A handled message shows that the session read its mailbox up to there, and not that its list still stood, since a direct message arrives without the list.
  So `missingSince` never goes past `listConfirmedAt`, and it takes off five minutes, since a message that the log stored just before can still have waited for its copy when the list was lost.
  Neither holds while the session has handled nothing and the time of its first opening is known: `missingSince` then gives that time as it is, or the time of the oldest open message where that is earlier.
  While the program runs, `mailTimes` gives `missingSince` the library's own times too, for this session alone, since they say nothing about the mailbox of a session that it replaced.
  The entry of a replaced session holds the facts and not the time that `missingSince` makes of them, so a later build can correct that rule for sessions that have ended already.
  Without a saved list it leaves out the time in `connectedAt`: the host saves that time before it opens the mail, so alone it does not show that the session ever reached Envoy.
  `connectedAtUnsure` says that the session can have read mail before `connectedAt`, as after a lost record: nothing later can show that it had not, so no later record takes the mark off.
  So the entry of a replaced session with that mark keeps the time also without a saved list, and the agent is told "since {time} or earlier": a line too many is better than a loss that nobody hears of.
  Until the session has handled its own mail, `missingSince` says "or earlier" by that mark, and for a replaced session by the one in its entry.
  Only a new session replaces another, at its own first start, so a replaced session that the record already names is the same replacement written again, and keeps its answer.
  A new session starts also where the read of the replaced one's record fails, as it can in Oh My Pi (`chain` in `session-transport.ts`).
  It then names that session and the ones that it had replaced in this process, each with only a path and `connectedAt: "not-known"`.
  Where that read only waits for a store, as in Claude Code and Codex, the new session waits with it.
  Where the replaced session's process has ended and its record does not answer, the new session names that session alone, and its next start reads the record again (`nameReplacedBefore`).

- A person can go back to a session that another one has replaced, so the new one names it only while it has not run again.
  On a host that can go native, a session's own record says when it starts (`starts`) and when another session takes its place (`leftId`, new each time), and the new session's entry for it holds that `leftId`.
  Before the new session opens the native path it reads the record of each replaced session that Envoy has not answered for, one after the other, until 16 of them stay named.
  Where that record has a start after that `leftId`, the new session marks that session and the ones that it had itself replaced as `returned`, and its opening names none of them to Envoy.
  The request for a token still names them: a name there only chooses the path of a session that has none yet, and moves no mail.
  The records of a returned session are still read for a message that Envoy gives again, since it can have handled that one before, and a message for it that Envoy has already put into the new session's own mailbox shows in the new session.
  The order of the rows decides, and not their times or the program that wrote them: a second program on the older session can have started before the switch, and a session that ends writes to its record after the new one has named it.
  In Oh My Pi's database such a record is the whole conversation, so a session on the relay reads none, and the first opening after a switch does not read the one that was just left, which cannot have run again.
  After a time on the relay it can have, so the opening reads it then.

- A session that ran on the relay without a topic has an empty list after its move, not a lost one (`relayHadNoTopic`).
  The position that the relay saves says so, and only where the records were never lost and no name of a topic waits.
  The save of that empty list looks again, since a follow can have been saved after the first look.

- On the native path only a `save` of the library ends `wholeListAsked` (`wholeList: "over"`): by `listAskIsOver`, or by a list whose gap has `followsSlept`.
  A gap of a page does not: the session's own gaps can come on two pages, and after a stop between them the line of the second one still has to name the topics.
  Only a `save` with `listWasAsked` sets it, and `wholeList` saves the topics as changes alone.
  The library asks for the whole list in a running program too, after a list with a lower number, and nothing would end a mark that was set there.

- A loss that comes with a list is told in the write of that list, once for each list by its number and `write`, also where a page told it before.
  A page's gap is new only by its `gap_id`, and one that a list has told is answered `handled-before`.

- On the native path the host marks a waiting follow with `wasFollowed` if an answer had already taken an earlier follow of its topic.
  Without a saved list that counts, the library cannot tell such a topic from one that the agent has just asked for, and only the first can have missed messages while Envoy's list was without it.
  So a first follow that is repeated before its answer has no mark, and neither has one after an end that still waits.
  A name of an own subagent never has it, since mail to a subagent comes with the session's own and not by the list.
  The `save` that names the topic in `takenOn` takes the mark off every follow of it that waits, in the record that holds the agent's line: all of them mean the same loss, and a mark that stayed would tell it again after a restart.
  The `save` that names the topic in `takenOff` with a reason of the service ends every marked follow of it that waits, in the record that holds the agent's line.
  It does so whatever ids the library names, since a follow can be written after the library has queued that notice, and it would bring back a topic whose end the agent reads.
  A follow without the mark is a new wish of the agent, so it stays, and so does an end.
  While such a follow waits, no line tells the removal: the service judges the follow by the same rights a moment later, and its answer tells the agent.
  `changed_elsewhere` ends no follow, since it closes nothing to the session.
  It has its line also while a follow of the topic waits: the topic was off for a time, and no answer to the follow says so.

- The host tells each removal that the library names, also where its own record does not follow the topic.
  Another program of the session can have followed it, and a second removal can come before the first list after the one before it.
  Besides a new follow that waits, only an end keeps it silent that the agent made itself and that has no answer yet.
  If the program stops before Envoy has confirmed that the removal was told, the agent can read its line twice: a start cannot tell that removal from a new one, and to be silent would hide the new one.

- A `save` that takes topics from the session takes them out of the saved list too, also out of the one that it brings, in the record that holds the agent's line.
  Those are the topics in `takenOff` with a reason of the service, and with `followsGone` all of them.
  Both spellings of an issue's topic end where either of them is taken off, except one that the new list holds and that the removal does not name itself: then another program followed that one and left the other.
  A refusal ends only the spelling that it names.
  A start compares Envoy's list with the saved one, so only then can it tell that another program followed such a topic again.
  Where Envoy has lost its list, a start sends the saved one in its place, and that would bring back mail of a topic that the agent takes for closed.
  The list keeps its `at`, since Envoy judges it by its number and never by its topics, and without the number it could not tell that a list was lost.
  The library's own copy of the list follows the same rule (`afterSave` in `src/native/session-news.ts`).

- The record keeps the last answer of the sign-in that carried a number, with the path that it named (`pathAnswer`).
  The sign-in counts the moves of a session, so an answer that puts it on the other path with a lower number comes from a sign-in that has lost moves, and so does the old path with the number 0 for a session that stood on the native one.
  Its mail stays on the path that it left, so the host tells the agent that messages may be missing (`src/host/path-loss.ts`).
  The line also names each replaced session in the record (`replaces`) whose mail Envoy has not answered for.
  Where a person went back to such a session and left it again, its newer end says whether its agent was told already (`owesNoLoss`), and it counts as native where either stay was.
  Only a program with the native path's servers saves those names, so after a `/clear` in a program without them the new session hears nothing of the earlier one's mail.
  The notice is saved in one write with the answer and shows on either path, also in a program without the native path's servers (`createRelayLosses`).
  It stays owed until it stands in the agent's conversation, and after that no start repeats it.
  A second loss after a new stay on the native path is told again.
  Each answer names its session, and one that comes before that session's own records are open waits in memory until they are.
  A store that wrote first would make the record look like one that had begun already, and a fork would then not take over the topics of its parent.
  An answer without a number tells nothing.
  An answer without one that opens the native path begins a new stay there.

- Four cases of that notice stay open.
  An answer without a number that names the native path counts as a stay there from the moment it comes, also while the session still waits for its delivery modes and has not opened the path: a later loss can then be told although no mail was lost.
  Two processes of one session save their answers in the order of their writes, which need not be the order in which the sign-in gave them: a loss can then be told once too often or not at all.
  Codex cuts a long line, so with very many replaced sessions the last ones are not named.
  A replaced session whose record could not be read counts as one that can still have mail, so the line can name it although it had none.

- A line on missing mail that begins at `recordLostAt` says "or earlier", since the host only noticed the loss then.
  So does one that begins at the first opening of the mail, except in a new session: Envoy names the last handled message only later, and until then the record can turn out to be incomplete.
  The write that saves that first time also saves that it is unsure (`connectedAtUnsure`), and nothing takes the mark away: a message handled later, a confirmed list or a restart says nothing about the time before, and a loss from then can still be open.
  No line waits for Envoy's word, so a session that lost nothing can read "or earlier" too.
  The host compares these times with the `since` of the library's notice and with nothing else: a list that Envoy confirms later moves the start of a new loss, and not that of one that is already open.

- A record without a handled message of the session's own mailbox looks the same after a loss as after the conversation was put back to before the first such message.
  So where the record is there, one line names both, and a line that names the loss alone stands only where the record's file or its mark is gone.
  The write that saves the line also saves the message that Envoy named, in `repeats`: a later start at which Envoy names it again finds nothing new.
  The line's id holds that message too, so a conversation that is put back once more is told once more.
  A missing file is told before Envoy names a message, so the first message that it names afterwards is saved without a line: both are one finding.
  Commands count as old up to the first opening and not up to the finding, since one from between the two may not have run yet.
  If it did run, the record no longer has its request, so the host asks Dispatch under a new one, and shows the message as a card where Dispatch refuses that.

- `change` hands the changes to the library inside its own turn, before the next write begins.
  A `save` that names a topic in `takenOn` takes `wasFollowed` off each follow in the record, and the library does the same with those that it has: one that reached it only after the answer would keep the mark and tell the loss again.

- A follow that was ended, as a host ends the topics of a role that it no longer holds, stays registered with its saved end: a post stored before the end still shows, and a later one is answered `done` without showing.
  In the Claude Code and Codex plugins a controller's private lane is the exception: only the holder of its role may read it, so the next registration leaves it out, and a post that the session had not received by then neither shows there nor counts as handled there.
  The client releases no ended topic by itself, since it cannot know that nothing is owed any more: a later message can arrive while an earlier one was lost on its way and comes again, and the listener names no message below which everything has come.
  An owed frame whose saved time cannot be read counts as owed to each ended topic that its subject fits, until it comes again: a refusal would stop each start of the session, and leaving it out would let the resume point pass it.
  `adoptFollows` restores listener-only topics with follow time 0, or with the time that the host saved for them, so backlog before the start is not hidden, and `setFollowed` never cancels an end or drops an ended topic: only an actual follow calls `resumeFollows`, and only `unfollow` drops one.
  An end holds for the main conversation alone: a host with subagents says with `isForSubagent` that later mail is for one of them, or the relay would answer it `done` before the host sees it.
  Same-stream `consumer_start` clears only refused debts below that start, never frames still in the host; stream recreation clears old debts and keeps the end.
  A refused message holds the resume point back only while somebody follows it: the listener does not send it again once its topic is left, so the point would stand still, and each start would ask for everything after it.
  The consumer asks only through `isForMainConversation` (`src/host/follows.ts`) whether mail is for the main conversation: one that asked only for today's follows would answer `done` to what an ended topic is still owed, and never show it.

- A refusal's class (`refused:<class>`) goes just before the `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers, their order and its give-up after a frame's third failure are the same without them.
  The class goes with each `nak` because an episode the client closes with no frame held reaches the listener as no summary, and the listener still records each refusal of a stored message.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees past that give-up, which ends what the listener can time of one frame.

- `roleHeldBy` and `mayActOnRoleRecord` are the one role rule of every client on the listener's path: a lookup confirms a hold only for this session and for this process, or for a claim that names no process, and a record another process wrote is acted on only while this process holds no role.
  For the note of a role that a process asked for, a role that this process only restored from a record does not count as held, so the note is still acted on.
  The listener frees on a release only the claims of the process that the release names, so a second client on a live session's id renews and releases only its own claims, and names another process only to end what a killed one left.
  `listenerRoleKey` says whether two names are one role to the listener, as `alpha` and `_.alpha` are, so a client compares roles through it.
  The listener names no holder to a caller that may not see it, and `setRole` reads that refusal as any other, with `UNNAMED_HOLDER` in place of the session id.

- `roleClaimMayLand` says whether a claim that failed may still give the role: one of its attempts got no answer, or an answer that does not say what happened.
  Such a claim can also reach the listener after the client gave it up, so a client gives the role back again and again for `LATE_ROLE_CLAIM_MS`.
  That is five minutes, the listener's live window: Linux stops sending the data of a closed connection after about two minutes, and the listener works on a claim for less than five seconds.

- A host gives a role back through `createRoleHandBacks` (`src/host/removals.ts`), and names in `holder_epochs` the number that the listener gave with the claim, where it gave one.
  The listener refuses a hand-back whose number is lower than that of the claim that stands, so a late one leaves a newer claim of the same session and process.
  A claim over a standing one keeps its number, so a hand-back without an answer could still end the claim that the host makes next.
  Before a host asks for a role again, `settle` therefore waits for an open hand-back of that role and session, and sends each one without an answer once more, under the same number.
  A success lets the claim go, and so does a refusal for good, such as a 400.
  After any other end the hand-back may still land: a try of the repeat got no answer, or the answer says nothing of the hand-back, as a 503, a 408, a 401 and a 429 do.
  Then the claim is not sent and fails as one that reached nothing, and the next try begins with the repeat.
  A hand-back that never left needs no repeat.
  The calls for one role and session go one after another, and each has the bounds of an unsubscribe, so a waiting one begins once each call ahead of it has been answered or given up.
  Once the stop has begun, a waiting one is refused without a call.
  The stop of Oh My Pi itself sends each hand-back that is still on its way once more, without a wait.
  That of Claude Code sends none: the role is still in its file of roles to give back, and the next process gives it back.
  These debts are in memory, one for each role, session and process, since the listener frees a claim only for the session and process that the hand-back names.
  A claim that got no answer has no number that the host knows, so its hand-back names none, and a late one can end a newer claim until the next heartbeat takes the role again.

- A session process registers only through its one `registrationLane` (`src/registration-lane.ts`): one registration at a time, in the order asked for, and a session's DELETE after that session's registration in flight.
  So the outcome the lane reads last is always that of the newest registration, and the retry it keeps never has to work out which of several overlapping registrations an outcome belongs to.
  The retry it owes is one registration, never a heartbeat tick, so it does not depend on a tick having started or on the steps a tick takes before it registers.
  A visit is distinct from its session id: leaving and returning to an id cannot revive an old registration, caller or acceptance.
  A DELETE ends the current visit before the host changes its id, and a new registration of that id waits for every earlier DELETE.
  Once a session's DELETE begins, its registration on the wire sends no further attempt and no resend.
  A heartbeat's settlement drops only the extra-tick debt it began with, not a debt created later by a send already in flight.
  A host that waits before sending checks the lane's visit, DELETE fence and remaining send demand again after that wait.
  Revoking a retry stops a retry-only send, not an independent caller or state rider that still needs it.

- A session's subscribe goes to the listener after each subscribe and unsubscribe that the host asked for before it, and an unsubscribe after each subscribe asked for before it (`src/interest-turns.ts`).
  A call that waits leaves once each of those is answered, refused or given up, its second try included, so a slow subscribe cannot reach the listener after a newer unsubscribe of its topic.
  Unsubscribes with no subscribe between them go out together, so a slow one holds no other back while another process of the session follows the other's topic again.
  They leave the same row in either order, since the listener writes a row only over the revision that it read, and reads the row again where another write came first.
  A task subagent's calls stand in its parent session's order.
  Clients that send through one `fetch` function share a session's order, and a client with a `fetch` of its own keeps its own.
  The wait and the call have separate bounds: a call waits for at most one whole call and one more try, 15.25 s by default, for all the calls before it together, and has both of its own tries after that.
  A call whose wait ends first is not sent and fails with `EnvoyUnreachedError`, so the host still owes it, and the calls behind it no longer wait for it.
  The stop gate and `fenced` are read when a call leaves, and its body is fixed when the host asks for it.
  The stop's hand-back, the session's DELETE and a role claim do not wait.

- Which token a session presents to the hub after each refusal, admission or end without an answer is one rule for this client and the Go one (`packages/envoy/natscred`), and `packages/envoy/natscred/testdata/refusals.json` holds both to it.
  A path-selecting host is the exception: "Transport selection" and "Credentials" above say which token it does not present again, and when it presents an admitted one again.

- A session whose NATS connection is gone has lines of it in its log (`src/nats-outage.ts`), and these lines are never told to the agent.
  On the native path the agent hears of a long silence all the same, by `session-outage.ts`.
  A registration goes over HTTP and is accepted without that connection, so it says nothing of whether messages arrive and ends none of these lines.
  After 60 s without a connection, and every 10 minutes after that, a line names the session, the number of dials, how long ago the last one began and what the last failed dial said.
  The age of the last dial tells redials that have stopped from redials that all fail.
  A dial that fails at the lookup of the server's name counts from that failure, since nats.js reports no beginning for it.
  When the same connection stands again after such a line, one more says how long it was gone and how many dials that took.
  Where the host opens a new connection in its place, no line says so.
  Both paths write these lines.
  On the native path `session mail waits for` and `session mail moves again` (`src/native/mail-log.ts`) say something else: mail can wait while the connection stands, and can go on waiting once it is back.

- The `dispatch` command writes each answer, refusal and warning through one pair of writers, which show a control character as its escape.
  Two things go past them: the part of an answer that its command names as a stored text, where standard output is no terminal, and a body that is not JSON.

## Role mail

`NativeMail` (`native-mail.ts`) holds one `RoleActor` for each role of the session, a `SessionActor` for the session's own mail where its host takes that, and the session's one heartbeat.

An actor carries out what `step` (`role.ts`) says, and `step` joins two parts: the lease (who holds the role) and the hand-over (what the host has of its mail).
Three parts know nothing of a role, so that session mail can use them as they are.
The row (`row.ts`) alone decides which item the host gets next and when: 16 open at most, in the order that its caller names, and again 5 seconds after a "not now".
It can pause in two ways after a "not now", one for each kind of mail.
A role's row gives nothing for those 5 seconds, and a session's row gives what stands before the item that was put off.
In a session each item waits out the 5 seconds of its own "not now", and no answer to another item makes them longer.
The loop (`actor.ts`) decides nothing: it takes one event at a time, carries out the acts in order, holds one timer and drops the requests that nobody waits for any more.
The watch (`standstill.ts`) alone decides when a wait counts as a standstill, when the host hears of it and when the log gets its line.
What ends a message is not shared: the hand-over keeps the pages, the order by stored number and a receipt or a refusal for each copy.
The lease imports nothing of the hand-over: `step` tells it in `Beside` whether the host is done, whether something is owed, and by when a release has to go.
An event only changes what is known, and calls go out at the next `time` event, so a second word that the host says inside a callback counts before anything is sent.
`step` and what it joins get the time and the random numbers as arguments and reach nothing outside, so a test can play any order of events.
The target `native_lint` refuses them the usual globals and imports that would, by a rule in `biome.json`; its list is not complete, and it cannot name `Math.random`.
`native-role-orders.test.ts` and `native-role-orders-later-starts.test.ts` play every event after each of 70 starts on a real `RoleActor`, against a small role service (`test/native/role-orders/`).
The first file has the 23 early starts and the 13 after the 12 minutes of looks, and the second has the 14 later ones and the 20 with a late answer or an old lease.
Their judge goes by the calls, the answers, the host's words, the clock and that service.
Of the state of the library it sees one thing: whether the mail of the role goes on (`mail.held` and `isStaying`), which has to be so where the host last heard `held`.
Clients that break one rule each (`broken-clients.ts` beside it) show that the judge finds what it is for.
Where the rules leave a choice, as with 5 or 10 seconds for a claim without an answer, a client that chooses otherwise than the library shows that the judge takes both.
They end the program with the same `endTimes` and `hasEnded` as `NativeMail`.
`LEGION_TEST_ROLE_DEPTH=2` plays every order of two events after each start, which takes about a minute, and `3` those of three, which take minutes.
After each event the judge asks what the host has been promised (`checks.ts` beside it): a claim for each role that it wants, a `read` after each loss, the name of a new holder, and one word where a role stands still.
At the end of each order it compares the role service with the host: a session holds a role only where its host last heard `held`, and where another session keeps the role or another process of this session has it, a host that asked for it last heard `lost` or `pending`.
`native-role-steady.test.ts` counts calls instead (`steady.ts` beside the judge): it holds one kind of answer to each call for ten minutes, or two kinds of one call in turn, and no kind of call may go on faster than its longest pause.
A role that none of these answers brings has to be told once, and only once, as standing still.
Where the host has given the role up and asks no question, the play goes on for 33 minutes, and the slow looks are checked too: one with each heartbeat that owes it, none before, and no word to the host.
It plays a fixed draw, and `LEGION_TEST_ROLE_STEADY_SHARE=0/40` plays the first of 40 shares of all of them.
`native-role-mail-runs.test.ts` plays the scripts and faults of `packages/contracts/fixtures/envoy-native/role-mail-runs.json`, which the Go library plays too, on a model of the role service (`test/native/role-mail-runs/`).
It judges a run by what the host is called with, what goes out and what is left in the mailbox.
Clients that break one rule each at the edge of the library (`broken-clients.ts`) show that the judge finds what it is for.
A client that acts by a list of times (`scripted-client.ts`) shows both sides of a rule that has an exception (`judged-plays.ts`): a play that the judge has to fault, and one beside it that it must not.
It also plays the host's words for one role in every order, as the block `words` of that file says.
`LEGION_TEST_EVERY_CALL=1 bun test --timeout 600000 src/__tests__/native-role-mail-runs.test.ts` plays each fault at every call that goes out, and not only at those that the file names, and adds the longer orders of the words.
The Bazel targets do not pass that variable on, since the full set takes longer than a small test may.
The host in these runs makes one claim by force of two calls, `holder` and then `take`, so it takes nothing where the holder is its own session and process.
The case tests (`native-role-cases*.test.ts`) use `NativeMail` and `MailWire` alone, on the same driven clock.
Their mailbox service extends the lease model of the orders tests, adding pages, liveness and scheduled faults rather than another set of lease rules.
`MailWire` is the one way out to the services.
`MailLinks` keeps the active NATS connection and replaces it when its sign-in changes.
The replacement listens on its context's live and reply subjects before the first heartbeat and role claims.
It reports the initial disconnected state before it dials, bounds a sign-in attempt to 20 seconds, and varies repeated pauses up to 30 seconds.
The old connection keeps the session's heartbeat while a replacement sign-in waits, but sends no role call under ended rights.
A connection whose sign-in states no rights stays open without a role call, since the renewal of its token runs on it and nobody else renews one; the first token that states rights replaces it.
A token from a file states none and is not renewed, so its connection closes.
`brokerSignIn` gives each connection a broker credential of its own, whose tokens all state the rights that the connection's context names, so what it presents, renews and drops is one token.
It discards a dial that completes after those rights changed, and an old connection redials only with a token of its own rights until the replacement stands.
A hub that refuses every dial has one token dropped until a connection stands, however many credentials the dials take.
A sign-in becomes the current one only after its last callback has returned; until then whoever holds the connection closes it.
Role calls carry the shared authority header and a context-bound role reply address.
Heartbeats have no NATS reply subject: the service answers their request id on the context's catchup inbox.
Replies enter the library asynchronously, never from inside a send.
The wire reports a lost connection only after a running `send` returns, never from inside that call.
The wire records the capabilities of each presence it writes, not those of a later callback value.
Presence text is made well-formed, stripped of control characters and cut at whole UTF-8 characters to fit the shared bounds.
Only an invalid session or process identity prevents presence; logs name a changed field and its byte length, never its text.
The hub tests use a driven clock and an in-memory NATS hub.
`bun_test_native_roles_hub` exercises the native session grant against three pinned NATS servers, including a server loss and a change of rights.

### The lease

The lease keeps what happened, and works out the rest in one place.
A conclusion such as "lost" or "a `read` is due" is right only until the next event, and an answer to one call must not wipe out what is known of another.

| Fact | What alone changes it |
| --- | --- |
| The host's last word, with a number | A new word. The answer to a claim that went out for that number ends it once the library knows who has the role, and where nobody has it, or a soft claim can win from the holder, the wish goes on as a soft one. A `read` that went out after the word can end it too, as described below. `not_allowed` ends it, whichever call brings it |
| Each claim that is out, from the moment it is sent | Its own definite answer, or a `read` that settles it. `unavailable` is no answer: the service can have stored the claim all the same |
| How far the calls had come when a claim was answered `unavailable` (`putOffBy`) | Nothing. It goes with the claim |
| The last call, a `read` or a claim, that has a definite answer (`shown`) | A definite answer to a call that went out later. The moment counts at which the call went out, and not the one at which its answer came |
| The last `read` that has a definite answer (`looked`) | A definite answer to a `read` that went out later, by the same moment |
| The claims of which one has won an epoch that a `read` has named | The definite answer of one of them, which takes that claim out. If that answer names the same epoch, nobody can say any more who won it, and the fact goes |
| Whether the host's last word has been answered with `held` (`wasGranted`) | A `held` for a claim of that word, also where its epoch is over by then, but not where it was over before the claim went out. A new word starts anew |
| Each release that is out, and that one went out for this epoch | An answer that ends the epoch, a later claim that is answered `held`, or a `read` that no longer names an epoch that was over already |
| What the library knew when a claim or a `read` went out: the holder and the newest epoch | Nothing. It goes with the call |
| Who has the role, as the service said last | An answer that counts, as `judged` decides. The end of an epoch, which leaves nobody or an unknown holder |
| The newest epoch that the library has heard of | It only rises. Each epoch up to it is over, except the one that the session holds, and no answer makes a hold of it again |
| An epoch of this session that is over, while the service still names it | An answer to a claim or a `read` that went out when it was over already. The answer to its release, a newer epoch of this session or a later `read` that no longer names it ends the fact |
| New rights that no answer has proved yet, after a `not_allowed` | The answer to a claim, or a `read` that does not name this session's own lease |
| Since when a wanted role is not held and the host has heard nothing of it | A hold, a word to the host, a new word of the host, or an answer that still names the holder for whom the role is pending |
| The rights refuse the role | New rights alone. The mode of a release is a fact of its own: a refusal makes it `release`, and a hand-back after that counts again |
| Why a `read` is due: a loss, a refusal, a heartbeat, a question of the host | For each reason, a definite answer to a `read` that went out later. An `unavailable` with the epoch of a holder answers the host's question too. The answer to a claim that counts ends the loss and the heartbeat too |
| At which heartbeat a slow look at a role that the host has given up was due last | A `read` that goes out after it. A later heartbeat takes its place |
| How long each kind of call pauses, and since when it has had no answer | Its own kind of call alone |
| What the host heard last, and after which of its words | A word to the host |
| The program's end, with its bounds | `close`. A second one can only shorten it. `NativeMail` keeps it, and every role reads it there: a role goes into its ending with the first event after it, whichever that is, and has not ended before |

One function, `judged`, says what an answer to a claim or a `read` means.
Five functions work out the rest: `nextCall` which call goes and when to look again, `canStillWin` whether a claim can still make the session a holder, `heldOpenBy` which of them holds the host's wish open, `isGivenBack` whether the role is surely gone, and `concluded` what the host hears.
`canStillWin` takes the call whose answer can settle a claim and the margin between the two: for a wish `shown` and 5 seconds, for the answer `taken` `looked` and 5 seconds, and at the end of the program and for the count of who won an epoch `looked` and 10.
The lease also answers whether a holder call can still go before a deadline, from the same scheduling rules as `nextCall`.
The program's end uses that answer, not another approximation of its calls and pauses.
The hand-over follows the epoch of the lease: a new one means that the mailbox is read from the start.
`LeaseChange.mail` says how a hold ends: at `lose` the host gets nothing more, and at `drop` what is owed is forgotten too, since another session has the role.

- One call about the holder is open at a time, for 5 seconds at most.
  A `read` goes beside it after a `superseded`, and a `read` or a release does while the program ends.
  A claim that waits behind a call has not gone out, so it cannot win and nothing waits for it.

- A claim that went out can win until it is settled: by its own answer, by a `read` that went out at least 5 seconds later (10 at the end of the program), or by a `read` that names a new epoch of this session which only this claim can have won.
  `release` answers `taken` only then.
  A claim that was answered `unavailable` is settled too by any `read` that went out after that answer, since the service has stored it by then or never does.
  Only one claim can have won the new epoch where no claim went out between that `read` and its answer, and where each other claim that could still win when the `read` went out has an answer of its own that names another epoch or none.
  That answer can come before the answer to the `read` or after it.
  For this count a claim that was not answered `unavailable` can still win until a `read` from at least 10 seconds after it has been answered, also before the program ends.
  A `read` that is answered later takes no claim out of the count: that a claim is too old to win does not say that it has not won this epoch.
  When another claim goes out, requests older than 12 minutes leave the wire, but the newest unsettled one stays as the doubt for them all.
  That entry settles by a later look alone, never by the rule for a single claim's newly named epoch.

- An answer is judged by what the library knew when its call went out.
  One with a higher epoch than any before counts, however old its call is.
  One with the newest epoch counts only if its call went out after each call that has said something of the holder since.
  One without an epoch speaks of the newest epoch that was known when its call went out.
  The refusal of the last claim can name another holder than the one that was known then.
  That holder took the role while the claim was under way, so the refusal counts, also where a later `read` was answered first, unless a newer epoch has come since.
  Where it names the holder that was known then, and a `read` has said since that nobody has the role under that holder's epoch, the holder has let it go after the refusal was written.
  So that refusal changes nothing, and one soft claim follows.

- A `read` that went out after the newest epoch was known can name an older one: then the service itself goes by an older lease.
  What that `read` says of the holder counts, but not against a refusal that came after it went out.
  The newest epoch stays, and what is over stays over.
  Where the session holds the role, such a `read` does not end the hold, whoever it names.
  One soft claim goes for each such `read` if the host wants the role, and its answer decides, since a claim takes nothing from a hold that stands.
  These claims have the growing pauses of those after a lost lease, since such a `read` can come each second for as long as the host asks.
  Beside a claim by force that has an epoch to name no soft claim goes: the answer to that claim decides on the hold too.

- An answer can name this session and process with an epoch that is over.
  Where that epoch ended while the call was under way, the answer is only late and changes nothing.
  Where it was over before the call went out, the service still has that lease, for example because a restore has brought it back.
  Then the library releases that epoch, once for each such answer, and only after that claims the role if the host wants it.
  The service can tell that release to wait for long, or carry it out and still say so.
  So a `read` that went out after such an answer ends the release with all its tries, if it no longer names this session and process with that epoch.
  A try that is still out then holds back no claim.
  A second restore can bring the lease back again, so an answer to a release that went out before such an answer ends only that one try.
  Until then a claim could only bring the same epoch again, so none goes.
  While the host wants the role, a `read` goes at each heartbeat for that long, also after the 12 minutes, and also where a claim would go after a change of rights.
  Where the session holds an epoch that it did not know of yet when the claim behind such an answer went out, the answer is only late.
  Its release goes too, but holds back no claim, no mail and no release of the hold.

- A `held_by_other` for a claim that a later claim has followed does not say who has the role, since it names no epoch and the later claim can still win.
  So it ends no wish of the host and brings no `lost`.
  But where the session held its epoch when the refused claim went out, another one had the role after that, and no epoch comes back.
  So that epoch is over, and the library asks `read` at once, as after a `superseded`.
  Else the host would believe in its hold until the next heartbeat.
  A refusal that names no holder does the same, but one in the name of this session and process leaves the hold as it is.

- An epoch of this session that is not over is a whole hold, however the library heard of it.
  Where the host wants the role, it hears `held`, its mail is read, and a soft claim follows, so that the service knows where to push.
  No mail goes to the host before it has heard `held` since it last let the role go, lost it or was refused.

- A role that is let go and wanted again before a release has gone out is held all the while, so the host hears `held` at once.
  After a release has gone out, only an answer to a claim says that it is still held.

- While a release has no answer no claim goes, since a claim would renew the epoch, and the late release would then free the role.
  Where every try was told to wait, nothing can come late, so the claim goes at once and the role stays held.
  Only a release that still goes again holds the claims back: that of the hold, or that of an epoch that the service still names.
  An earlier one that never gets its answer would hold them back for good.
  A `done` leaves the session no lease, so no release of another epoch has to go after it until an answer names this session and process again.
  Where the host has let the role go, or the epoch of that answer is over, that epoch is released, also a newer one than that of the `done`.
  Where the host wants the role again, a newer epoch is its new hold and stays.

- A claim by force for which the host names no epoch takes the role only where nobody has it, or from a holder in doubt whose epoch a `read` has named.
  A `read` goes first, and the claim goes directly after the answer that nobody has the role, with no other call or word between.
  The claim names the epoch of that `read`, also an older one than the newest, and also where the `read` shows the session's own lease as handed back.
  So a claim that arrives late takes the role from nobody who came after that `read`.
  After `no_lease`, which gives no epoch, a soft claim goes first, since one by force without an epoch takes the role from whoever has it when it arrives.
  It goes before a `read` for the host's question too, but not where it goes again or on a new connection.
  `no_lease` is also the answer about a holder whom the session may not see, and then the refusal of the soft claim has no name.
  Only that refusal brings a claim by force without an epoch, one, and at once, also where the next soft claim has a pause.
  Where that one cannot go at once, or its answer is lost, the wish begins again with the `read`, and each further round waits for the growing pauses of a claim after a loss.
  An answer that names another session, or another process of this one, makes the wish a soft one, but for one to a question from before the host's word.
  A refusal in the session's own name answers nothing, so the next soft claim stands for the wish by force too.
  Where the claim has to wait at that moment, a new `read` goes once the wait is over.
  Where that `read` names another session that keeps the role, the wish is over and the host hears `lost`.
  A `read` that went out before the host's word ends no wish.
  Where it names this session and process, the host hears `held`, and the claim that follows is a soft one.
  Where it names another process of this session, the host hears `pending`, and the claims go on softly.
  Such a claim that has no answer does not go again by force: a `read` goes, and where it finds nobody the claim after it is a soft one.
  The wish stays one by force all the same: where a later `read` answers `no_lease`, the refusal without a name brings one claim by force again.
  Where that `read` gives an epoch, such a refusal ends the wish, since the holder took the role after it.
  The same holds for a `read` that gives an epoch while the soft claim waits.
  So is the claim after a `read` that names somebody with an older epoch while the session holds the role.
  A host that wants to take the role from its holder names the epoch that `holder` gave it.
  The service can answer a `read` with `unavailable` and the epoch of a holder, where it cannot say whether that holder runs or whether the session may see it.
  Then the claim goes at once with that epoch, as if the host had named it, since the wait of that answer holds back only the next `read`.
  An epoch older than the newest one that the library knows counts only where the `read` went out after the library had learned that newest one: the service itself goes by an older lease then.
  Where a claim for the same word has no answer yet, or the epoch is the session's own, the wish goes on as a soft one.
  So does a wish whose soft claim has to wait: no claim by force without an epoch follows it any more.
  `holder` hands such an answer on to the host, which hears of no holder by it.

- Another session keeps the role where it is `live`, has not handed the role back and is not the program's last session.
  From any other holder a soft claim wins, at the latest five minutes after a hand-back, so a `read` that names one ends no wish.
  The refusal of a soft claim ends the wish, also where it names no holder, except where the holder is `live` and has handed the role back.
  Then the host hears `pending` with that session, and the claims go on with the pauses of a pending role.
  A host that has the role hears `lost` with that session first, and `pending` in the next step, unless it has said a word in between.
  The service refuses a claim by force with an epoch that is over whatever its holder is, so one soft claim goes in its place unless another session keeps the role.
  After a refusal in the name of this session and process that claim goes too, with the pause of a claim after such a refusal.

- A `read` that went out after the host's word and names an epoch of this session that is not over ends the wish for a soft claim too.
  The claim that follows is the library's own, so it does not go again once the host has heard `lost`.
  Such a `read` ends no wish where it shows the lease as handed back, or while a release of that epoch has no answer.

- While a claim waits for a time that the service named, a `read` goes at each heartbeat for as long as that wait lasts, also after the 12 minutes.
  Where it names another session that keeps the role, the wish is over and the host hears `lost`, except for a claim by force whose epoch is still the newest.
  Such a `read` ends no wish where it went out before the last refusal came.
  Where it says that nobody has the role any more under a newer epoch, the host hears `lost` without a name for the hold that it had, and the claim goes after its wait.
  Where the claim waits for no such time, its answer tells the host, which hears nothing of that loss before.

- Of the host's open wish, `lost` is the end only where another session keeps the role: its lease is `live`, not handed back and not that of the program's last session, or it has refused a soft claim and has not handed the role back.
  It is also the end where nobody has said who has the role for 5 seconds after a `superseded`.
  A claim of this process that has no definite answer holds the wish open until a `read` or a claim is answered that went out at least 5 seconds after it.
  Each such claim counts: soft or by force, and also from before the host's last word, the last connection or the last change of rights.
  It counts too where a `read` has shown a hold that only it can have won: that settles it for `release` and for the end of the program, but it has no answer of its own.
  The service can have stored a claim that it answered with `unavailable`, but after that answer nothing of it can come, so there a call that went out later is enough.
  When the answer comes does not count, since a slow one can be older than a claim that came to the service after its call.
  While the wish is held open this way no claim goes, and one `read` goes at the end of those 5 seconds.
  Where that `read` says that nobody has the role, a refusal that was held back does not end the wish, also where it came while the `read` was out: one soft claim goes, and its answer decides.
  Only where it came while the `read` was out and the host has heard `lost` since its last word is the wish over, and no claim goes.
  The host hears no name of a new holder either, since any `lost` would end its wish, but for the `lost` of a hold that it has: that one names the holder and ends no wish.
  For the same reason a `lost` of an earlier word gets no new name while the host asks for the role.
  Where that `read` names this process with an epoch that is over, the library gives that epoch back and claims softly: the service knows no later holder any more.
  A wish that `held` has granted ends without that wait, and so does one that is not allowed.
  A `held` for an epoch that was over before its claim went out grants nothing: it only shows an old lease, and an earlier claim can still win.
  `pending` ends no wish, also not for another process of this session.

- The refusal of the last claim can come after an answer to a later `read` or to an older claim, and nobody can say which of them the service gave last.
  The wish then stays open and goes on as a soft one, also where the library believes that it holds the role itself.
  A soft claim goes at once, or with the pause of a pending role, and its answer decides, since it takes the role from nobody who keeps it.
  Only where the refusal and what the library knows both name another session that keeps the role is the wish over.
  While a wish is open, a host that has no hold hears no `lost` by the refusal of a claim from before that word, since the refusal says nothing of what came after it.

- After a `not_allowed` the host hears neither `held` nor `pending` and gets no mail until an answer under new rights shows that they reach the role.
  A `read` that names a lease of this session does not show it, also not one of another process or one that is handed back, since the service names such a lease under any rights.
  The next claim shows it, so it goes without the pauses of a pending role, which begin with the `pending` that the host hears.

- A refusal in the name of this session and process says nothing of another holder, so it ends no wish.
  The next claim goes after a growing pause, as after a lost lease, but the first one for a new word of the host goes at once.
  Beside a hold with no open wish no claim follows it at all.

- After a `superseded` a `read` goes at once, and again until it is answered, also beside a release or a hand-back without an answer and where the host has let the role go.
  A host that has the role hears within 5 seconds that it is lost, with the holder if a `read` has named one by then.
  A `read` that names this session with an older epoch ends those 5 seconds too: the library gives that epoch back and claims the role, and the host hears of no loss.
  A name that comes later is told only where it ends a wish that the host has said since.

- The library's own waits end at 24 to 30 seconds, and a wait that the service named holds back its own kind of call alone.
  A new word of the host ends a wait of the library for the claim, and never one that the service named.
  A `read` for a claim by force also waits after an answer that says nothing new.
  It goes at once where the library has learned since the last one that an epoch is over, of a newer epoch or of another holder.

- A claim names the session before until the role is held for the first time, whatever the host has said or heard since, and never after that.
  Else the direct mail of that session would never come to this one.

- A role that the host was told is lost counts as one that it does not want, until it asks again.
  Else a claim from before the loss, a new connection or new rights would give the session a role that its host knows as lost.

- A wait cannot be made without the time that ends it.
  A pause that the service named is never shortened, since it speaks of the service and not of the connection, the rights or the hold.
  So one that is named for a page counts also where the hold has ended before that answer comes.
  The whole wait is at most a day, including its random part, so that no single answer can stop a role for good.

- Each call to the service counts its own time without an answer.
  An answer to another call is no progress for it: the heartbeat's `read` is answered every 90 seconds also while no mail comes and no receipt is taken.
  A `held` is no progress for the mail either, so a role that is won again and again without a page stands still.
  Its line in the log names a page as what is missing, and not an answer, since answers do come.
  Calls that have had no answer for two minutes after a named pause are an error of their own.
  Answers that bring no hold are no progress for a role that the host wants.
  After two minutes of them the host hears once that the role stands still, and the line in the log is a warning that names the claim, the page or the pause.
  A silence that the host has heard lasts until a hold or another word, also where the host had asked for the role again less than two minutes before it: a `read` that finds nobody is no progress.
  A host that has heard `pending` knows it already, as long as the answers still name that holder.
  A `lost`, a `not_allowed` and the host's own release end a standstill in the same moment, so the host never hears later that such a role moves again.
  Where it asks for the role again, the two minutes begin anew.
  A role that loses its connection or its rights waits from that moment, also with no call open: the next connection has to claim it again, and until then another session can take it.

- The host's calls outlive a hold of the role, since a host can take minutes for one.
  They count among the 16 of the next hold, and a receipt for one names the epoch that is held when it goes.
  One that is open for two minutes is a line in the log also after its hold.

- After a lost connection, a change of rights or a new hold, no message is given from memory: another session can have handled it meanwhile, so only a new read says what is unread.
  A copy that the host had put off leaves its place in the row, so that nothing stored after it is given before the read has reached it.
  A gap stays, since it speaks of the mailbox and names no message.
  It too waits for that read, since another session can have the role by then and saves it itself.

- Where a page that was not read from the start shows a `gap_at` that no page has shown before, the library gives nothing of that page to the host and reads from the start.
  The mailbox was lost or restored in between, so new messages can have numbers below the place that the reading had reached.
  A value has been shown once a page with it has come, whether the host has saved the gap or not: else a slow host would bring one such read after another.
  So the library keeps each value that a page has shown, and an earlier time than that of a saved gap is a new gap too: a restore can bring the mailbox back to before it.
  What the library holds goes to the host first, in its order, then the gap, then what that read brings, since numbers give no order across a loss.
  A copy that comes in both ways is given once, by its id.
  Where another page is dropped within a minute after that read, the next one waits 5 seconds, then twice as long each time, at most 60 seconds, and longer by a random part.

- An event of the connection, the heartbeat or the end reaches every role before any role acts on it.
  So where a callback of one role brings a newer event, all roles still hear both, in the same order, and none acts on the older one alone.

- Only the step for the time gives the host an item, one at most, and the actor asks for that step once it has taken in every event that has come.
  The item is alone in its step: where a step calls the service, tells the host a word or writes a line to the log, the item waits for the next one.
  So a release, a close or a lost connection that comes from inside one of these counts before the item goes.
  Calls wait in the same way for a word that follows from the lease.
  Else an item could start behind one that the host has just put off, also where it answers several from inside one call.
  A promise that `give` returns can have failed already and says so only later, so the next item waits for a timer of 0 ms.

- The host's calls and its answers are plain function calls, and an answer is taken in before `answer` returns.
  So whatever the host is given after its "not now" was started with that answer known.
  The Go library, whose host answers from another thread, gives a number for this; here a host has nothing to compare.

- A claim can reach the service a little more than 10 minutes after it was sent, since a connection of the service lives that long at most.
  Heartbeats are 90 seconds apart, so the session looks for 12 minutes, at each heartbeat, for a lease that it does not know of, and keeps or releases it.
  It looks on each new connection too, where no claim goes, since one that breaks every 80 seconds never comes to a regular heartbeat.
  After a change of rights it claims again at each heartbeat for those 12 minutes, since a late claim of the old rights would send the pushes to a name on which nobody listens.

- After those 12 minutes the session looks slowly at each role that it has ever claimed and that the host has let go, has lost and not asked for again, or is denied.
  A restore of the service can bring such a lease back at any time, and a claim can have won one that the session never heard of.
  One `read` goes with the first heartbeat that comes 5 minutes or more after the last answered `read` went out, for as long as the program runs.
  A new connection and new rights count as a heartbeat here, since each sends one.
  Where the answer names this process, and not as one that has handed the role back, the role is released.
  Any other answer, or none, changes nothing: the host has given the role up, so it hears of no new holder and no `silent`.
  Without an answer the `read` goes again with the next heartbeat and not sooner, and it waits for a time that the service named.

- What the host has handled is owed until its receipt is answered or an answer that counts names another holder.
  The word that an epoch is over says nothing about a message, so its receipt goes again under the next epoch of this session.
  Once the program ends, no claim goes out any more.
  Where something is owed, or the host has let the role go, a `read` goes at once and again each second, as long as the library does not know who has the role or a claim can still win.
  A receipt that has had no answer more than once goes again at once too, since its next try could come after the end.
  If the whole connection is gone, unsent work stays until the final bound in case it returns.
  If only role rights are down while the heartbeat still stands, the roles leave the presence its reserved share.

- No receipt goes out under an epoch that is over, and a release only where the service still names that epoch as this session's.

- Before a role goes, each message that the host is done with has had its receipt or refusal under the epoch that goes, also where a late claim has just brought that epoch.
  Else the service gives the message to the next holder again.
  It waits 10 seconds for them at most, less where the program ends sooner, and not at all where the rights refuse the role.
  Behind a `read` or a claim without an answer it waits 5 seconds at most, and behind a pause that was named for another call not at all.
  On a new connection the release waits up to 5 seconds for their answers, since one that overtakes them has the same effect.
  While a release has no answer, a later release of the host gives the receipts no new 10 seconds.

- A role that the host wants again before a release can have reached the service stays held, with no release at all.
  Else it would be free for a moment, and its messages would come again.

- A claim that follows a lost lease keeps a growing distance to the last one, so that nothing goes round without a pause.
  It counts there also where a new connection or new rights make it due at once.
  Only a minute without such a claim starts the distance again, counted from its last repeat: a minute in which it was repeated is no quiet one.
  A `lost` that leaves a wish of the host open leaves the claim's pause as it is.
  The waits for a role that another process of the session still holds have a count of their own.
  It goes on while the host's last word is `pending`, whatever a `read` says of the holder, and also where a `held` came in between, until a minute has passed without such a wait.

- No role call waits for the heartbeat, and a heartbeat that fails ends no role.
  While none is taken, two of them are 40 seconds apart at most: 10 for an answer and 30 of pause, also where the service names a longer one.
  A wait that the service names holds back the regular heartbeat too, up to those 30 seconds.
  The wait in the answer to an older heartbeat counts too, as long as that answer comes in time.
  The read service relies on that when it judges after an absence of its own which sessions are gone.

- The service pushes a message only to a session that it counts as `live`.
  So once the host has heard that no heartbeat stands, the library reads the mail of each role that it holds as after a push, every 90 seconds, until one stands.
  A heartbeat stands once the service has taken it: one that is refused, or that is not sent since the presence does not fit, does not.
  One stands also where its answer comes after the next one has gone out, for 10 seconds after it went out itself and unless a later one has been refused before or did not fit.
  The two minutes until the host hears that none stands then run from when the last one went out.
  A wait that the service named for this read holds here too.
  Without a connection or without rights no such read is due, and the first one goes once there is a connection again.

- The host's `log`, `tell` and `tellSession` can throw, and no role stops for that.

- A session whose sign-in states no rights makes no call for a role, and its mail stays with the listener.

- The end of a program releases no role, so that mail that waits wakes the next start.
  The end of its presence goes last, and after it nothing.
  A presence that had no answer when the end began can still be written after that end, so the end goes once more when it is answered or its time for an answer is over.
  That end, too, goes no sooner than 250 milliseconds after the last one, but for the first on a new connection.

- A message reaches the host with the envelope that the library has read, so that no host takes for mail what the library refuses.
  A host's `never` supplies no arbitrary reason: it becomes `host_refused`, or `agent_input_refused` with the instruction's refusal case.
  A message that cannot be read comes through `give` as well, with its id and no content, and is refused as `unreadable` once the host has saved its word.
  Else a program that ends in between would leave nobody who has heard of it.
  Each time a message is due for the host, also after it was put off, the library checks its payload's delivery mode against the capabilities of the last presence written.
  The wire supplies those capabilities through the required `NativeMailOptions.capabilities` callback.
  A missing capability or an unreadable delivery request ends that copy as `host_refused` and holds up no later copy.
  A copy with the mark of a possible repeat goes to the host whatever its mode: the host may have handled it already, and only its record can say so.

## Session mail

A session's mail is decided in three parts that reach nothing outside, and each of them can be read and tested alone.

The mailbox (`mailbox.ts`) alone decides what a copy's number means: which live copy is the next one, when a page is due, and up to which place everything is handled.
Five facts carry it, and none stands in for another, since another program or a restore can move what the service says at any time:

| Fact | What it is for | When it goes |
| --- | --- | --- |
| How far the present reading has come | The next page, and whether a live copy follows on it | At a new reading |
| The library's own place, the end of the finished prefix | What a receipt names | With the mailbox, or by a page from the start that ends below it. An unfinished copy that comes to light at or below it moves it back to the end of what is finished before that copy |
| The place that the service has answered | Whether a receipt is owed, and half of forgetting a message | At the next answer, or by a page from the start that shows a copy at or below it |
| The highest place that a receipt has named | Whether an owed place goes at once, as one that was never sent, or again with pauses | With the mailbox, or with the connection |
| The highest number of each message in each mailbox, live or in a page, given or not, also in a page that comes too late to count | Whether a copy is known | Once both places have passed that number, while no read is out and none from the start is owed. A message that was refused stays known while the program runs, so that its sender hears of it once |

A copy is passed over because its message is known, or because its number is not above the one that its read named (`isBelowRead`).
The library has gone over the numbers up to there and may have forgotten their ids, so such a copy would come twice: it reaches nobody and holds no place, a line in the log names it, and the gaps of its page count.
No other number says whether a copy is new.
A number belongs to a log, so at the same number the page's word on the log replaces the library's own, or a receipt would name a place that no longer exists.
The pages of one read that named no mailbox can name two or three, and one more read settles which is the present one, since their order proves nothing.
A mailbox that was never seen takes the place of the present one at once, whatever names it.
One that was left comes back by a page alone, because a copy or an answer that names it can have been on its way for long: such a word only asks for one read.
Each such word is kept for the mailbox that it names, and only a page of that mailbox, or one whose read went out after the word, answers it.
So a mailbox that was left keeps the numbers of what is unfinished there.
The host can still have such a message, and the present mailbox can show it again under any number, so it stays known until no mailbox that was left holds it.
A read can be heard for two minutes, also once a newer one is out.
Its page counts only if the read went out after the last event that began the reading anew; a page that is late still says which numbers it saw, and can show that the answered place has fallen.
A message that only a dropped copy has shown holds the place until a page has gone over its number whose read went out after that copy came.
So does a damaged copy of which only the mailbox and the number can be read.
So does fan-out's entry `gap` that comes live and is dropped, although it has no message id.
The gap that only a dropped page has named holds the number of its `last_lost` too, or a receipt beyond it would end a loss that the host has never heard of.
No read goes for that gap alone, and the library forgets it: a later page names it again, or the service has the loss under another `gap_id`.
While the host has that message open, no page ends the hold: a lower number of it can still come back.
Each number of a message holds by itself, also while the host has the message under another number.
A refused message is the exception: it holds no number that a page has gone over, and none that a page gave to another entry of the log, because what that page has shown there counts (`leavePassedNumbers`).
Once the present reading has gone over such a number, a read from the start is owed as long as it holds.
That read names the number in `reach`, or a copy of the service that is behind would answer with a page that ends below it.
A number above the reading that came while another mailbox was the present one asks for one read and no more: after a restore the service may never reach it, and a read that waited for it would go out for ever.
A number that came while another mailbox was the present one is not named there either, for the same reason.
A dropped copy at or below the answered place holds the place like any other: the records of the service can have gone back to a copy without the library's knowing, and the next receipt would count that message as read.
Only a message that the library still knows as finished holds nothing, so a late copy of one that it has forgotten costs one read more.
The wait that a page names belongs to its mailbox and goes with that page: of those of one mailbox the longest counts, and an answer from between two pages ends that of the first alone.
A message that the host still has holds back no place at its number once the present reading shows another one there, since the mailbox has gone back since then (`isSafe`).
Nor does it at or below the answered place, which has gone over that number already: to hold back the receipt of a gap there would only take the message from the row.
The last message that the host finished is kept for each log and outlives its mailbox, because a receipt names it to a session record that has lost its own.
A receipt confirms a gap only where no page has named that gap since the receipt went out, or a loss that was noted anew would be confirmed unheard.
A gap that is confirmed stays known, so a page that still brings it is confirmed once more and the host hears nothing of it.
After an answer with a lower place that repeat waits with the place, and only a gap that no receipt of this program has named goes at once: a service that forgets both would else get a receipt for each of its pages.
A gap is known by its `gap_id` alone, and a receipt names it by the session and that id.
So the host hears of a new id however like an older gap it is, and the receipt of a gap that was joined with a later loss ends nothing of the joined one.
A page with `gaps_full` has no room for a gap that belongs to it, so it can end below the number that its read named and still be the page of that read: it is taken in, another read stays owed, and it never counts as the page past the gaps.
While the service's record of losses is full, a list that would add one is `unavailable` with `gaps_full`, and no mail comes before that list is stored.
So a refusal with that word starts one read beside the owed list, and no other `unavailable` does (`session-full-record.ts`).
The next such read waits for the next such refusal, and each wait that the service names holds it.
An ordinary page that answers it while the sign-in is owed counts for nothing, since the host may not see a copy before that, and the first read after the sign-in brings those copies.
A page that says `gaps_full` itself brings its gaps alone, whatever its read went out for: it moves no number, no place and no replaced mailbox, and it is no first page.
It ends the other tries of its read all the same, so the page of an older one counts for nothing after it.
The host gets these gaps also before the first page, and the receipt for the saved ones names nothing beside them, under the mailbox and the log of that page.
The place of a handled copy still waits for the first page, or the service could not see that it passes a copy which was hidden until then.
An ordinary page shows itself which gaps are left, so from then on they go with the other receipts.
Where such a page has come before the full one, they go alone as long as one of them has been in no receipt, and their repeat goes with the others: a gap that is saved meanwhile would else wait for the pause of that repeat.
Where the full page is of another mailbox than the present one, the repeat goes alone as well, since only the mailbox of that page takes it.
Where another mailbox becomes the present one after it, they wait for its first page, and then go with its receipts.
An own loss on a flagged page has `followsSlept` unless this connection's sign-in is stored and no recovery is open: until then the topics of the host's record may have collected no mail.
After a recovery one read is owed until its page has come, also where nothing is unread: that page alone can show that no gap is left, and a quiet session gets no other occasion for it.

The list of topics (`follows.ts`, with `list-answer.ts` for what an answer changes, and `list-save.ts` for what a `save` does) keeps the agent's changes until the service has answered them and the host has saved that answer.
Each change that the host has to keep goes out in one `save`, in order (`session-news.ts`).
What the library owes is kept as separate debts.
Each has one beginning and one end, and none is worked out from another: one recovery state would make the answer to one debt end another.

| Debt | Begins | Ends |
| --- | --- | --- |
| A sign-in as at a start | A start, `replaces_wanted`, each `no_list`, and another log, whether the heartbeat, a live copy or a `changed` names it | `stored` to a call with `start` |
| A list under the program's own rights | New rights, or a list from elsewhere that stands under other rights | `stored` to a call that went out for this debt; where only a list from elsewhere began it, also a `changed` whose list stands under the program's own rights |
| A list under a token from after the save of a removal word (`fresh`) | The sign-in for the saved words stands, or a start finds open words in the record | `stored` to a call that went out for this debt |
| The whole list: the remembered one, the host's, or an empty one | `no_list` | The next list that is taken in |
| One question about another list number that a heartbeat names | The first such number, also with `replaces_wanted`, whose sign-in asks it; a later number takes its place and keeps its moment | The answer to a call that went out after that heartbeat, a list that has reached the newest number or belongs to another log, any list where the heartbeat named no number, or `no_list` |
| The question to the host for its topics, with the list that waits for its answer | `no_list` to a call without a `base`, or one that names another stay than the list that the host has saved or has just given; or a `changed` that may lack a topic which only the host knows, unless the host gave the list that was just sent, in the stay of that `changed` | The host's answer, or the end of the mark where only the mark asked for it |
| A `save` that holds the next list back | The mark, the empty list, `knewList` or the notice of a restored topic is queued | That `save` has succeeded. A mark that is only queued also goes when the end of an older one could not be saved, since that one still stands |
| The mark of a recovery (`listWasAsked`) | Its `save` has succeeded | The `save` of its end has succeeded: `listAskIsOver`, or a list whose `gap` has `followsSlept` |

An answer ends only what its own call stood for: rights that change while a list is out stay owed.
So each call carries what stood when it went out: its debts, its words, and the notices behind its `saved`.
Another log is one other than that of the library's own list.
While it has no list, or no answer has counted yet, no log is another one: else each live copy would begin the sign-in anew, and the mail would stand still.
The number that a heartbeat names under another log says nothing about the library's list, so no question goes for it: the next heartbeat names that log again.
While the host is asked for its topics, the log and the number of a heartbeat count for nothing, since the answer to come can rest on either; a wanted sign-in and a live copy of another log count at once.
A recovery is open from the `no_list` that began it, and its mark stands from the `save`: a gap that comes in between belongs to the recovery already, and a `save` of an older recovery never ends a newer one.
A `changed` that needs the host is taken in only once the host has answered, so a stop in between loses nothing.
Until then it settles only the question about another list number, and takes back an end of the mark that is not yet being written: that end goes behind the `save` of the list, since the host's answer rests on the mark.
The wait of a topic in `later` belongs to the topic: whichever follow of it is the newest keeps it, and an end goes at once and ends it.
The first list after a move can put off or refuse a topic of the old path that no call of the library named: the one is saved as a follow without an answer, and the other is told.
A topic in `added` is told only where the saved list lacks it or has it without a word to the agent, and `saved` does not name it for that.
Where the agent has ended such a topic, the end goes out in `remove` behind that word.
An answer that was lost is made up for by a `changed` first, which does not say what came from the old path.
So the topics that a list brings without a word are saved with its place (`untold` in `at`), and the next `stored` to a `start` that has the word of the move ends that: what its `added` names of them is told.
A removal that a newer answer has named outlasts such an answer: the topic is not told as added, its list is saved without it, and `saved` names the removal.

A list is known by its log, its number and its `write`, since a log that lost its end gives the same number to another list.
So a heartbeat or an answer with the own number and another `write` speaks of another list.
A list also belongs to a stay (`came_by`): the time from one move of the session to the next.
A list of another stay proves nothing about the topics of this one, so the two are not compared: a topic that only one of them has is told only where `added` names it, or where the host has heard of its removal and it is back.
A topic that a waiting `save` tells as back is the exception: any later list that lacks it tells it as gone, or the host would show a topic that nobody follows.
A list without a stay and one with a stay belong to different ones.
The whole list carries both words of the newest `no_list`, `last_write` and `came_by`.
They are kept in memory alone, since the list can have been lost once more before a restart, and they say nothing of that loss; the first list then hears `no_list` again.
A whole list that hears `no_list` goes again with the new words, at once the first time, then after 5, 10, 20 and every 30 seconds.
The host is asked at most once for a recovery, and again only where a later `no_list` names another stay.
A follow that the host has named goes no more once its next naming leaves the topic out (`withWhole`), since the agent can have ended it where the session was in between.
A waiting follow that no naming has had still goes.
The ids of a follow that was left out are kept (`leftOut`), so that the next word on its topic answers them too, or a host that still has that follow would hand it on again at its next start.
The remembered list names, behind its own topics, each topic whose follow still waits, if the session had it before or the follow is one that the library made (`followsOfKnownTopics`).
Such a follow of the library has the id `<list id>/<topic>`, so a host gives none of its own changes an id that ends with its topic behind a slash.
The service counts the mail that such a topic can have missed from the newest whole list that named it, so a list without it would lose that mail unseen.
Once such a list is `stored`, the follow of each topic that it named is settled as it stood when the list went out, and an end that waits goes out by itself (`upToFollow`).
A follow without the mark `wasFollowed` goes in a call of its own.

An answer to a list can name a gap: mail that may be missing because the list before was lost.
That gap goes into the same `save` as its list, or a stop in between would keep the new list and lose the warning.
While a recovery is open it has `followsSlept`: the topics of the host's record collected no mail, the host names them beside the gap, and this `save` ends the mark.
An answer that repeats the list which the host already has brings no second warning.
A `list` that is too long becomes several: the saved notices alone, then its ends, and then each follow alone, since the first two make room; ends that are too long together go in halves.
A part of a call without notices takes a later notice along, so that no removal holds it up; only where that is too long too, it goes behind the notices.
Notices that are too long together go in halves too, and each list then names no more of them than fitted.
Only a follow that was too long alone, with no notice beside it, is dropped and told.
A name that no list can hold is refused before it is kept, or it would hold up each wish beside it, and an end of it is only answered.
The tries of one `list` are one call: the first definite answer to any of them ends it, and a later one counts as lost, which the library has to bear anyway.
A sign-in that goes while a list is out is no try of that list and takes its place: an answer to the list counts no more, and what it carried goes again.
The host is asked only once it has saved the answers to earlier lists, or its own list would lack what they settled.
Where it knows no list after `changed`, the service's list stands: nothing is added back, and each topic that it lacks is told as gone.
The library alone writes and ends the mark: a `save` of its own ends it once a page has passed the gaps of the session's record and the host has saved them.
Only a list that the library stored itself becomes the first one from which live copies count, since the list of a `changed` can have been stored under other rights.
While the rights and the identity of the log stay as they are, that number never falls, also not with a lower list of the library's own: a copy below it comes by a page, which the service judges by the present rights, and an old word that takes a project away stays below it.
That a topic was followed before is known from the saved list, or, where none counts, from the host's mark `wasFollowed` on a waiting change.

A removal by the service is told once (`removals.ts`).
It counts as told from the queued notice on.
What the host has saved of it is named in `saved` until a list that carried this very notice is stored: the answer to a list that spoke of an older notice of the topic says nothing about the newer one.
While a newer notice of the topic waits for its `save`, `saved` does not name the topic, and that wait asks for no list.
An answer can name the removal again while the list is out that says it in `saved`: the next list says it once more, because the service took it away before and waits for that word again.
That ends with an answer that names it no more, to a call sent after the notice was saved, or with a list that has the topic again and is newer than each that named the removal.
A removal that a heartbeat or another list names again after the answer to its own `saved` is said in `saved` again (`tell`).
Newer is a higher number of the same log, and also the answer to each call that went out after the last answer that named the removal had come: a lower number or another log can only mean that the log came back from a copy.
It is the last answer and not the first, or a list from between the two would bring the topic back until the next heartbeat.
A heartbeat that names it while an open list adds the topic changes nothing, because the answer to that list decides.
An answer to a call from before that proves nothing, because the service can have written it before the removal.
A heartbeat counts from the `save` of the notice alone, since it can name no list that has the topic again.
A stored answer to a try that itself added the topic does end it, whatever the log is called and whatever became of the topic, because such a try can only have gone out after the library had heard of the removal, and the service forgets the removal with it.
The lists that follow one another because of the answers alone make one row (`list-row.ts`), whatever each answer was, and also where the host saves in between.
In one row each of these steps goes at once one time: the sign-in for another log, the whole list after `no_list`, that list again after a second `no_list`, the repeat after the first `changed`, the change again after the whole list that its `no_list` asked for, and the `saved` word.
Every further list of the row goes after 5, 10, 20 and every 30 seconds, and the one that follows on the answer to a list which has waited so goes at once if it is another step.
A list counts as one that has waited only where the row's pause has held it, and not where a slow save has.
The repeat after `changed` stays free behind the sign-in that the same answer asked for (`owesRepeat`).
A question has nothing to repeat, so a `changed` to it can free the next list, and no later one.
The row ends when an answer leaves no list due and nothing to save, also where a list was too long for its one change.
New rights begin a row of their own.
A sign-in that a heartbeat, a live copy or a read has begun goes without the row's pause (`ownStart`).
Where the row's newest answer is `no_list`, the whole list of such a sign-in is the row's whole list too, so the change goes again at once after it.
A list that only restates the rights waits in no row, since it has pauses of its own, and neither does the question for a list that a heartbeat has named (`isQuestion`).
A list with a change that has not gone out yet belongs to no row and ends none, and a part of a list that was too long counts as such a change.
Where the pause holds a part back that only names removals in `saved`, the next part with a change goes without it (`startPart`).
The `save` of the notice ends each waiting follow of the topic with the mark `wasFollowed`, also one that the host hands on in the meantime, because the mark repeats what was followed until now.
So a follow that such a `save` will end counts as none from the notice on: for a remembered topic that the service puts off, the library makes one of its own.
A follow without the mark is a new wish, and goes out once that `save` has succeeded.
The mark counts as it will stand once the host has saved all that waits: where a waiting `save` tells that the topic is back, the follow is a new wish already, so a slow host comes to the same end as a fast one.
A heartbeat tells and changes nothing about a topic that an open `list` adds, since only the answer to that `list` says which of the two came last.
Lists are compared with the host's saved list as it stands once every waiting `save` is through (`listOnceSaved` in `session-news.ts`), because a notice can wait for its `save` longer than the next answer takes.
A refusal is told once: the library remembers for each topic the one that the host was told last, and the same one is no news until the host changes that topic or a list has had it.
That memory ends with the program, so a program that starts again can tell a refusal a second time.
A waiting follow explains that a topic has come, and a waiting end that it has gone, and never the reverse: a topic that was off is told although a follow of it waits, because messages may be missing.
An older end, or an older follow, explains it only while a try that carried it has no answer.
One that a `changed` has answered did nothing, so the topic went or came through another program.
Words that wait at a start count as tried, because the program can have stopped before it heard the answer.
Each list that the host saves takes the place of the one before, and each notice of a removal by the service takes its topic out, since a host that starts from its saved list hears that a topic is back only where that list lacks it.
So an older list that still has the topic is saved without it, both in its topics and in what they leave out.
So is a list whose own answer is the first word on that removal.
The notice that all follows are gone takes every topic out for the same reason, and keeps the list's number.
In the running program it counts as an empty list of the stay that the last `no_list` named, also where the host had saved none, so a topic that the service has after all is told.
A topic that another program ended stays with that program's list, which already lacks it.
The session's own names are told neither as taken on nor as taken off (`session-names.ts`), since the service leaves them out of each list without a word: a follow of one is answered, and that is all.
They are its direct name and those of its subagents, and its own lanes of Dispatch, merge states, Envoy's notices and the broker's wakes.
A limited member is refused its own merge states, and the host hears that as any other refusal.

A stored copy becomes an item for the host, or the reason of its refusal, in `read-session-copy.ts` alone.
Its `origin_subject` is handed on as it was stored, and a subject of a private project begins with `private.<KEY>.`.

`step` (`session.ts`) joins them: an event changes what is known, and calls, saves and items for the host go out only at the next `time` event, so a second word that the host says inside a callback counts before anything is sent.
Each kind of call has one lane with its own wait, and an answer ends only the try that it names, so an answer to an older try never frees a newer one.
That answer still shows that the service speaks, so the silence of the lane begins anew with it, also while the service has closed the lane or refuses the call.
A definite answer to a list is the exception: it ends every try of that list, also where a sign-in has to take its place, so that the sign-in goes at once and not after the pause of the newest try (`lastTry`).
A `bad_request` to an older try counts for nothing, because it says nothing of the call that goes now, and it stays an older one also once the newer try has its answer.
Two such answers count all the same: the host hears once of a malformed list whose place a sign-in has taken, since no newer try of that list goes, and any try of an end answers it.
A list that heard `bad_request` has brought no topic, so it explains none that a later list has (`withoutTry`).
The same holds for a read that a page has answered, and for one from before the mailbox was left or the list was lost.
A wait that an `unavailable` names to one try of a read holds nothing once the page of any try has come, and stands where it came before that page.
A receipt and a refusal keep such a wait from any of their tries.
The two minutes of a standstill run through a wait that the service has named: they begin once something is wanted that no answer has brought, and not with the wait (`wanted`).
Once a page has settled the newest read and no try of it is out, any other answer to such a read lets the next one go, because the pause belonged to the read that is over.
An answer to a read from before the mailbox was left or the list was lost ends no pause of the reads that came after it.
A `bad_request` to a read or a receipt that names a mailbox which was left is not told and holds back nothing, because no such call goes again.
A useful answer to an older list or receipt leaves the pause that an answer without use to a newer one began.
A read from before the host put a message off is no such one: the next read asks the same.
Where an older try ends without an answer while a newer one is out, the lane keeps both its running pause and the wait that the older try heard, so the newer try has its time.
A new connection, an answer and the next regular heartbeat end a pause of the library's own, but not the one after a call that heard of another mailbox, and never a wait that the service named.
The first heartbeat of a new connection can be the regular one, and then does what any other regular one does, also while the session's rights have ended.
The session's own heartbeat goes once on each new connection at once, and only its next try waits out what the service named.
A wait that the service named holds for the service.
A wait that a page named is that page's mailbox's alone, also where the page itself was dropped: it ends early by a page of another mailbox, or by the answer to a heartbeat, a receipt or a refusal that went out after that page and names another one.
No live copy ends it and no answer to an older call, since both can speak of a time before the page.
Where a new connection or the regular heartbeat ends a pause early, the silence that was to be counted from its end begins with the call that goes then, or mail that stands still would be told as moving.
The pause after a "not now" belongs to the mailbox of the copy that was put off, so it holds neither the first read of another mailbox nor a read that asks which mailbox is the present one.
In the row that pause belongs to the copy: what stands before it goes to the host at once, a gap too, and what stands behind it waits with it.
Each item waits out the 5 seconds of its own "not now", and no answer to another item makes them longer.
It then comes again once nothing behind it is open, so the host never has an earlier message start beside a later one that it still has.
A copy that was put off under a mailbox that is left keeps no place in the row: the numbers of two mailboxes can't be compared, so it comes again where the new mailbox has it.
Where the reading of its own mailbox begins anew on the same connection, the copy keeps its place and holds the receipt, but comes from memory only once a page has gone over it: until then the reading can still bring an earlier message (`readAgain`, `leaveOut`).
A gap stands before each copy that is not at the host: the page that brought the gap can have brought that copy, and a copy that the library no longer holds may never come again.
A lane that nothing asks for any more rests: its running wait goes on, and no silence is counted from it, so a lost answer to a needless repeat never looks like mail that stands still.
A page ends a standstill of the reads only where it goes further or brings mail that the host was not asked about, because each new connection can bring back what the host put off, and nothing has moved then.
The modes of delivery that count are those of the presence last written, which the step hears by an event: a new session has none.
They count only for a message that has come live and by no page.
One that a page has brought goes to the host in any mode, each time, because the host's record can have it from an earlier program, and only the host can say so (`ingestPage`).
A message that the host puts off is judged by them once more, since a mode can go while the host has the message.
A live copy of another log asks for a sign-in and leaves the reading of the mailbox as it is, as a heartbeat that names that log does: a new reading would hold up the copies that the host put off until its page comes.
A log that has begun a sign-in begins no other by a live copy until a list stands under it (`askedLogs`): copies of a log that was left can come late, and a heartbeat names a log that is back.
A place that no receipt has named yet goes out at once, also in the pause before an older place is repeated.
A place whose receipt an earlier connection has lost counts as such a place on the next one (`cut`), and only a wait that the service named or the pause after another mailbox holds it.
A read's `no_list` asks for one sign-in, and where one was owed before it, the `stored` to that one is enough (`refusedRead`).
A list that others overtake goes again at once after its first `changed`, and then with growing pauses; the `changed` to a question about another list number counts for nothing there, since that question does not go again.
A receipt or a refusal that a newer one made needless is still heard for two minutes, since the newer one can have lost its answer.
It counts for its word on another mailbox than its own call named, and for the wait that the service names.
Of two such waits for a refused message the longer one holds it, also in the mailbox that comes next, and the wait that an older receipt hears holds the next receipt.
The pause of a refused read ends where a `list` hears `no_list`, because the read of that recovery goes as soon as its sign-in is stored, or as soon as the newest read before it is answered.
It does so once: from the second `no_list` in a row on the read keeps its growing pauses until a page comes, whatever a `list` hears, or list and read would run in a loop.
Those pauses belong to the mailbox, so they do not hold the first read of the next one.
They grow with each `no_list` in a row, and not with the calls before it that had no answer: an answer ends an outage.
An answer that contradicts its call cannot be read: a page of another mailbox than its read named, or `other_mailbox` to a call that named none or that very mailbox.
Nothing of it counts, and the call goes again as after no answer, or a wrong release of the service would make each call go as fast as it answers.
A page that names its own mailbox below the `reach` of its read, with neither `more` nor a wait, counts all the same: nothing goes live before the first page, so a library that dropped such pages would bring no mail at all.
The next read goes on for that number, but only `more`, `gaps_full` and a wait keep a live copy from following on a page, since they alone say that the service has something before it.
Such a page, like one with `more`, goes on only from a higher place of the session itself or of a replaced session that it reads or has named: a page that moves no place which the next read can name would come again as fast as the service answers.
Only a place that goes again waits, since a service that came back from a copy can answer lower than it was told before.
Such a lower answer is progress of the receipts, and of nothing else: the silence of that lane begins anew while its pauses go on growing, and a read that stands still is told all the same.
A receipt, a refusal or a read that names a mailbox and hears of another one starts a pause for that kind of call and that mailbox (`session-elsewhere.ts`), or two copies of the service that differ would send the library round as fast as they answer.
That pause grows each time, and only an answer that says how such a call went ends it: for a read that is a page of the mailbox that it named.
No other page ends such a pause, and no change of the mailbox.
A new connection lets the next receipt and the next refusal go at once, one time.
The pause that runs then holds those after it, and the next ones go on growing.
The pause of a read runs on over it, and the first read of the connection goes at once without a name, since it would else keep back mail and receipts for the rest of that pause.
A call without an answer goes again after 5, 10, 20 and then every 30 seconds, and a `list` after 10, 20 and then every 30.
The service works on a `list` for up to 9 seconds and then names a pause itself, so a sooner try has the same work done twice, just when the service is slow.
It has the same limit for mail, receipts and refusals, but those calls are not known to come near it, so they keep their 5 seconds.
The `list` that ends a session goes again after a quarter of a second until the time of the end is over, and then with growing pauses: a lost end would else not go again before the program is gone.
A list that finds another program's list goes again at once the first time, and then with growing pauses until it is stored or nothing is left to send.
A wish that has to wait for a save of the host is still left to send, and a list with nothing left to send takes the pause of those tries with it.
While the service refuses the list as malformed that pause goes on, also with nothing left to send, and the next wish begins the silence anew.
Mail that waits for a sign-in is silent from the moment when that sign-in became due, whatever the lane of the lists carried before and whatever its tries have heard since.
Where a nearer cause has lasted for two minutes too, such as a broken connection, the log names that one.
The time in which the host holds that list, or in which a wait that the service named holds it, counts too.
A wait that a page names counts where more is known or the page has said that more is to come, and else that page leaves nothing to miss (`hasMoreToRead`).
That row of tries and the pause that runs outlive a new connection, a new token and new rights, because two programs that take turns would otherwise never slow down.
A list that hears `no_list` is followed by its whole list at once, because without a list in force the session's mail stops.
Where ordinary lists hear it again and again, the wish waits with growing pauses, which count from the time at which the recovery is stored.
Only lists that no mail waits for wait with it: the whole list goes at once, and so does a sign-in that becomes due meanwhile.
A page is progress of the reads where it moves the place of any session that its read named, and not only the own one.
It has to go beyond the furthest place that the pages of its mailbox have reached for that session in this program (`furthest`), or connections and mailboxes that take turns would begin the two minutes anew each time.
Leaving a mailbox or a connection clears no such place, and the library keeps those of the 16 mailboxes with the newest pages.
A mailbox that goes back under its old id keeps it too, so the host can hear of a standstill there although pages go on.
A page from the start, which names no place, is progress only by a message that the host was not asked about.
The read for a message that only a dropped copy has shown stays owed over a break: the first read of the next connection names that number in `reach`, or a page from a server that is behind it would end the asking.
A number that came while another mailbox was the present one is never named so, since it is owed only until one page of its mailbox has come.
A message that the host has counts in `at_host` under the highest number that the pages and the taken live copies of the present mailbox have shown it under (`countAtHost`), and one that the host has put off counts until it is finished.
A refusal keeps no number of its own: it goes under the number of its message in the present reading (`shownAt`), since the service can have given an older number to another message.
A message that a page only hides stays in the reading at its number.
Where the pages show another message there, or have not come so far, the refusal waits until one shows its own, and that wait is no standstill.
It waits in the same way where a dropped copy has brought another message under that number, until a page of a later read has gone over it (`isOfAnother`).
A mailbox can go back to an earlier state under its old id, and then a live copy can follow on the reading under a number that another message is known to have.
The host gets that copy at once, also past a copy in the row that a break has emptied (`forgetPassed`), since the service can lose it before the next page.
Its number then belongs to neither message until a page of a later read has gone over it: a mark holds the receipts there, the reading begins anew, and a page whose read is out by then raises no place, ends no hold and settles no number (`goesOverOther`).
Its copies go to the host all the same, since a mailbox that has gone back may never show them again (`doubted`).
They stay dropped where that page is late for another reason too: a new connection, new rights, another mailbox, or a "not now" that begins the reading anew.
So do the copies of such a page that is itself of another mailbox than the present one.
The same mark holds a number where a page shows another message under it than a live copy that came after its read had gone out (`since`), and it stays where the host has handled one of the two messages or both (`isOverOther`).
A message that loses its number in this way is still named in a receipt once the host has handled it (`completeByHost`).
An end waits for a refusal without a number until the first page of the connection has come.
It waits further for such a refusal, and for a handled message whose number the reading has not reached, while a page can still bring it in time and the host has room for a message (`isPageOwed`).
Once the host has ended the session for good, a sign-in for another log holds no such page, because that sign-in may never be answered (`isReadHeld`).
Copies of those pages that wait for the host hold no such read.
With a full row the end waits for the host alone, and when its time is over the message stays unconfirmed, so the next program gets it again.
A finished receipt and refusal go out before the end of the session's presence, and nothing goes out after it.
Any refusal but `unavailable` answers an end, whichever of its tries hears it, and no further try goes.
The host hears a refused end of the list once, as `call-unfit` for `list`, since the session's list still stands; a refused end of the presence is told in the log only.
While the program ends, a pause of the library's own for either is cut to one second before that end (`hurry`), so that one more try can still be answered, or the next program would get the message again.
A wait that the service has named is not cut, and neither is the pause of a try that is still out, that of a receipt which was answered with a lower place, or one that would leave less than 250 ms between two tries.
They stay open until their answers or the bound, because the actor takes back a request that the step no longer waits for.
An end for good waits for the answer to a sign-in that is out, because that answer can name another list, and it begins none.
It waits in the same way for a list for new rights that is out while a receipt waits for the first page (`isListForRightsOut`).
Once that list is stored, one read and the receipt go; after any other answer the end goes without them, because no receipt moves a place under new rights before that.
A sign-in that the last one has overtaken is still heard for that name, because the service can have stored its list last.
With three sign-ins out, the end can still name an older list, since a `no_list` to the second drops the first.
From the host's word on a heartbeat owes no sign-in either, or the end would go out at once and leave behind the receipts that wait for the first page.

A receipt and a refusal wait for the first page of the connection and for no list, since they speak of the mailbox and not of the topics.
Only the receipt for the gaps of a full record goes before that page.
The end of the list waits for the roles of the program as well, so that the end of the presence goes out in the same moment and no regular heartbeat goes between the two.
Every end begins with that wait, also that of a program that only stops, and the event `roles-ended` is the end of it.
After a lost connection the end of the presence can leave just before that of the list.
An end for good goes after them, except on a connection without a page whose sign-in is owed: there none can go, so the end waits for the open calls alone.
It waits for no receipt or refusal that can go only when the presence has to end, two seconds before the end of the host's time, unless that call is out or has something to say that none has said yet.
Where only a further page can show the number of a refused message or of a handled one, the session reads on for it, also while the host has put off a copy or never gets one: once the session ends, neither holds a read.
Such a page leaves only the ids and the numbers of its messages behind, because the host gets none of them any more.
A receipt that is out holds it also where a copy below its place has come since, though the library would send no such receipt now.
For the same reason it waits for none while the first page can no longer come before that: a pause of the library's own or the wait of a page holds the read, or the service has closed the lane, and the only read still out is from before a `no_list` or from a mailbox that was left, which makes its page worthless.
While the lane is not closed so, such a read holds the end, because its answer lets the first read go.
After `bad_request` to a first read it does wait, whichever try has heard it: the next regular heartbeat lets that read go, and the step cannot know when that comes.

A list can stand under other rights than the program's own, since a second program of the session or the service can have stored it, and nobody can see which of the two rights are the newer ones.
So the library keeps the rights of the list that it holds (`session-rights.ts`), and compares them with its own before each list that it sends, not only when an answer brings another list.
Where they differ, a token that is asked for after that list decides: the step says `sign-in-again`, waits for `signed-in-again`, states its list alone, and then sends its own changes.
That token is asked for at once, also while a pause still holds the list, and the list keeps its pause.
A connection that comes back is no such sign-in, and neither are new rights alone, since nobody can tell when their token was asked for.
Its own last list needs none: rights that change once bring one list.
A list that waits for the host's topics keeps its rights and those that the program had when its answer came, so rights that change in the meantime cost no second token.

A list that is owed only since one came from other rights holds back no mail, so live mail and reads go on while a token or the list has no answer (`isMailHeld` in `follows.ts`).
New rights and the first start of a program hold both back until their own list is stored, and a later start holds back the reads alone.
While one of them waits for the token, the host hears it as `mail-silent`.
It hears the same where they wait for the host itself: for its whole list, or for the save before that question (`isListWithHost`).
Its answer alone ends no such silence, since the mail comes only after the list.

Calls whose answers settle nothing are bounded, whatever the answers are (`call-bound.ts`): 64 go in a row and then 24 a minute.
`list`, `mail`, `receipt` and `refuse` have a bound each: with one for all, a list whose topic has to wait would take every place, and no read or receipt would go.
The pauses above each hold for one kind of answer, and a wrong service can always find two that send the calls round between them.
An answer settles something where a wish of the host, a message, a gap or a refusal is through for good, or where a page shows a message or a gap for the first time on this connection; each counts once for each connection.
A message that the host turns away counts for its refusal as soon as the host says so, once.
So does a page that says `more` and takes the reading of its mailbox further than every page before it on this connection, and a receipt whose answer names a further place.
The rights can hide thousands of copies in a row, and after a restore one message can stand in the mailbox many times.
The size of the step does not matter, because the service can end a page after a single copy.
A follow that the library makes for itself is no wish of the host, since a service can name such topics for ever.
An `unavailable` sets the pace itself and costs nothing, while a wait in `later` holds its own topic alone and counts as nothing settled.
A plain number of calls would not do, since a long list that goes out in single follows needs one for each.
The refusals that leave in one step count as one call, a new connection begins with the full 64, and once the program ends nothing waits.
So a right service slows only calls to which it names short waits again and again, and the log says once for each connection that calls go slower.
The waits of all topics count together, since each topic that waits has a `list` of its own: one topic slows `list` where its waits are under 2.5 seconds, and three topics where theirs are under 7.5 seconds.

The host hears of three silences, each after two minutes and with a pair of words of its own (`session-watch.ts`).
`mail-silent` says that no mail can come, and `mail-answers` ends it once a page has come or a heartbeat has shown nothing new, since a new connection alone brings no mail.
Where only the host's answer to its oldest open message was missing, `mail-answers` comes with that answer.
`receipts-silent` says that receipts or refusals have no answer while the mail goes on, and `receipts-answered` ends it.
`changes-silent` names topics whose change has no answer, and `changes-answered` names them again once they have one.
A stop, and rights that are gone, end all three without a word.

While the held list has the program's own rights, another number in a heartbeat is asked about at once.
A list that states nothing but rights waits ten minutes after the last such list for the same two rights that was stored, and is never dropped.
Else two programs with different rights for good would sign in and write the list in turn at every heartbeat.
A heartbeat that says that no list is in force ends those ten minutes, since nobody follows the session's topics then, and no list of another program can be written over.
It counts only if it went out after the last answer to a list, and a heartbeat with a number ends nothing.
A list that is due stays due until one of ours is stored: neither a `changed` nor a heartbeat begins ten minutes.
Only a stored list begins that wait: one that is due and hears `changed` goes again on the new base after 5, 10, 20 and then every 30 seconds, with the token that it has while the other rights stay the same.
Else a program that writes its list more often than every ten minutes would keep ours out for good.
A heartbeat that says that no list is in force ends none of these pauses, nor one after a failure, nor one that the service has named.
A `changed` under third rights leaves the ten minutes that run for those.
A change of the agent, a word of the service that the host has saved, a start and another log each end either wait at once, with a sign-in of their own.
A change that a waiting `save` answers or ends is none any more, so it ends neither.
Nor does a saved word of the service while a newer one about its topic waits for the `save`, since the list could not name it.
A program that stops states its rights no more, and the end of a session names its list without a new token.

A project that the session has lost is heard of in three ways: by the service's own word (`project_removed`), by a sign-in whose rights lack a project of the last rights, and by the `lacks` of a list (`lost-projects.ts`).
The `lacks` only records a loss of the past, and the mail of a project that the rights name goes on.
After a word or such a sign-in the library drops what it holds of the project and gives nothing of it, and the host puts off each copy that it has not shown (`project-gone`).
A word acts from its copy alone only above the first list stored under the present rights, since an older one can speak of a right that has come back since.
It acts also where the copy itself is dropped, because 16 messages are open or a page waits for its turn.
A word in a page that counts for nothing acts for the moment only: the first page brings it again, and one that does not come again counts once that page is read to its end.

Each word is saved open in `projectRecord`, and a sign-in of its own then asks whether the project is still gone.
Only a list under a token that was asked for after that save settles the word (the debt `fresh` in `follows.ts`): an older token can be from before the removal.
A word waits beside a newer one of its project that has no such token yet, also one that only a page that counts for nothing has brought.
The receipt passes the word only once the record with it is saved, so a crash leaves it in the mailbox or in the record.
A settled word stays in the record as closed for 72 hours, so a start that reads it again does nothing for it.

What an event takes away leaves the row without an end, so the receipt stops below the first copy that the host has not handled.
Mail given again leaves in the same way, also where a page brings it while its project is lost, and it holds the receipt of its stretch.
Once the words are settled, a page from the confirmed place brings what the present rights still name, and the receipt goes on from there (`readLeftOut`).

Without a `projectRecord` from the host nothing tells a start which projects the session had.
Then a word and a sign-in take the project away all the same, for as long as the program runs.
A loss that a word told of comes back as `project-back` with its times, and one that only a sign-in showed as `mail-may-be-missing`, without them.
Nothing is saved there, so the word is confirmed at once.

The service refuses a token while another connection of the session holds another list of projects.
The dial ends at the first such refusal, the host hears `sign-in-refused` once until a sign-in stands, and the next tries wait 5, 10, 20 and then every 30 seconds (`mail-dial.ts`).
A standing connection whose own redial is refused like that says nothing of it, and the host hears `mail-silent`.

Each loss stands in `projectRecord`, which the host saves whole (`project-record.ts`, `session-projects.ts`).
Beside the library only `hasLost` and `hadByName` read it, for a card that the host saved.
So that file stands outside `src/native`: a session on the relay reads it too, and loads nothing of the native path.
The native path takes it through `src/native/project-record.ts`, the name that `biome.json` lists among the decisions about mail.
The record also holds the projects of the last rights and the words of the service, and each change of it goes into the write of the list or the page that told of it.
A loss ends with the first list under the program's own rights, and one of a project that those rights lack, or about which a word is still open, stays open.
The rights at the time of the service's answer decide that, also where that list waits for the host's topics and the rights change meanwhile.
The rights of a person or of the public name no projects, so there such a list ends every loss, because `lacks` names only projects that the caller may see.
A record of more than 64 KiB gives up the names of its open losses, and the host then hears of one loss without a name.
A loss goes into the same `save` as the list that told of it, and its end into the same `save` as its notice, so a stop in between loses neither and tells nothing twice.
A loss begins at the time of the word, or at the first list whose rights lack the project.
One that a `lacks` told begins at the last time at which the session's list surely stood: the newest confirmation of this run, or else the `listConfirmedAt` that the host gave at the start.
That start is fixed when the loss is first heard, and no later confirmation narrows it.
A host without a confirmation gives the time at which it found its record lost, or at which it first opened this mail, and mail can be missing from before that time too.
The library hands such a time back unchanged and says nothing of the doubt, so the host saves the doubt in the write that saves the time, and knows the time again by its value.

A heartbeat names in `at_host` the highest number that the present mailbox has shown for a message that the host has had, also one that it put off.
A live copy that the library drops does not count there, or its number would hide from the service's alarm a message before it that never came.

`listConfirmedAt` and `nothingMissingAt` are the times at which a heartbeat went out, and never those of its answer, so neither is ever too late (`session-confirmation.ts`).
Only a heartbeat with the number and the `write` of the library's own list confirms that list.
It has to go out after the last answer that can have changed the list, and `list_too_large` is none (`changedCall`).
A `stored` confirms nothing, since fan-out has not read that list yet.
An answer with a gap confirms nothing either, since a loss that is open would then count as told.
Nor does one that comes while a list waits for the host's topics, or a list or a loss for its `save`, since what that list left out is not saved yet.
`nothingMissingAt` also stands still while a dropped copy has shown a number of the present mailbox that no page has gone over (`lacksDropped` in `mailbox.ts`).
A copy whose message is open at the host counts as read once the reading has reached its number, and not before, since what lies below that number can be unread.
A number that came while another mailbox was the present one counts until a page of its mailbox has come whose read went out after it, and only a heartbeat that went out after that page moves the time on.
A gap entry of fan-out that came live above the library's number (`reach`) holds `nothingMissingAt` until a page has reached it, since a heartbeat from a server that is behind can name an older newest copy.
A message that only a dropped copy has shown holds `nothingMissingAt` where it is, because the host lacks it.
The library keeps both in memory alone: the host saves `listConfirmedAt` with what it has handled, and gives it back at a start.

A `save` is one write.
This is what a host does with the words about its list and the losses of it:

| Word | What the host does with it |
| --- | --- |
| `list` | Saves it whole and gives it back unchanged as `savedList` at a start. Its `at` has four parts, `logId`, `listSeq`, `write` and, for a session that has moved, `cameBy`; a list that comes back without one of them is another list. Where it has `untold`, the agent has not heard of those topics yet: a later `takenOn` names them, though they are in the saved list |
| `gap` | Saves it in the write of its list and always tells the agent. With `followsSlept` it names the topics of the `list` beside the gap, and the same write ends `listWasAsked`; no `listAskIsOver` comes for that recovery |
| `listWasAsked`, `listAskIsOver` | Sets the mark, or ends it, and gives it back at a start |
| `knewList` | Saves it in the same write. It says whether Envoy knew a list of the session, or the end of one, from before this start, so a host without any record can tell a lost record from a first start. It comes at most once in a run, and only where the host gave neither `savedList` nor `listWasAsked`. With `isNew` no word means `false`, so that no `save` holds the first list of a session that Envoy does not know either; where Envoy knows an end of its list, `true` has a `save` of its own. A host that had a record at the start passes over it, since the run before can have stored that list |
| `changes`, `answered` | Adds the changes that the library made, and strikes those that are answered; no `save` does both to one change |
| `takenOn`, `takenOff`, `refused` | Tells the agent, and brings its record of the topics in line. `takenOn` with the reason `move` names topics that the saved list lacks, and those that it has in `untold` |
| `followsGone` | Empties its record of the topics |
| `replaced` | Saves each answer with its name, gives both back at a start, and tells the agent where that mail may not come |
| `leftOut` | Tells the agent once for each count and time that it has not told before, since a later run brings it again |

A gap of a page comes as an item of its own, outside a `save`: the host knows it by `gap_id` alone and answers it once it has saved it.
It never comes before the host has saved `knewList`, since the sign-in waits for that `save` and the first page for the sign-in.
That rests on the service, whose first answer to a start without a `base` is `changed` or `no_list`: after a first `gaps_full` the library would read a page of gaps before its list.
The act `whole` asks for the host's topics, and it can come a second time in one recovery, for another stay.

The tests play the step without a connection, on answers that they write themselves (`test/native/session-bench.ts`).
`test/native/session-record.ts` is a host's disk: only a write that ended counts there, and a program that starts again gets nothing else.
`test/native/session-library.ts` lets the stand-in below answer the step, for what only the two together show.

The tests of session mail have a stand-in of the read service of their own (`test/native/session-mail/`).
It takes encoded requests, gives encoded answers and imports nothing of `src/native`, so what the library decides is held against the words of the calls and not against itself.
Both sides use the codecs of `packages/contracts`, whose own tests hold the wire.
It says what the service answers and refuses, and never whether a caller did right: a judge reads each call, its arrivals and its answers in `asked`, and what is stored in `moment()`.
Its state is plain data without a function, so a search can copy it at any moment and go on in two ways.
`listInForce` (`view.ts`) alone says which stored list counts for service answers and writes, also before a call has repaired the stores.
Fan-out's own store has its place in the log and the last list it read for each session.
Fan-out copies by that list until the log gives it a later one; it does not infer the list from the service's answer.
How late it reads changes nothing: what stood in the log before a message, and how old that list was when the message was stored, decide on its copy.
After the log came back under a new identity it goes on at the lowest of its place and the ends that the log has had since; under its own identity it goes on at its place.
Where a later one was not written on the list that fan-out had read, it puts a gap of its own before its first copy, and knows nothing of the service's gap for the same loss.
It puts none where its row was taken under another identity of the log or the records, or where the list in that row had ended by its age.
So one lost list can be told more than once, and fan-out tells it once.
After a loss of fan-out's bucket, no old row counts: each is read again from the log without another fan-out gap, since the service tells the bucket's loss.
A missing row under the same bucket is a loss only when its entry lies at or above that bucket's immutable first place, or that place cannot be compared.
Each stored list has two numbers: the name that callers see, which a renewal keeps, and its own place in the log, by which the stores are compared.
Each public list has its own write ID, kept by renewals and recovery, so an equal log number never proves that two lists are the same.
Gaps have independent IDs: joining draws a new one even when the description is unchanged, and a receipt ends only the named IDs.
Lists retain the rights that returned after an intervening loss, so a later program can hear what was missing even when the newest rights are whole.
The fixture can name the move that began a stay, and the topics of the old path that its first list takes over (`moves.ts`), without modelling the move's inherited mail.
A replaced session keeps its own mailbox, and the last entry on its list subject says who gets its direct mail (`handover`).
Only these entries decide who reads what: the names that a session has stated say no more than where to look for them.
`handover-view.ts` works out from them which mailboxes a session reads and from which place, which are finished, and how long the own mail waits.
`handovers.ts` alone writes them, and tells each session that had asked for mail that goes another way.
A page (`page.ts`) takes the newest predecessor first, an order that the calls leave open.
The stand-in looks at each call whether a predecessor is gone, and not once a minute as the service does.
`predecessor` in `service.ts` puts a session into the situation in which its successor finds it.
The gap for a copy that a reader passed unseen is not modelled, so a test puts it into an answer by hand.
Mail that is given again is (`session-mail/given-again.ts`).
The store of the CI events is the field `event` of a message, which a test leaves out for a text that has ended (`stored-read.ts`).
A read of one message that meets another one of its session is answered `unavailable`, and so is each one after 18 seconds while `isCiStoreSilent` is set.
`serviceView` adds what is still owed to a session: the number that a list has to be above, each loss that no gap has named, and each topic in `taken_off`.
Each of these ends only by its own end, so a new store identity or a whole list ends none of the others.
Both views only look.
`Ledger.settle` writes what follows in the session's record at once, or nothing where no gap can be noted.
A `list` is admitted before anything is written: one that is answered `unavailable` for want of a gap, a presence or fan-out's place changes no store.
Fan-out's place in the log is one of the facts below which no list may be written, and no return of another store sets it back.
The service knows that the log lacks the list in force only by the log's new identity, by fan-out's row, which names another list although fan-out has passed this one, by a newer entry that stands no higher than the number in the records, or by a write that the log refuses, a renewal included.
Until then every call goes by the copy in the records.
From then on the list goes back in with its gap, and no call is decided by it until it stands again and the log has reached the number on record for it.
A heartbeat is also `unknown` while a topic of the list is closed and no list may go into the log, and that alone does not say that the log lacks a list.
A receipt moves the session's place before a loss is noted, so a copy that it confirms owes no gap.

### The mail of replaced sessions

A session can take the place of others, and then reads their mailboxes beside its own one (`other-mailboxes.ts`).
Each of these mailboxes has the same facts as the own one, and the rules of `mailbox.ts` hold for each alone: its numbers, its place, its gaps and what a page says of it.
What belongs to the session stands once, with the own mailbox: the `mailbox_id`, the reads that are out, the wait that a page names, and which messages are known.
So a message that lies in two mailboxes goes to the host once, and its second copy takes the place of a finished one.
Inside the library a copy of another mailbox carries the `mailbox_id` and the session together, and only the calls split the two again (`storeOf`).

The service alone says whose mailboxes are read: in `through` of a page, in `newest` of a heartbeat and in `places` of a receipt's answer (`nowRead`).
Such a word counts only if its call went out after the last one that counted, since an older answer can speak of a time before a handover.
A page that names no mailbox, or that leaves some out (`more_mailboxes`), takes none away.
A mailbox that is no longer named is dropped with what waits of it: its session has its mail itself again, or nothing of it is left.
What the host has open of it stays open, and a message of it that the host puts off then is gone.
One that is named again begins at the place that the service has for it.
A page does not say for which mailbox its wait is, so the next read goes at once where a mailbox comes or goes.

A message that lies in two mailboxes can lose the copy that waits for the host when its mailbox goes.
Then nobody holds the message any more, though the other mailbox counts it as read.
So before each read the library looks for such messages in all mailboxes, and where it finds one it reads all mail again from the places (`readLeftOut`).
One such reading is enough, since each copy of its page goes into the row or is finished or refused.
A session that ends does not, since it leaves its waiting mail to the next program.
Nor does one in which the loss of a project is open, since a sign-in is still to say which of that mail comes.
A word that a project is taken away counts as held, since it waits for the host's save and not for a page.
Where the host handles or refuses a message that lies in two mailboxes, that ends it in each of them that the session still reads, also after the replaced session runs again.
A refusal waits under its message, and only when it goes does the library choose the copy: the one that the host got, else any other (`numbered` in `session-refusals.ts`).
A mailbox counts for it only while it is read and a page of this connection has come for it, since another message can have come under an older number.
Chosen earlier, the mailbox could be gone or read anew by then, and nothing behind the other copy could be confirmed.
Where no mailbox shows the message, the refusal, or after a new `mailbox_id` its reason alone, stays until a page brings the message again.
Only an answer for the mailbox that it went to last ends it.

One read goes for all mailboxes, with a number for each whose reading stands.
One receipt goes for all places.
The mail of the replaced sessions comes before the own one.
The own mailbox counts as not read until a page names it, so a live copy of the own mail waits for a page as before the first one.
A receipt leaves out each mailbox without a reading, and confirms the others.
Once a page has named it, both go in the order of their pages, and the own mail is held back again only where another mailbox comes.
At most 16 calls of the host are open, and a finished message of a replaced session takes one of them until a receipt for it is answered (`takenSlots`).
Else more than 16 messages could reach two sessions, where the replaced one runs again before the receipt.
Such a message holds up no read, since after a reconnect only a page can bring the place whose receipt gives its call back.
One that lies behind a copy of a message that still waits takes none, in whichever mailbox the library has that message from: no receipt covers it before that message has gone to the host, and 16 of them would hold that message back for ever.

The names of the replaced sessions come from the host alone, and stand in `replaced-names.ts`.
Each first list and each later sign-in carries `replaces` where it can name every replaced session, since none of them has an answer yet.
After a sign-in with `replaces`, also with an empty one, the service asks for no name any more.
So it goes out empty only where the host gave no name, and is left out where a name has an answer: if the session records were restored meanwhile, the next heartbeat still asks for the names.
The names without an answer then go alone at once, without `start`, as they do after `try_again`.
A whole list, and the sign-in that `replaces_wanted` asks for, carry all names whatever their answers were, since the service has lost what it knew of them.
So does the first list of a new session, after which the service does not ask.
Where that question comes while a sign-in is out that does not name all, another one goes once it is stored.
An answer goes to the host in a `save`, and only where it differs from the one that the host gave.
A name that no list can hold goes out in none, or the service would take no list of the session, and the host hears `unknown` for it.
`try_again` is no answer: that name goes again alone at its time, without `start`, and the own mail waits for it for a minute at most.
A `changed` settles no name.
A name that is due ends the pause of a list that only restates the rights.
`left_out` counts the sessions that the service no longer follows, and the host hears of each count and time once in a run (`leftOut`).

A session that was itself replaced and runs again hears it by `replaces_wanted`, and signs in once with its own list.
It reads on from its own place, and the gap `went_to` says where its mail went meanwhile.

A replaced session ends in a way of its own (`session-ends.ts`), because the next one waits for it.
The host says so with `end(ms, "replaced")`, since the library cannot see why a session ends.
Then the end waits for no open call: what the host has not handled goes to the next session.
Once the receipts are answered, the two ends have two seconds, and a sign-in that is out has the first of them.
`end` then resolves with the ids that no answered receipt covers, and the next session takes them as `handledBefore`.
Until both ends are answered the connection stays for 30 seconds at most, and the ends go again with growing pauses.
It stays as long for a sign-in that was out: if the service takes that one after the ends, the session has a list and a presence again, and its mail would not come to the next one.
So both ends go once more, the one of the list with the name from that late answer.
Without rights no end can go, so the connection closes as soon as a sign-in states none, or with the stop where that one still waits.
The host hears `no-rights` only while the stop waits, since this session is over for it afterwards.

### Mail given again

An operator can give handled messages again, and a server can bring a copy late that the session was told to be lost.
Both come in `given_again` of a page, beside the ordinary copies, and each carries the time at which it was given (`given-again.ts`).
A message counts once for each such time: that pair is its key, so it goes to the host although its ordinary copy is known, handled or still open.
It stands outside the row (`session-again.ts`).
It is given where the ordinary mail has nothing to give, it takes one of the 16 calls of the host, and no place, number or refusal changes by it.
One that the host puts off comes again after five seconds and holds back nothing else.
One that this host cannot be shown is finished without a word to anybody, since its sender has had an answer before.

What was given at one time out of one mailbox is a stretch, for which the service keeps one number.
A receipt names the last copy of a stretch before the first one that is not finished, among those that pages have brought.
So a finished copy waits for each lower one, or a crash would lose what the host has put off.
A message that leaves the memory unfinished, as at a lost connection, goes on holding its stretch.
The page of a later read ends that: it brings the message again, or it names a higher copy of the stretch without it, and then the service has passed it over.
The pair of a finished message stays known while the program runs, without its text, so another number of it is confirmed and not shown.

Two things start a read for such mail (`owed`):

- The flag `given_again` of a heartbeat, where nothing of it is known or something has left the memory.
  Else the flag says what the host already has, or that a copy can still come, and for both the answer to the receipt starts the next read.

- The answer to a receipt that named some of it.
  The read goes out after that answer, because one that was out before can bring the same copies once more: those are passed over by the number that the receipt has confirmed.

Both wait for what each read waits for: a free call of the host, the sign-in, and the wait that the service has named.
A receipt for such mail goes at once, but after an answer with a lower place it waits with that place.
A stretch ends where its mailbox is no longer read, and with another `mailbox_id`: then no receipt names it, and a page can begin it again.
The ids that a replaced session passes on at its end name what was given again too, as the message's id, a space and its time, where no answered receipt covers it.
They stay until such a receipt, also where the mailbox was restored in between and no page has named them since.
The next host saves them as they are, and answers `handled-before` to a message with that id and time, also in a later program.
For the bound of the calls a page counts as progress where a stretch has gone further, and not where each page names a new time.

### CI events

A CI event lies in a mailbox as a reference alone, and the library fetches its text by its number in the log, with the call `read` (`session-ci.ts`).
It asks once the reference is the next message for the host, also for one that is given again, and for one event at a time: the service answers a second lookup of a session `unavailable`.
Until then the reference stands in the row like any message that the host has not had, so nothing passes it and no read goes for what comes live behind it.
The request names the copy by its session, its mailbox and its number there, so the text comes also once the follow has ended, and for the mailbox of a replaced session.
The host gets the event as an ordinary message: `mail` is the copy's own in all but the `body`, which is the event's.
A reference that cannot be read is an unreadable message as any other, or the event would be lost without a word.

| Answer | What becomes of the event |
| --- | --- |
| `message` | The host gets it with its text |
| `too_large`, `ended` | The host gets the reference with `ciWithoutText` and that reason |
| A `status` of a later release, or an answer that names its request and cannot be read further | As `ended`: the same lookup would be answered the same again, and would hold all mail behind it |
| `not_for_you` | That copy is finished without a word to the host, so the place goes over it, and no receipt names it in `handled` |

`not_for_you` is about the copy that the request names, and never about the event.
A session that reads the mailbox of a replaced one can have a copy of the same event in each, and its own can be owed to it all the same.
So the library asks for the other copy next, and one that comes only later is new.
`ended` can be about the named copy alone too, so another copy that is known is asked for first.
But the event is owed from then on: where no copy brings its text, the host gets the reference as `ended`, also if the others are `not_for_you`.
The answer to a lookup that named a mailbox from before a restore settles nothing, since another copy can stand at its number by then.
Each of these is a result, and only a result says that the store of the CI events answers.
From the first lookup without one, references wait 30 seconds together, and then the first goes to the host as `unavailable`.
Later ones go so at once and without a lookup, but for one a minute, which waits five seconds (`silent`).
No refusal, new connection or change of rights begins the 30 seconds anew, or a connection that drops again and again would hold all mail for good.
A result that comes after its event has gone without the text gives the host nothing more, and still ends the outage.

Within its wait a lookup goes again after the pauses of every call, and after the wait that an `unavailable` names.
An older try counts as long as no result has come for its event, since the service refuses a repeat that meets it.
After `other_mailbox` the copy comes again by a page of the present mailbox, and its lookup keeps the pause that runs, so two copies of the service that differ cannot send the library round.
A `bad_request` is told once (`call-unfit`), and the next lookup waits for the regular heartbeat.
The bound of the calls knows no lookup, because a result ends its event, or the copy that it named, and every other answer has a pause.

The text stays in memory while the host puts the message off.
Where a page brings the message again, it brings the reference, and the text is fetched again.
One that the page of a new reading leaves out comes from memory with its text.
Once the session ends no lookup goes and no answer counts: the reference stays unread, and the next session or program gets the event.

### The connection of a session

`openSessionMail` (`mail-open.ts`) is what the package exports of all this, with `openRoleMail` for role mail alone, `brokerSignIn` and the types of the host.
It joins `MailLinks`, which owns the connection, to `NativeMail`, which owns what is said on it, and neither knows the other's inside.
`SessionActor` (`session-actor.ts`) carries out what the step says and decides nothing about mail.
`ready` resolves once the first list is stored or the session is over, and never rejects.
The log names what a host's own code failed with in session mail by its class or code, never by its text, unless it is a `LoggableError`.

A call of session mail carries no NATS reply subject: the service answers the `request_id` on the inbox of the connection's context (`mail-calls.ts`).
The first answer to a request counts, and a later one to the same request changes nothing, for a heartbeat as for every other call.
The `mail` part of a heartbeat counts only until a newer heartbeat has gone out, because the newer answer tells the same things as they stand later.
A list with `start` carries the presence, which counts as written with it, and `path_change`, the newest move that the present token names.
A token that names no move leaves the field out, since a 0 says that the session never moved.
A live copy counts by the stored subject in its header, so one that another session's mailbox holds is dropped, and one that cannot be read still tells its number (`mail-live.ts`).

`signInAgain` asks for a token after the call, whatever token is on its way already, and several callers in that time share one (`mail-sign-in.ts`).
The token client numbers its trades for this: another user of the client can have one open, and a token of a trade that began before the call is dropped and asked for once more.
A host with token functions of its own therefore hands on the client's token itself, not a copy.
A request without an answer ends after 20 seconds and goes again: where the host selects the path, none comes while the broker names no path.
A token with the same rights leaves the connection as it is, and one with other rights replaces it before the caller hears of it.
A connection that is lost while its replacement is being dialled brings no dial of its own.

Session mail needs the new path, and role mail runs on both, so `openSessionMail` alone has the sign-in look at the path of a token (`need` in `mail-connection.ts`, `mail-path.ts`).
A token that names neither a path nor a reason names the old one, and one with a reason alone names none that is known.
Neither opens a connection, and neither is handed to a connection that stands: with the same rights the connection goes on until it ends.
Other rights count at once, as with any other token, since mail that waits under the old ones can be of a project that the session has lost.
Once it is down, such a token closes the client, which would else dial by itself with the token of before (`#closeOnOtherPath` in `mail-links.ts`).
Where the path is not known, that token is dropped, and another is asked for after 5, 10, 20 and every 30 seconds.
The host hears each reason once until a connection stands, and after two minutes that its mail stands still.
On the old path the session is over for this object: it asks for nothing more, tells no standstill, and lets each `save` that waits go on.
`old-path` names the changes without an answer in the order in which the host said them (`session-unanswered.ts`), and none whose answer is being saved.
Across topics that order can differ for words that the library made itself, since a word of a topic never comes before an older one of the same topic.

`handledBefore` can be a promise, so that a session that takes the place of another in one program opens before that one has ended.
The session is present and claims its roles meanwhile, and its first list waits, so no message comes before the ids of those that the earlier session has handled.
Those ids are never named as handled in a receipt of this session, and its own end passes on the ones that no answered receipt covers.
Where the promise fails, the list goes without ids and the log says so: a message can come twice then, and none is lost.
An `end` waits for ids that are still on their way, within its own time, and the log says so where they do not come.
With "replaced" it waits for them longer, until 16 seconds after this session was opened: the host of the one before has five seconds to stop, its `end` takes ten at most (`END_MS`), and the last second keeps the two from ending in the same moment.
Else a second `/clear` in that time would show again what the first session has handled.
A `close` or a plain `end` after it ends that longer wait, since no next session takes the ids then.
Meanwhile no connection opens, or a heartbeat would go out that nothing ends.

`end` counts at once, also while a stop runs, and it rejects where that stop has finished, since the list then goes on until it is too old.
What it gives are the ids that the host has handled and no answered receipt covers.

The agent's live view goes over the same connection and waits for nothing (`mail-agent-stream.ts`): an order comes at once, however many messages the host still has open.
The session subscribes to orders once its host takes them, so that whoever asks before hears at once that nobody answers.
An order comes with a `reply` only where its reply subject is one that the session's grant and the server let it publish on, since the server's refusal would be read as a word on the session's rights.
An order that the host fails on, at once or after a wait, is one warning in the log.
A frame or a reply that cannot go out now is dropped and its call says so, since the client would otherwise keep it and send an old picture later.

`native-session-orders.test.ts` plays the orders of a few events after each of many starts on the whole `step`, against the stand-in of the read service (`test/native/session-orders/`).
Each pair of things that can be open at once is open in one of those starts.
From each new state all faults but one are healed, without a new connection where one stands, and then all mail has to come and the place has to reach the end.
Its judge (`test/native/session-judge/`) sees the calls, the answers, the host's words, the clock and that service, and nothing of the state of the library.
It counts the row of the lists by the calls and the answers, and the open saves and the host's wishes say when that row ends.
From the third answer of a row on, the next list may wait for the row's pause, and at most a quarter longer.
Where a pause of the library can have caused a delay, the judge counts it as one, so it can miss a list that goes late after a slow save.
By itself the test plays single events, and `bun_test_native_session_events` does so in shares with each change.
`LEGION_TEST_SESSION_DEPTH=2` plays every order of two.
The target `bun_test_native_session_orders` does that in shares, together with `bun_test_native_session`, `bun_test_native_session_long` and `bun_test_native_session_search`.
It has 601 shares, a prime, so each share plays rows of many starts and the slow starts don't fill one that has to end within the 60 seconds of a target.
No wildcard runs it, because all shares together take about three and a half hours of CPU time.
`LEGION_TEST_SESSION_DEPTH=3` plays every order of three from five of the starts, which takes several times as long.
No target does that, so play it by hand after a change to the library's rules, the judge or the search.
Divide it by 300 (`LEGION_TEST_SESSION_SHARE=1/300` and so on): then no share gets two parts with the same first event, since the long parts are those of a few first events.
Every order of five events doesn't end on the whole step, in this library or in the one in Go, so the two search in different ways.
The searches in Go (`packages/envoy/nativeclient/`) go deep into each half alone: five events for the mailbox with `-every-mail-order` (`inbox_test.go`), and four for the topics with `-every-follow-order` (`follows_test.go`).
Without those flags they play three for the mailbox, and three or two for the topics.
The search here goes broad over both halves together: two events from 51 starts, three from five starts, and random walks of up to 14 events.
A longer order that no start stands for and no walk met has not been played.
`native-session-steady.test.ts` gives one kind of answer, or two in turn, for ten minutes and looks whether a call goes on without its pause; `test/native/session-steady-wide.ts` does so for each pair of answers.
`native-session-replaced-plays.test.ts` plays what the order search leaves out: sessions that have replaced others, and a message of a replaced session that the host has open while that session runs again.
Its tables vary where the message lies, what the host says of it and when, which sessions run again, which calls or answers are lost or late, where the connection breaks and whether the message's project goes.
In each play the mail behind that message has to come in order, once, or twice where an operator gives it again, and the place has to reach the end.

### Messages that the session stores itself

`SessionMail.sends` (`own-sends.ts`) stores a message to an agent or to a team's topic in the log, and asks the role service to store one to a role.
The bytes of a message, what each answer means and every number are the contract's (`packages/contracts/src/envoy-native-session-send.ts`), which the library in Go reads too.
A stack has to give its sessions the right to this, and a stack that does not refuses each such message.
`sends.isAllowed` says what the session's present token says of it (`envoy_sends`), and a host that reads `false` there sends through the listener.

It stands at the connection, beside the live view, and the mail's `step` knows nothing of it.
So the order search of session mail has no message of this kind in it, and `native-own-sends.test.ts` has the cases of its own.

`send` gives one answer, and no later than ten seconds after the call.
`stored` and `refused` are the last word.
`kept` says that nobody knows yet whether the message is stored: the library sends the same message again by itself until it knows, and `later` has the last word.
An agent that sent a kept message again by itself would send it twice, so its host says that there is no need to.

- A second call with the key of an earlier one for the same receiver is that message.
  It gets that message's answer, also under other rights and without a connection, where that one waits, is stored or may be stored.
  Otherwise nothing of it is stored, and the call is a new message.
  The library knows the last 1,000 keys of messages that are or may be stored, and a session that starts anew knows none.
  Then only the reader's own check of the key is left.

- A message that is refused or given up says whether a try of it had no answer (`may_be_stored`).
  Its agent then hears that it may have arrived, and not that it did not.

- Each try has the same id, by which the log knows a message again for 72 hours after it has stored it.
  The library goes on after that too, since a message with an end to its tries could get lost in a long outage.
  So a message can be stored a second time where its first answer got lost and no later try came through for three days.

- Each try on one connection has the same reply address, so a late answer to an earlier one still counts.

- A message gets its address and its bytes under the rights of the connection that it goes out on.
  One to an agent or a team keeps them once a try of it may have been stored.
  One that is said without a connection has none until then, since rights that have ended could put a private title on a topic that others read.
  Where the session has lost a project since it said the message, a new form of the message carries the session's id alone, since the title can be about that project.
  A message that is said without a connection counts as said under the projects of the last connection and of the one that it first goes out on.

- The room for a message is decided once, when it is said, and without a connection for its body under the projects of the last connection.
  So a message that was answered `kept` is never refused because the store is full.

- The hub says on the connection that it refuses a subject, and names nothing but that subject.
  It ends each message that is on its way there, since a message that waited for an answer would wait forever.

- The address and the body of a message to a role hold the session's rights.
  Under other rights it is formed anew with its id, by which the role service knows it again.
  A message to an agent or a team that may be stored keeps its bytes, and the hub refuses it where the session has lost the right to its subject.

- Messages that an outage kept go out in the order in which they were said.
  Otherwise one that is kept can be stored after a later one.

- The messages are in memory alone.
  The log of the program names each one once it is kept, and again once it is stored, so a line of the first kind without one of the second names a message that can be lost.

The connection outlives the mail while a message is kept, and dials again where it breaks, for eleven minutes at most.
It serves those messages alone then: the live view and the session's mail have ended with the `close`.
A host for which a person waits calls `sends.close` with a shorter time, and shows the messages that it gives up.
On the old path the library has no connection, so it gives them up at once.

### What a host relies on

`SessionMailOpening` (`mail-open.ts`) is all that the library asks of a host: what it has saved, `signIn`, `presence`, `log`, and the `SessionMailHost` (`host.ts`) that takes its mail.
`SessionMail` (`mail-options.ts`) is all that a host can ask of a library that runs.

| From | To | What crosses the boundary |
| --- | --- | --- |
| Host | Library | What it has saved (`SessionMailOptions`), its changes of topics, the roles that it wants, the messages that it sends, the end, and one answer for each item that it was given |
| Library | Host | `give` with one message, one gap or one message that cannot be read, `save` with news of the list, `wholeList` with a question for its topics, and notices in `tell` and `tellSession` |
| Library | Log and role service | Each message that the session stores itself, until an answer says that it is stored or refused |
| Library | Service | The calls `list`, `mail`, `receipt`, `refuse`, `read` and `heartbeat`, each under the context of the connection's rights |
| Service | Library | Each answer on the inbox of that context, and each stored copy on the session's live name |

The host saves three things, and each of them is one write:

- What it was given and has handled goes to disk by its id, with the newest `status().listConfirmedAt`, before the host answers `handled`: a message and one that cannot be read by the message's id, and a gap by its `gap_id`.
  A message with `givenAgain` goes there by its id and `givenAt` together.

- The news of a `save` goes to disk whole, before its promise resolves.

- A change of a topic goes to disk before `change` hears of it, and it stays there until the `answered` of a `save` names it.

A start has one order:

1. The host gives back what it has saved.

2. The first list signs the session in and names no change, and `ready` resolves once it is stored.
  The next list carries each change that has no answer yet, so those topics stand only once a `save` has their ids in `answered`.

3. The first page is read after that, from the place that the service has for the session.

4. Receipts go out after that page, but for the one that makes room in a full record of losses.

A connection that takes the place of a lost one begins with the page, and one under other rights begins with the list.

This is what the library promises about one message:

| When | What the host can count on |
| --- | --- |
| While the program runs | The message comes once and in the order of the mailbox, also over a lost server and a change of rights |
| The host has answered `not-now` | It comes again, after five seconds at the earliest |
| The program starts again | It comes again if the service has not taken its receipt, so the host looks for its `message_id` in the record and answers `handled-before` |
| New rights bring a message that the old ones hid | It comes late, after newer ones |
| An operator gives a message again, or a server brings it late | It comes with `givenAgain`, once for each `givenAt`, in no order with the ordinary mail |
| The message cannot be read | It comes as `unreadable`, without its content |
| The text of a CI event cannot be had | The message comes with `ciWithoutText`, which names the event and the reason, at most 30 seconds after its turn |
| Mail can be missing | A `gap` says so, and it comes again until the host has answered that it is handled; one that a list brings comes in a `save` instead, and once that is saved it is told |

At most 16 messages of the session are open at the host, and the next one waits for an answer.
`bun_test_native_session_hub` plays the start, the loss of a server, new rights, the topics and the end against three pinned NATS servers, with the rights of a session's own login.

## Session mail host

A plugin that opens `openSessionMailHost` keeps these rules, which the types do not show.

- `identity` is saved with each line and message, so that the plugin's store finds it after a crash.

- `subject` is the verified subject on which the message was published, a subagent's own address too.

- `lines` stand below the card.
  One of them says that Legion's daemon sent the message, and it comes from the verified subject alone (`daemonLines`), never from the words, the sender or the source, and never through a role.
  The words of a message stand inside its card, so they cannot pass for that line.

- `show`: `effect` resolves once the message is durable in the conversation.
  A harness that saves no `hand-over` of its own awaits `begin` right before it queues the card, and queues nothing where `begin` rejects.
  It rejects with `NeverShownError` where it never can be, and the host then refuses the message for good.

- A message that another session handled starts no turn, so its card can wait for hours while it holds one of the session's 16 places at the library.
  Four such cards wait there at a time.
  The host saves each further one as a card that the agent is owed (`handledElsewhere`), and answers it at once, so that later mail finds room.
  It waits in the program as the first four do, and each start on either path shows it again without a turn (`openSavedCards` on the relay).
  A copy that the relay brings waits for it.
  The debt itself holds the message's id, its time and the session that it was for, so that a `/clear` of Claude Code can hand it on.
  It ends once it has shown, with a Stop, or with its project.
  The session can lose the project while its program does not run.
  So the card waits for the session's list on the native path, and for the token's rights on the relay, and ends unseen where its project is gone (`hasLost`).
  After a `/clear` the new session's record does not name the projects of the one before, so the debt says whether that one had this project by name (`wasNamed`).
  A saved command does not run: the card shows it, and its sender hears that from an answer that the record owes, also where the program stops between the two.

- `handOn` is for a plugin whose subagents have their mail through the session.
  It gives `undefined` for mail that is the session's alone.
  Else `taken` resolves with the reason that the record keeps once the subagent has the message, and rejects where Envoy is to give it again.
  With `showsHere` the session's own agent gets the message too.
  It gets `recipient`, the session that the message is for, since a session also takes the mail of the one that it replaced.
  What an operator gives again does not go to it, so the session's agent sees each such message.

- `showsEveryEvent` is asked at each look, since a program can become one that shows quiet events after its start.

- `note` stops no turn.

- `takeBack`: `taken` is out of the harness's queue and unseen, `seen` is in the conversation, and `not-known` can still come.
  For a Stop (`forStop`) the host ends the running turn in the same step, so the harness also takes back what that turn has taken and not shown.
  All three hosts make what they place with `place` (`src/host/placed.ts`): once a message is taken back, an error of its work no longer ends it.

- `accept` is called for a Send and an Aside alone, and asks Dispatch until it answers or `signal` is aborted.
  An attempt that this session took before is `taken` where the host's `isNew` says so, also where an earlier process asked for it, and else `card`.
  `card` means that another take stands: the message shows, and nothing of it runs.

- `carryOut` awaits `begin` right before a command starts.
  Where `begin` rejects, nothing starts, and `effect` rejects with the same error.
  A shell command of a session whose path moves meanwhile is the exception: its start is saved on the new path, and it goes on.
  It ends with `stopped` where the program took a person's message back in its own Stop and the host did not ask for it: `not-run` where the agent cannot have read it, else `not-known`.
  A message that only waits for a later turn has no such end, and it is shown then.

- `mayHaveSeen` also counts a step that has no saved end, and for a Retry such a step of an earlier attempt (`mayRepeat`).
  The host asks it only where the record has no row, no owed answer and no end of the message.
  It has to settle: the message, a Stop and the mail behind wait for it.

- `mailTimes` gives the times of the library's `status()`: those at which a call went out, so that none is too late.

- `takes` names the delivery modes of the session's presence.
  Envoy gives a message that may be a repeat also in a mode that is not among them, since an earlier program can have handled it.
  The host refuses such a message unless its record has it.

- `turnAdmission.enter` is called once for each message and each news of Envoy, and what it gives holds that one until it resolves.
  The host gives no word for a held message, asks Dispatch nothing about it and shows nothing of it, so Envoy and Dispatch keep it as one that no session has taken.
  A Stop, the loss of its role and the loss of its project reach it all the same.
  The minute for Dispatch's word on a person's message starts when the message goes on.
  `unsettled` counts each message and each news that the host has without a word, and leaves out those that are held.
  The library says `mail-silent` once a message has waited two minutes for the host's word.
  The host keeps that back while a message that was held, or any message during a close, has no word yet, and tells it only where the silence still stands after the last of them.

- Receipts that have no answer are a line in the log alone, since new messages come all the while.

- `startsFirst` is true only on an empty conversation, when this program starts the session's id for the first time.
  The record keeps that as `firstStart`, so a start that ended before Envoy had stored a list counts as none, also where the person has written since.
  A session that has been on the relay is no such session (`over`), since mail can wait for it there.

- `earlierHere` names only the sessions that this process had before this one: a process that is gone may have shown mail of any other.

- `handledBefore` is what `end` gives for the session that this one replaces, as a value or as a promise.
  Where it is `not-known`, no session counts as ended here, since that session may have shown a message that Envoy gives again.

- A role moves to the new session while the old one is still open, since Envoy gives a role that is free to any session that waits for it.
  From the `leave` of the old session on, only the new one shows the role's messages.
  Once the claim has won, Envoy may refuse the old session's last answers, so the new one looks for each message of a role in the records of the sessions that it replaces.
  One that was refused there for good is refused again, since a receipt would count it as handled.
  It looks there for every other message too, also one of its own mailbox: an answer that came after the old session's end counts for nothing, so Envoy can put that message into the new session's list.
  A message that Envoy stored more than five minutes after this session first connected is not looked for, since the earlier sessions had stopped by then.
  That limit is this session's own, since an earlier one can have been opened again after its successor.
  It is on Envoy's clock: `connectedAtEnvoy`, saved with `connectedAt` where the offset of the program's clock was known then, or else `connectedAt` less the present offset (`clockOffset`).
  What an operator gives again is looked up by its id and the time at which it was given, since it is to show once more.
  It does so at every start, since a kill can come between the claim and the old session's end.

- `recordOf` opens the record of a replaced session by its id, and gives `undefined` only where that record is missing or cannot be opened.
  A message that is not newer than the move then says that it may be a repeat, and a command in it does not run.
  A line that it finds counts as shown only with a `seenAt`.

- The new session's messages of a role wait until the old one has ended, because only then is the old record complete.

- `openSessionMailHost` resolves only once the store has answered.
  A follow that the agent asks for before that has nothing to save it, so the plugin says in its answer that the follow is not saved.

- `change` resolves once the changes are saved and handed on, after each earlier write of the host.
  Until then a change counts neither here nor at Envoy.
  A plugin that answers its agent sooner puts its limit on this one promise, from the call on: the wait for an earlier change of the same topic is then part of it.
  It resolves with the empty topics of the call as `refused`: they are neither saved nor handed on, and the plugin tells its agent.

- `close` takes back what waits in the harness's queue, starts no new write, and resolves once the write that was under way has ended, and each take-back too.
  A plugin opens the next host of the session only after that.
  It lasts as long as the store gives no answer, so a program that ends sets its own limit.

- No subagent may send before the native session's `ready` resolves: Envoy has then stored this session's own list.
  Each start waits for it once.
  It rejects once the session has left the native path, since the library's own `ready` stays open then.

- The function that is given to `change` calls the library's `change` before it returns: a wait in it would let the next `save` overtake the changes.

- The host hears of a release right before the library does, and the outage's `claimRole` comes right before the library's `want` or `take`.
  The library's notices do not name a claim, and the answer to a release can end a silence after the role was claimed again.
  So after a new claim the end of a silence that was told is shown only once the role is held.

- For each role the library tells `silent` and `answers` in turn, except at a new claim of a role that was given up or lost.
  There it drops a silence that stands and tells no `answers` for it, since its two minutes begin anew with the claim.
  So the host keeps no `silent` of a role that was given up, and `claimRole` forgets the one of a role that was lost or refused.

## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.
  `src/dispatch-execute.ts` carries the command table, so code bundled by either Oh My Pi plugin imports a Dispatch helper from its defining module to avoid pulling that table into the extension.

- A removed command keeps its name as data in `src/dispatch-retired-commands.ts`: its route, its method, an example body and, where the server takes the call only from some callers, that rule.
  The parser answers the name with one line that holds the whole `dispatch api` call, so an agent that learned the command from an older text can still do the job.
  Where the caller's shell names no usable session, or a host that the program does not know, the line first says what to set right.
  A test looks each such call up in the server's OpenAPI documents, so the change that removes a route also changes the line that names it.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

- A canonical record interest remains stored in its public spelling when its project becomes private.
  The consumer validates the private wrapper and the record's carried project, issue and type before matching that spelling.
  The one other frame it matches there is the listener's notice that this record was too large to relay, which it knows by its key, its reason and the subject it names.
  The shared renderer keeps quiet records out of ordinary conversations, while a controller's `skipNothing` option shows their payload through that same renderer.

- NATS connections use nats.js v3: `@nats-io/transport-node` and `@nats-io/nats-core`.
  `@nats-io/jetstream` and `@nats-io/kv` are test-only dependencies, since a session reads its frames from the listener's relay and opens no stream or bucket itself.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles.
The `dispatch` command bundle is in `@legion/dispatch-client` (`//packages/dispatch-client:dispatch_cli_bundle`).
Run the suite through the package's `test` script, which sets the guard; the package's `bunfig.toml` loads the row-deadline preload for every `bun test` here.

The tests of what a session follows run the real Pi and Claude hosts in simulated processes, against a model of the listener (`test/listener-model.ts`).
One scheduler (`test/harness-scheduler.ts`) decides the order of each call, frame, timer and crash on virtual time, so a schedule plays the same way again.
The model follows the Go listener: a change to how the listener applies a subscribe, an unsubscribe or a role claim changes the model in the same pull request.
A plugin can meet a listener of either age, so the model has both rules for an unfollow that names an ordinary topic.
The newer listener applies it for 3.5 seconds after it arrived and not once its caller has hung up; the older one applies it for 12 seconds, also after a hang-up.
Every other unsubscribe has the 12 seconds under both.
`createListenerModel({ age })` sets the rule for one row, and `HARNESS_LISTENER=older` sets it for each row and search that names none.
The judge (`test/harness-invariants.ts`) sees what the user did, the listener's row, what each host shows and what it saved, and nothing of how a host orders its calls.
A crash or a stop can cut an act off, and the judge then settles it by what was saved when the next process started, or at that end where none did.
Each follow, unfollow and removal in its schedule carries the names it was asked for (`named`).
So a removal of a wide form ends its base topic in the judge's reading only where nobody asked for that topic by its own name.
Each follow and unfollow also says how many entries the schedule had when it ended (`entriesAtEnd`).
So another process's unfollow excuses a lost follow only where it was asked for after that follow, or was still open when the follow was asked for.
Each follow carries the event ids of the Dispatch removals that the session had saved when it was asked for (`taken`).
A Dispatch removal goes by its event id and never by its process.
It may end a follow only where the follow was made at most 2 s after the removal was stored, the session had not saved the removal when the follow was asked for, and an unsubscribe of the topic came after the follow.
A removal for which the first two hold also excuses a follow that the host left out, whichever of the two reached the session first.
So a call that a host sends again for a removal it took before excuses nothing, whichever process sends it.
The judge writes those 2 s itself and does not read the hosts' `FOLLOW_CLOCK_ALLOWANCE_MS`, so it finds a host that allows more.
Neither host's search leaves out a loss, and new seeds of Claude Code's can still find one after a removal by Dispatch, so whoever runs it by hand compares a red order with that kind first.
`test/reference-host.test.ts` plants one fault at a time in a small host and names the row that fails for it.
A `test.failing` row is a loss that a host still has.
`HARNESS_EXPLORE_PRODUCT=1 bun test --timeout 800000 harness-explore` in the package of a host searches its schedules for more of them, which the suite does not do.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived (moves to `dispatch-client` with map 2).

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
