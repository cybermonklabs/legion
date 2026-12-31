# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener.
pi-envoy, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or registration lane.
The `dispatch` command bundle is in `@legion/dispatch-client`; the source modules are here until a later map moves them.
This package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, durable host records and the topic policy the hosts share.
  A host keeps for itself only how it shows a card, warns and persists, but the Oh My Pi plugin holds more of the records than that (below).
  The Oh My Pi, Claude Code and Codex plugins keep durable host records (`src/host/`).
  A Claude Code session keeps none where its Envoy id is not the id of its transcript, or where it runs beside a Legion bridge that is older than the plugin; there it answers a repeat from the delivery ledger.
  With records, a host adapter stores them and finds or confirms exact conversation rows, shared policy decides whether a delivery is handled, and the ledger's saved file or entries are read only to take them over.
  The running part of the records (`src/host/record-runtime.ts`) joins the delivery, the store hold and the outage line to one session's journal, waits for a message's own line, and saves the follows, the relay position and each loss that the agent was told.
  Oh My Pi's plugin runs on it and supplies the journal.
  That plugin holds a few rules on the records that are not about Oh My Pi, such as which hand-overs of an earlier process have no end yet (`packages/pi-envoy/src/host-records.ts` and `packages/pi-envoy/extensions/envoy.ts`).
  Claude Code and Codex have a running part of their own (`packages/claude-envoy/src/claude-record-delivery.ts`), since there a message's line is not its record.

- Role mail (`src/native/`): the session's side of the role service, by which a session holds a role, reads its mailbox and confirms what its host has handled.
  "Role mail" below says how it is divided.

- Session mail's host side (`openSessionMailHost` in `src/host/session-mail-host.ts`): what the native library calls, over a session's durable host records.
  "Session mail host" below has the rules that a plugin keeps.
  It settles each message by the rules that the relay's hosts use for a repeat, a command and a Stop, and the plugin's harness supplies what differs between the programs (`SessionMailHarness`): it shows a line, takes one back, runs a command, and speaks to Dispatch.
  Which messages the program carries out for Dispatch is one rule for every plugin (`isPersonsTurn` in `src/delivery.ts`): a person's direct message, and each side question, whoever asked it.
  A Stop takes back only those that a person wrote, so a side question of another session keeps its place and gets its answer.
  Each `save` of the library is one record, so a crash keeps all of it or nothing, and a line that the agent is owed is shown from the record, also after a restart.
  An append that got no answer is looked for in the store by its record id before it is tried again, since an older build applies each copy of a record and could so follow an ended topic again.
  A record that its schema refuses never goes to the store: the call that wanted it fails, and a message that needs it is refused for good, so neither holds back other mail.
  That holds for a result of the harness too.
  A `hand-over` record without an end marks its message as a possible repeat at the next start, also one that a program saved for a subagent's message.
  Dispatch gives no take for a side question, so the host asks for none and saves a `hand-over` before the question runs: one with that record and no answer is a card at the next start, and does not run again.
  The relay of the same program can still carry out a side question or a command when the path moves.
  The harness names that work with `stillHandling`, and a native copy waits for it and takes its outcome, so nothing is asked, run or answered twice.
  Where the relay gives the work up, the copy is put off, and when it comes again the record decides.
  Losses of one mailbox, or of one role, of which the agent has not read yet are one line: the host takes the line of the first back, and saves all of them in one write once the joined line stands.
  That line has the id of each of them, so a kill before the write shows none twice.
  A line on topics that slept names those of the list that the library had when it asked for its mail, not what the agent changed since.
  Where a corrected return of a project comes before the agent has read the first one, the host takes that line back.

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

- At a start the library gets back the saved list and the changes that have no answer yet.
  It always gets a time from which mail can be missing too: the last saved one at which Envoy confirmed the session's list, also without a saved list.
  Before any such time it is the one at which the host noticed that its record was lost, or else that at which the session first opened its mail: each can be too early, and never too late.
  The host saves that first time before it opens the mail, and does not open it while the save fails: a program that stopped before its first list would otherwise leave a later time to its next start.
  The library also gets back the newest record of projects that the host saved, and `lost` only where the host has none.
  If such a record stands when the host finds that its record of messages was lost, or is saved after that, the host itself tells once what may be missing.
  The host never saves such a time as a confirmed one, so a line on missing mail still says "or earlier" where nothing was confirmed.
  If Envoy names a last handled message that the record does not know, the record counts as lost, from its first time on, unless a completion in it is of the session's own mailbox (`logStoredAt`): then the conversation was put back.
  Each message of that mailbox waits for this check, also where a Stop takes it back, so a start that stopped before the check leaves no such completion.
  A saved list, `repeats`, and completions of the relay or of a role can stand without the check, so they do not count.
  After a role that this session held is lost without a name, nobody may hold it, and the library claims nothing by itself.
  So the host claims it again at once, and the agent reads of the loss, and that the session holds the role again if the claim succeeds.
  A second such loss within a minute of the claim is told and waits for the agent: a host that cannot keep the role would claim it without end.
  A role that an earlier session of this program still has is claimed at once in that session's name, once for each such session, and the agent reads nothing of it: a claim of the session in between may never have reached Envoy.
  A message shows what its `envelope` says and not what its copy's body holds, since the copy of a CI event holds only a reference to it.
  If a project's return is timed before its loss, the line puts the earlier time first; it changes neither saved time.
  A topic that the library adds back after Envoy's list had lost it is told, although the saved list has it: its messages can be missing, and another program of the agent can have ended it on purpose.
  A refusal that answers no change of this session, as of a topic that only Envoy's old path had, is told once for each move to this path; each removal is told.
  A topic that one save names both in its list and as taken off stays followed, without a line, and a change of it stays open, since a library may join several lists behind one save.

- A session's outages (`src/host/session-outage.ts`): one memory of who told that no messages arrive, for each session of a program and for both paths.
  A silence is told by the path controller, by the library's heartbeat or by the library's mail.
  The agent reads one line when the first of them tells it, and that messages arrive again once each has told its end: a heartbeat can be answered while the session's mail still stands still.
  The session's record names an outage before its line shows, and the end after that shows, so a program that resumes the session tells an end that is still owed: for the session's own mail, and for a role once it holds that role again.
  The line of an end carries the id of its outage, and a program that resumes the session first looks in the conversation for the ends that the record still owes, so a kill between the line and its save repeats nothing.
  A refusal of the path, of the sign-in or of the session is told once, also during a silence, and has the same one end.
  The record names each refusal by its outage and the digest of its words before its line shows, so a program that resumes the session does not tell it again before that end.
  A start looks for those lines in the conversation too, and does not count one that a kill kept out of it.
  Mail or news from Envoy, and a silence that the path controller tells, end that memory: the same refusal is told again after them.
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
  One outage silences the roles too, and their own requests go out again up to 60 seconds after the connection is back.
  So a role's silence is told only after 90 seconds without an answer in which no silence of the session stood, and those begin again in full once the session's last one has ended.
  A claim that Envoy answered while it does not count the role as free yet is no silence: the agent reads once that it is pending, and then that the session holds the role.
  The agent also reads that the session holds the role where the claim had no answer for two minutes, or where the plugin says with `tellGrant` that its tool has stopped waiting.
  The line on a loss is saved before it shows, so what follows it for that role waits until it has shown.
  A role that is lost, refused or given up ends its silence without a further line.
  If it is claimed again while the library still counts it as silent, its 90 seconds begin with the new claim.

- Session transport (`openSessionTransport` in `src/host/session-transport.ts`): the one owner of a session's way to Envoy where the plugin has the native path.
  It joins the path controller, the session mail host and the library, and the plugin supplies its harness, its records, its sign-in and the start of its relay.
  A plugin without the native path opens none and starts its relay itself, so its token request names no path.
  The mail host stays open until the library has stopped, since the library's last receipts need the host's answers.
  Where another session takes this one's place, that session's record names this one before this one ends: a stop in between then loses no mail.
  An end that Envoy did not take is not sent again, since the new session names the old one at each start until Envoy has answered for it.
  The old session ends once each role that moves has a word at the new one and the old host has answered each call that it had open, or five seconds after the claims: its answers do not count any more after its end.
  A further session that replaces the new one opens only once that move is over, or after ten seconds, since until then the role is still on its way and the ids of that move are missing.
  Where the new one had claimed no role yet, it never will: the further session claims from the session that still holds the role and ends that one (`passOn`), over any number of sessions that never opened.
  A role is taken by force only at the epoch that its lease has just named, so a holder that came in between keeps it.
  `opened` runs at each opening of the library, and the plugin says there again which roles it wants: a library that opens after a time on the relay knows none.
  `roleAnswered` says of a role whether this session holds it, for what the plugin keeps only while it does; while the host claims a lost role again, it says nothing.
  `claimUnderWay` has the words for that time, so that a tool that is asked who holds the role does not name this session.
  A tool that is asked to claim the role in that time waits for this claim instead of taking the role.
  An order of the live view comes with `reply` where Dispatch waits for an answer.
  The answer goes out on the connection that the library holds then, since a Stop can end long after its order, and `reply` gives false without one.

- One list holds the deliveries that `envoy_inbox` answers (`src/host/session-inbox.ts`), on either path.
  The host names the sender in its own form, and gives the identity of a message where a repeat must not be listed again.

- The native registry (`src/host/native-registry.ts`): it stands in the place of the listener's client for the topics and roles of a session on the native path.
  Its topics are those that the session's records hold as followed; the session's own address and a role are none of them, and neither is a subagent's address, which the plugin names.

- Transport selection (`src/host/transport-path.ts`): a session gives each connection path-filtered broker token functions.
  A token reaches a connection only when its answer selects that path, with authority on native.
  A selectable path change closes the old transport before a new factory starts, and the newest answer after that close decides which one; ordinary drops stay inside nats.js or the native library.
  Every answer that reaches a connection, also one read from the broker client's cache, counts as the newest one, so no later decision follows an older one.
  A connection that stands keeps its token while an incomplete renewal is held back, and a relay that stands is kept until native delivery modes are known; a relay that still dials or has dropped is closed.
  Factories honour their signal during startup and report each connection's up and down transitions, including its first admission.
  The controller tells the agent of a silence only after two minutes in which no transport runs, since the native library tells its own outages and two sources would tell one outage twice.
  A native start that keeps failing counts as such a silence, since no library runs to tell it; a relay that fails to start or loses its connection is not told.
  It adds none to a notice that the path is unknown or unavailable while that notice stands.
  Delivery modes are read from a function for current presence, never used to restart a running native library.
  A pending mode update retains the last known list, since removing a capability from presence makes the library refuse queued mail in that mode.
  No plugin has the native path yet, so none names it in a token request.

- Dispatch access: the HTTP client, the `dispatch` command and its settings, bundled by `@legion/dispatch-client`.
  The source modules are here; this package holds the credentials, error types and the config file reader they use.

- Credentials: `@legion/cipher-client` exchanges a machine's identity or presents a token written by the session runtime.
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

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.
  On the native path a card writes its sender's role with that role's project, which it reads from the sender's claim: the message's own project is the one it was sent to.

- A host without records answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed; otherwise it answers `nak` and the frame stays on the stream.
  The consumer redelivers what is not acknowledged, so the delivery ledger records what the host wrote and keeps a frame from showing twice.

- A frame that tells of a gap or a replaced stream moves the session's saved place at once only where the host answers that it stored the notice.
  A place saved before the notice would lose it at a kill, so a host that only holds the notice in memory, or cannot tell, answers nothing, and the place moves with the next message that it writes.

- A host with durable records makes the effect durable, commits its completion record, then answers the relay `done`.
  A conversation effect names its original session, journal incarnation and exact saved entry or byte range.
  A side question or command names the confirmed Dispatch answer instead.
  Admission releases the next harness handoff without settling the earlier frame.
  A copy that waits for the outcome of an earlier message, such as a Retry of a question whose answer is still open, is admitted as soon as that message is, so it holds up no later one.
  A storage outage keeps the frame pending with progress and never enters delivery failure give-up.
  While the records do not answer, one hold (`createStoreHold`) stops the whole session: no other message shows, no command or side question starts, and nothing is answered `done`, since what the session handles then could not be recorded and would come again.
  One caller asks the store for all of them, so the store is not asked once per message.
  A call that the store leaves open for more than a few seconds counts as no answer too, so a lock that another process keeps, or a sync that hangs, holds the session and is told like a refusal.
  The hold counts its silence from the question that got no answer, and a command that has waited for 60 seconds of it does not start.
  The agent is told after a minute without an answer, and that minute starts again at each answer, so a call from before an answer never tells again of an outage that is over.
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

- Handled identities stay for the conversation's lifetime without count eviction.
  One function, `repeats` (`src/host/identity.ts`), decides whether a copy is a message that a host with records already holds: against the records, a delivery in work, a line whose record a crash lost, and a line of an earlier release.
  It compares the names of the two copies (`namesOf`), and an index only finds candidates for it.
  Event ids and eligible dedupe keys are source-bound; session mail also binds the sender and the SHA-256 of the exact words.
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
  A command is decided where it starts (`begin`), by the id of its message alone: the records are read again there, one start at a time, and once any copy has started, no other one runs, whatever words, mode, attempt or recipient it names.
  Before that, only a copy of the same attempt or key is kept from its start: a Retry with a key of its own is a message of its own, so the host asks Dispatch for it, and shows it as a card where Dispatch refuses.
  A Stop that took back one copy of an attempt holds for each other copy of it, so the person who reads "not run" is not wrong a moment later.
  A message stays open until its start is saved, and a Stop takes it back there (`takeBack`), whatever it waits for: a host keeps no list of its own that a message leaves earlier.

- Record projection validates an append batch before exposing any of it.
  Adapters commit the bytes before publishing the prepared projection.
  Optional unknown records remain byte-for-byte intact, and unsupported required records or unreadable initialized storage stop handling rather than become an empty history.
  A new value in a kind that an older build knows stops that build, also with `required: false`, so a session would take no mail after a rollback.
  So a build that adds an outcome, a mode or a follow operation gives that record the next `format`, and `required: false` where an older build may go on without it.
  The older build then keeps the record's bytes and knows nothing of it: it can show that message again.
  The kinds `native-session`, `notice-shown` and `operator-replay` always say `required: false`, and the projection refuses them otherwise: an older build then keeps their bytes and goes on.
  A `notice-shown` whose notice no readable record holds counts as shown and changes nothing else, since a later build can have saved that notice in a record of which this build keeps only the bytes.
  On the native path a session takes its mail straight from Envoy, without the listener's relay; no session is on it yet.
  What the native path saves in one step is one record, since a file adapter cuts a torn tail at the last newline: a crash can keep the first records of a batch and lose the later ones.
  So a step that changes what the session follows is inside its `follow-change` record.
  A store can hold one record twice, when a host appends it again after an append that got no answer.
  The projection applies it once and keeps only the bytes of the second copy, so no reader of `view.records` applies it again.
  An older build's projection applies it once too, but keeps the second copy whole, so what reads `view.records` there, such as `savedFollows`, applies it twice and could bring back a topic that was ended in between.
  So a host looks in its store for the id before it appends a record again.
  The projection refuses a record that names another session, whatever its kind.
  A fork copies the first session's entries, so its store leaves those out before projecting them.
  So no list, change or notice of the first session counts for the fork, and a host that lets it go on with the follows saves them in a record of the fork's own.
  `computeLegacyTakeover` makes the records of completed legacy effects and replaces the follows at each detected older-writer takeover, and its records have new ids each time.
  What an earlier release marked as taken, where no line names the message, hides nothing by itself in Claude Code and Codex, and the words decide when a copy comes (`src/taken-lines.ts` of claude-envoy).
  The copy stays hidden, and its sender is told, where an unnamed line from five minutes before the note until the upgrade holds its words or Dispatch's present ones, or where that cannot be read.
  The lookback allows for a note written after the message's line.
  A command is never decided by words: what was noted does not run again, also after 72 hours, and the sender is told that its result is not known.
  An `owed` record keeps what the host still has to do for a message that nobody brings back whole: a card whose frame is already answered, or an answer on its way to Dispatch.
  It makes no message handled, and a completion of the message ends it.
  Only the native host answers a copy of such a message as handled, since its start sends the answer without the copy.
  It notes `oldestOpenStoredAt` and `listConfirmedAt` as a completion does, since it can be the last record before a kill.

- A session whose first list has not come keeps a follow or its end only as an open change (`unlistedWishes`), since a saved list would count as the whole one.
  The registry reads the open follows in place of the list (`follows` in `src/host/native-registry.ts`): an end finds the follow that it ends, and a second registration repeats no follow.
  A start on the relay registers the open follows, saves the list, and releases at the listener what was ended.
  The listener warns of a topic that Envoy's native path refuses, and the relay leaves out one that reaches the inbox of another session, so the host tells the agent of both (`wishesOnRelay`).
  It tells them once, at the first registration, and a kill between the two leaves them untold.

- On the native path the first list that Envoy gives replaces the follows too, since it is the whole list.
  `native.list` keeps that list as Envoy gave it, and the follow fields of the same record hold it with the changes that have no answer yet: an older build, or a return to the relay, reads only those fields, and would otherwise follow a topic again that the agent has ended.
  The number of that list (`at`) is kept whole, also with fields that this build does not know, so the library can add one without a change here.
  Nothing here compares it: only the library can judge by it whether the list still counts.
  `projectRecord` is the library's own record of its projects: it is kept whole too, and nothing here acts on it.
  The changes that the library made itself (`libraryChanges`) stand in front of every open change of the host, although they are saved later: the last change of a topic counts, and an end that the agent made while the list was on its way has to stay the last.
  A change that is saved again while it waits replaces the earlier copy whole and keeps its place, also in `libraryChanges`, since the last change of a topic counts.
  So the save that tells the agent of a topic that was added again can take `wasFollowed` off every follow of it that waits.
  On the relay, a follow or an end saves only what changed since its process last read or saved the follows (`followChange`).
  A relay position holds only the follow times that its own process knows, so a topic that is still followed keeps its earlier time where a later position does not name it, and a topic that was left keeps its time until the next position, since a start finds by it a topic whose end was never saved.

- A completion names the time in Envoy's log only for mail of the session's own mailbox, and a refused message does not move `lastHandledStoredAt`: a later time would hide unread mail from the notice about missing messages (`missingSince`).
  Each completion also notes when the log stored the oldest own message that is still open (`oldestOpenStoredAt`) and when Envoy last confirmed the session's own list (`listConfirmedAt`), since nothing else can name them after a kill.
  For `oldestOpenStoredAt` only the last completion or `owed` record that knows the native path counts, and one without it says that none was open.
  A record knows that path if it has `logStoredAt`, `messageId` or `oldestOpenStoredAt`.
  The relay, a takeover and an older build write none of the three, so their records leave the old value, which can then only be too early.
  For `listConfirmedAt` the newest one that any completion saved counts: the library has none from a restart until the first answer without a gap, and the one saved before is still true.
  A handled message shows that the session read its mailbox up to there, and not that its list still stood, since a direct message arrives without the list.
  So `missingSince` never goes past `listConfirmedAt`, and it takes off five minutes, since a message that the log stored just before can still have waited for its copy when the list was lost.
  Neither holds while the session has handled nothing and the time of its first opening is known: `missingSince` then gives that time as it is, or the time of the oldest open message where that is earlier.
  While the program runs, the host gives `missingSince` the times of the library's `status()`, for this session alone, since they say nothing about the mailbox of a session that it replaced.
  The entry of a replaced session holds the facts and not the time that `missingSince` makes of them, so a later build can correct that rule for sessions that have ended already.
  Without a saved list it leaves out the time in `connectedAt`: the host saves that time before it opens the mail, so alone it does not show that the session ever reached Envoy.
  `connectedAtUnsure` says that the session can have read mail before `connectedAt`, as after a lost record: nothing later can show that it had not, so no later record takes the mark off.
  So the entry of a replaced session with that mark keeps the time also without a saved list, and the agent is told "since {time} or earlier": a line too many is better than a loss that nobody hears of.
  Until the session has handled its own mail, `missingSince` says "or earlier" by that mark, and for a replaced session by the one in its entry.
  Only a new session replaces another, at its own first start, so a replaced session that the record already names is the same replacement written again, and keeps its answer.

- On the native path only the library's word (`wholeList: "over"`) ends `wholeListAsked`, and a saved gap does not: the session's own gaps can come on two pages, and after a stop between them the line of the second one still has to name the topics.
  Only a `save` with `listWasAsked` sets it, and `wholeList` saves the topics as changes alone.
  The library asks for the whole list in a running program too, after a list with a lower number, and nothing would end a mark that was set there.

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

- A `save` that takes topics from the session and brings no list takes them out of the saved list too, in the record that holds the agent's line.
  Those are the topics in `takenOff` with a reason of the service, and with `followsGone` all of them.
  A start compares Envoy's list with the saved one, so only then can it tell that another program followed such a topic again.
  Where Envoy has lost its list, a start sends the saved one in its place, and that would bring back mail of a topic that the agent takes for closed.
  The list keeps its `at`, since Envoy judges it by its number and never by its topics, and without the number it could not tell that a list was lost.
  A list that a `save` brings is saved as it comes: only the library knows whether it is older than the removal.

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
  `adoptFollows` restores listener-only topics with follow time 0 so backlog before the start is not hidden, and `setFollowed` never cancels an end or drops an ended topic: only an actual follow calls `resumeFollows`, and only `unfollow` drops one.
  An end holds for the main conversation alone: a host with subagents says with `isForSubagent` that later mail is for one of them, or the relay would answer it `done` before the host sees it.
  Same-stream `consumer_start` clears only refused debts below that start, never frames still in the host; stream recreation clears old debts and keeps the end.
  The consumer asks only through `isForMainConversation` (`src/host/follows.ts`) whether mail is for the main conversation: one that asked only for today's follows would answer `done` to what an ended topic is still owed, and never show it.

- A refusal's class (`refused:<class>`) goes just before the `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers, their order and its give-up after a frame's third failure are the same without them.
  The class goes with each `nak` because an episode the client closes with no frame held reaches the listener as no summary, and the listener still records each refusal of a stored message.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees past that give-up, which ends what the listener can time of one frame.

- `roleHeldBy` and `mayActOnRoleRecord` are the one role rule of every client on the listener's path: a lookup confirms a hold only for this session and for this process, or for a claim that names no process, and a record another process wrote is acted on only while this process holds no role.
  The listener frees on a release only the claims of the process that sent it, so a second client on a live session's id can neither renew nor release the first one's claim.

- A session process registers only through its one `registrationLane` (`src/registration-lane.ts`): one registration at a time, in the order asked for, and a session's DELETE after that session's registration in flight.
  So the outcome the lane reads last is always that of the newest registration, and the retry it keeps never has to work out which of several overlapping registrations an outcome belongs to.
  The retry it owes is one registration, never a heartbeat tick, so it does not depend on a tick having started or on the steps a tick takes before it registers.
  A visit is distinct from its session id: leaving and returning to an id cannot revive an old registration, caller or acceptance.
  A DELETE ends the current visit before the host changes its id, and a new registration of that id waits for every earlier DELETE.
  Once a session's DELETE begins, its registration on the wire sends no further attempt and no resend.
  A heartbeat's settlement drops only the extra-tick debt it began with, not a debt created later by a send already in flight.
  A host that waits before sending checks the lane's visit, DELETE fence and remaining send demand again after that wait.
  Revoking a retry stops a retry-only send, not an independent caller or state rider that still needs it.

- Which token a session presents to the hub after each refusal, admission or end without an answer is one rule for this client and the Go one (`packages/envoy/natscred`), and `packages/envoy/natscred/testdata/refusals.json` holds both to it.
  A path-selecting host is the exception: "Transport selection" and "Credentials" above say which token it does not present again, and when it presents an admitted one again.

## Role mail

`RoleMail` holds one `RoleActor` for each role of the session, and the session's heartbeat.
An actor carries out what `step` (`role.ts`) says, and `step` joins two parts: the lease (who holds the role) and the hand-over (what the host has of its mail).
Three parts know nothing of a role, so that session mail can use them as they are.
The row (`row.ts`) alone decides which item the host gets next and when: 16 open at most, in the order that its caller names, and again 5 seconds after a "not now".
The loop (`actor.ts`) decides nothing: it takes one event at a time, carries out the acts in order, holds one timer and drops the requests that nobody waits for any more.
The watch (`standstill.ts`) alone decides when a wait counts as a standstill, when the host hears of it and when the log gets its line.
What ends a message is not shared: the hand-over keeps the pages, the order by stored number and a receipt or a refusal for each copy.
The lease imports nothing of the hand-over: `step` tells it in `Beside` whether the host is done, whether something is owed, and by when a release has to go.
An event only changes what is known, and calls go out at the next `time` event, so a second word that the host says inside a callback counts before anything is sent.
`step` and what it joins get the time and the random numbers as arguments and reach nothing outside, so a test can play any order of events.
The target `native_lint` refuses them the usual globals and imports that would, by a rule in `biome.json`; its list is not complete, and it cannot name `Math.random`.
`native-role-orders.test.ts` and `native-role-orders-later-starts.test.ts` play every order of two events after each of 28 starts, half of the starts each, on a real `RoleActor`, against a small role service (`test/native/role-orders/`).
Their judge sees the calls, the answers, the host's words, the clock and that service, and nothing of the state of the library, so it does not follow a change of the lease.
They end the program with the same `endTimes` and `hasEnded` as `RoleMail`.
`LEGION_TEST_ROLE_DEPTH=3` plays the orders of three events, which take minutes.
`native-role-mail-runs.test.ts` plays the scripts and faults of `packages/contracts/fixtures/envoy-native/role-mail-runs.json`, which the Go library plays too, on a model of the role service (`test/native/role-mail-runs/`).
It judges a run by what the host is called with, what goes out and what is left in the mailbox.
Clients that break one rule each at the edge of the library (`broken-clients.ts`) show that the judge finds what it is for.
It also plays the host's words for one role in every order, as the block `words` of that file says.
`LEGION_TEST_EVERY_CALL=1 bun test --timeout 600000 src/__tests__/native-role-mail-runs.test.ts` plays each fault at every call that goes out, and not only at those that the file names, and adds the longer orders of the words.
The Bazel targets do not pass that variable on, since the full set takes longer than a small test may.
The host in these runs makes one claim by force of two calls, `holder` and then `take`, so it takes nothing where the holder is its own session and process.
The case tests (`native-role-cases*.test.ts`) use `RoleMail` and `RoleWire` alone, on the same driven clock.
Their mailbox service extends the lease model of the orders tests, adding pages, liveness and scheduled faults rather than another set of lease rules.
`RoleWire` is the one way out to the services.
`RoleLinks` keeps the active NATS connection and replaces it when its sign-in changes.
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
| The host's last word, with a number | A new word. The answer to a claim that went out for that number ends it, and so does `not_allowed`, whichever call brings it |
| Each claim that is out, from the moment it is sent | Its own definite answer, or a `read` that settles it. `unavailable` is no answer: the service can have stored the claim all the same |
| Each release that is out, and that one went out for this epoch | An answer that ends the epoch, or a later claim that is answered `held` |
| Who has the role, as the service said last | An answer that counts. One with an epoch counts if none before had a higher one. One without counts only if its call went out after the library first heard of the newest epoch, and after each call that has said something of the holder since |
| The highest epoch that is over | It only rises, and no answer makes a hold of it again |
| The rights refuse the role | New rights alone. The mode of a release is a fact of its own: a refusal makes it `release`, and a hand-back after that counts again |
| Why a `read` is due: a loss, a refusal, a heartbeat, a question of the host | For each reason, a definite answer to a `read` that went out later. The answer to a claim that counts ends the loss and the heartbeat too |
| How long each kind of call pauses, and since when it has had no answer | Its own kind of call alone |
| What the host heard last, and after which of its words | A word to the host |
| The program's end, with its bounds | `close`. A second one can only shorten it. `RoleMail` keeps it, and every role reads it there: a role goes into its ending with the first event after it, whichever that is, and has not ended before |

Four functions work out the rest: `nextCall` which call goes and when to look again, `canStillWin` whether a claim can still make the session a holder, `isGivenBack` whether the role is surely gone, and `concluded` what the host hears.
The lease also answers whether a holder call can still go before a deadline, from the same scheduling rules as `nextCall`.
The program's end uses that answer, not another approximation of its calls and pauses.
The hand-over follows the epoch of the lease: a new one means that the mailbox is read from the start.
`LeaseChange.mail` says how a hold ends: at `lose` the host gets nothing more, and at `drop` what is owed is forgotten too, since another session has the role.

- One call about the holder is open at a time, for 5 seconds at most.
  A `read` goes beside it after a `superseded`, and a `read` or a release does while the program ends.
  A claim that waits behind a call has not gone out, so it cannot win and nothing waits for it.

- A claim that went out can win until it is settled: by its own answer, by a `read` that went out at least 5 seconds later (10 at the end of the program), or, where it is the only one, by a `read` that names a new epoch of this session.
  `release` answers `taken` only then.
  When another claim goes out, requests older than 12 minutes leave the wire, but the newest unsettled one stays as the doubt for them all.
  That entry settles by a later look alone, never by the rule for a single claim's newly named epoch.

- An epoch of this session that is not over is a whole hold, however the library heard of it.
  Where the host wants the role, it hears `held`, its mail is read, and a soft claim follows, so that the service knows where to push.
  No mail goes to the host before it has heard `held` since it last let the role go, lost it or was refused.

- A role that is let go and wanted again before a release has gone out is held all the while, so the host hears `held` at once.
  After a release has gone out, only an answer to a claim says that it is still held.

- While a release has no answer no claim goes, since a claim would renew the epoch, and the late release would then free the role.
  Where every try was told to wait, nothing can come late, so the claim goes at once and the role stays held.

- A claim by force that named no epoch does not go twice.
  A `read` goes in its place, and that one ends the wish too where it names a holder.

- After a `superseded` the host hears within 5 seconds that the role is lost, with the holder if a `read` has named one by then.

- The library's own waits end at 24 to 30 seconds, and a wait that the service named holds back its own kind of call alone.
  A new word of the host ends a wait of the library for the claim, and never one that the service named.

- A claim names the session before until the role is held for the first time, whatever the host has said or heard since, and never after that.
  Else the direct mail of that session would never come to this one.

- A role that the host was told is lost counts as one that it does not want, until it asks again.
  Else a claim from before the loss, a new connection or new rights would give the session a role that its host knows as lost.

- A wait cannot be made without the time that ends it.
  A pause that the service named is never shortened, since it speaks of the service and not of the connection, the rights or the hold.
  One of more than a day counts as a day, so that no single answer can stop a role for good.

- Each call to the service counts its own time without an answer.
  An answer to another call is no progress for it: the heartbeat's `read` is answered every 90 seconds also while no mail comes and no receipt is taken.
  A `held` is no progress for the mail either, so a role that is won again and again without a page stands still.
  Calls that have had no answer for two minutes after a named pause are an error of their own.
  A role that loses its connection or its rights waits from that moment, also with no call open: the next connection has to claim it again, and until then another session can take it.

- The host's calls outlive a hold of the role, since a host can take minutes for one.
  They count among the 16 of the next hold, and a receipt for one names the epoch that is held when it goes.
  One that is open for two minutes is a line in the log also after its hold.

- After a lost connection, a change of rights or a new hold, no message is given from memory: another session can have handled it meanwhile, so only a new read says what is unread.
  A copy that the host had put off leaves its place in the row, so that nothing stored after it is given before the read has reached it.
  A gap stays, since it speaks of the mailbox and names no message.
  It too waits for that read, since another session can have the role by then and saves it itself.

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

- What the host has handled is owed until its receipt is answered or an answer names another holder.
  The word that an epoch is over says nothing about a message, so its receipt goes again under the next epoch of this session.
  Once the program ends, no claim goes out any more.
  Where something is owed, or the host has let the role go, a `read` goes at once and again each second, as long as the library does not know who has the role or a claim can still win.
  A receipt that has had no answer more than once goes again at once too, since its next try could come after the end.
  If the whole connection is gone, unsent work stays until the final bound in case it returns.
  If only role rights are down while the heartbeat still stands, the roles leave the presence its reserved share.

- Nothing goes out under an epoch that is over, neither a receipt nor a release.

- Before a role goes, each message that the host is done with has had its receipt or refusal under the epoch that goes, also where a late claim has just brought that epoch.
  Else the service gives the message to the next holder again.
  It waits 10 seconds for them at most, less where the program ends sooner, and not at all where the rights refuse the role.
  Behind a `read` or a claim without an answer it waits 5 seconds at most, and behind a pause that was named for another call not at all.
  On a new connection the release waits up to 5 seconds for their answers, since one that overtakes them has the same effect.

- A role that the host wants again before a release can have reached the service stays held, with no release at all.
  Else it would be free for a moment, and its messages would come again.

- A claim that follows a lost lease keeps a growing distance to the last one, so that nothing goes round without a pause.
  It counts there also where a new connection or new rights make it due at once.
  The waits for a role that another process of the session still holds have a count of their own, which goes on only while the host's last word is `pending`.

- No role call waits for the heartbeat, and a heartbeat that fails ends no role.
  While none is taken, two of them are 40 seconds apart at most: 10 for an answer and 30 of pause, also where the service names a longer one.
  A wait that the service names holds back the regular heartbeat too, up to those 30 seconds.
  The read service relies on that when it judges after an absence of its own which sessions are gone.

- The host's `log`, `tell` and `tellSession` can throw, and no role stops for that.

- A session whose sign-in states no rights makes no call for a role, and its mail stays with the listener.

- The end of a program releases no role, so that mail that waits wakes the next start.
  The end of its presence goes last, and after it nothing.
  A presence that had no answer when the end began can still be written after that end, so the end goes once more when it is answered or its time for an answer is over.

- A message reaches the host with the envelope that the library has read, so that no host takes for mail what the library refuses.
  A host's `never` supplies no arbitrary reason: it becomes `host_refused`, or `agent_input_refused` with the instruction's refusal case.
  A message that cannot be read is refused as `unreadable`, and the host hears its id once during a hold, with no content.
  Each time a message is due for the host, also after it was put off, the library checks its payload's delivery mode against the capabilities of the last presence written.
  The wire supplies those capabilities through the required `RoleMailOptions.capabilities` callback.
  A missing capability or an unreadable delivery request ends that copy as `host_refused` and holds up no later copy.

## Session mail host

A plugin that opens `openSessionMailHost` keeps these rules, which the types do not show.

- `identity` is saved with each line and message, so that the plugin's store finds it after a crash.

- `subject` is the verified subject on which the message was published, a subagent's own address too.

- `isDaemonInstruction` comes from the verified origin alone, never from the words, the sender or the source.

- `show`: `effect` resolves once the message is durable in the conversation.
  It rejects with `NeverShownError` where it never can be, and the host then refuses the message for good.

- `handOn` is for a plugin whose subagents have their mail through the session.
  It gives `undefined` for mail that is the session's alone.
  Else `taken` resolves with the reason that the record keeps once the subagent has the message, and rejects where Envoy is to give it again.
  With `showsHere` the session's own agent gets the message too.
  What an operator gives again does not go to it, so the session's agent sees each such message.

- `note` stops no turn.

- `takeBack`: `taken` is out of the harness's queue and unseen, `seen` is in the conversation, and `not-known` can still come.
  For a Stop (`forStop`) the host ends the running turn in the same step, so the harness also takes back what that turn has taken and not shown.

- `accept` is called for a Send and an Aside alone, and asks Dispatch until it answers or `signal` is aborted.
  An attempt that this session took before is `taken`, also where an earlier process or another copy asked for it.
  `card` means that another take stands: the message shows, and nothing of it runs.

- `carryOut` awaits `begin` right before a command starts.
  Where `begin` rejects, nothing starts, and `effect` rejects with the same error.
  It ends with `stopped` where the program took a person's message back in its own Stop and the host did not ask for it: `not-run` where the agent cannot have read it, else `not-known`.
  A message that only waits for a later turn has no such end, and it is shown then.

- `mayHaveSeen` also counts a step that has no saved end, and for a Retry such a step of an earlier attempt (`mayRepeat`).
  The host asks it only where the record has no row, no owed answer and no end of the message.
  It has to settle: the message, a Stop and the mail behind wait for it.

- `wasRead` is always true on Claude Code: its records find only a line that a request carried or that the conversation still holds.

- `mailTimes` gives times at which a call went out, so that none is too late.

- `takes` names the delivery modes of the session's presence.
  Envoy gives a message that may be a repeat also in a mode that is not among them, since an earlier program can have handled it.
  The host refuses such a message unless its record has it.

- Receipts that have no answer are a line in the log alone, since new messages come all the while.

- `startsFirst` is true only on an empty conversation, when this program starts the session's id for the first time.

- `record` is `gone-beside-native-lines` if the record is missing although the conversation has a line that came by native.

- `earlierHere` names only the sessions that this process had before this one: a process that is gone may have shown mail of any other.

- `handledBefore` is what `end` gives for the session that this one replaces, as a value or as a promise.
  Where it is `not-known`, no session counts as ended here, since that session may have shown a message that Envoy gives again.

- A role moves to the new session while the old one is still open, since Envoy gives a role that is free to any session that waits for it.
  From the `leave` of the old session on, only the new one shows the role's messages.
  Once the claim has won, Envoy may refuse the old session's last answers, so the new one looks for each message of a role in the records of the sessions that it replaces.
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

- No subagent may send before `firstList` resolves.

- The function that is given to `change` calls the library's `change` before it returns: a wait in it would let the next `save` overtake the changes.

- The host hears of a release right before the library does, and the outage's `claimRole` comes right before the library's `want` or `take`.
  The library's notices do not name a claim, and the answer to a release can end a silence after the role was claimed again.
  So after a new claim the end of a silence that was told is shown only once the role is held.

- For each role the library tells `silent` and `answers` in turn, and never the same one twice.
  It tells no new `silent` where a role is claimed again during the same silence.

## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.
  `src/dispatch-execute.ts` carries the command table, so code bundled by either Oh My Pi plugin imports a Dispatch helper from its defining module to avoid pulling that table into the extension.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

- NATS connections use nats.js v3: `@nats-io/transport-node` and `@nats-io/nats-core`.
  `@nats-io/jetstream` and `@nats-io/kv` are test-only dependencies, since a session reads its frames from the listener's relay and opens no stream or bucket itself.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles.
The `dispatch` command bundle is in `@legion/dispatch-client` (`//packages/dispatch-client:dispatch_cli_bundle`).
Run the suite through the package's `test` script, which sets the guard; the package's `bunfig.toml` loads the row-deadline preload for every `bun test` here.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived (moves to `dispatch-client` with map 2).

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
